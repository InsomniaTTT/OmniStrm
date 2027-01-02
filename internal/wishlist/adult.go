package wishlist

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/cloud115"
	"strm-gen/internal/config"
	"strm-gen/internal/source"
)

// 常用简繁互转字符表（覆盖中文影视、女优艺名、字幕与成人专区高频汉字，零外部依赖）。
const (
	s2tSimplified = "国产无码亚结丝袜萝传媒极伦调学师选辑网红湾韩双飞内颜诱处邻护汉动画里苍桥枫樱爱梦泽优纱铃丽华莲实绘纯广艳娇骚荡欲乐欢亲剧录频清蓝经独专现场窥泄约模妇妈校园办室酒馆车震战群换绿绑缚恋丰满翘长值顶级品创资源套装热推荐破解幕轨译组压缩整删减节点击观看免费员福写图风妩媚感渔吊带开档连体泳仆兔袍粤语对话听声喘喷湿润致线反差主偶东热道勒呆韵离单闺蜜表嫂婶卖递按技医院诊宿舍书电梯铁桌议温浴池滩营帐森疗检查催停止时间越触界恶堕魅灵兽猫狐龙圣剑骑宫复仇报胁强暴轮奸迷药醉睡轨叛通伦胞胎趴狂派直屏票定制包养援围媛演明脸变伪漫游戏彩圣去兵吞后乘当观汉喉齐庭扩具蛋棒假阳抠失浆液拉质超光盘印净藏绝稀播发抢先载结单链分享传网云严禁满区岛欧亚华体双嵌挂软配"
	s2tTraditional = "國產無碼亞結絲襪蘿傳媒極倫調學師選輯網紅灣韓雙飛內顏誘處鄰護漢動畫裏蒼橋楓櫻愛夢澤優紗鈴麗華蓮實繪純廣艷嬌騷蕩慾樂歡親劇錄頻清藍經獨專現場窺洩約模婦媽校園辦室酒館車震戰群換綠綁縛戀豐滿翹長值頂級品創資源套裝熱推薦破解幕軌譯組壓縮整刪減節點擊觀看免費員福寫圖風嫵媚感漁吊帶開檔連體泳僕兔袍粵語對話聽聲喘噴濕潤緻線反差主偶東熱道勒呆韻離單閨蜜表嫂嬸賣遞按技醫院診宿舍書電梯鐵桌議溫浴池灘營帳森療檢查催停止時間越觸界惡墮魅靈獸貓狐龍聖劍騎宮復仇報脅強暴輪姦迷藥醉睡軌叛通倫胞胎趴狂派直屏票定制包養援圍媛演明臉變偽漫遊戲彩聖去兵吞後乘當觀漢喉齊庭擴具蛋棒假陽摳失漿液拉質超光盤印淨藏絕稀播發搶先載結單鏈分享傳網雲嚴禁滿區島歐亞華體雙嵌掛軟配"
)

var (
	s2tRuneMap map[rune]rune
	t2sRuneMap map[rune]rune

	reMainstreamMovieNoise = regexp.MustCompile(`(?i)国产电影|电影《|豆瓣|国粤语|国语配音|粤语配音|全\s*\d+\s*集|电视剧|短剧|真人秀|综艺|动画电影|央视|纪录片|系列合集|\d+部合集|高码率\s*DDP5\.1`)
	reAdultCNSignal        = regexp.MustCompile(`(?i)中文字幕|中字|中文|国语|國語|国产|國產|麻豆|果冻|果凍|天美|星空|糖心|91大神|91cm|玩偶姐姐|无码|無碼|破解|流出|汉化|漢化|繁中|简中|簡中|字幕|极品|極品|自拍|探花|约炮|約炮|网曝|網曝|网红|網紅`)
	reJavDBVideoLink       = regexp.MustCompile(`href="(/v/[A-Za-z0-9]+)"`)
	reJavDBTitleTag        = regexp.MustCompile(`(?is)<title>\s*([^<]+?)\s*</title>`)
	reJavDBCurrentTitle    = regexp.MustCompile(`(?is)<strong[^>]*class="[^"]*current-title[^"]*"[^>]*>(.*?)</strong>`)
	reJavDBMagnetBlock     = regexp.MustCompile(`(?is)<div[^>]*class="[^"]*\bitem\b[^"]*"[^>]*data-type="magnet"[^>]*>(.*?)<div class="buttons">`)
	reJavDBDataSize        = regexp.MustCompile(`data-size="(\d+)"`)
	reJavDBDataDate        = regexp.MustCompile(`data-date="(\d{8})"`)
	reJavDBMagnetHref      = regexp.MustCompile(`href="(magnet:\?xt=urn:btih:[^"]+)"`)
	reJavDBMagnetName      = regexp.MustCompile(`(?is)<span[^>]*class="name"[^>]*>(.*?)</span>`)
	reJavDBMagnetMeta      = regexp.MustCompile(`(?is)<span[^>]*class="meta"[^>]*>(.*?)</span>`)
	reHTMLStrip            = regexp.MustCompile(`<[^>]+>`)
)

func init() {
	sr := []rune(s2tSimplified)
	tr := []rune(s2tTraditional)
	n := len(sr)
	if len(tr) < n {
		n = len(tr)
	}
	s2tRuneMap = make(map[rune]rune, n)
	t2sRuneMap = make(map[rune]rune, n)
	for i := 0; i < n; i++ {
		if sr[i] == tr[i] {
			continue
		}
		if _, ok := s2tRuneMap[sr[i]]; !ok {
			s2tRuneMap[sr[i]] = tr[i]
		}
		if _, ok := t2sRuneMap[tr[i]]; !ok {
			t2sRuneMap[tr[i]] = sr[i]
		}
	}
}

func toTraditionalCN(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if nr, ok := s2tRuneMap[r]; ok {
			b.WriteRune(nr)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func toSimplifiedCN(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if nr, ok := t2sRuneMap[r]; ok {
			b.WriteRune(nr)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ExpandAdultQueries 针对私密/18+ 检索词做智能多形态扩展（供磁力源与自定义在线源复用）：
// 1. 番号格式归一（"ssis001" -> "SSIS-001", "SSIS001"）；
// 2. 英文词去空格紧凑变体（"hongkong doll" -> "hongkongdoll"，在 Sukebei / DHT 命中率提升 50-100 倍）；
// 3. 中文简繁双查（"国产" -> "国产"+"國產"，"波多野结衣" -> "波多野结衣"+"波多野結衣"）。
func ExpandAdultQueries(raw string) []string {
	return expandAdultQueries(raw)
}

// expandAdultQueries 针对私密/18+ 检索词做智能多形态扩展。
func expandAdultQueries(raw string) []string {
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		k := strings.ToLower(s)
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}

	if m := reAdultCodeSep.FindStringSubmatch(q); len(m) == 3 {
		prefix := strings.ToUpper(m[1])
		num := m[2]
		add(prefix + "-" + num)
		add(prefix + num)
	}
	add(q)

	// 含空格的英文名补充紧凑无空格变体（如 "hongkong doll" -> "hongkongdoll"）
	if !hasHan(q) && hasLatinLetters(q) && strings.ContainsAny(q, " _-") {
		compact := strings.NewReplacer(" ", "", "_", "", "-", "").Replace(q)
		if len(compact) >= 4 {
			add(compact)
		}
	}

	// 中文简繁双查（覆盖 Sukebei / 港台 DHT 大量繁体标题）
	if hasHan(q) {
		if trad := toTraditionalCN(q); trad != q {
			add(trad)
		}
		if simp := toSimplifiedCN(q); simp != q {
			add(simp)
		}
	}

	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

// searchAdultAll 是「私密 (18+)」分类专属聚合管线：跳过豆瓣/IMDB/烂番茄，
// 并发搜索 Sukebei Nyaa（按做种排序 + 简繁/无空格/中字多词并发）+ Torrents-CSV 全球 DHT JSON API +
// 海盗湾 cat=500 + PanSou（过滤普通电影噪音），并对中文/中字资源加权置顶。
func searchAdultAll(ctx context.Context, hc *http.Client, opts SearchOptions, start time.Time) *SearchResponse {
	q := strings.TrimSpace(opts.Query)
	queries := expandAdultQueries(q)
	isCode := reAdultCodeSep.MatchString(q)

	meta := &MediaMeta{
		Query:       q,
		Title:       q,
		MediaType:   "adult",
		SearchTerms: queries,
	}
	meta.ExistingLocal = FindLocalMatches(opts.Tasks, meta)

	var (
		mu       sync.Mutex
		all      []SearchResult
		warnings []string
		wg       sync.WaitGroup
	)
	addResults := func(items []SearchResult, warn string) {
		mu.Lock()
		all = append(all, items...)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		mu.Unlock()
	}

	// 1. Sukebei Nyaa RSS（按做种降序，并发检索全部简繁/去空格变体；番号再补一次 "<番号> 中文" 精准拉中文字幕）
	sukebeiQueries := append([]string(nil), queries...)
	if isCode && len(queries) > 0 {
		sukebeiQueries = append(sukebeiQueries, queries[0]+" 中文")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		var sWG sync.WaitGroup
		var sMu sync.Mutex
		var gotAny bool
		var firstErr error
		for _, sq := range sukebeiQueries {
			sq := sq
			sWG.Add(1)
			go func() {
				defer sWG.Done()
				sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
				defer cancel()
				items, err := searchSukebei(sCtx, hc, sq)
				sMu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else if len(items) > 0 {
					gotAny = true
				}
				sMu.Unlock()
				if len(items) > 0 {
					addResults(items, "")
				}
			}()
		}
		sWG.Wait()
		if !gotAny && firstErr != nil {
			addResults(nil, "Sukebei: "+firstErr.Error())
		}
	}()

	// 2. Knaben 多站聚合 JSON API（聚合 1337x / LimeTorrents / Sukebei / TPB / RuTracker 等，需走代理或直连可达）
	knabenQueries := queries
	if len(knabenQueries) > 2 {
		knabenQueries = knabenQueries[:2]
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		var kWG sync.WaitGroup
		var kMu sync.Mutex
		var gotAny bool
		var firstErr error
		for _, kq := range knabenQueries {
			kq := kq
			kWG.Add(1)
			go func() {
				defer kWG.Done()
				kCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				items, err := searchKnaben(kCtx, hc, kq)
				kMu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else if len(items) > 0 {
					gotAny = true
				}
				kMu.Unlock()
				if len(items) > 0 {
					addResults(items, "")
				}
			}()
		}
		kWG.Wait()
		if !gotAny && firstErr != nil {
			addResults(nil, "Knaben: "+firstErr.Error())
		}
	}()

	// 3. JavDB 中文番号/女优磁力库（含中文字幕/无码破解/高清精确标注，走 PassWall 代理毫秒级返回）
	wg.Add(1)
	go func() {
		defer wg.Done()
		jCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		items, err := searchJavDB(jCtx, hc, queries[0])
		if err != nil {
			addResults(nil, "JavDB: "+err.Error())
			return
		}
		addResults(items, "")
	}()

	// 4. Torrents-CSV 全球 DHT JSON API（免反爬、含做种与体积、含大量中文合集与 4K 资源）
	dhtQueries := queries
	if len(dhtQueries) > 3 {
		dhtQueries = dhtQueries[:3]
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		var dWG sync.WaitGroup
		var dMu sync.Mutex
		var gotAny bool
		var firstErr error
		for _, dq := range dhtQueries {
			dq := dq
			dWG.Add(1)
			go func() {
				defer dWG.Done()
				dCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				items, err := searchTorrentsCSV(dCtx, hc, dq)
				dMu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else if len(items) > 0 {
					gotAny = true
				}
				dMu.Unlock()
				if len(items) > 0 {
					addResults(items, "")
				}
			}()
		}
		dWG.Wait()
		if !gotAny && firstErr != nil {
			addResults(nil, "DHT磁力: "+firstErr.Error())
		}
	}()

	// 3. 海盗湾 TPB 成人分区（cat=500，优先使用非中文词或紧凑英文词）
	tpbQueries := []string{}
	for _, cand := range queries {
		if !hasHan(cand) && hasLatinLetters(cand) {
			tpbQueries = append(tpbQueries, cand)
			if len(tpbQueries) >= 2 {
				break
			}
		}
	}
	if len(tpbQueries) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tpbHC := newHTTP1IPv4Client(12 * time.Second)
			var tWG sync.WaitGroup
			var tMu sync.Mutex
			var gotAny bool
			var firstErr error
			for _, tq := range tpbQueries {
				tq := tq
				tWG.Add(1)
				go func() {
					defer tWG.Done()
					pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
					defer cancel()
					items, err := fetchPirateBayOnce(pCtx, tpbHC, tq, "500")
					tMu.Lock()
					if err != nil {
						if firstErr == nil {
							firstErr = err
						}
					} else if len(items) > 0 {
						gotAny = true
					}
					tMu.Unlock()
					if len(items) > 0 {
						addResults(items, "")
					}
				}()
			}
			tWG.Wait()
			if !gotAny && firstErr != nil {
				addResults(nil, "海盗湾: "+firstErr.Error())
			}
		}()
	}

	// 4. PanSou（保留 115 秒存与磁力，过滤普通院线电影/电视剧噪音以免淹没私密结果）
	if psURL := strings.TrimRight(strings.TrimSpace(opts.PanSouURL), "/"); psURL != "" {
		psQueries := queries
		if len(psQueries) > 2 {
			psQueries = psQueries[:2]
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var psWG sync.WaitGroup
			var psMu sync.Mutex
			var gotAny bool
			var firstErr error
			for _, pq := range psQueries {
				pq := pq
				psWG.Add(1)
				go func() {
					defer psWG.Done()
					pCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
					defer cancel()
					items, err := searchPanSou(pCtx, hc, psURL, pq)
					psMu.Lock()
					if err != nil {
						if firstErr == nil {
							firstErr = err
						}
					} else {
						filtered := filterPanSouForAdult(items)
						if len(filtered) > 0 {
							gotAny = true
							addResults(filtered, "")
						}
					}
					psMu.Unlock()
				}()
			}
			psWG.Wait()
			if !gotAny && firstErr != nil {
				addResults(nil, "PanSou: "+firstErr.Error())
			}
		}()
	}

	// 5. 可选 Torznab（Prowlarr / Jackett）
	if tzURL := strings.TrimSpace(opts.TorznabURL); tzURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			items, err := searchTorznab(pCtx, hc, tzURL, opts.TorznabKey, queries[0], "")
			if err != nil {
				addResults(nil, "Torznab: "+err.Error())
				return
			}
			addResults(items, "")
		}()
	}

	wg.Wait()

	ranked := rankAndDedupResults(all, meta)
	counts := map[string]int{}
	for _, r := range ranked {
		counts[r.SourceGroup]++
	}
	return &SearchResponse{
		Meta:         meta,
		Results:      ranked,
		SourceCounts: counts,
		Warnings:     warnings,
		ElapsedMs:    time.Since(start).Milliseconds(),
	}
}

// filterPanSouForAdult 清理 PanSou 常规影视频道混入的院线电影/连续剧/综艺噪音，
// 同时保留所有含私密特征或来自 18+ 频道的 115 秒存与磁力。
func filterPanSouForAdult(items []SearchResult) []SearchResult {
	out := make([]SearchResult, 0, len(items))
	for _, it := range items {
		if reAdultJunk.MatchString(it.Title) || reAdultCodeSep.MatchString(it.Title) {
			out = append(out, it)
			continue
		}
		if reMainstreamMovieNoise.MatchString(it.Title) {
			continue
		}
		// 夸克频道基本全为常规影视/短剧，私密搜索无明确信号时跳过，防止刷屏
		if it.Kind == "quark" {
			continue
		}
		out = append(out, it)
	}
	return out
}

func searchSukebei(ctx context.Context, hc *http.Client, query string) ([]SearchResult, error) {
	endpoint := "https://sukebei.nyaa.si/?page=rss&q=" + url.QueryEscape(strings.TrimSpace(query)) + "&s=seeders&o=desc"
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseSukebeiRSS(body)
}

func parseSukebeiRSS(body []byte) ([]SearchResult, error) {
	var rss struct {
		Channel struct {
			Items []struct {
				Title    string `xml:"title"`
				PubDate  string `xml:"pubDate"`
				Seeders  string `xml:"seeders"`
				InfoHash string `xml:"infoHash"`
				Size     string `xml:"size"`
				Category string `xml:"category"`
				Trusted  string `xml:"trusted"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &rss); err != nil {
		return nil, err
	}
	var out []SearchResult
	for i, it := range rss.Channel.Items {
		if i >= 60 {
			break
		}
		hash := strings.ToLower(strings.TrimSpace(it.InfoHash))
		if len(hash) < 32 {
			continue
		}
		title := strings.TrimSpace(it.Title)
		seeds, _ := strconv.Atoi(strings.TrimSpace(it.Seeders))
		szBytes := parseSizeFromText("[" + strings.TrimSpace(it.Size) + "]")
		szText := strings.TrimSpace(it.Size)
		if szText == "" && szBytes > 0 {
			szText = source.FormatSizeMB(szBytes)
		}
		var tags []string
		if strings.EqualFold(strings.TrimSpace(it.Trusted), "yes") {
			tags = append(tags, "可信源")
		}
		mag := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(title))
		out = append(out, SearchResult{
			Kind:        "magnet",
			Source:      "Sukebei",
			SourceGroup: "sukebei",
			Title:       title,
			URL:         mag,
			InfoHash:    hash,
			SizeBytes:   szBytes,
			SizeText:    szText,
			Seeders:     seeds,
			Tags:        tags,
			PublishTime: formatShortDate(it.PubDate),
		})
	}
	return out, nil
}

// searchTorrentsCSV 查询公开 DHT 索引接口 torrents-csv.com，补充中文网红/合集/无码磁力。
func searchTorrentsCSV(ctx context.Context, hc *http.Client, query string) ([]SearchResult, error) {
	endpoint := "https://torrents-csv.com/service/search?q=" + url.QueryEscape(strings.TrimSpace(query)) + "&size=50"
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseTorrentsCSVJSON(body)
}

func parseTorrentsCSVJSON(body []byte) ([]SearchResult, error) {
	var parsed struct {
		Torrents []struct {
			InfoHash    string `json:"infohash"`
			Name        string `json:"name"`
			SizeBytes   int64  `json:"size_bytes"`
			CreatedUnix int64  `json:"created_unix"`
			Seeders     int    `json:"seeders"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(parsed.Torrents))
	for _, it := range parsed.Torrents {
		hash := strings.ToLower(strings.TrimSpace(it.InfoHash))
		if len(hash) < 32 {
			continue
		}
		title := strings.TrimSpace(it.Name)
		if title == "" {
			continue
		}
		pub := ""
		if it.CreatedUnix > 0 {
			pub = time.Unix(it.CreatedUnix, 0).Format("2006-01-02")
		}
		szText := ""
		if it.SizeBytes > 0 {
			szText = source.FormatSizeMB(it.SizeBytes)
		}
		mag := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(title))
		out = append(out, SearchResult{
			Kind:        "magnet",
			Source:      "DHT 磁力",
			SourceGroup: "dht",
			Title:       title,
			URL:         mag,
			InfoHash:    hash,
			SizeBytes:   it.SizeBytes,
			SizeText:    szText,
			Seeders:     it.Seeders,
			PublishTime: pub,
		})
	}
	return out, nil
}

// searchKnaben 调用公开聚合磁力 JSON API（api.knaben.org/v1），一次请求即可聚合
// 1337x / LimeTorrents / Sukebei / TPB / RuTracker 等多站中文与成人资源。
func searchKnaben(ctx context.Context, hc *http.Client, query string) ([]SearchResult, error) {
	payload, _ := json.Marshal(map[string]any{
		"query":           strings.TrimSpace(query),
		"size":            50,
		"order_by":        "seeders",
		"order_direction": "desc",
		"hide_unsafe":     false,
		"hide_xxx":        false,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.knaben.org/v1", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseKnabenJSON(body)
}

func parseKnabenJSON(body []byte) ([]SearchResult, error) {
	var parsed struct {
		Hits []struct {
			Title        string `json:"title"`
			Bytes        int64  `json:"bytes"`
			Date         string `json:"date"`
			Hash         string `json:"hash"`
			MagnetURL    string `json:"magnetUrl"`
			Seeders      int    `json:"seeders"`
			Category     string `json:"category"`
			CachedOrigin string `json:"cachedOrigin"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(parsed.Hits))
	for _, it := range parsed.Hits {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			continue
		}
		// 过滤明显常规院线电影（如 Knaben LimeTorrents 中分类为 Movies 且无私密信号的常规片）
		catLow := strings.ToLower(strings.TrimSpace(it.Category))
		if (catLow == "movies" || strings.HasPrefix(catLow, "movies /") || strings.HasPrefix(catLow, "tv")) &&
			!reAdultJunk.MatchString(title) && !reAdultCodeSep.MatchString(title) {
			continue
		}
		if reMainstreamMovieNoise.MatchString(title) && !reAdultJunk.MatchString(title) {
			continue
		}

		mag := strings.TrimSpace(it.MagnetURL)
		hash := strings.ToLower(strings.TrimSpace(it.Hash))
		if hash == "" && mag != "" {
			hash = cloud115.ExtractInfoHash(mag)
		}
		if mag == "" && len(hash) >= 32 {
			mag = fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(title))
		}
		if mag == "" || len(hash) < 32 {
			continue
		}
		origin := strings.TrimSpace(it.CachedOrigin)
		if idx := strings.IndexByte(origin, ' '); idx > 0 {
			origin = origin[:idx]
		}
		srcName := "Knaben"
		if origin != "" {
			srcName = "Knaben·" + origin
		}
		szText := ""
		if it.Bytes > 0 {
			szText = source.FormatSizeMB(it.Bytes)
		}
		out = append(out, SearchResult{
			Kind:        "magnet",
			Source:      srcName,
			SourceGroup: "knaben",
			Title:       title,
			URL:         mag,
			InfoHash:    hash,
			SizeBytes:   it.Bytes,
			SizeText:    szText,
			Seeders:     it.Seeders,
			PublishTime: formatShortDate(it.Date),
		})
	}
	return out, nil
}

// searchJavDB 检索 JavDB 中文番号与女优页面，并发拉取前 5 条作品详情页并提取高清/中文字幕/无码破解磁力。
func searchJavDB(ctx context.Context, hc *http.Client, query string) ([]SearchResult, error) {
	endpoint := "https://javdb.com/search?q=" + url.QueryEscape(strings.TrimSpace(query)) + "&f=all"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,zh-TW;q=0.8")
	req.Header.Set("Cookie", "over18=1; locale=zh")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// JavDB 对匿名出口 IP 有访客查询配额限制（返回 401 login_required），静默跳过不刷告警
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	links := parseJavDBSearchLinks(string(body), 5)
	if len(links) == 0 {
		return nil, nil
	}

	var (
		mu  sync.Mutex
		out []SearchResult
		wg  sync.WaitGroup
	)
	for _, path := range links {
		path := path
		wg.Add(1)
		go func() {
			defer wg.Done()
			dCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
			defer cancel()
			dReq, err := http.NewRequestWithContext(dCtx, http.MethodGet, "https://javdb.com"+path, nil)
			if err != nil {
				return
			}
			dReq.Header.Set("User-Agent", config.DefaultUserAgent)
			dReq.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,zh-TW;q=0.8")
			dResp, err := hc.Do(dReq)
			if err != nil {
				return
			}
			defer func() { _ = dResp.Body.Close() }()
			if dResp.StatusCode != http.StatusOK {
				return
			}
			dBody, err := io.ReadAll(io.LimitReader(dResp.Body, 2<<20))
			if err != nil {
				return
			}
			items := parseJavDBDetailPage(string(dBody), 4)
			if len(items) > 0 {
				mu.Lock()
				out = append(out, items...)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out, nil
}

func parseJavDBSearchLinks(pageHTML string, limit int) []string {
	matches := reJavDBVideoLink.FindAllStringSubmatch(pageHTML, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if len(m) != 2 {
			continue
		}
		p := m[1]
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func parseJavDBDetailPage(pageHTML string, maxMagnets int) []SearchResult {
	code := ""
	pageTitle := ""
	if m := reJavDBTitleTag.FindStringSubmatch(pageHTML); len(m) == 2 {
		t := strings.TrimSpace(html.UnescapeString(m[1]))
		if idx := strings.Index(t, "|"); idx > 0 {
			t = strings.TrimSpace(t[:idx])
		}
		pageTitle = t
		fields := strings.Fields(t)
		if len(fields) > 0 && (strings.Contains(fields[0], "-") || reAdultCodeSep.MatchString(fields[0])) {
			code = strings.ToUpper(fields[0])
		}
	}
	cnTitle := ""
	if m := reJavDBCurrentTitle.FindStringSubmatch(pageHTML); len(m) == 2 {
		cnTitle = strings.TrimSpace(html.UnescapeString(reHTMLStrip.ReplaceAllString(m[1], "")))
	}
	displayBase := cnTitle
	if displayBase == "" {
		displayBase = pageTitle
	}
	if code != "" && !strings.Contains(strings.ToUpper(displayBase), code) {
		displayBase = strings.TrimSpace(code + " " + displayBase)
	}
	if len([]rune(displayBase)) > 88 {
		displayBase = string([]rune(displayBase)[:88]) + "…"
	}

	blocks := reJavDBMagnetBlock.FindAllStringSubmatch(pageHTML, -1)
	if len(blocks) == 0 {
		return nil
	}
	type cand struct {
		res  SearchResult
		rank int
	}
	var cands []cand
	seenHash := map[string]bool{}
	for _, blk := range blocks {
		full := blk[0]
		hm := reJavDBMagnetHref.FindStringSubmatch(full)
		if len(hm) != 2 {
			continue
		}
		mag := html.UnescapeString(strings.TrimSpace(hm[1]))
		hash := cloud115.ExtractInfoHash(mag)
		if len(hash) < 32 || seenHash[hash] {
			continue
		}
		seenHash[hash] = true

		magName := ""
		if nm := reJavDBMagnetName.FindStringSubmatch(full); len(nm) == 2 {
			magName = strings.TrimSpace(html.UnescapeString(reHTMLStrip.ReplaceAllString(nm[1], "")))
		}
		var szBytes int64
		if sm := reJavDBDataSize.FindStringSubmatch(full); len(sm) == 2 {
			if mb, err := strconv.ParseInt(sm[1], 10, 64); err == nil && mb > 0 {
				szBytes = mb << 20
			}
		}
		szText := ""
		if mm := reJavDBMagnetMeta.FindStringSubmatch(full); len(mm) == 2 {
			metaTxt := strings.TrimSpace(html.UnescapeString(reHTMLStrip.ReplaceAllString(mm[1], "")))
			if parsed := parseSizeFromText("[" + metaTxt + "]"); parsed > 0 {
				szBytes = parsed
			}
		}
		if szBytes > 0 {
			szText = source.FormatSizeMB(szBytes)
		}
		pub := ""
		if dm := reJavDBDataDate.FindStringSubmatch(full); len(dm) == 2 && len(dm[1]) == 8 {
			pub = dm[1][:4] + "-" + dm[1][4:6] + "-" + dm[1][6:8]
		}

		hasSub := strings.Contains(full, ">字幕<") || strings.Contains(strings.ToUpper(magName), "-C") || strings.Contains(magName, "中字")
		hasHD := strings.Contains(full, ">高清<")
		hasUncens := strings.Contains(magName, "无码") || strings.Contains(magName, "無碼") || strings.Contains(strings.ToUpper(magName), "-UC")

		var tags []string
		rank := 0
		prefixTags := ""
		if hasSub {
			tags = append(tags, "中文字幕")
			prefixTags += "[中文字幕]"
			rank += 40
		}
		if hasUncens {
			tags = append(tags, "无码破解")
			prefixTags += "[无码破解]"
			rank += 25
		}
		if hasHD {
			tags = append(tags, "高清")
			rank += 15
		}
		quality := ""
		if hasHD {
			quality = "1080P"
		}
		title := displayBase
		if prefixTags != "" {
			title = prefixTags + " " + title
		}
		if magName != "" {
			title = title + " · " + magName
		}

		cands = append(cands, cand{
			rank: rank,
			res: SearchResult{
				Kind:        "magnet",
				Source:      "JavDB",
				SourceGroup: "javdb",
				Title:       strings.TrimSpace(title),
				URL:         mag,
				InfoHash:    hash,
				SizeBytes:   szBytes,
				SizeText:    szText,
				Quality:     quality,
				Tags:        tags,
				PublishTime: pub,
			},
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].rank != cands[j].rank {
			return cands[i].rank > cands[j].rank
		}
		return cands[i].res.SizeBytes > cands[j].res.SizeBytes
	})
	if maxMagnets > 0 && len(cands) > maxMagnets {
		cands = cands[:maxMagnets]
	}
	out := make([]SearchResult, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.res)
	}
	return out
}
