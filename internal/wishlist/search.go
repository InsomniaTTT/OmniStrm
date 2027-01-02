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
	IMDbRating    float64  `json:"imdb_rating,omitempty"`
	IMDbVotes     int      `json:"imdb_votes,omitempty"`
	IMDbURL       string   `json:"imdb_url,omitempty"`
	RTScore       int      `json:"rt_score,omitempty"`
	RTPercent     string   `json:"rt_percent,omitempty"`
	RTURL         string   `json:"rt_url,omitempty"`
	RTCertified   bool     `json:"rt_certified,omitempty"`
	ExistingLocal []string `json:"existing_local,omitempty"`
	GroupKey      string   `json:"group_key,omitempty"`  // 后端实体归桶键：db:<id> | col:<series> | t:<norm> | misc:other
	GroupKind     string   `json:"group_kind,omitempty"` // "" | "collection" | "other"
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
	ExtRatings *ExternalRatingsStore
}

var (
	reSizeInTitle  = regexp.MustCompile(`(?i)[\[\(（\s](\d+(?:\.\d+)?)\s*(TB|GB|GiB|MB|MiB|G|M)[\]\)）\s]?`)
	reMikanHash    = regexp.MustCompile(`(?i)/([a-f0-9]{40})\.torrent`)
	reCAMJunk      = regexp.MustCompile(`(?i)(?:^|[^a-z])(hdcam|camrip|hdts|telesync|telecine|tsrip|tc|cam)(?:[^a-z]|$)|枪版|抢先版|清晰版tc`)
	reAdultCodeSep = regexp.MustCompile(`(?i)^([a-z]{2,6})[-_\s]?(\d{2,6})$`)
)

// expandAdultQueries 针对私密/18+ 检索词做智能番号格式归一（如 "ssis001" -> ["SSIS-001", "ssis001"]），
// 提升 Sukebei / 海盗湾 cat=500 / PanSou 命中率。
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
	if len(out) > 2 {
		out = out[:2]
	}
	return out
}

// searchAdultAll 是「私密 (18+)」分类专属聚合管线：跳过豆瓣/IMDB/烂番茄，
// 并发搜索 Sukebei Nyaa RSS + 海盗湾 cat=500 成人专区 + PanSou 全插件（含 u3c3 / 115 / 夸克），并做本地库查重。
func searchAdultAll(ctx context.Context, hc *http.Client, opts SearchOptions, start time.Time) *SearchResponse {
	q := strings.TrimSpace(opts.Query)
	queries := expandAdultQueries(q)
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

	// 1. Sukebei Nyaa RSS（日系/中文/欧美 18+ 磁力主力，含做种数与体积）
	wg.Add(1)
	go func() {
		defer wg.Done()
		sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		items, err := searchSukebei(sCtx, hc, queries[0])
		if err != nil {
			addResults(nil, "Sukebei: "+err.Error())
			return
		}
		addResults(items, "")
	}()

	// 2. 海盗湾 TPB 成人分区（cat=500，覆盖 501 电影 / 505 HD / 506 短片）
	wg.Add(1)
	go func() {
		defer wg.Done()
		pCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		tpbHC := newHTTP1IPv4Client(12 * time.Second)
		items, err := fetchPirateBayOnce(pCtx, tpbHC, queries[0], "500")
		if err != nil {
			addResults(nil, "海盗湾: "+err.Error())
			return
		}
		addResults(items, "")
	}()

	// 3. PanSou 全插件并发检索（115 / 夸克 / u3c3 / 磁力）
	if psURL := strings.TrimRight(strings.TrimSpace(opts.PanSouURL), "/"); psURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var psWG sync.WaitGroup
			var psMu sync.Mutex
			var gotAny bool
			var firstErr error
			for _, pq := range queries {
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

	// 4. 可选 Torznab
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

func searchSukebei(ctx context.Context, hc *http.Client, query string) ([]SearchResult, error) {
	endpoint := "https://sukebei.nyaa.si/?page=rss&q=" + url.QueryEscape(strings.TrimSpace(query))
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
		if i >= 40 {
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
	if cat == "adult" || cat == "xxx" {
		return searchAdultAll(ctx, hc, opts, start)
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

	// 0. 与 PanSou/海盗湾 并发预拉取豆瓣标准影视骨架（~0.3s 完成，绝不因 PanSou 耗时而触发 ctx 超时导致骨架为空）
	var preSkel []searchSkeletonEntity
	wg.Add(1)
	go func() {
		defer wg.Done()
		sCtx, sCancel := context.WithTimeout(ctx, 8*time.Second)
		defer sCancel()
		preSkel = buildSearchDoubanSkeleton(sCtx, hc, meta, opts.Cache)
	}()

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
	enrichSearchResultsWithMetaAndDouban(ctx, hc, ranked, meta, preSkel, opts.Cache, opts.Tasks)
	if opts.ExtRatings != nil {
		opts.ExtRatings.EnrichSearchResults(ctx, hc, ranked)
	}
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

var (
	reCollectionPack = regexp.MustCompile(`(?i)(?:系列合集|系列全|系列[\(（]全|电影合集|合集|打包|全\s*[2-9一二三四五六七八九十两]\d?\s*部|[二三四五六七八九十]部全集|[1一]\s*[-~至到]\s*[2-9]\d?\s*部|\b1\s*[-~]\s*[2-9]\b|[三四五六七八]部曲|\b(?:complete|full)\s+(?:collection|series|saga|box\s*set)\b|\b(?:8|7|6|5|4|3)\s*[-]?\s*(?:film|movie)\s*(?:collection|pack)?\b|\btrilogy\b|\bquadrilogy\b|\banthology\b|\bcollection\b|\bbox\s*set\b)`)
	reSeriesCoreCut  = regexp.MustCompile(`(?:与|之|：|:|\(|（|第[一二三四五六七八九十\d]+[部季])`)
)

// extractSeriesCoreName 从标准译名中提取系列主名（如 "哈利·波特与魔法石" -> "哈利·波特"，"沙丘2" -> "沙丘"）。
func extractSeriesCoreName(title string) string {
	s := strings.TrimSpace(title)
	if s == "" {
		return ""
	}
	if loc := reSeriesCoreCut.FindStringIndex(s); loc != nil && loc[0] >= 6 { // 至少 2 个汉字
		s = strings.TrimSpace(s[:loc[0]])
	}
	return strings.Trim(s, "·-—:： ")
}

// isCollectionResource 判断单条资源是否属于「多部电影/系列打包合集」（而非单部影片或单季剧集）。
func isCollectionResource(rawTitle string) bool {
	return reCollectionPack.MatchString(rawTitle)
}

// splitSubtitleTokens 提取电影副标题中的强区分词（例如 "哈利·波特与魔法石" -> ["魔法石"]，"Harry Potter and the Chamber of Secrets" -> ["chamber", "secrets"]），
// 并把美英常见异译词归一（Sorcerer <-> Philosopher）。
func splitSubtitleTokens(title, coreNorm string) []string {
	low := strings.ToLower(strings.TrimSpace(title))
	low = strings.ReplaceAll(low, "sorcerer's", "philosopher")
	low = strings.ReplaceAll(low, "sorcerers", "philosopher")
	low = strings.ReplaceAll(low, "sorcerer", "philosopher")
	low = strings.ReplaceAll(low, "philosopher's", "philosopher")
	low = strings.ReplaceAll(low, "philosophers", "philosopher")

	var out []string
	seen := map[string]bool{}
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}

	// 1. 中文副标题（剥离系列主名后剩下的强特征汉字词）
	if hasHan(low) {
		norm := normalizeForLocalMatch(low)
		if coreNorm != "" && strings.HasPrefix(norm, coreNorm) {
			rest := strings.TrimPrefix(norm, coreNorm)
			rest = strings.TrimPrefix(rest, "与")
			rest = strings.TrimPrefix(rest, "之")
			if len([]rune(rest)) >= 2 {
				add(rest)
			}
		}
		// 上/下部标记（如 死亡圣器上 / 死亡圣器下）
		if strings.Contains(low, "上") || strings.Contains(low, "part 1") || strings.Contains(low, "part.1") || strings.Contains(low, "pt1") {
			add("__part1__")
		}
		if strings.Contains(low, "下") || strings.Contains(low, "part 2") || strings.Contains(low, "part.2") || strings.Contains(low, "pt2") {
			add("__part2__")
		}
	} else {
		if strings.Contains(low, "part 1") || strings.Contains(low, "part.1") || strings.Contains(low, "part i") {
			add("__part1__")
		}
		if strings.Contains(low, "part 2") || strings.Contains(low, "part.2") || strings.Contains(low, "part ii") {
			add("__part2__")
		}
	}

	// 2. 英文区分实词（忽略冠词介词与常见技术词）
	stop := map[string]bool{
		"the": true, "and": true, "of": true, "in": true, "to": true, "a": true, "an": true, "for": true,
		"with": true, "on": true, "at": true, "by": true, "part": true, "movie": true, "film": true,
		"2160p": true, "1080p": true, "720p": true, "uhd": true, "hdr": true, "hdr10": true, "web": true,
		"webrip": true, "bluray": true, "remux": true, "x265": true, "x264": true, "hevc": true, "h265": true,
		"atmos": true, "ddp5": true, "aac": true, "mkv": true, "mp4": true, "extended": true, "cut": true,
		"multi": true, "dual": true, "audio": true, "sub": true, "subs": true, "complete": true,
	}
	for _, w := range reAlpha.FindAllString(low, -1) {
		if len(w) < 4 || stop[w] {
			continue
		}
		// 跳过纯年份和系列主名英文词本身
		if w[0] >= '0' && w[0] <= '9' {
			continue
		}
		if coreNorm != "" && strings.Contains(coreNorm, w) {
			continue
		}
		add(w)
	}
	return out
}

type searchSkeletonEntity struct {
	DoubanID   string
	Title      string
	SubTitle   string
	Year       string
	PosterURL  string
	Rating     float64
	Votes      int
	URL        string
	IsTV       bool
	NormTitle  string
	NormSub    string
	SubTokens  []string
}

// matchSkeletonEntity 把单条搜索结果精准归桶到最匹配的豆瓣标准影视卡（实体优先匹配）。
// 返回命中的候选卡片；若所有候选卡片都存在年份冲突或副标题冲突，则返回 nil。
func matchSkeletonEntity(rawTitle, extractedTitle, extractedYear, coreCNNorm, coreEngNorm string, skel []searchSkeletonEntity) *searchSkeletonEntity {
	if len(skel) == 0 {
		return nil
	}
	rawNorm := normalizeForLocalMatch(rawTitle)
	extNorm := normalizeForLocalMatch(extractedTitle)
	rawTokens := map[string]bool{}
	for _, tk := range splitSubtitleTokens(rawTitle, coreCNNorm) {
		rawTokens[tk] = true
	}
	for _, tk := range splitSubtitleTokens(rawTitle, coreEngNorm) {
		rawTokens[tk] = true
	}

	var best *searchSkeletonEntity
	bestScore := 0

	for i := range skel {
		c := &skel[i]
		score := 0

		// 1. 年份强约束：若资源标题和候选卡片都明确带年份且不相等（允许 ±1 年误差除外：同一系列不同部往往差 1 年，因此必须精确匹配！）
		if extractedYear != "" && c.Year != "" {
			if extractedYear == c.Year {
				score += 45
			} else {
				continue // 明确不同年份，绝不错误合并（如 2001 影版 vs 2026 剧版、2001 魔法石 vs 2002 密室）
			}
		}

		// 2. 上下部冲突保护（死亡圣器上 vs 下）
		candHasP1, candHasP2 := false, false
		for _, tk := range c.SubTokens {
			if tk == "__part1__" {
				candHasP1 = true
			}
			if tk == "__part2__" {
				candHasP2 = true
			}
		}
		if (candHasP1 && rawTokens["__part2__"] && !rawTokens["__part1__"]) ||
			(candHasP2 && rawTokens["__part1__"] && !rawTokens["__part2__"]) {
			continue
		}

		// 3. 副标题 / 强区分词匹配（如 "密室"/"chamber"、"魔法石"/"philosopher"/"sorcerer"）
		subHit := 0
		for _, tk := range c.SubTokens {
			if tk == "__part1__" || tk == "__part2__" {
				if rawTokens[tk] {
					subHit++
					score += 35
				}
				continue
			}
			if rawTokens[tk] || (len([]rune(tk)) >= 2 && strings.Contains(rawNorm, tk)) {
				subHit++
				score += 55
			}
		}

		// 4. 完整中/英文片名命中
		if c.NormTitle != "" && (extNorm == c.NormTitle || strings.Contains(rawNorm, c.NormTitle)) {
			score += 50
		}
		if c.NormSub != "" && len(c.NormSub) >= 6 && (extNorm == c.NormSub || strings.Contains(rawNorm, c.NormSub)) {
			score += 50
		}

		// 5. 若候选卡是剧集（如 2026 HBO 哈利波特剧版）且资源明确带有剧集特征（S01E01 / 更02集 / 全8集 / 📺）
		// 且提取出的纯剧名精确匹配系列主名或剧版片名（排除 Wizards of Baking 等衍生综艺），强力归桶到该剧版卡片
		if c.IsTV && reTVOrNonMovie.MatchString(rawTitle) {
			score += 30
			matchesCore := (coreCNNorm != "" && (extNorm == coreCNNorm || extNorm == c.NormTitle)) ||
				(coreEngNorm != "" && (extNorm == coreEngNorm || extNorm == c.NormSub))
			if matchesCore {
				score += 60
			}
		}

		// 6. 若资源带了精确年份且片名正好等于系列主名（如 "Harry Potter 2026"、"哈利波特 2026"），直接命中同年份卡片
		if extractedYear != "" && c.Year == extractedYear {
			if (coreCNNorm != "" && extNorm == coreCNNorm) || (coreEngNorm != "" && extNorm == coreEngNorm) {
				score += 45
			}
		}

		// 防止仅靠年份（45 分）误判：至少需要 >= 50 分（且命中副标题/完整名/剧集核心/同年份核心）
		if score >= 50 && (subHit > 0 || score >= 85 || len(skel) == 1) {
			if score > bestScore {
				bestScore = score
				best = c
			}
		}
	}
	return best
}

// buildSearchDoubanSkeleton 与资源搜索并发执行：拉取豆瓣标准影视骨架并通过精确 DoubanID 补齐评分，
// 避免用模糊片名查豆瓣评分时把《哈利·波特与魔法石 (2026)》错误覆盖成《寻找哈利：魔法背后的匠心 (2026)》。
func buildSearchDoubanSkeleton(ctx context.Context, hc *http.Client, meta *MediaMeta, cache *doubanRatingCache) []searchSkeletonEntity {
	if hc == nil || meta == nil {
		return nil
	}
	now := time.Now()
	const doubanMobileBase = "https://m.douban.com"

	baseQ, _ := SplitQueryAndYear(meta.Query)
	coreCN := extractSeriesCoreName(meta.Title)
	if coreCN == "" {
		coreCN = baseQ
	}
	coreEng := meta.OriginalTitle
	coreCNNorm := normalizeForLocalMatch(coreCN)
	coreEngNorm := normalizeForLocalMatch(coreEng)

	var skel []searchSkeletonEntity
	skelByID := map[string]int{}
	addDoubanItem := func(it doubanItem) {
		id := strings.TrimSpace(it.ID)
		if id == "" {
			return
		}
		if _, exists := skelByID[id]; exists {
			return
		}
		sub := cleanSubTitle(it.SubTitle)
		var toks []string
		toks = append(toks, splitSubtitleTokens(it.Title, coreCNNorm)...)
		toks = append(toks, splitSubtitleTokens(sub, coreEngNorm)...)
		e := searchSkeletonEntity{
			DoubanID:  id,
			Title:     strings.TrimSpace(it.Title),
			SubTitle:  sub,
			Year:      strings.TrimSpace(it.Year),
			PosterURL: strings.TrimSpace(it.Img),
			URL:       fmt.Sprintf("https://movie.douban.com/subject/%s/", id),
			IsTV:      it.Type == "tv" || strings.TrimSpace(it.Episode) != "",
			NormTitle: normalizeForLocalMatch(it.Title),
			NormSub:   normalizeForLocalMatch(sub),
			SubTokens: toks,
		}
		skelByID[id] = len(skel)
		skel = append(skel, e)
	}

	var skelQueries []string
	seenSQ := map[string]bool{}
	addSQ := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		k := strings.ToLower(s)
		if !seenSQ[k] {
			seenSQ[k] = true
			skelQueries = append(skelQueries, s)
		}
	}
	if coreCN != "" && hasHan(coreCN) {
		addSQ(strings.ReplaceAll(coreCN, "·", ""))
	}
	if baseQ != "" {
		addSQ(baseQ)
	}
	if coreEng != "" && !hasHan(coreEng) {
		addSQ(coreEng)
	}

	var skelMu sync.Mutex
	var skelWG sync.WaitGroup
	for _, sq := range skelQueries {
		sq := sq
		skelWG.Add(1)
		go func() {
			defer skelWG.Done()
			qCtx, qCancel := context.WithTimeout(ctx, 4*time.Second)
			list := fetchDoubanSuggestList(qCtx, hc, sq)
			qCancel()
			skelMu.Lock()
			for _, it := range list {
				addDoubanItem(it)
			}
			skelMu.Unlock()
		}()
	}
	skelWG.Wait()

	// 按精确 DoubanID 补齐评分（绝对不会用别的电影覆盖当前卡片的片名或海报！）
	type idRatingJob struct {
		idx int
		id  string
		ck  string
	}
	var rJobs []idRatingJob
	for i := range skel {
		ck := "id:" + skel[i].DoubanID
		if info, hit := cache.get(ck, now); hit && info.ID == skel[i].DoubanID {
			if info.Rating > 0 {
				skel[i].Rating = info.Rating
				skel[i].Votes = info.Votes
			}
			if skel[i].PosterURL == "" && info.PosterURL != "" {
				skel[i].PosterURL = info.PosterURL
			}
			continue
		}
		if len(rJobs) < 8 {
			rJobs = append(rJobs, idRatingJob{idx: i, id: skel[i].DoubanID, ck: ck})
		}
	}
	if len(rJobs) > 0 {
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, jb := range rJobs {
			jb := jb
			wg.Add(1)
			go func() {
				defer wg.Done()
				jCtx, jCancel := context.WithTimeout(ctx, 3*time.Second)
				det := fetchDoubanRexxarDetail(jCtx, hc, doubanMobileBase, jb.id)
				jCancel()
				if det == nil {
					return
				}
				info := doubanInfo{
					ID:        jb.id,
					Title:     skel[jb.idx].Title,
					Year:      skel[jb.idx].Year,
					Rating:    det.Rating.Value,
					Votes:     det.Rating.Count,
					URL:       skel[jb.idx].URL,
					PosterURL: skel[jb.idx].PosterURL,
					FetchedAt: now,
				}
				if info.PosterURL == "" && det.Pic.Normal != "" {
					info.PosterURL = det.Pic.Normal
				}
				if cache != nil {
					cache.set(jb.ck, info)
				}
				mu.Lock()
				if det.Rating.Value > 0 {
					skel[jb.idx].Rating = det.Rating.Value
					skel[jb.idx].Votes = det.Rating.Count
				}
				if skel[jb.idx].PosterURL == "" && det.Pic.Normal != "" {
					skel[jb.idx].PosterURL = det.Pic.Normal
				}
				mu.Unlock()
			}()
		}
		wg.Wait()
	}

	// 若骨架中存在「同名电影 + 同名剧版」（例如 2001 影版《哈利·波特与魔法石》和 2026 HBO 剧版《哈利·波特与魔法石》），
	// 自动给剧版卡片追加「（剧版）」标识，让用户在海报墙一眼区分剧版与老电影。
	titleCount := map[string]int{}
	for _, c := range skel {
		titleCount[c.NormTitle]++
	}
	for i := range skel {
		if skel[i].IsTV && titleCount[skel[i].NormTitle] > 1 && !strings.Contains(skel[i].Title, "剧版") {
			skel[i].Title = skel[i].Title + "（剧版）"
		}
	}
	return skel
}

// isDoubanTitleReasonableMatch 校验豆瓣查回来的片名是否与查询片名有基本字符重合，防止幕后纪录片/同名无关片污染缓存。
func isDoubanTitleReasonableMatch(queryTitle, doubanTitle, doubanOrig string) bool {
	qn := normalizeForLocalMatch(queryTitle)
	if qn == "" {
		return false
	}
	for _, cand := range []string{doubanTitle, doubanOrig} {
		cn := normalizeForLocalMatch(cand)
		if cn == "" {
			continue
		}
		if cn == qn || strings.Contains(cn, qn) || strings.Contains(qn, cn) {
			return true
		}
		// 汉字重合度校验（至少 60% 字符重合，拦住 "哈利波特与魔法石" vs "寻找哈利魔法背后的匠心"）
		if hasHan(qn) && hasHan(cn) {
			qr := []rune(qn)
			cSet := map[rune]int{}
			for _, r := range cn {
				cSet[r]++
			}
			hit := 0
			for _, r := range qr {
				if cSet[r] > 0 {
					hit++
					cSet[r]--
				}
			}
			if float64(hit)/float64(len(qr)) >= 0.65 {
				return true
			}
		}
	}
	return false
}

// enrichSearchResultsWithMetaAndDouban 采用「并发预拉豆瓣标准影视骨架 → 系列合集单独成卡 → IMDB/骨架精准归桶 → 剩余补查与杂项收尾」
// 四步归类，彻底解决多源脏标题导致的错合与碎卡刷屏问题。
func enrichSearchResultsWithMetaAndDouban(ctx context.Context, hc *http.Client, results []SearchResult, meta *MediaMeta, skel []searchSkeletonEntity, cache *doubanRatingCache, tasks []config.TaskConfig) {
	if len(results) == 0 {
		return
	}
	now := time.Now()
	const (
		doubanWebBase    = "https://www.douban.com"
		doubanBase       = "https://movie.douban.com"
		doubanMobileBase = "https://m.douban.com"
	)

	// 推导系列核心名（如 "哈利·波特与魔法石" -> "哈利·波特"）与用户搜索年份提示
	hintYear := ""
	baseQ := ""
	coreCN := ""
	coreEng := ""
	if meta != nil {
		baseQ, hintYear = SplitQueryAndYear(meta.Query)
		coreCN = extractSeriesCoreName(meta.Title)
		if coreCN == "" {
			coreCN = baseQ
		}
		coreEng = meta.OriginalTitle
	}
	coreCNNorm := normalizeForLocalMatch(coreCN)
	coreEngNorm := normalizeForLocalMatch(coreEng)

	// 若调用方未预拉骨架（如单元测试直接调用），在此补拉一次
	if len(skel) == 0 && hc != nil && meta != nil {
		skel = buildSearchDoubanSkeleton(ctx, hc, meta, cache)
	}

	// 挑选系列封面兜底（优先骨架中第一张有海报的）
	fallbackPoster := ""
	if meta != nil && meta.PosterURL != "" {
		fallbackPoster = meta.PosterURL
	}
	for _, c := range skel {
		if fallbackPoster == "" && c.PosterURL != "" {
			fallbackPoster = c.PosterURL
			break
		}
	}

	// 确定默认主卡（当某条资源标题极简如 "后会友期 4K" 或 "Harry Potter 2026" 时可安全兜底）
	var primarySkel *searchSkeletonEntity
	for i := range skel {
		if hintYear != "" && skel[i].Year == hintYear {
			primarySkel = &skel[i]
			break
		}
	}
	if primarySkel == nil && len(skel) == 1 {
		primarySkel = &skel[0]
	}

	// Step 2 & 3: 逐条归桶（合集优先独立成卡 -> 豆瓣骨架精准匹配 -> 剩余独立片名限时补查豆瓣）
	type extraLookup struct {
		key   string
		title string
		year  string
	}
	extraCache := map[string]doubanInfo{}
	var extraJobs []extraLookup
	seenExtra := map[string]bool{}
	unmatchedIdx := make([]int, 0)

	collectionTitle := coreCN
	if collectionTitle == "" && meta != nil {
		collectionTitle = meta.Title
	}
	if collectionTitle == "" {
		collectionTitle = "系列"
	}
	colKey := "col:" + normalizeForLocalMatch(collectionTitle)

	for i := range results {
		r := &results[i]
		mt, yr := extractMovieTitleAndYear(r.Title)
		r.MovieTitle = mt
		r.Year = yr

		// A. 多部系列合集打包资源 -> 单独合并成 1 张「系列合集」卡片，绝不污染单部电影
		if isCollectionResource(r.Title) {
			r.GroupKey = colKey
			r.GroupKind = "collection"
			r.MovieTitle = collectionTitle + " · 系列合集"
			r.Year = ""
			if r.PosterURL == "" {
				r.PosterURL = fallbackPoster
			}
			continue
		}

		// B. 若 TPB/EZTV 自带精确 IMDB ID 且命中主搜索词，优先精准归到对应豆瓣主卡（如 tt13918446 -> 2026 哈利波特剧版）
		if meta != nil && r.IMDBID != "" && meta.IMDBID != "" && strings.EqualFold(r.IMDBID, meta.IMDBID) && primarySkel != nil {
			r.DoubanID = primarySkel.DoubanID
			r.DoubanRating = primarySkel.Rating
			r.DoubanVotes = primarySkel.Votes
			r.DoubanURL = primarySkel.URL
			r.PosterURL = primarySkel.PosterURL
			r.MovieTitle = primarySkel.Title
			r.OriginalTitle = primarySkel.SubTitle
			r.Year = primarySkel.Year
			r.GroupKey = "db:" + primarySkel.DoubanID
			continue
		}

		// C. 优先匹配豆瓣标准影视骨架
		if hit := matchSkeletonEntity(r.Title, mt, yr, coreCNNorm, coreEngNorm, skel); hit != nil {
			r.DoubanID = hit.DoubanID
			r.DoubanRating = hit.Rating
			r.DoubanVotes = hit.Votes
			r.DoubanURL = hit.URL
			r.PosterURL = hit.PosterURL
			r.MovieTitle = hit.Title
			r.OriginalTitle = hit.SubTitle
			r.Year = hit.Year
			r.GroupKey = "db:" + hit.DoubanID
			continue
		}

		// C. 未命中前几张骨架的条目，记录下来做二次豆瓣补查（如系列第 3/5/6/7 部等）
		unmatchedIdx = append(unmatchedIdx, i)
		norm := normalizeForLocalMatch(mt)
		if norm == "" {
			continue
		}
		ck := norm + "|" + yr
		if info, hit := cache.get(ck, now); hit && info.ID != "" && isDoubanTitleReasonableMatch(mt, info.Title, info.OriginalTitle) {
			extraCache[ck] = info
			continue
		}
		if !seenExtra[ck] && len(extraJobs) < 8 {
			seenExtra[ck] = true
			extraJobs = append(extraJobs, extraLookup{key: ck, title: mt, year: yr})
		}
	}

	// 并发补查剩余独立影片（如哈利波特第 3/5/6/7 部，限时 3s）
	if len(extraJobs) > 0 && hc != nil {
		eCtx, eCancel := context.WithTimeout(ctx, 3000*time.Millisecond)
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, jb := range extraJobs {
			jb := jb
			wg.Add(1)
			go func() {
				defer wg.Done()
				jCtx, jCancel := context.WithTimeout(eCtx, 2500*time.Millisecond)
				info, ok := lookupDoubanMovie(jCtx, hc, doubanWebBase, doubanBase, doubanMobileBase, jb.title, "", jb.year, now)
				jCancel()
				if ok && info.ID != "" && isDoubanTitleReasonableMatch(jb.title, info.Title, info.OriginalTitle) {
					if cache != nil {
						cache.set(jb.key, info)
					}
					mu.Lock()
					extraCache[jb.key] = info
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		eCancel()
	}
	if cache != nil {
		cache.save()
	}

	// Step 4: 为二次补查命中的条目回填豆瓣卡片；其余零散无豆瓣条目按规则合并或归入末尾「其他相关资源」
	for _, idx := range unmatchedIdx {
		r := &results[idx]
		norm := normalizeForLocalMatch(r.MovieTitle)
		ck := norm + "|" + r.Year
		if info, ok := extraCache[ck]; ok && info.ID != "" {
			r.DoubanID = info.ID
			r.DoubanRating = info.Rating
			r.DoubanVotes = info.Votes
			r.DoubanURL = info.URL
			if info.PosterURL != "" {
				r.PosterURL = info.PosterURL
			}
			if info.Title != "" && hasHan(info.Title) {
				r.MovieTitle = info.Title
			}
			if r.Year == "" && info.Year != "" {
				r.Year = info.Year
			}
			r.GroupKey = "db:" + info.ID
			continue
		}

		// 若该条目与主卡完全同名（且无年份冲突），并入主卡（解决 "后会友期 4K" 缺年份被拆开的问题）
		if primarySkel != nil && (norm == primarySkel.NormTitle || norm == coreCNNorm || (coreEngNorm != "" && norm == coreEngNorm)) &&
			(r.Year == "" || primarySkel.Year == "" || r.Year == primarySkel.Year) {
			r.DoubanID = primarySkel.DoubanID
			r.DoubanRating = primarySkel.Rating
			r.DoubanVotes = primarySkel.Votes
			r.DoubanURL = primarySkel.URL
			r.PosterURL = primarySkel.PosterURL
			r.MovieTitle = primarySkel.Title
			r.OriginalTitle = primarySkel.SubTitle
			r.Year = primarySkel.Year
			r.GroupKey = "db:" + primarySkel.DoubanID
			continue
		}

		// 其余无法对齐到任何豆瓣影视卡的杂项/衍生/碎片条目 -> 统一归入末尾「其他相关资源」，避免满屏无海报碎卡
		if len(skel) > 0 {
			r.GroupKey = "misc:other"
			r.GroupKind = "other"
			r.MovieTitle = "其他相关资源"
			r.Year = ""
		} else if norm != "" {
			r.GroupKey = "t:" + norm
		}
	}

	// 回填本地媒体库查重标记
	localIndex := buildLocalLibraryIndex(tasks)
	for i := range results {
		r := &results[i]
		if r.GroupKind == "other" || r.GroupKind == "collection" {
			continue
		}
		if r.MovieTitle == "" {
			r.MovieTitle = r.Title
		}
		r.ExistingLocal = matchLocalLibraryIndex(localIndex, r.MovieTitle, r.OriginalTitle, r.Title, r.IMDBID)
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
	// 海盗湾 Video 分类码：200=全部视频（同时覆盖 207 HD电影 + 208 HD剧集 + 211 4K电影 + 212 4K剧集）；
	// 单独查 207 或 208 会直接漏掉 211/212 里的 4K UHD 资源！
	var queries []struct {
		q   string
		cat string
	}
	seenQ := map[string]bool{}
	addQ := func(q, c string) {
		q = strings.TrimSpace(q)
		if q == "" {
			return
		}
		k := strings.ToLower(q) + "|" + c
		if seenQ[k] {
			return
		}
		seenQ[k] = true
		queries = append(queries, struct{ q, cat string }{q: q, cat: c})
	}

	if imdbID != "" {
		// 用 cat=200 按 IMDB 查全部视频（同时拿到 HD 与 4K 电影/剧集）
		addQ(imdbID, "200")
	}
	if engBase != "" && !hasHan(engBase) && hasLatinLetters(engBase) {
		// 显式并发补查 4K 专属分区（211 4K 电影 / 212 4K 剧集），避免刚上的 4K VIP 种子被高做种 1080p 挤出前 100
		if cat == "tv" {
			addQ(engBase, "212")
		} else if cat == "movie" {
			addQ(engBase, "211")
		} else {
			addQ(engBase, "212")
			addQ(engBase, "211")
		}
	}
	if len(queries) == 0 && engQuery != "" && !hasHan(engQuery) && hasLatinLetters(engQuery) {
		addQ(engQuery, "200")
	}
	if len(queries) == 0 {
		return nil, nil
	}

	var (
		mu      sync.Mutex
		items   []SearchResult
		lastErr error
		okAny   bool
		wg      sync.WaitGroup
	)
	for _, spec := range queries {
		spec := spec
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := fetchPirateBayOnce(ctx, hc, spec.q, spec.cat)
			mu.Lock()
			if err != nil {
				lastErr = err
			} else {
				okAny = true
				items = append(items, res...)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	// 若主查询全空，用英文片名 + cat=200 兜底一次
	if len(items) == 0 && engQuery != "" && !hasHan(engQuery) && hasLatinLetters(engQuery) {
		if retry, rErr := fetchPirateBayOnce(ctx, hc, engQuery, "200"); rErr == nil {
			okAny = true
			items = append(items, retry...)
		} else if lastErr == nil {
			lastErr = rErr
		}
	}
	if len(items) == 0 && engBase != "" && engBase != engQuery && !hasHan(engBase) && hasLatinLetters(engBase) {
		if retry, rErr := fetchPirateBayOnce(ctx, hc, engBase, "200"); rErr == nil {
			okAny = true
			items = append(items, retry...)
		}
	}
	if !okAny && lastErr != nil {
		return nil, lastErr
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
		IMDB     string `json:"imdb"`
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
			IMDBID:      strings.TrimSpace(it.IMDB),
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
	// 按来源分组配额均衡截断（每源保留前 40 条、总量上限 160），防止 PanSou 115/夸克结果数超过 80 条时把海盗湾/EZTV 全部挤掉
	const maxPerSourceGroup = 40
	const maxTotalResults = 160
	groupCnt := map[string]int{}
	balanced := make([]SearchResult, 0, len(out))
	for _, r := range out {
		sg := r.SourceGroup
		if groupCnt[sg] >= maxPerSourceGroup {
			continue
		}
		groupCnt[sg]++
		balanced = append(balanced, r)
		if len(balanced) >= maxTotalResults {
			break
		}
	}
	return balanced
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
		isVIP := false
		for _, tg := range r.Tags {
			if tg == "VIP认证" {
				isVIP = true
				pts += 12
				break
			}
		}
		switch {
		case r.Seeders >= 100:
			pts += 22
		case r.Seeders >= 20:
			pts += 14
		case r.Seeders >= 5:
			pts += 7
		case r.Seeders == 0 && !isVIP && (r.SourceGroup == "tpb" || r.SourceGroup == "eztv"):
			// TPB 新发 4K VIP 种子（cat=212/211）经常被 apibay 报 0 做种但实际秒离，仅对非 VIP 0 做种降权
			pts -= 15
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
