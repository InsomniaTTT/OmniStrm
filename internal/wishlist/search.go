package wishlist

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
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
	"strm-gen/internal/quark"
	"strm-gen/internal/source"
)

// SearchResult 描述聚合搜种返回的单条资源候选（支持 115 分享秒存、夸克 4K 秒存、磁力离线、电驴离线），
// 并附带规范片名、年份、豆瓣评分与海报，支持前端按同一影片合并成海报墙展示。
type SearchResult struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"` // "115" | "quark" | "magnet" | "ed2k"
	Source        string   `json:"source"`
	SourceGroup   string   `json:"source_group"` // "pan115" | "quark" | "cn_magnet" | "tpb" | "eztv" | "mikan" | "torznab"
	Title         string   `json:"title"`
	MovieTitle    string   `json:"movie_title,omitempty"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          string   `json:"year,omitempty"`
	URL           string   `json:"url"`
	Password      string   `json:"password,omitempty"`
	InfoHash      string   `json:"info_hash,omitempty"`
	SizeBytes     int64    `json:"size_bytes,omitempty"`
	SizeText      string   `json:"size_text,omitempty"`
	Seeders       int      `json:"seeders,omitempty"`
	Quality       string   `json:"quality,omitempty"` // "4K" | "1080P" | "720P" | ""
	Tags          []string `json:"tags,omitempty"`
	PublishTime   string   `json:"publish_time,omitempty"`
	Score         int      `json:"score"`

	DoubanID      string   `json:"douban_id,omitempty"`
	DoubanRating  float64  `json:"douban_rating,omitempty"`
	DoubanVotes   int      `json:"douban_votes,omitempty"`
	DoubanURL     string   `json:"douban_url,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
	IMDBID        string   `json:"imdb_id,omitempty"`
	ExistingLocal []string `json:"existing_local,omitempty"`
}

// SearchResponse 封装完整的多源搜种结果、元数据与各源状态摘要。
type SearchResponse struct {
	Meta         *MediaMeta     `json:"meta"`
	Results      []SearchResult `json:"results"`
	SourceCounts map[string]int `json:"source_counts"`
	Warnings     []string       `json:"warnings,omitempty"`
	ElapsedMs    int64          `json:"elapsed_ms"`
}

// SearchOptions 定义一次聚合搜种请求的参数与外部源配置。
type SearchOptions struct {
	Query      string
	Category   string // "all" | "movie" | "tv" | "anime"
	PanSouURL  string
	TorznabURL string
	TorznabKey string
	Tasks      []config.TaskConfig
	Cache      *doubanRatingCache
}

var (
	reSizeInTitle = regexp.MustCompile(`(?i)[\[\(（\s](\d+(?:\.\d+)?)\s*(TB|GB|GiB|MB|MiB|G|M)[\]\)）\s]?`)
	reMikanHash   = regexp.MustCompile(`(?i)/([a-f0-9]{40})\.torrent`)
	reCAMJunk     = regexp.MustCompile(`(?i)(?:^|[^a-z])(hdcam|camrip|hdts|telesync|telecine|tsrip|tc|cam)(?:[^a-z]|$)|枪版|抢先版|清晰版tc`)
)

// NewIPv4HTTPClient 创建强制走 IPv4 (tcp4) 的 HTTP 客户端，避免 R4S/OpenWrt 上 Cloudflare IPv6 超时问题。
func NewIPv4HTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", addr)
		},
		MaxIdleConns:        32,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 8 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

// SearchAll 并发调度中文元数据识别、本地查重与全部已启用搜索源（PanSou / 海盗湾 / EZTV / 蜜柑 RSS / Torznab），
// 去重并按“115 秒存 / 清晰度 / 中字国语 / 做种热度 / 体积合理度”综合排序返回。
func SearchAll(ctx context.Context, hc *http.Client, opts SearchOptions) *SearchResponse {
	start := time.Now()
	q := strings.TrimSpace(opts.Query)
	cat := strings.ToLower(strings.TrimSpace(opts.Category))
	if cat == "" {
		cat = "all"
	}

	meta := ResolveMediaMeta(ctx, hc, q)
	meta.ExistingLocal = FindLocalMatches(opts.Tasks, meta)

	baseQ, _ := SplitQueryAndYear(q)

	// 构造适合欧美源（TPB）的纯英文检索词：绝不把含汉字的片名或纯年份发给 apibay.org
	engBase := ""
	if cand := strings.TrimSpace(meta.OriginalTitle); cand != "" && !hasHan(cand) && hasLatinLetters(cand) {
		engBase = cand
	} else if !hasHan(baseQ) && hasLatinLetters(baseQ) {
		engBase = baseQ
	}
	engQuery := engBase
	if engQuery != "" && meta.Year != "" && !strings.Contains(engQuery, meta.Year) {
		engQuery = strings.TrimSpace(engQuery + " " + meta.Year)
	}

	// 构造 PanSou 模糊纠偏检索词列表（最多 3 个不重复高信号词：标准中文名 / 规范英文名 / 剥离年份后的原词）
	panSouQueries := buildPanSouQueries(q, baseQ, meta)
	meta.SearchTerms = panSouQueries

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

	// 1. PanSou（中文磁力 + 115 分享秒存 + 夸克 4K 聚合；并发检索纠偏后的标准中英文片名）
	if psURL := strings.TrimRight(strings.TrimSpace(opts.PanSouURL), "/"); psURL != "" && len(panSouQueries) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var psWG sync.WaitGroup
			var psMu sync.Mutex
			var gotAny bool
			var firstErr error
			for _, pq := range panSouQueries {
				pq := pq
				psWG.Add(1)
				go func() {
					defer psWG.Done()
					pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
					defer cancel()
					items, err := searchPanSou(pCtx, hc, psURL, pq)
					psMu.Lock()
					if err != nil {
						if firstErr == nil {
							firstErr = err
						}
					} else if len(items) > 0 {
						gotAny = true
					}
					psMu.Unlock()
					if len(items) > 0 {
						addResults(items, "")
					}
				}()
			}
			psWG.Wait()
			if !gotAny && firstErr != nil {
				addResults(nil, "PanSou: "+firstErr.Error())
			}
		}()
	}

	// 2. The Pirate Bay (apibay.org IPv4 + HTTP/1.1) —— 欧美电影 & 剧集主力
	if cat != "anime" && (meta.IMDBID != "" || engQuery != "") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			tpbHC := newHTTP1IPv4Client(12 * time.Second)
			items, err := searchPirateBay(pCtx, tpbHC, engQuery, engBase, meta.IMDBID, cat)
			if err != nil {
				addResults(nil, "海盗湾: "+err.Error())
				return
			}
			addResults(items, "")
		}()
	}

	// 3. EZTV —— 欧美剧集单集与分季补充
	if meta.IMDBID != "" && (cat == "tv" || (cat == "all" && meta.MediaType != "movie")) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			items, err := searchEZTV(pCtx, hc, meta.IMDBID)
			if err != nil {
				addResults(nil, "EZTV: "+err.Error())
				return
			}
			addResults(items, "")
		}()
	}

	// 4. 蜜柑计划国内镜像 RSS —— 中文动漫 / 日漫剧场版（优先使用纠偏后的中文片名）
	mikanQ := baseQ
	if hasHan(meta.Title) {
		mikanQ = meta.Title
	}
	if cat == "anime" || (cat == "all" && hasHan(mikanQ)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			items, err := searchMikanime(pCtx, hc, mikanQ)
			if err != nil {
				// 蜜柑作为补充源，常规电影查不到不刷屏告警
				if cat == "anime" {
					addResults(nil, "蜜柑动漫: "+err.Error())
				}
				return
			}
			addResults(items, "")
		}()
	}

	// 5. 可选 Prowlarr / Jackett (标准 Torznab XML)
	if tzURL := strings.TrimSpace(opts.TorznabURL); tzURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			searchKey := meta.Title
			if engQuery != "" && !hasHan(q) {
				searchKey = engQuery
			}
			items, err := searchTorznab(pCtx, hc, tzURL, opts.TorznabKey, searchKey, meta.IMDBID)
			if err != nil {
				addResults(nil, "Torznab: "+err.Error())
				return
			}
			addResults(items, "")
		}()
	}

	wg.Wait()

	ranked := rankAndDedupResults(all, meta)
	enrichSearchResultsWithMetaAndDouban(ctx, hc, ranked, meta, opts.Cache, opts.Tasks)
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

// enrichSearchResultsWithMetaAndDouban 为搜索结果逐条提取规范片名与年份，并用持久化豆瓣缓存 + 限时并发查豆瓣
// 补齐海报、豆瓣评分与统一中文译名，使同一部电影/剧集的中英文多源资源在前端海报墙中自动合并为一张卡片。
func enrichSearchResultsWithMetaAndDouban(ctx context.Context, hc *http.Client, results []SearchResult, meta *MediaMeta, cache *doubanRatingCache, tasks []config.TaskConfig) {
	if len(results) == 0 {
		return
	}
	now := time.Now()
	const (
		doubanWebBase    = "https://www.douban.com"
		doubanBase       = "https://movie.douban.com"
		doubanMobileBase = "https://m.douban.com"
	)

	metaTitleNorm := ""
	metaOrigNorm := ""
	if meta != nil {
		metaTitleNorm = normalizeForLocalMatch(meta.Title)
		metaOrigNorm = normalizeForLocalMatch(meta.OriginalTitle)
	}

	type lookupKey struct {
		key   string
		title string
		year  string
	}
	cacheMap := map[string]doubanInfo{}
	var pending []lookupKey
	seenPending := map[string]bool{}

	// 先查一次主搜索词本身的豆瓣评分（供同片兜底复用）
	var primaryInfo doubanInfo
	if meta != nil && strings.TrimSpace(meta.Title) != "" {
		pk := normalizeForLocalMatch(meta.Title) + "|" + strings.TrimSpace(meta.Year)
		if info, hit := cache.get(pk, now); hit {
			primaryInfo = info
			cacheMap[pk] = info
		} else {
			pending = append(pending, lookupKey{key: pk, title: meta.Title, year: meta.Year})
			seenPending[pk] = true
		}
	}

	// 1. 提取每条结果的片名与年份，并汇总待查豆瓣的唯一片名
	for i := range results {
		mt, yr := extractMovieTitleAndYear(results[i].Title)
		if mt == "" && meta != nil {
			mt = meta.Title
		}
		if yr == "" && meta != nil && metaTitleNorm != "" && normalizeForLocalMatch(mt) == metaTitleNorm {
			yr = meta.Year
		}
		results[i].MovieTitle = mt
		results[i].Year = yr

		norm := normalizeForLocalMatch(mt)
		if norm == "" {
			continue
		}
		ck := norm + "|" + yr
		if _, ok := cacheMap[ck]; ok {
			continue
		}
		if info, hit := cache.get(ck, now); hit {
			cacheMap[ck] = info
			continue
		}
		if !seenPending[ck] && len(pending) < 14 {
			seenPending[ck] = true
			pending = append(pending, lookupKey{key: ck, title: mt, year: yr})
		}
	}

	// 2. 限时并发补齐未命中缓存的豆瓣海报与评分（上限 4.5s，绝不拖慢搜索响应）
	if len(pending) > 0 && hc != nil {
		dCtx, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
		defer cancel()
		jobCh := make(chan lookupKey, len(pending))
		for _, p := range pending {
			jobCh <- p
		}
		close(jobCh)

		var mu sync.Mutex
		var wg sync.WaitGroup
		workers := 5
		if len(pending) < workers {
			workers = len(pending)
		}
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobCh {
					if dCtx.Err() != nil {
						return
					}
					jCtx, jCancel := context.WithTimeout(dCtx, 3500*time.Millisecond)
					info, ok := lookupDoubanMovie(jCtx, hc, doubanWebBase, doubanBase, doubanMobileBase, job.title, "", job.year, now)
					jCancel()
					if ok && info.ID != "" {
						if cache != nil {
							cache.set(job.key, info)
						}
						mu.Lock()
						cacheMap[job.key] = info
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
		if cache != nil {
			cache.save()
		}
	}

	if meta != nil && primaryInfo.ID == "" && strings.TrimSpace(meta.Title) != "" {
		pk := normalizeForLocalMatch(meta.Title) + "|" + strings.TrimSpace(meta.Year)
		if info, ok := cacheMap[pk]; ok && info.ID != "" {
			primaryInfo = info
		}
	}

	localIndex := buildLocalLibraryIndex(tasks)

	// 3. 回填豆瓣信息与本地查重标记
	for i := range results {
		r := &results[i]
		norm := normalizeForLocalMatch(r.MovieTitle)
		ck := norm + "|" + r.Year
		info, hasInfo := cacheMap[ck]
		if (!hasInfo || info.ID == "") && r.Year != "" {
			if info2, ok2 := cacheMap[norm+"|"]; ok2 && info2.ID != "" {
				info = info2
				hasInfo = true
			}
		}
		// 如果该条目与主搜索元数据完全同片（中/英文名一致且年份不冲突），复用主搜索词的豆瓣评分/海报/IMDB
		sameAsMeta := meta != nil && ((metaTitleNorm != "" && norm == metaTitleNorm) || (metaOrigNorm != "" && norm == metaOrigNorm)) &&
			(r.Year == "" || meta.Year == "" || r.Year == meta.Year)
		if (!hasInfo || info.ID == "") && sameAsMeta && primaryInfo.ID != "" {
			info = primaryInfo
			hasInfo = true
		}

		if hasInfo && info.ID != "" {
			r.DoubanID = info.ID
			r.DoubanRating = info.Rating
			r.DoubanVotes = info.Votes
			r.DoubanURL = info.URL
			if info.PosterURL != "" {
				r.PosterURL = info.PosterURL
			}
			if info.Title != "" && hasHan(info.Title) {
				if !hasHan(r.MovieTitle) {
					r.OriginalTitle = r.MovieTitle
				}
				r.MovieTitle = info.Title
			}
			if r.Year == "" && info.Year != "" {
				r.Year = info.Year
			}
		}
		if sameAsMeta && meta != nil {
			if r.PosterURL == "" && meta.PosterURL != "" {
				r.PosterURL = meta.PosterURL
			}
			if r.IMDBID == "" && meta.IMDBID != "" {
				r.IMDBID = meta.IMDBID
			}
			if r.OriginalTitle == "" && meta.OriginalTitle != "" {
				r.OriginalTitle = meta.OriginalTitle
			}
			if r.Year == "" && meta.Year != "" {
				r.Year = meta.Year
			}
		}
		if r.MovieTitle == "" {
			r.MovieTitle = r.Title
		}
		r.ExistingLocal = matchLocalLibraryIndex(localIndex, r.MovieTitle, r.OriginalTitle)
	}
}

func searchPanSou(ctx context.Context, hc *http.Client, baseURL, query string) ([]SearchResult, error) {
	payload, _ := json.Marshal(map[string]any{
		"kw":          query,
		"cloud_types": []string{"115", "quark", "magnet", "ed2k"},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/search", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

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
	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			MergedByType map[string][]struct {
				URL      string `json:"url"`
				Password string `json:"password"`
				Note     string `json:"note"`
				Datetime string `json:"datetime"`
				Source   string `json:"source"`
			} `json:"merged_by_type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 JSON 失败: %w", err)
	}

	var out []SearchResult
	for kindKey, list := range parsed.Data.MergedByType {
		k := strings.ToLower(kindKey)
		if k != "115" && k != "quark" && k != "magnet" && k != "ed2k" {
			continue
		}
		for _, it := range list {
			u := strings.TrimSpace(it.URL)
			if u == "" {
				continue
			}
			title := strings.TrimSpace(it.Note)
			if title == "" {
				title = query
			}
			// 截断过长 TG 频道宣传文案，只保留核心首行
			if idx := strings.IndexAny(title, "\r\n"); idx > 0 {
				title = strings.TrimSpace(title[:idx])
			}
			if len([]rune(title)) > 140 {
				title = string([]rune(title)[:140]) + "…"
			}

			sizeBytes := parseSizeFromText(it.Note)
			srcLabel, srcGroup := formatPanSouSource(it.Source, k)
			res := SearchResult{
				Kind:        k,
				Source:      srcLabel,
				SourceGroup: srcGroup,
				Title:       title,
				URL:         u,
				Password:    strings.TrimSpace(it.Password),
				InfoHash:    cloud115.ExtractInfoHash(u),
				SizeBytes:   sizeBytes,
				PublishTime: formatShortDate(it.Datetime),
			}
			if sizeBytes > 0 {
				res.SizeText = source.FormatSizeMB(sizeBytes)
			}
			out = append(out, res)
		}
	}
	return out, nil
}

func formatPanSouSource(raw, kind string) (label, group string) {
	low := strings.ToLower(strings.TrimSpace(raw))
	if kind == "115" {
		name := strings.TrimPrefix(raw, "tg:")
		name = strings.TrimPrefix(name, "plugin:")
		if name == "" {
			name = "PanSou"
		}
		return "115秒存·" + name, "pan115"
	}
	if kind == "quark" {
		name := strings.TrimPrefix(raw, "tg:")
		name = strings.TrimPrefix(name, "plugin:")
		if name == "" {
			name = "PanSou"
		}
		return "夸克秒存·" + name, "quark"
	}
	pluginNames := map[string]string{
		"plugin:clxiong":      "磁力熊",
		"plugin:clmao":        "磁力猫",
		"plugin:cldi":         "磁力弟",
		"plugin:lou1":         "BT之家",
		"plugin:dygang":       "电影港",
		"plugin:xb6v":         "新版6v",
		"plugin:rrbt":         "人人BT",
		"plugin:dy4k":         "电影4K",
		"plugin:thepiratebay": "海盗湾",
		"plugin:nyaa":         "Nyaa",
		"plugin:zxzj":         "在线之家",
		"plugin:gaoqing888":   "高清888",
	}
	if cn, ok := pluginNames[low]; ok {
		return cn, "cn_magnet"
	}
	clean := strings.TrimPrefix(strings.TrimPrefix(raw, "plugin:"), "tg:")
	if clean == "" {
		clean = "中文磁力"
	}
	return "PanSou·" + clean, "cn_magnet"
}

// buildPanSouQueries 基于原始输入与豆瓣/IMDB 纠偏元数据，生成最多 3 个高命中率且去重的 PanSou 检索词。
// 例如："后会有期2026" -> ["后会友期", "后会有期"]；
//       "harrypotter2026" -> ["哈利·波特与魔法石", "哈利波特", "Harry Potter"]。
func buildPanSouQueries(rawQ, baseQ string, meta *MediaMeta) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len([]rune(s)) < 2 {
			return
		}
		k := strings.ToLower(s)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, s)
	}

	if meta != nil {
		// 1. 纠偏后的标准片名优先（如 "后会友期"、"哈利·波特与魔法石"）
		if meta.Title != "" {
			add(meta.Title)
			// 对含 "·" / 副标题的中文译名补一个简洁主名（如 "哈利·波特与魔法石" -> "哈利波特"）
			if hasHan(meta.Title) {
				shortCN := strings.ReplaceAll(meta.Title, "·", "")
				if idx := strings.IndexAny(shortCN, "：:与"); idx >= 9 { // >= 3 个汉字
					shortCN = strings.TrimSpace(shortCN[:idx])
				}
				if shortCN != "" && shortCN != meta.Title {
					add(shortCN)
				}
			}
		}
		// 2. 规范带空格的英文原名（如 "Harry Potter"）
		if meta.OriginalTitle != "" && !hasHan(meta.OriginalTitle) && hasLatinLetters(meta.OriginalTitle) {
			add(meta.OriginalTitle)
		}
	}

	// 3. 剥离年份后的原始输入（避免原词与纠偏词不同时漏掉精确匹配，但不把已纠正的无空格英文如 harrypotter 塞进前 3）
	if baseQ != "" {
		if hasHan(baseQ) || strings.Contains(baseQ, " ") || len(out) == 0 {
			add(baseQ)
		}
	}
	if len(out) == 0 && rawQ != "" {
		add(rawQ)
	}
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

func searchPirateBay(ctx context.Context, hc *http.Client, engQuery, engBase, imdbID, cat string) ([]SearchResult, error) {
	catCode := "200"
	switch cat {
	case "movie":
		catCode = "207"
	case "tv":
		catCode = "208"
	}
	query := imdbID
	if query == "" {
		query = engQuery
	}
	items, err := fetchPirateBayOnce(ctx, hc, query, catCode)
	if err != nil {
		return nil, err
	}
	// 若用指定分类或 IMDB 未命中，回退到 cat=200 + 规范英文片名（带年份）
	if len(items) == 0 && (catCode != "200" || (imdbID != "" && engQuery != "")) {
		fallbackQ := ""
		if engQuery != "" && !hasHan(engQuery) && hasLatinLetters(engQuery) {
			fallbackQ = engQuery
		} else if catCode != "200" && imdbID != "" {
			fallbackQ = imdbID
		}
		if fallbackQ != "" {
			if retry, rErr := fetchPirateBayOnce(ctx, hc, fallbackQ, "200"); rErr == nil {
				items = retry
			}
		}
	}
	// 若带年份（如 "Harry Potter 2026"）仍 0 结果，再去掉年份兜底搜纯片名（如 "Harry Potter"）
	if len(items) == 0 && engBase != "" && engBase != engQuery && !hasHan(engBase) && hasLatinLetters(engBase) {
		if retry, rErr := fetchPirateBayOnce(ctx, hc, engBase, "200"); rErr == nil {
			items = retry
		}
	}
	return items, nil
}

func hasLatinLetters(s string) bool {
	cnt := 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			cnt++
			if cnt >= 2 {
				return true
			}
		}
	}
	return false
}

func fetchPirateBayOnce(ctx context.Context, hc *http.Client, q, catCode string) ([]SearchResult, error) {
	endpoint := fmt.Sprintf("https://apibay.org/q.php?q=%s&cat=%s", url.QueryEscape(q), url.QueryEscape(catCode))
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
	var raw []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		InfoHash string `json:"info_hash"`
		Seeders  string `json:"seeders"`
		Size     string `json:"size"`
		Status   string `json:"status"`
		Added    string `json:"added"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}

	out := make([]SearchResult, 0, len(raw))
	for _, it := range raw {
		if it.ID == "0" || len(it.InfoHash) < 32 {
			continue
		}
		seeds, _ := strconv.Atoi(it.Seeders)
		sz, _ := strconv.ParseInt(it.Size, 10, 64)
		hash := strings.ToLower(strings.TrimSpace(it.InfoHash))
		mag := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(it.Name))
		var tags []string
		if it.Status == "vip" || it.Status == "trusted" {
			tags = append(tags, "VIP认证")
		}
		pub := ""
		if ts, err := strconv.ParseInt(it.Added, 10, 64); err == nil && ts > 0 {
			pub = time.Unix(ts, 0).Format("2006-01-02")
		}
		out = append(out, SearchResult{
			Kind:        "magnet",
			Source:      "海盗湾 TPB",
			SourceGroup: "tpb",
			Title:       strings.TrimSpace(it.Name),
			URL:         mag,
			InfoHash:    hash,
			SizeBytes:   sz,
			SizeText:    source.FormatSizeMB(sz),
			Seeders:     seeds,
			Tags:        tags,
			PublishTime: pub,
		})
	}
	return out, nil
}

func searchEZTV(ctx context.Context, hc *http.Client, imdbID string) ([]SearchResult, error) {
	numID := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(imdbID)), "tt")
	if numID == "" {
		return nil, nil
	}
	endpoint := fmt.Sprintf("https://eztvx.to/api/get-torrents?imdb_id=%s&limit=40&page=1", url.QueryEscape(numID))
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
	var parsed struct {
		Torrents []struct {
			Filename  string `json:"filename"`
			Hash      string `json:"hash"`
			MagnetURL string `json:"magnet_url"`
			SizeBytes string `json:"size_bytes"`
			Seeds     int    `json:"seeds"`
			Released  int64  `json:"date_released_unix"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(parsed.Torrents))
	for _, it := range parsed.Torrents {
		if it.MagnetURL == "" {
			continue
		}
		sz, _ := strconv.ParseInt(it.SizeBytes, 10, 64)
		pub := ""
		if it.Released > 0 {
			pub = time.Unix(it.Released, 0).Format("2006-01-02")
		}
		out = append(out, SearchResult{
			Kind:        "magnet",
			Source:      "EZTV 美剧",
			SourceGroup: "eztv",
			Title:       strings.TrimSpace(it.Filename),
			URL:         it.MagnetURL,
			InfoHash:    strings.ToLower(strings.TrimSpace(it.Hash)),
			SizeBytes:   sz,
			SizeText:    source.FormatSizeMB(sz),
			Seeders:     it.Seeds,
			PublishTime: pub,
		})
	}
	return out, nil
}

func searchMikanime(ctx context.Context, hc *http.Client, query string) ([]SearchResult, error) {
	endpoint := "https://mikanime.tv/RSS/Search?searchstr=" + url.QueryEscape(query)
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
	var rss struct {
		Channel struct {
			Items []struct {
				Title     string `xml:"title"`
				Link      string `xml:"link"`
				PubDate   string `xml:"pubDate"`
				Enclosure struct {
					URL    string `xml:"url,attr"`
					Length int64  `xml:"length,attr"`
				} `xml:"enclosure"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &rss); err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(rss.Channel.Items))
	for i, it := range rss.Channel.Items {
		if i >= 25 {
			break
		}
		m := reMikanHash.FindStringSubmatch(it.Enclosure.URL)
		if len(m) != 2 {
			continue
		}
		hash := strings.ToLower(m[1])
		mag := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(it.Title))
		res := SearchResult{
			Kind:        "magnet",
			Source:      "蜜柑动漫",
			SourceGroup: "mikan",
			Title:       strings.TrimSpace(it.Title),
			URL:         mag,
			InfoHash:    hash,
			SizeBytes:   it.Enclosure.Length,
			PublishTime: formatShortDate(it.PubDate),
		}
		if it.Enclosure.Length > 0 {
			res.SizeText = source.FormatSizeMB(it.Enclosure.Length)
		}
		out = append(out, res)
	}
	return out, nil
}

func searchTorznab(ctx context.Context, hc *http.Client, rawURL, apiKey, query, imdbID string) ([]SearchResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	params := u.Query()
	params.Set("t", "search")
	if strings.TrimSpace(apiKey) != "" {
		params.Set("apikey", strings.TrimSpace(apiKey))
	}
	if query != "" {
		params.Set("q", query)
	}
	if imdbID != "" {
		params.Set("imdbid", imdbID)
	}
	u.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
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
	var rss struct {
		Channel struct {
			Items []struct {
				Title   string `xml:"title"`
				Link    string `xml:"link"`
				Size    int64  `xml:"size"`
				PubDate string `xml:"pubDate"`
				Attrs   []struct {
					Name  string `xml:"name,attr"`
					Value string `xml:"value,attr"`
				} `xml:"attr"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &rss); err != nil {
		return nil, err
	}
	var out []SearchResult
	for _, it := range rss.Channel.Items {
		link := strings.TrimSpace(it.Link)
		seeds := 0
		hash := ""
		for _, a := range it.Attrs {
			switch strings.ToLower(a.Name) {
			case "magneturl":
				if strings.HasPrefix(strings.ToLower(a.Value), "magnet:") {
					link = a.Value
				}
			case "infohash":
				hash = strings.ToLower(strings.TrimSpace(a.Value))
			case "seeders":
				seeds, _ = strconv.Atoi(a.Value)
			}
		}
		if hash != "" && !strings.HasPrefix(strings.ToLower(link), "magnet:") {
			link = fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(it.Title))
		}
		if !strings.HasPrefix(strings.ToLower(link), "magnet:") {
			continue
		}
		if hash == "" {
			hash = cloud115.ExtractInfoHash(link)
		}
		res := SearchResult{
			Kind:        "magnet",
			Source:      "Torznab",
			SourceGroup: "torznab",
			Title:       strings.TrimSpace(it.Title),
			URL:         link,
			InfoHash:    hash,
			SizeBytes:   it.Size,
			Seeders:     seeds,
			PublishTime: formatShortDate(it.PubDate),
		}
		if it.Size > 0 {
			res.SizeText = source.FormatSizeMB(it.Size)
		}
		out = append(out, res)
	}
	return out, nil
}

func rankAndDedupResults(raw []SearchResult, meta *MediaMeta) []SearchResult {
	dedup := make(map[string]SearchResult, len(raw))
	orderKeys := make([]string, 0, len(raw))

	for idx, r := range raw {
		// 过滤明显枪版（CAM/TS/TC）
		if reCAMJunk.MatchString(r.Title) {
			continue
		}
		enrichResult(&r, meta)

		key := ""
		switch {
		case r.Kind == "115":
			if code, _, ok := cloud115.ParseShareURL(r.URL, r.Password); ok {
				key = "115:" + strings.ToLower(code)
			} else {
				key = "url:" + strings.ToLower(r.URL)
			}
		case r.Kind == "quark":
			if pwdID, _, ok := quark.ParseShareLink(r.URL, r.Password); ok {
				key = "quark:" + strings.ToLower(pwdID)
			} else {
				key = "url:" + strings.ToLower(r.URL)
			}
		case r.InfoHash != "":
			key = "btih:" + strings.ToLower(r.InfoHash)
		default:
			key = fmt.Sprintf("raw:%d:%s", idx, strings.ToLower(r.URL))
		}

		if prev, exists := dedup[key]; exists {
			if r.Score > prev.Score || (r.Score == prev.Score && r.Seeders > prev.Seeders) {
				dedup[key] = r
			}
			continue
		}
		r.ID = fmt.Sprintf("r%d", len(orderKeys)+1)
		dedup[key] = r
		orderKeys = append(orderKeys, key)
	}

	out := make([]SearchResult, 0, len(dedup))
	for _, k := range orderKeys {
		out = append(out, dedup[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].Seeders != out[j].Seeders {
			return out[i].Seeders > out[j].Seeders
		}
		return out[i].SizeBytes > out[j].SizeBytes
	})
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

func enrichResult(r *SearchResult, meta *MediaMeta) {
	low := strings.ToLower(r.Title)
	pts := 0
	var tags []string
	tags = append(tags, r.Tags...)

	if r.Kind == "115" {
		pts += 60
		tags = append(tags, "115 0秒秒存")
	} else if r.Kind == "quark" {
		pts += 58
		tags = append(tags, "夸克 302秒存")
	}

	switch {
	case strings.Contains(low, "2160p") || strings.Contains(low, "4k") || strings.Contains(low, "uhd"):
		r.Quality = "4K"
		pts += 35
	case strings.Contains(low, "1080p") || strings.Contains(low, "1080i"):
		r.Quality = "1080P"
		pts += 25
	case strings.Contains(low, "720p"):
		r.Quality = "720P"
		pts += 10
	}

	if strings.Contains(low, "dolby vision") || strings.Contains(low, ".dv.") || strings.Contains(low, "杜比视界") {
		tags = append(tags, "杜比视界")
		pts += 6
	} else if strings.Contains(low, "hdr") {
		tags = append(tags, "HDR")
		pts += 4
	}
	if strings.Contains(low, "remux") {
		tags = append(tags, "REMUX")
		pts += 6
	}
	if strings.Contains(low, "中字") || strings.Contains(low, "国语") || strings.Contains(low, "双语") ||
		strings.Contains(low, "简繁") || strings.Contains(low, "chs") || strings.Contains(low, "mandarin") {
		tags = append(tags, "含中文/国语")
		pts += 18
	}

	if r.Kind != "115" && r.Kind != "quark" {
		switch {
		case r.Seeders >= 100:
			pts += 22
		case r.Seeders >= 20:
			pts += 14
		case r.Seeders >= 5:
			pts += 7
		case r.Seeders == 0 && (r.SourceGroup == "tpb" || r.SourceGroup == "eztv"):
			pts -= 15
		}
		for _, tg := range r.Tags {
			if tg == "VIP认证" {
				pts += 12
				break
			}
		}
	}

	// 体积合理性权重：拦截 <300MB 疑似样片/假包；轻微降权 >65GB 蓝光原盘（Remux/WEB-DL 更适合 STRM）
	if r.SizeBytes > 0 {
		switch {
		case r.SizeBytes < 300<<20:
			pts -= 30
		case r.SizeBytes > 65<<30:
			pts -= 8
		case r.SizeBytes >= 2<<30 && r.SizeBytes <= 35<<30:
			pts += 8
		}
	}

	if meta != nil && meta.Year != "" && strings.Contains(r.Title, meta.Year) {
		pts += 10
	}

	r.Tags = dedupStrings(tags)
	r.Score = pts
}

func parseSizeFromText(s string) int64 {
	m := reSizeInTitle.FindStringSubmatch(s)
	if len(m) != 3 {
		return 0
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0
	}
	unit := strings.ToUpper(m[2])
	switch unit {
	case "TB":
		return int64(val * 1024 * 1024 * 1024 * 1024)
	case "GB", "GIB", "G":
		return int64(val * 1024 * 1024 * 1024)
	case "MB", "MIB", "M":
		return int64(val * 1024 * 1024)
	default:
		return 0
	}
}

func formatShortDate(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	for _, layout := range []string{time.RFC3339, time.RFC1123Z, time.RFC1123, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return ""
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
