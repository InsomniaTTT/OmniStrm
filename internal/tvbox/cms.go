// Package tvbox 实现内置于 strm-gen 的开源 TVBox 苹果 CMS JSON 采集客户端、
// 轻量级 M3U8 去广告动态代理、以及「reality TV」Emby 独立库的追更与最新综艺自动同步引擎。
package tvbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
	"strm-gen/internal/wishlist"
)

// Episode 表示单期综艺或单集剧集。
type Episode struct {
	Index int    `json:"index"` // 1 基集号
	Name  string `json:"name"`  // 原始期数/集名，如 "20261227期"、"第01集"
	URL   string `json:"url"`   // 原始 .m3u8 地址
}

// VodItem 表示从苹果 CMS JSON 接口解析出的单部影视/综艺详情。
type VodItem struct {
	SiteKey  string    `json:"site_key"`
	SiteName string    `json:"site_name"`
	VodID    string    `json:"vod_id"`
	Title    string    `json:"title"`
	TypeName string    `json:"type_name"`
	Year     string    `json:"year,omitempty"`
	Area     string    `json:"area,omitempty"`
	Pic      string    `json:"pic,omitempty"`
	Remarks  string    `json:"remarks,omitempty"`
	Blurb    string    `json:"blurb,omitempty"`
	VodTime  string    `json:"vod_time,omitempty"`
	Episodes []Episode `json:"episodes,omitempty"`
	EpCount  int       `json:"ep_count"`
}

// DefaultSites 返回在 R4S 上实测支持关键词搜索、且视频分片端口兼容网页端+Infuse 的开源苹果 CMS JSON 采集源。
// 注：红牛/豪华/爱奇艺采集走 :65 端口会被浏览器拦截，天涯/最大资源服务端关闭了 wd 搜索接口，均默认关闭作为备选。
func DefaultSites() []config.TVBoxSite {
	return []config.TVBoxSite{
		{Key: "mdzy", Name: "魔都资源（推荐/无加密）", API: "https://www.mdzyapi.com/api.php/provide/vod/", Enabled: true},
		{Key: "jinying", Name: "金鹰资源", API: "https://jyzyapi.com/provide/vod/from/jinyingm3u8/", Enabled: true},
		{Key: "gszy", Name: "光速资源", API: "https://api.guangsuapi.com/api.php/provide/vod/", Enabled: true},
		{Key: "tyzy", Name: "天涯资源（仅列表/不支持搜索）", API: "https://tyyszy.com/api.php/provide/vod/", Enabled: false},
		{Key: "hnzy", Name: "红牛资源（:65端口/仅Infuse）", API: "https://www.hongniuzy2.com/api.php/provide/vod/", Enabled: false},
		{Key: "hhzy", Name: "豪华资源（:65端口/仅Infuse）", API: "https://hhzyapi.com/api.php/provide/vod/", Enabled: false},
		{Key: "iqiyi", Name: "爱奇艺采集（:65端口/仅Infuse）", API: "https://iqiyizyapi.com/api.php/provide/vod/", Enabled: false},
		{Key: "360zy", Name: "360资源（备用）", API: "https://360zy.com/api.php/provide/vod/", Enabled: false},
	}
}

// DefaultAutoSyncCategories 返回默认自动同步的综艺/真人秀分类匹配词。
func DefaultAutoSyncCategories() []string {
	return []string{"综艺", "真人秀"}
}

type cmsEnvelope struct {
	Code      any               `json:"code"`
	Msg       string            `json:"msg"`
	Page      any               `json:"page"`
	PageCount any               `json:"pagecount"`
	Total     any               `json:"total"`
	List      []json.RawMessage `json:"list"`
}

func stripAlphaNumHan(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r >= 0x4e00 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// fuzzyRuneOverlap 计算查询词中有多少比例的字符出现在片名中（用于错字模糊匹配，如 "后会有期" vs "后会友期" = 3/4 = 0.75）。
func fuzzyRuneOverlap(title, keyword string) float64 {
	st, sk := stripAlphaNumHan(title), stripAlphaNumHan(keyword)
	if st == "" || sk == "" {
		return 0
	}
	kr := []rune(sk)
	if len(kr) < 2 {
		return 0
	}
	tSet := make(map[rune]int)
	for _, r := range st {
		tSet[r]++
	}
	hit := 0
	for _, r := range kr {
		if tSet[r] > 0 {
			hit++
			tSet[r]--
		}
	}
	return float64(hit) / float64(len(kr))
}

// matchesSearchKeyword 严格校验搜索结果片名是否真正匹配用户查询词（或其纠偏后的标准片名），
// 防止某些关闭了 wd 搜索接口的 CMS 站直接吐出首页随机短剧污染结果列表。
func matchesSearchKeyword(title, keyword string) bool {
	nt := strings.ToLower(strings.TrimSpace(title))
	nk := strings.ToLower(strings.TrimSpace(keyword))
	if nt == "" || nk == "" {
		return false
	}
	if strings.Contains(nt, nk) {
		return true
	}
	// 支持空格分词匹配（如搜 "哈哈哈哈哈 第六季" 命中 "哈哈哈哈哈第六季"）
	tokens := strings.Fields(nk)
	if len(tokens) > 1 {
		for _, tok := range tokens {
			if !strings.Contains(nt, tok) {
				return false
			}
		}
		return true
	}
	st, sk := stripAlphaNumHan(nt), stripAlphaNumHan(nk)
	return sk != "" && strings.Contains(st, sk)
}

func matchesAnyKeyword(title string, keywords []string, allowFuzzy bool) bool {
	for _, k := range keywords {
		if matchesSearchKeyword(title, k) {
			return true
		}
	}
	if allowFuzzy {
		for _, k := range keywords {
			if len([]rune(stripAlphaNumHan(k))) >= 3 && fuzzyRuneOverlap(title, k) >= 0.65 {
				return true
			}
		}
	}
	return false
}

// SearchAllSites 并发搜索全部已启用的 TVBox JSON 采集源并汇总返回（支持自动剥离年份、豆瓣同音错字纠偏与前导字模糊兜底）。
func SearchAllSites(ctx context.Context, hc *http.Client, sites []config.TVBoxSite, keyword string) ([]VodItem, []string) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}

	base, hintYear := wishlist.SplitQueryAndYear(kw)
	if base == "" {
		base = kw
	}

	// 快速查一次豆瓣联想（上限 2.5s）：自动把同音错字（如 "后会有期2026" -> "后会友期"）或英文名纠偏为标准中文名
	var searchTerms []string
	seenTerm := map[string]bool{}
	addTerm := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		lk := strings.ToLower(s)
		if seenTerm[lk] {
			return
		}
		seenTerm[lk] = true
		searchTerms = append(searchTerms, s)
	}

	correctedTitle := ""
	mCtx, mCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	meta := wishlist.ResolveMediaMeta(mCtx, hc, kw)
	mCancel()
	if meta != nil && strings.TrimSpace(meta.Title) != "" {
		cand := strings.TrimSpace(meta.Title)
		if !strings.EqualFold(cand, base) {
			correctedTitle = cand
			addTerm(cand)
		}
	}
	addTerm(base)

	runPass := func(terms []string, allowFuzzy bool) ([]VodItem, []string) {
		var (
			mu       sync.Mutex
			all      []VodItem
			warnings []string
			seenVod  = map[string]bool{}
			wg       sync.WaitGroup
		)
		for _, s := range sites {
			if !s.Enabled || strings.TrimSpace(s.API) == "" {
				continue
			}
			for _, term := range terms {
				site := s
				t := term
				wg.Add(1)
				go func() {
					defer wg.Done()
					sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
					defer cancel()
					items, err := SearchSite(sCtx, hc, site, t)
					mu.Lock()
					if err != nil {
						warnings = append(warnings, fmt.Sprintf("%s: %v", site.Name, err))
					} else {
						for _, it := range items {
							if !matchesAnyKeyword(it.Title, searchTerms, allowFuzzy) {
								continue
							}
							uid := it.SiteKey + ":" + it.VodID
							if seenVod[uid] {
								continue
							}
							seenVod[uid] = true
							all = append(all, it)
						}
					}
					mu.Unlock()
				}()
			}
		}
		wg.Wait()
		return all, warnings
	}

	all, warnings := runPass(searchTerms, false)

	// 若精确词与纠偏词均未命中（或用户输入带年份/错字且仅搜到无关老片），用前 2 个字做一次模糊兜底
	if len(all) == 0 {
		rs := []rune(stripAlphaNumHan(base))
		if len(rs) >= 3 {
			prefix := string(rs[:2])
			fbItems, _ := runPass([]string{prefix}, true)
			all = append(all, fbItems...)
		}
	}

	lBase := strings.ToLower(base)
	lCorr := strings.ToLower(correctedTitle)
	sort.SliceStable(all, func(i, j int) bool {
		ti, tj := strings.ToLower(all[i].Title), strings.ToLower(all[j].Title)
		// 1. 纠偏标准片名 / 精确片名优先
		iExact := (lCorr != "" && ti == lCorr) || ti == lBase
		jExact := (lCorr != "" && tj == lCorr) || tj == lBase
		if iExact != jExact {
			return iExact
		}
		// 2. 若用户显式带了年份（如 "后会有期2026"），同年份结果优先
		if hintYear != "" {
			iY, jY := strings.TrimSpace(all[i].Year) == hintYear, strings.TrimSpace(all[j].Year) == hintYear
			if iY != jY {
				return iY
			}
		}
		// 3. 前缀匹配优先
		iPre := (lCorr != "" && strings.HasPrefix(ti, lCorr)) || strings.HasPrefix(ti, lBase)
		jPre := (lCorr != "" && strings.HasPrefix(tj, lCorr)) || strings.HasPrefix(tj, lBase)
		if iPre != jPre {
			return iPre
		}
		// 4. 优先无加密主力源（魔都资源）
		iMd, jMd := all[i].SiteKey == "mdzy", all[j].SiteKey == "mdzy"
		if iMd != jMd {
			return iMd
		}
		// 5. 年份越新越靠前，同年份集数多者靠前
		if all[i].Year != all[j].Year {
			return all[i].Year > all[j].Year
		}
		if all[i].EpCount != all[j].EpCount {
			return all[i].EpCount > all[j].EpCount
		}
		return all[i].VodTime > all[j].VodTime
	})
	return all, warnings
}

// SearchSite 在单个苹果 CMS JSON 站点按关键词搜索并返回完整播放分集信息。
func SearchSite(ctx context.Context, hc *http.Client, site config.TVBoxSite, keyword string) ([]VodItem, error) {
	u, err := buildCMSURL(site.API, map[string]string{
		"ac": "detail",
		"wd": strings.TrimSpace(keyword),
	})
	if err != nil {
		return nil, err
	}
	return fetchCMSItems(ctx, hc, site, u)
}

// ListRecent 拉取单个站点最近 hours 小时内更新的第 page 页影片详情。
func ListRecent(ctx context.Context, hc *http.Client, site config.TVBoxSite, hours, page int) ([]VodItem, error) {
	if hours <= 0 {
		hours = 168
	}
	if page <= 0 {
		page = 1
	}
	u, err := buildCMSURL(site.API, map[string]string{
		"ac": "detail",
		"h":  strconv.Itoa(hours),
		"pg": strconv.Itoa(page),
	})
	if err != nil {
		return nil, err
	}
	return fetchCMSItems(ctx, hc, site, u)
}

// FetchDetail 按 vod_id 获取单部剧集最新完整分集列表。
func FetchDetail(ctx context.Context, hc *http.Client, site config.TVBoxSite, vodID string) (*VodItem, error) {
	u, err := buildCMSURL(site.API, map[string]string{
		"ac":  "detail",
		"ids": strings.TrimSpace(vodID),
	})
	if err != nil {
		return nil, err
	}
	items, err := fetchCMSItems(ctx, hc, site, u)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("未在 %s 找到 vod_id=%s", site.Name, vodID)
	}
	return &items[0], nil
}

// FetchDetailsBatch 批量拉取同一站点多个 vod_id 的详情（按 20 个一批，大幅加速追更同步）。
func FetchDetailsBatch(ctx context.Context, hc *http.Client, site config.TVBoxSite, vodIDs []string) ([]VodItem, error) {
	if len(vodIDs) == 0 {
		return nil, nil
	}
	var all []VodItem
	const chunkSize = 20
	for i := 0; i < len(vodIDs); i += chunkSize {
		end := i + chunkSize
		if end > len(vodIDs) {
			end = len(vodIDs)
		}
		u, err := buildCMSURL(site.API, map[string]string{
			"ac":  "detail",
			"ids": strings.Join(vodIDs[i:end], ","),
		})
		if err != nil {
			continue
		}
		items, err := fetchCMSItems(ctx, hc, site, u)
		if err != nil {
			if len(all) == 0 && i == 0 {
				return nil, err
			}
			continue
		}
		all = append(all, items...)
	}
	return all, nil
}

// TestSite 测试单个 CMS 采集源是否返回合法 JSON 数据。
func TestSite(ctx context.Context, hc *http.Client, site config.TVBoxSite) (int, error) {
	u, err := buildCMSURL(site.API, map[string]string{"ac": "list"})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, err
	}
	var env cmsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, fmt.Errorf("非标准 CMS JSON 接口")
	}
	total := anyInt(env.Total)
	if total <= 0 && len(env.List) == 0 {
		return 0, fmt.Errorf("接口返回空列表")
	}
	return total, nil
}

func fetchCMSItems(ctx context.Context, hc *http.Client, site config.TVBoxSite, endpoint string) ([]VodItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var env cmsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("解析 JSON 失败: %w", err)
	}

	out := make([]VodItem, 0, len(env.List))
	for _, raw := range env.List {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		vid := anyStr(m["vod_id"])
		name := strings.TrimSpace(anyStr(m["vod_name"]))
		if vid == "" || name == "" {
			continue
		}
		eps := ParsePlayEpisodes(anyStr(m["vod_play_from"]), anyStr(m["vod_play_url"]))
		if len(eps) == 0 {
			continue
		}
		blurb := stripHTMLTags(anyStr(m["vod_content"]))
		if blurb == "" {
			blurb = stripHTMLTags(anyStr(m["vod_blurb"]))
		}
		if len([]rune(blurb)) > 260 {
			blurb = string([]rune(blurb)[:260]) + "…"
		}
		out = append(out, VodItem{
			SiteKey:  site.Key,
			SiteName: site.Name,
			VodID:    vid,
			Title:    name,
			TypeName: strings.TrimSpace(anyStr(m["type_name"])),
			Year:     strings.TrimSpace(anyStr(m["vod_year"])),
			Area:     strings.TrimSpace(anyStr(m["vod_area"])),
			Pic:      strings.TrimSpace(anyStr(m["vod_pic"])),
			Remarks:  strings.TrimSpace(anyStr(m["vod_remarks"])),
			Blurb:    blurb,
			VodTime:  strings.TrimSpace(anyStr(m["vod_time"])),
			Episodes: eps,
			EpCount:  len(eps),
		})
	}
	return out, nil
}

// ParsePlayEpisodes 解析苹果 CMS 的 vod_play_from 与 vod_play_url（$$$ 分隔播放器、# 分隔分集、$ 分隔集名与地址），
// 自动挑选包含 .m3u8 播放流的线路，跳过网页 iframe 播放器线路。
func ParsePlayEpisodes(playFrom, playURL string) []Episode {
	if strings.TrimSpace(playURL) == "" {
		return nil
	}
	fromGroups := strings.Split(playFrom, "$$$")
	urlGroups := strings.Split(playURL, "$$$")

	bestIdx := -1
	bestScore := -1
	for i, grp := range urlGroups {
		lowGrp := strings.ToLower(grp)
		score := 0
		if strings.Contains(lowGrp, ".m3u8") {
			score += 100
		}
		if i < len(fromGroups) && strings.Contains(strings.ToLower(fromGroups[i]), "m3u8") {
			score += 50
		}
		if score > bestScore && strings.Contains(lowGrp, "http") {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		bestIdx = 0
	}

	rawEps := strings.Split(urlGroups[bestIdx], "#")
	out := make([]Episode, 0, len(rawEps))
	for _, entry := range rawEps {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		var epName, epURL string
		if idx := strings.Index(entry, "$"); idx >= 0 {
			epName = strings.TrimSpace(entry[:idx])
			epURL = strings.TrimSpace(entry[idx+1:])
		} else {
			epURL = entry
		}
		if !config.IsHTTPPrefix(epURL) {
			continue
		}
		// 仅收录可由 Emby/HLS 直接播放的流（.m3u8 或常见直链视频），过滤 HTML 网页播放器
		lowU := strings.ToLower(epURL)
		if !strings.Contains(lowU, ".m3u8") && !strings.Contains(lowU, ".mp4") && !strings.Contains(lowU, ".mkv") {
			continue
		}
		if epName == "" {
			epName = fmt.Sprintf("第%02d集", len(out)+1)
		}
		out = append(out, Episode{
			Index: len(out) + 1,
			Name:  epName,
			URL:   epURL,
		})
	}
	return out
}

var (
	reLineComment = regexp.MustCompile(`(?m)^\s*//.*$`)
	reHTMLTags    = regexp.MustCompile(`<[^>]+>`)
)

// ImportFromTVBoxConfig 从任意开源 TVBox 配置 JSON URL 中提取所有标准苹果 CMS JSON 源（type=1）。
func ImportFromTVBoxConfig(ctx context.Context, hc *http.Client, configURL string) ([]config.TVBoxSite, error) {
	if hc == nil {
		hc = wishlist.NewIPv4HTTPClient(15 * time.Second)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(configURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("拉取 TVBox 配置失败 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	cleaned := reLineComment.ReplaceAll(raw, nil)
	var parsed struct {
		Sites []struct {
			Key  string `json:"key"`
			Name string `json:"name"`
			Type int    `json:"type"`
			API  string `json:"api"`
		} `json:"sites"`
	}
	if err := json.Unmarshal(cleaned, &parsed); err != nil {
		return nil, fmt.Errorf("解析 TVBox JSON 失败（部分加密配置不支持直接解析）: %w", err)
	}

	seenAPI := map[string]bool{}
	var out []config.TVBoxSite
	for i, s := range parsed.Sites {
		apiURL := strings.TrimSpace(s.API)
		if s.Type != 1 || !config.IsHTTPPrefix(apiURL) || !strings.Contains(strings.ToLower(apiURL), "provide/vod") {
			continue
		}
		norm := strings.TrimRight(strings.ToLower(apiURL), "/")
		if seenAPI[norm] {
			continue
		}
		seenAPI[norm] = true
		key := sanitizeKey(s.Key)
		if key == "" {
			key = fmt.Sprintf("site%d", i+1)
		}
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = key
		}
		out = append(out, config.TVBoxSite{
			Key:     key,
			Name:    name,
			API:     apiURL,
			Enabled: true,
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("该配置中未找到标准苹果 CMS JSON 源（type=1 且含 provide/vod）")
	}
	return out, nil
}

func buildCMSURL(baseAPI string, params map[string]string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseAPI))
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func sanitizeKey(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range low {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func stripHTMLTags(s string) string {
	s = reHTMLTags.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	return strings.Join(strings.Fields(s), " ")
}

func anyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		return fmt.Sprint(x)
	}
}

func anyInt(v any) int {
	n, _ := strconv.Atoi(strings.TrimSpace(anyStr(v)))
	return n
}
