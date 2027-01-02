package wishlist

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"strm-gen/internal/cloud115"
	"strm-gen/internal/config"
	"strm-gen/internal/source"
)

// Recent4KItem 表示近 N 天内单个数据源的 4K 电影资源条目，并附带豆瓣评分与本地库查重结果。
type Recent4KItem struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`         // "115" | "magnet" | "ed2k"
	Source        string   `json:"source"`       // 例如 "115秒存·QukanMovie" / "电影港" / "海盗湾 TPB"
	SourceGroup   string   `json:"source_group"` // "pan115" | "cn_magnet" | "tpb"
	Title         string   `json:"title"`        // 原始资源标题
	MovieTitle    string   `json:"movie_title"`  // 清洗后或豆瓣匹配的规范片名
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          string   `json:"year,omitempty"`
	URL           string   `json:"url"`
	Password      string   `json:"password,omitempty"`
	InfoHash      string   `json:"info_hash,omitempty"`
	SizeBytes     int64    `json:"size_bytes,omitempty"`
	SizeText      string   `json:"size_text,omitempty"`
	Seeders       int      `json:"seeders,omitempty"`
	Quality       string   `json:"quality,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	PublishTime   string   `json:"publish_time"`
	PublishUnix   int64    `json:"publish_unix"`
	Score         int      `json:"score"`

	DoubanID      string   `json:"douban_id,omitempty"`
	DoubanRating  float64  `json:"douban_rating,omitempty"`
	DoubanVotes   int      `json:"douban_votes,omitempty"`
	DoubanURL     string   `json:"douban_url,omitempty"`
	DoubanGenres  []string `json:"douban_genres,omitempty"`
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
}

// Recent4KResponse 封装最近 N 天各源 4K 电影发现响应。
type Recent4KResponse struct {
	Days         int            `json:"days"`
	GeneratedAt  time.Time      `json:"generated_at"`
	FromCache    bool           `json:"from_cache"`
	Items        []Recent4KItem `json:"items"`
	SourceCounts map[string]int `json:"source_counts"`
	Warnings     []string       `json:"warnings,omitempty"`
	ElapsedMs    int64          `json:"elapsed_ms"`
}

// Recent4KOptions 控制近 N 天 4K 电影发现拉取的外部源与参数。
type Recent4KOptions struct {
	Days      int
	PanSouURL string
	Tasks      []config.TaskConfig
	Now        time.Time
	Cache      *doubanRatingCache
	ExtRatings *ExternalRatingsStore
	// 可选覆盖地址（单元测试注入 mock server 用，生产留空）
	TPBBaseURL          string
	DoubanBaseURL       string
	DoubanMobileBaseURL string
	DoubanWebBaseURL    string
}

const (
	defaultRecent4KDays      = 30
	recent4KCacheTTL         = 30 * time.Minute
	recent4KMaxPerSource     = 80
	recent4KMaxDoubanLookups = 90
	doubanHitCacheTTL        = 24 * time.Hour
	doubanMissCacheTTL       = 15 * time.Minute
)

var (
	reMagnetBTIH   = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-f]{40}|[a-z2-7]{32})(?:[^0-9a-fA-Z]|$)`)
	reMagnetLoose  = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-f]{40})([0-9a-zA-Z]*)`)
	re4KSignal     = regexp.MustCompile(`(?i)(?:2160p|4k|uhd|remux)`)
	reTVOrNonMovie      = regexp.MustCompile(`(?i)📺|\bS\d{1,2}E\d{1,3}\b|\bS\d{1,2}\s*[-~]\s*S?\d{1,2}\b|\bS0?\d\b|\bE[Pp]?\d{1,3}\b|\bSeason\s*\d+\b|\bComplete\s+Series\b|\[01-\d+|全\s*\d+\s*[集期话]|共\s*\d+\s*[集期话]|更新至|第\s*\d+\s*[集季期话]|两季|三季|四季|五季|全季|多季|季全|TV全集|剧集|连续剧|韩剧|美剧|日剧|国剧|国产剧|短剧|综艺|真人秀|演唱会|有声书|合集打包|系列合集|\d+部合集`)
	reAdultJunk         = regexp.MustCompile(`(?i)\b(?:FC2[-_ ]?PPV|SSIS|SSNI|SONE|STARS|START|IPX|IPZZ|MIDV|MIDA|ABP|ABW|PRED|JUL|JUQ|JUR|CAWD|DASS|EBOD|EBWH|FSDSS|HMN|KAWD|MEYD|MIAA|MIAB|MIDE|MKMP|MUDR|NIMA|NSFS|PPPE|PPPD|ROE|SDAB|SDDE|SDMU|SDNM|SHKD|SNIS|SQTE|URE|VENX|WAAA|WANZ|HEYZO|CARIB|1PONDO|TOKYO[-_ ]?HOT|PACOPACOMAMA|10MUSUME)[-_ ]?\d{2,7}\b|\b(?:XXX|JAV|PORN|HENTAI|ONLYFANS|NSFW|BRAZZERS|NAUGHTYAMERICA|BANGBROS|VIXEN|BLACKED|TUSHY|DEEPER|MOFOS|REALITYKINGS|EVILANGEL|DIGITALPLAYGROUND|SEXART|METART|HEGRE|X-?ART|PLAYBOY|PENTHOUSE|UNCENSORED|CREAMPIE|BLOWJOB|GANGBANG|MILF|CUCKOLD)\b|无码|有码|破解流出|无码流出|中出|内射|颜射|潮吹|巨乳|爆乳|人妻|熟女|痴女|痴汉|女优|步兵|骑兵|麻豆|果冻传媒|天美传媒|星空无限|精东影业|蜜桃影像|糖心|91大神|约炮|探花|三级片|情色|色情|伦理片|韩国伦理|日本伦理|番号|国产AV|极品少妇|高清无码`)
	reReleaseYear  = regexp.MustCompile(`(?:^|[^\d])((?:19\d{2}|20[0-3]\d))(?:[^\d]|$)`)
	reTechCutoff        = regexp.MustCompile(`(?i)(?:^|[\s.\-_【\[\(（·])(?:s\d{1,2}e\d{1,3}|s\d{1,2}|season\s*\d+|2160p|1080p|720p|4k|uhd|blu-?ray|bdrip|remux|web-?dl|webrip|hdr10\+?|hdr|sdr|dv|dolby|h\.?265|x265|hevc|h\.?264|x264|iso|原盘|国语|粤语|双语|中字|简繁|特效字幕|杜比|高码|修复|无水印|完结|更新至|更至|更\d+[集期话]|全\s*\d+\s*[集期话]|mkv|mp4)(?:$|[\s.\-_】\]\)）·\d第])`)
	reLeadingYearPrefix = regexp.MustCompile(`(?i)^((?:19|20)\d{2})\s*(?:4k|2160p|1080p|uhd|hdr)?\s*[|｜/·\-—:：]\s*`)
	reLeadingDecor      = regexp.MustCompile(`^(?:[\s📺🎭🎬🗄🔥⭐★☆💎📀🎥🎞️📌🔴🟢🟡🔵▶►•·|/\-]+|(?:资源名称|片名|名称|电影|4K电影|推荐)\s*[:：]\s*)+`)
	reBracketTag   = regexp.MustCompile(`^(?:\[[^\]]{1,28}\]|【[^】]{1,28}】)\s*`)
	reCJKRun       = regexp.MustCompile(`[\p{Han}][\p{Han}0-9：:·\-—\s]{0,36}`)
	reLatinWord    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9'’:\-&,.\s]{1,60}`)

	reDoubanResultSID    = regexp.MustCompile(`sid:\s*(\d+)`)
	reDoubanResultTitle  = regexp.MustCompile(`(?s)<h3>.*?<a[^>]+>([^<]+)</a>`)
	reDoubanResultRating = regexp.MustCompile(`class="rating_nums">([0-9.]+)</span>`)
	reDoubanResultVotes  = regexp.MustCompile(`\((\d+)人评价\)`)
	reDoubanResultCast   = regexp.MustCompile(`class="subject-cast">([^<]+)</span>`)
	reDoubanResultImg    = regexp.MustCompile(`<img\s+src="([^"]+)"`)
	reDoubanResultType   = regexp.MustCompile(`<h3>\s*<span>\[([^\]]+)\]</span>`)
)

// flexInt64 兼容 apibay.org precompiled（JSON 数字）和 q.php（JSON 字符串）两种整数编码。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// 容忍浮点或非数字异常字段，避免整批解析失败
		if fv, fErr := strconv.ParseFloat(s, 64); fErr == nil {
			*f = flexInt64(fv)
			return nil
		}
		*f = 0
		return nil
	}
	*f = flexInt64(v)
	return nil
}

// doubanInfo 保存单部电影的豆瓣评分与元数据。
type doubanInfo struct {
	ID            string    `json:"id,omitempty"`
	Title         string    `json:"title,omitempty"`
	OriginalTitle string    `json:"original_title,omitempty"`
	Year          string    `json:"year,omitempty"`
	Rating        float64   `json:"rating,omitempty"`
	Votes         int       `json:"votes,omitempty"`
	URL           string    `json:"url,omitempty"`
	Genres        []string  `json:"genres,omitempty"`
	PosterURL     string    `json:"poster_url,omitempty"`
	IsTV          bool      `json:"is_tv,omitempty"`
	FetchedAt     time.Time `json:"fetched_at"`
}

// doubanRatingCache 管理豆瓣评分的并发安全内存缓存 + 可选磁盘持久化。
type doubanRatingCache struct {
	mu      sync.RWMutex
	path    string
	entries map[string]doubanInfo
	dirty   bool
}

func newDoubanRatingCache(path string) *doubanRatingCache {
	c := &doubanRatingCache{
		path:    path,
		entries: make(map[string]doubanInfo),
	}
	c.load()
	return c
}

func (c *doubanRatingCache) load() {
	if c.path == "" {
		return
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var m map[string]doubanInfo
	if err := json.Unmarshal(raw, &m); err == nil && m != nil {
		c.entries = m
	}
}

func (c *doubanRatingCache) get(key string, now time.Time) (doubanInfo, bool) {
	if c == nil || key == "" {
		return doubanInfo{}, false
	}
	c.mu.RLock()
	it, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		return doubanInfo{}, false
	}
	ttl := doubanHitCacheTTL
	if it.ID == "" && !it.IsTV {
		ttl = doubanMissCacheTTL
	}
	if now.Sub(it.FetchedAt) > ttl {
		return doubanInfo{}, false
	}
	return it, true
}

func (c *doubanRatingCache) set(key string, it doubanInfo) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	c.entries[key] = it
	c.dirty = true
	// 控制缓存体积上限，防止长期运行无限增长
	if len(c.entries) > 2000 {
		cutoff := time.Now().Add(-72 * time.Hour)
		for k, v := range c.entries {
			if v.FetchedAt.Before(cutoff) {
				delete(c.entries, k)
			}
		}
	}
	c.mu.Unlock()
}

func (c *doubanRatingCache) save() {
	if c == nil || c.path == "" {
		return
	}
	c.mu.Lock()
	if !c.dirty {
		c.mu.Unlock()
		return
	}
	snap := make(map[string]doubanInfo, len(c.entries))
	for k, v := range c.entries {
		snap[k] = v
	}
	c.dirty = false
	c.mu.Unlock()

	_ = os.MkdirAll(filepath.Dir(c.path), 0o755)
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, c.path)
	}
}

// FetchRecent4KMovies 聚合拉取最近 N 天内三个数据源（115 秒存 / 中文磁力 / 海盗湾）的 4K 电影资源，
// 过滤非电影与枪版，并发补充豆瓣评分、中文片名、海报与本地库查重标记。
func FetchRecent4KMovies(ctx context.Context, hc *http.Client, opts Recent4KOptions) *Recent4KResponse {
	start := time.Now()
	days := opts.Days
	if days <= 0 {
		days = defaultRecent4KDays
	}
	if days > 60 {
		days = 60
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	cutoffUnix := cutoff.Unix()
	maxFutureUnix := now.Add(24 * time.Hour).Unix()

	tpbBase := strings.TrimRight(opts.TPBBaseURL, "/")
	if tpbBase == "" {
		tpbBase = "https://apibay.org"
	}
	doubanBase := strings.TrimRight(opts.DoubanBaseURL, "/")
	if doubanBase == "" {
		doubanBase = "https://movie.douban.com"
	}
	doubanMobileBase := strings.TrimRight(opts.DoubanMobileBaseURL, "/")
	if doubanMobileBase == "" {
		doubanMobileBase = "https://m.douban.com"
	}
	doubanWebBase := strings.TrimRight(opts.DoubanWebBaseURL, "/")
	if doubanWebBase == "" {
		doubanWebBase = "https://www.douban.com"
	}

	var (
		mu         sync.Mutex
		rawItems   []Recent4KItem
		warnings   []string
		chartIndex map[string]doubanInfo
		wg         sync.WaitGroup
	)
	addItems := func(items []Recent4KItem, warn string) {
		mu.Lock()
		rawItems = append(rawItems, items...)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		mu.Unlock()
	}

	psURL := strings.TrimRight(strings.TrimSpace(opts.PanSouURL), "/")

	// 1. 预拉取豆瓣「最新 / 热门」电影榜（0.3s 一次性获得 ~100 部新片豆瓣评分，并用最新片单反查 PanSou 补齐新片 115 与中文磁力）
	wg.Add(1)
	go func() {
		defer wg.Done()
		cCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		idx, latest := fetchDoubanChartIndex(cCtx, hc, doubanBase, now)
		mu.Lock()
		chartIndex = idx
		mu.Unlock()

		if psURL != "" && len(latest) > 0 {
			fanoutTitles := latest
			if len(fanoutTitles) > 14 {
				fanoutTitles = fanoutTitles[:14]
			}
			fCtx, fCancel := context.WithTimeout(ctx, 10*time.Second)
			defer fCancel()
			fanoutItems := fanoutPanSouByTitles(fCtx, hc, psURL, fanoutTitles, cutoffUnix, maxFutureUnix)
			addItems(fanoutItems, "")
		}
	}()

	// 2. PanSou（115 秒存 + 中文磁力）：并发查流媒体 4K 高频词（WEB-DL/HDR/高码）与近年份，避免被老片蓝光原盘洗版挤占
	if psURL != "" {
		keywords := []string{"WEB-DL", "HDR", "4K", "2160p", "杜比视界", "高码", "UHD", "REMUX", now.Format("2006"), fmt.Sprintf("%d", now.Year()-1)}
		var psErrMu sync.Mutex
		var psErrs int
		var psGot int
		var psWG sync.WaitGroup
		for _, kw := range keywords {
			kw := kw
			psWG.Add(1)
			go func() {
				defer psWG.Done()
				pCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
				defer cancel()
				items, err := fetchPanSouRecent4K(pCtx, hc, psURL, kw, cutoffUnix, maxFutureUnix)
				if err != nil {
					psErrMu.Lock()
					psErrs++
					psErrMu.Unlock()
					return
				}
				psErrMu.Lock()
				psGot += len(items)
				psErrMu.Unlock()
				addItems(items, "")
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			psWG.Wait()
			if psErrs == len(keywords) && psGot == 0 {
				addItems(nil, "PanSou（115 秒存 / 中文磁力）暂时不可用或超时")
			}
		}()
	} else {
		addItems(nil, "未配置 PanSou 地址，115 秒存与中文磁力暂不可用")
	}

	// 3. 海盗湾 TPB（cat=211 4K UHD 电影专属分区；强制 HTTP/1.1 + 主接口 18s 宽容超时，主接口返回后最多多等 3s 辅助接口）
	wg.Add(1)
	go func() {
		defer wg.Done()
		tCtx, cancel := context.WithTimeout(ctx, 22*time.Second)
		defer cancel()
		tpbClient := hc
		if opts.TPBBaseURL == "" {
			tpbClient = newHTTP1IPv4Client(18 * time.Second)
		}
		items, warn := fetchTPBRecent4K(tCtx, tpbClient, tpbBase, cutoffUnix, maxFutureUnix)
		addItems(items, warn)
	}()

	wg.Wait()

	// 去重 + 每源上限平衡 + 提取规范片名与年份
	deduped := dedupAndBalanceRecent4K(rawItems)

	// 补充豆瓣评分：先命中最新/热门榜与持久化缓存，再通过豆瓣网页影视搜索 (cat=1002) 快速匹配前 50 部，
	// 保证 115 / 中文磁力 / 海盗湾 三源首屏几乎 100% 均有豆瓣评分与中文译名，剩余后台补全。
	enriched, remainingJobs := enrichRecent4KWithDouban(ctx, hc, deduped, chartIndex, opts.Cache, doubanWebBase, doubanBase, doubanMobileBase, now)
	if opts.Cache != nil {
		opts.Cache.save()
	}

	// 若仍有未查询的影片且调用方提供了持久化缓存，启动温和后台补全，
	// 下次打开或刷新页面即可 0ms 命中完整豆瓣评分。
	if len(remainingJobs) > 0 && opts.Cache != nil {
		go warmRemainingDoubanCache(hc, remainingJobs, opts.Cache, doubanWebBase, doubanBase, doubanMobileBase)
	}

	// 补充 IMDb 官方每日评分与烂番茄 Tomatometer（本地 O(1) + 缓存优先 + 限时并发）
	if opts.ExtRatings != nil {
		opts.ExtRatings.EnrichRecent4K(ctx, hc, enriched, true)
	}

	// 一次性扫描本地 STRM 库（含 Emby 刮削 .nfo 的中文名/原名/IMDB ID）进行查重
	localIndex := buildLocalLibraryIndex(opts.Tasks)
	for i := range enriched {
		enriched[i].ExistingLocal = matchLocalLibraryIndex(localIndex, enriched[i].MovieTitle, enriched[i].OriginalTitle, enriched[i].Title, enriched[i].IMDBID)
		enriched[i].ID = fmt.Sprintf("r4k_%d", i+1)
	}

	// 默认按发布时间倒序，同日按豆瓣评分、资源综合分倒序
	sort.SliceStable(enriched, func(i, j int) bool {
		if enriched[i].PublishTime != enriched[j].PublishTime {
			return enriched[i].PublishTime > enriched[j].PublishTime
		}
		if enriched[i].DoubanRating != enriched[j].DoubanRating {
			return enriched[i].DoubanRating > enriched[j].DoubanRating
		}
		return enriched[i].Score > enriched[j].Score
	})

	counts := map[string]int{
		"pan115":    0,
		"cn_magnet": 0,
		"tpb":       0,
	}
	for _, it := range enriched {
		counts[it.SourceGroup]++
	}

	return &Recent4KResponse{
		Days:         days,
		GeneratedAt:  now,
		FromCache:    false,
		Items:        enriched,
		SourceCounts: counts,
		Warnings:     dedupStrings(warnings),
		ElapsedMs:    time.Since(start).Milliseconds(),
	}
}

func fetchPanSouRecent4K(ctx context.Context, hc *http.Client, baseURL, kw string, cutoffUnix, maxFutureUnix int64) ([]Recent4KItem, error) {
	payload, _ := json.Marshal(map[string]any{
		"kw":          kw,
		"cloud_types": []string{"115", "magnet"},
		"res":         "merge",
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Code int `json:"code"`
		Data struct {
			MergedByType map[string][]struct {
				URL      string   `json:"url"`
				Password string   `json:"password"`
				Note     string   `json:"note"`
				Datetime string   `json:"datetime"`
				Source   string   `json:"source"`
				Images   []string `json:"images"`
			} `json:"merged_by_type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}

	var out []Recent4KItem
	for kindKey, list := range parsed.Data.MergedByType {
		k := strings.ToLower(strings.TrimSpace(kindKey))
		if k != "115" && k != "magnet" && k != "ed2k" {
			continue
		}
		for _, it := range list {
			srcLow := strings.ToLower(strings.TrimSpace(it.Source))
			// 排除 Nyaa 动漫单集、PanSou 内部重复海盗湾插件，以及成人/JAV 插件源（如 u3c3）
			if srcLow == "plugin:nyaa" || srcLow == "plugin:thepiratebay" || isBlockedAdultSource(srcLow) {
				continue
			}

			ts := parseFlexibleTime(it.Datetime)
			if ts.IsZero() || ts.Unix() < cutoffUnix || ts.Unix() > maxFutureUnix {
				continue
			}

			rawNote := strings.TrimSpace(it.Note)
			title := cleanResourceHeadline(rawNote)
			if title == "" {
				continue
			}
			// 专属 4K 频道（如 tg:dianying4k）或纯 4K 关键词检索命中的非 1080p/720p 条目视为 4K
			isDedicated4KSrc := srcLow == "tg:dianying4k" || srcLow == "tg:aliyun_4k_movies" || srcLow == "plugin:dy4k" || srcLow == "tg:gimy115iso"
			is4KKeyword := kw == "4K" || kw == "2160p" || kw == "UHD" || kw == "杜比视界" || kw == "REMUX"
			titleLow := strings.ToLower(title)
			hasLowerRes := strings.Contains(titleLow, "1080p") || strings.Contains(titleLow, "720p") || strings.Contains(titleLow, "480p")
			trust4K := isDedicated4KSrc || (is4KKeyword && !hasLowerRes)
			// 必须含 4K 特征且是电影而非剧集/枪版
			if !isLikely4KMovie(title, rawNote, trust4K) {
				continue
			}

			u := strings.TrimSpace(it.URL)
			infoHash := ""
			if k == "magnet" {
				cleaned, hash, ok := sanitizeMagnetURL(u, title)
				if !ok {
					continue
				}
				u = cleaned
				infoHash = hash
			} else if k == "115" {
				if !cloud115.IsShareLink(u) {
					continue
				}
			}

			srcLabel, srcGroup := formatPanSouSource(it.Source, k)
			if srcGroup != "pan115" && srcGroup != "cn_magnet" {
				continue
			}

			sizeBytes := parseSizeFromText(rawNote)
			poster := ""
			if len(it.Images) > 0 && strings.HasPrefix(it.Images[0], "http") {
				poster = it.Images[0]
			}
			item := Recent4KItem{
				Kind:        k,
				Source:      srcLabel,
				SourceGroup: srcGroup,
				Title:       title,
				URL:         u,
				Password:    strings.TrimSpace(it.Password),
				InfoHash:    infoHash,
				SizeBytes:   sizeBytes,
				PublishTime: ts.Format("2006-01-02"),
				PublishUnix: ts.Unix(),
				Quality:     "4K",
				PosterURL:   poster,
			}
			if sizeBytes > 0 {
				item.SizeText = source.FormatSizeMB(sizeBytes)
			}
			enrichRecent4KScore(&item)
			out = append(out, item)
		}
	}
	return out, nil
}

// fanoutPanSouByTitles 用豆瓣最新电影片名定向反查本地 PanSou，补齐通用 4K 关键词因单频道 20 条上限遗漏的新片资源。
func fanoutPanSouByTitles(ctx context.Context, hc *http.Client, psURL string, titles []string, cutoffUnix, maxFutureUnix int64) []Recent4KItem {
	jobCh := make(chan string, len(titles))
	for _, t := range titles {
		q := strings.TrimSpace(t)
		if idx := strings.IndexAny(q, "：:"); idx >= 6 {
			q = strings.TrimSpace(q[:idx])
		}
		if q != "" {
			jobCh <- q
		}
	}
	close(jobCh)

	var (
		mu  sync.Mutex
		out []Recent4KItem
		wg  sync.WaitGroup
	)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for q := range jobCh {
				if ctx.Err() != nil {
					return
				}
				qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				items, err := fetchPanSouRecent4K(qCtx, hc, psURL, q, cutoffUnix, maxFutureUnix)
				cancel()
				if err != nil || len(items) == 0 {
					continue
				}
				mu.Lock()
				out = append(out, items...)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

// newHTTP1IPv4Client 创建强制 IPv4 + HTTP/1.1 的客户端，规避 Cloudflare HTTP/2 在部分线路下卡死的问题。
func newHTTP1IPv4Client(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", addr)
		},
		ForceAttemptHTTP2:   false,
		TLSNextProto:        make(map[string]func(string, *tls.Conn) http.RoundTripper),
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

func fetchTPBRecent4K(ctx context.Context, hc *http.Client, baseURL string, cutoffUnix, maxFutureUnix int64) ([]Recent4KItem, string) {
	type tpbEntry struct {
		ID       flexInt64 `json:"id"`
		Name     string    `json:"name"`
		InfoHash string    `json:"info_hash"`
		Seeders  flexInt64 `json:"seeders"`
		Size     flexInt64 `json:"size"`
		Status   string    `json:"status"`
		Added    flexInt64 `json:"added"`
		IMDB     string    `json:"imdb"`
	}

	fetchOne := func(eCtx context.Context, ep string) ([]Recent4KItem, error) {
		req, err := http.NewRequestWithContext(eCtx, http.MethodGet, ep, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", config.DefaultUserAgent)
		req.Header.Set("Accept", "application/json, */*")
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
		var raw []tpbEntry
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, err
		}
		var local []Recent4KItem
		for _, it := range raw {
			if it.ID == 0 || len(strings.TrimSpace(it.InfoHash)) < 32 {
				continue
			}
			added := int64(it.Added)
			if added < cutoffUnix || added > maxFutureUnix {
				continue
			}
			title := strings.TrimSpace(it.Name)
			if !isLikely4KMovie(title, title, true) {
				continue
			}
			hash := strings.ToLower(strings.TrimSpace(it.InfoHash))
			mag := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(title))
			var tags []string
			if it.Status == "vip" || it.Status == "trusted" {
				tags = append(tags, "VIP认证")
			}
			sz := int64(it.Size)
			item := Recent4KItem{
				Kind:        "magnet",
				Source:      "海盗湾 TPB",
				SourceGroup: "tpb",
				Title:       title,
				URL:         mag,
				InfoHash:    hash,
				SizeBytes:   sz,
				SizeText:    source.FormatSizeMB(sz),
				Seeders:     int(it.Seeders),
				Quality:     "4K",
				Tags:        tags,
				PublishTime: time.Unix(added, 0).Format("2006-01-02"),
				PublishUnix: added,
				IMDBID:      strings.TrimSpace(it.IMDB),
			}
			enrichRecent4KScore(&item)
			local = append(local, item)
		}
		return local, nil
	}

	// 主接口 q.php?q=2160p&cat=211（容器实测 ~6s 返回 31KB 完整 4K 电影列表）+ 辅助接口 48h 榜；
	// 主接口先返回后最多再给辅助接口 3 秒宽限，避免被慢接口拖死总耗时。
	primaryEP := baseURL + "/q.php?q=2160p&cat=211"
	secondaryEP := baseURL + "/precompiled/data_top100_48h_211.json"

	type resPack struct {
		items []Recent4KItem
		err   error
	}
	pCh := make(chan resPack, 1)
	sCh := make(chan resPack, 1)

	sCtx, sCancel := context.WithTimeout(ctx, 18*time.Second)
	defer sCancel()

	go func() {
		pCtx, pCancel := context.WithTimeout(ctx, 17*time.Second)
		defer pCancel()
		items, err := fetchOne(pCtx, primaryEP)
		pCh <- resPack{items: items, err: err}
	}()
	go func() {
		items, err := fetchOne(sCtx, secondaryEP)
		sCh <- resPack{items: items, err: err}
	}()

	var out []Recent4KItem
	okCount := 0
	var lastErr error

	select {
	case pr := <-pCh:
		if pr.err == nil {
			okCount++
			out = append(out, pr.items...)
			select {
			case sr := <-sCh:
				if sr.err == nil {
					okCount++
					out = append(out, sr.items...)
				}
			case <-time.After(3 * time.Second):
				sCancel()
			case <-ctx.Done():
				sCancel()
			}
		} else {
			lastErr = pr.err
			select {
			case sr := <-sCh:
				if sr.err == nil {
					okCount++
					out = append(out, sr.items...)
				} else {
					lastErr = sr.err
				}
			case <-ctx.Done():
			}
		}
	case sr := <-sCh:
		if sr.err == nil {
			okCount++
			out = append(out, sr.items...)
		} else {
			lastErr = sr.err
		}
		select {
		case pr := <-pCh:
			if pr.err == nil {
				okCount++
				out = append(out, pr.items...)
			} else if okCount == 0 {
				lastErr = pr.err
			}
		case <-ctx.Done():
		}
	case <-ctx.Done():
		lastErr = ctx.Err()
	}

	if okCount == 0 && lastErr != nil {
		return nil, "海盗湾 TPB 拉取失败: " + lastErr.Error()
	}
	return out, ""
}

// sanitizeMagnetURL 校验并清理 PanSou 中偶发带尾巴（如 "...1080P" / "...Channel"）或被截断的磁力链。
func sanitizeMagnetURL(rawURL, title string) (string, string, bool) {
	u := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(strings.ToLower(u), "magnet:?") {
		return "", "", false
	}
	if m := reMagnetBTIH.FindStringSubmatch(u); len(m) == 2 {
		return u, strings.ToLower(m[1]), true
	}
	if m := reMagnetLoose.FindStringSubmatch(u); len(m) == 3 {
		hash := strings.ToLower(m[1])
		tail := strings.ToLower(m[2])
		// 如果 TG 帖子解析把 "1080P" 粘在磁力哈希尾部，说明该条磁力实际是 1080P 版本而非 4K，跳过
		if strings.HasPrefix(tail, "1080") || strings.HasPrefix(tail, "720") {
			return "", "", false
		}
		clean := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", hash, url.QueryEscape(title))
		return clean, hash, true
	}
	return "", "", false
}

// cleanResourceHeadline 截断 Telegram 帖子中冗长的剧情简介，保留首行精简标题。
func cleanResourceHeadline(note string) string {
	s := strings.TrimSpace(note)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "\r\n"); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	// TG 影视帖子常用全角空格 \u3000\u3000 开启长简介
	if idx := strings.Index(s, "\u3000\u3000"); idx >= 4 {
		s = strings.TrimSpace(s[:idx])
	}
	// 去除混入标题尾部的裸磁力链接片段
	if idx := strings.Index(strings.ToLower(s), "magnet:?"); idx > 6 {
		s = strings.TrimSpace(s[:idx])
	}
	runes := []rune(s)
	if len(runes) > 150 {
		s = string(runes[:150]) + "…"
	}
	return s
}

func isBlockedAdultSource(srcLow string) bool {
	for _, blocked := range []string{
		"plugin:u3c3", "plugin:sehuatang", "plugin:javbus", "plugin:javdb",
		"plugin:sukebei", "plugin:18av", "plugin:pornhub", "plugin:missav", "plugin:avsox",
	} {
		if srcLow == blocked {
			return true
		}
	}
	for _, kw := range []string{"u3c3", "jav", "porn", "nsfw", "sehua", "adult", "18av", "missav"} {
		if strings.Contains(srcLow, kw) {
			return true
		}
	}
	return false
}

func isLikely4KMovie(title, fullNote string, trust4KCategory bool) bool {
	if title == "" {
		return false
	}
	if reCAMJunk.MatchString(title) {
		return false
	}
	if reAdultJunk.MatchString(title) || (fullNote != "" && reAdultJunk.MatchString(fullNote[:minInt(len(fullNote), 240)])) {
		return false
	}
	if reTVOrNonMovie.MatchString(title) {
		return false
	}
	if trust4KCategory {
		return true
	}
	if re4KSignal.MatchString(title) {
		return true
	}
	// 若首行标题只有片名年份（例如 tg:dianying4k），检查完整 note 是否明确标注 2160P/4K
	if fullNote != "" && fullNote != title && re4KSignal.MatchString(fullNote) && !reTVOrNonMovie.MatchString(fullNote[:minInt(len(fullNote), 180)]) {
		return true
	}
	return false
}

func parseFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "0001-") {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
		time.RFC1123Z,
		time.RFC1123,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func enrichRecent4KScore(it *Recent4KItem) {
	low := strings.ToLower(it.Title)
	pts := 35 // 默认都是 4K
	tags := append([]string{}, it.Tags...)

	if it.Kind == "115" {
		pts += 50
		tags = append(tags, "115 0秒秒存")
	}
	if strings.Contains(low, "dolby vision") || strings.Contains(low, ".dv.") || strings.Contains(low, " dv ") || strings.Contains(low, "杜比视界") {
		tags = append(tags, "杜比视界")
		pts += 8
	} else if strings.Contains(low, "hdr") {
		tags = append(tags, "HDR")
		pts += 5
	}
	if strings.Contains(low, "remux") {
		tags = append(tags, "REMUX")
		pts += 8
	} else if strings.Contains(low, "原盘") || strings.Contains(low, "iso") || strings.Contains(low, "bdmv") {
		tags = append(tags, "蓝光原盘")
		pts += 4
	}
	if strings.Contains(low, "atmos") || strings.Contains(low, "杜比全景声") || strings.Contains(low, "truehd") {
		tags = append(tags, "全景声")
		pts += 3
	}
	if strings.Contains(low, "中字") || strings.Contains(low, "国语") || strings.Contains(low, "双语") ||
		strings.Contains(low, "简繁") || strings.Contains(low, "chs") || strings.Contains(low, "mandarin") {
		tags = append(tags, "含中文/国语")
		pts += 16
	}
	if it.Kind != "115" {
		switch {
		case it.Seeders >= 100:
			pts += 22
		case it.Seeders >= 20:
			pts += 14
		case it.Seeders >= 5:
			pts += 7
		}
		for _, tg := range it.Tags {
			if tg == "VIP认证" {
				pts += 10
				break
			}
		}
	}
	if it.SizeBytes > 0 {
		switch {
		case it.SizeBytes < 800<<20:
			pts -= 25
		case it.SizeBytes >= 4<<30 && it.SizeBytes <= 45<<30:
			pts += 8
		}
	}
	it.Tags = dedupStrings(tags)
	it.Score = pts
}

func dedupAndBalanceRecent4K(raw []Recent4KItem) []Recent4KItem {
	byKey := make(map[string]Recent4KItem, len(raw))
	for idx, it := range raw {
		key := ""
		switch {
		case it.Kind == "115":
			if code, _, ok := cloud115.ParseShareURL(it.URL, it.Password); ok {
				key = "115:" + strings.ToLower(code)
			} else {
				key = "115u:" + strings.ToLower(it.URL)
			}
		case it.InfoHash != "":
			// 保留来源分组前缀，确保中文磁力与海盗湾各自可见，同时同组内去重
			key = it.SourceGroup + ":btih:" + strings.ToLower(it.InfoHash)
		default:
			key = fmt.Sprintf("%s:raw:%d:%s", it.SourceGroup, idx, strings.ToLower(it.URL))
		}
		if prev, exists := byKey[key]; exists {
			if it.PublishUnix > prev.PublishUnix || (it.PublishUnix == prev.PublishUnix && it.Score > prev.Score) {
				byKey[key] = it
			}
			continue
		}
		byKey[key] = it
	}

	grouped := map[string][]Recent4KItem{
		"pan115":    nil,
		"cn_magnet": nil,
		"tpb":       nil,
	}
	for _, it := range byKey {
		movieTitle, year := extractMovieTitleAndYear(it.Title)
		it.MovieTitle = movieTitle
		it.Year = year
		grouped[it.SourceGroup] = append(grouped[it.SourceGroup], it)
	}

	var out []Recent4KItem
	curYear := time.Now().Year()
	for _, grp := range []string{"pan115", "cn_magnet", "tpb"} {
		list := grouped[grp]
		sort.SliceStable(list, func(i, j int) bool {
			yi, _ := strconv.Atoi(list[i].Year)
			yj, _ := strconv.Atoi(list[j].Year)
			ri := yi == 0 || yi >= curYear-1
			rj := yj == 0 || yj >= curYear-1
			if ri != rj {
				return ri
			}
			if list[i].PublishUnix != list[j].PublishUnix {
				return list[i].PublishUnix > list[j].PublishUnix
			}
			if list[i].Score != list[j].Score {
				return list[i].Score > list[j].Score
			}
			return list[i].Seeders > list[j].Seeders
		})
		if len(list) > recent4KMaxPerSource {
			list = list[:recent4KMaxPerSource]
		}
		out = append(out, list...)
	}
	return out
}

// extractMovieTitleAndYear 从资源发布标题中提取干净的片名与发行年份，供豆瓣检索使用。
func extractMovieTitleAndYear(rawTitle string) (string, string) {
	s := strings.TrimSpace(rawTitle)
	if s == "" {
		return "", ""
	}
	s = reLeadingDecor.ReplaceAllString(s, "")
	year := ""
	// 剥离类似 "2026 4K｜后会友期" 的前置年份栏目头，避免年份位于索引 0 导致后续切出纯 "2026"
	if m := reLeadingYearPrefix.FindStringSubmatchIndex(s); len(m) == 4 {
		year = s[m[2]:m[3]]
		s = strings.TrimSpace(s[m[1]:])
		s = reLeadingDecor.ReplaceAllString(s, "")
	}
	// 去除前导发布组标签（如 [电影天堂] / 【4K】），但保留片名本身
	for i := 0; i < 3; i++ {
		next := reBracketTag.ReplaceAllString(s, "")
		if next == s || strings.TrimSpace(next) == "" {
			break
		}
		// 若方括号内看起来就是片名（无 4K/2160p/制作组/下载等词且剩余以年份/技术词开头），停止剥离
		bracketed := strings.TrimSpace(strings.TrimSuffix(s, next))
		inner := strings.Trim(bracketed, "[]【】 ")
		if inner != "" && !re4KSignal.MatchString(inner) && !strings.Contains(inner, "制作") && !strings.Contains(inner, "字幕") && !strings.Contains(inner, "资源") {
			if reReleaseYear.FindStringIndex(next) != nil && reReleaseYear.FindStringIndex(next)[0] <= 2 {
				s = inner + " " + next
				break
			}
		}
		s = strings.TrimSpace(next)
	}

	yearPos := -1
	if loc := reReleaseYear.FindStringSubmatchIndex(s); len(loc) == 4 {
		y := s[loc[2]:loc[3]]
		if y != "2160" {
			year = y
			yearPos = loc[2]
		}
	}

	head := s
	if yearPos > 2 {
		head = s[:yearPos]
	}
	if loc := reTechCutoff.FindStringIndex(head); loc != nil && loc[0] > 1 {
		head = head[:loc[0]]
	}

	// 清理分隔符与残留括号
	head = strings.NewReplacer(
		".", " ",
		"_", " ",
		"·", " ",
		"|", " ",
		"/", " ",
		"(", " ",
		")", " ",
		"（", " ",
		"）", " ",
		"[", " ",
		"]", " ",
		"【", " ",
		"】", " ",
	).Replace(head)
	head = strings.Join(strings.Fields(head), " ")
	head = strings.Trim(head, "-—:：,， ")

	if head == "" {
		head = strings.TrimSpace(rawTitle)
		if len([]rune(head)) > 36 {
			head = string([]rune(head)[:36])
		}
	}

	// 若片名同时含中文与后缀外文（例如 "以他人之名 En nombre de otro" 或 "沙丘2 Dune Part Two"），
	// 优先提取中文主片名作为首查词，能极大提高豆瓣命中率。
	if hasHan(head) {
		if m := reCJKRun.FindString(head); strings.TrimSpace(m) != "" {
			cn := strings.Trim(strings.TrimSpace(m), "-—:： ")
			if len([]rune(cn)) >= 2 {
				return cn, year
			}
		}
	}
	return head, year
}

func fetchDoubanChartIndex(ctx context.Context, hc *http.Client, doubanBase string, now time.Time) (map[string]doubanInfo, []string) {
	tags := []string{"最新", "热门"}
	out := make(map[string]doubanInfo)
	var latestTitles []string
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, tag := range tags {
		tag := tag
		wg.Add(1)
		go func() {
			defer wg.Done()
			endpoint := fmt.Sprintf("%s/j/search_subjects?type=movie&tag=%s&sort=time&page_limit=50&page_start=0", doubanBase, url.QueryEscape(tag))
			if tag == "热门" {
				endpoint = fmt.Sprintf("%s/j/search_subjects?type=movie&tag=%s&sort=recommend&page_limit=50&page_start=0", doubanBase, url.QueryEscape(tag))
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", config.DefaultUserAgent)
			req.Header.Set("Referer", doubanBase+"/")
			resp, err := hc.Do(req)
			if err != nil {
				return
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				return
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				return
			}
			var parsed struct {
				Subjects []struct {
					ID    string `json:"id"`
					Title string `json:"title"`
					Rate  string `json:"rate"`
					URL   string `json:"url"`
					Cover string `json:"cover"`
				} `json:"subjects"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				return
			}
			mu.Lock()
			for _, sub := range parsed.Subjects {
				title := strings.TrimSpace(sub.Title)
				norm := normalizeForLocalMatch(title)
				if norm == "" {
					continue
				}
				if tag == "最新" {
					latestTitles = append(latestTitles, title)
				}
				rate, _ := strconv.ParseFloat(strings.TrimSpace(sub.Rate), 64)
				info := doubanInfo{
					ID:        strings.TrimSpace(sub.ID),
					Title:     title,
					Rating:    rate,
					URL:       strings.TrimSpace(sub.URL),
					PosterURL: strings.TrimSpace(sub.Cover),
					FetchedAt: now,
				}
				if info.URL == "" && info.ID != "" {
					info.URL = "https://movie.douban.com/subject/" + info.ID + "/"
				}
				out[norm] = info
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out, latestTitles
}

type doubanLookupJob struct {
	key      string
	title    string
	altTitle string
	year     string
}

func enrichRecent4KWithDouban(
	ctx context.Context,
	hc *http.Client,
	items []Recent4KItem,
	chartIndex map[string]doubanInfo,
	cache *doubanRatingCache,
	doubanWebBase, doubanBase, doubanMobileBase string,
	now time.Time,
) ([]Recent4KItem, []doubanLookupJob) {
	resolved := make(map[string]doubanInfo)
	byGroupJobs := map[string][]doubanLookupJob{
		"pan115":    nil,
		"cn_magnet": nil,
		"tpb":       nil,
	}
	queued := make(map[string]bool)

	for _, it := range items {
		norm := normalizeForLocalMatch(it.MovieTitle)
		if norm == "" {
			continue
		}
		cacheKey := norm + "|" + it.Year
		if _, ok := resolved[cacheKey]; ok {
			continue
		}
		// 1. 优先命中豆瓣最新/热门榜（0ms）
		if chartIndex != nil {
			if ci, ok := chartIndex[norm]; ok {
				resolved[cacheKey] = ci
				if cache != nil {
					cache.set(cacheKey, ci)
				}
				continue
			}
		}
		// 2. 命中持久化缓存
		if ci, ok := cache.get(cacheKey, now); ok {
			resolved[cacheKey] = ci
			continue
		}
		if queued[cacheKey] {
			continue
		}
		queued[cacheKey] = true
		alt := ""
		if hasHan(it.Title) {
			if m := reLatinWord.FindString(it.Title); strings.TrimSpace(m) != "" {
				cand := strings.TrimSpace(reTechCutoff.Split(m, 2)[0])
				if len(cand) >= 3 && !re4KSignal.MatchString(cand) {
					alt = cand
				}
			}
		}
		byGroupJobs[it.SourceGroup] = append(byGroupJobs[it.SourceGroup], doubanLookupJob{
			key:      cacheKey,
			title:    it.MovieTitle,
			altTitle: alt,
			year:     it.Year,
		})
	}

	// 按 cn_magnet / tpb / pan115 三源轮询交错排期，且同源内优先查近两年新片
	curYear := now.Year()
	for _, g := range []string{"cn_magnet", "tpb", "pan115"} {
		list := byGroupJobs[g]
		sort.SliceStable(list, func(i, j int) bool {
			yi, _ := strconv.Atoi(list[i].year)
			yj, _ := strconv.Atoi(list[j].year)
			ri := yi >= curYear-1
			rj := yj >= curYear-1
			if ri != rj {
				return ri
			}
			return yi > yj
		})
		byGroupJobs[g] = list
	}

	var allJobs []doubanLookupJob
	groups := []string{"cn_magnet", "tpb", "pan115"}
	for idx := 0; len(allJobs) < recent4KMaxDoubanLookups; idx++ {
		added := false
		for _, g := range groups {
			if idx < len(byGroupJobs[g]) {
				allJobs = append(allJobs, byGroupJobs[g][idx])
				added = true
				if len(allJobs) >= recent4KMaxDoubanLookups {
					break
				}
			}
		}
		if !added {
			break
		}
	}

	// 豆瓣网页影视搜索 (cat=1002) 单次耗时 ~200ms 且抗限流极强：2 并发同步查前 48 部约 5 秒完成
	syncLimit := 48
	if len(allJobs) < syncLimit {
		syncLimit = len(allJobs)
	}
	syncJobs := allJobs[:syncLimit]
	remainingJobs := allJobs[syncLimit:]

	if len(syncJobs) > 0 {
		jobCh := make(chan doubanLookupJob, len(syncJobs))
		for _, j := range syncJobs {
			jobCh <- j
		}
		close(jobCh)

		var mu sync.Mutex
		workers := 2
		if len(syncJobs) < workers {
			workers = len(syncJobs)
		}
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobCh {
					if ctx.Err() != nil {
						return
					}
					lCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
					info, cacheable := lookupDoubanMovie(lCtx, hc, doubanWebBase, doubanBase, doubanMobileBase, j.title, j.altTitle, j.year, now)
					cancel()

					mu.Lock()
					resolved[j.key] = info
					mu.Unlock()
					if cache != nil && cacheable {
						cache.set(j.key, info)
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(110 * time.Millisecond):
					}
				}
			}()
		}
		wg.Wait()
	}

	// 交叉回填：若英文片名（如 TPB 的 Digger）与同批次已查出的豆瓣条目 OriginalTitle 匹配，直接复用评分
	origIndex := make(map[string]doubanInfo)
	for _, info := range resolved {
		if info.ID != "" && info.OriginalTitle != "" {
			if nk := normalizeForLocalMatch(info.OriginalTitle); nk != "" {
				origIndex[nk] = info
			}
		}
	}

	out := make([]Recent4KItem, 0, len(items))
	for _, it := range items {
		norm := normalizeForLocalMatch(it.MovieTitle)
		cacheKey := norm + "|" + it.Year
		info, ok := resolved[cacheKey]
		if (!ok || info.ID == "") && norm != "" {
			if oi, hit := origIndex[norm]; hit {
				info = oi
				ok = true
			}
		}
		if ok {
			// 若豆瓣明确识别为剧集或情色/成人片，从 4K 电影发现榜中剔除
			if info.IsTV {
				continue
			}
			isErotic := false
			for _, g := range info.Genres {
				if g == "情色" || g == "成人" {
					isErotic = true
					break
				}
			}
			if isErotic {
				continue
			}
			if info.ID != "" {
				it.DoubanID = info.ID
				it.DoubanRating = info.Rating
				it.DoubanVotes = info.Votes
				it.DoubanURL = info.URL
				it.DoubanGenres = info.Genres
				if info.Title != "" {
					if it.OriginalTitle == "" && it.MovieTitle != "" && !strings.EqualFold(it.MovieTitle, info.Title) {
						it.OriginalTitle = it.MovieTitle
					}
					it.MovieTitle = info.Title
				}
				if info.OriginalTitle != "" {
					it.OriginalTitle = info.OriginalTitle
				}
				if it.Year == "" && info.Year != "" {
					it.Year = info.Year
				}
				// 优先保留 PanSou 自带海报（如 Telegram 封面），仅当原封面为空时使用豆瓣海报（前端会自动走代理）
				if it.PosterURL == "" && info.PosterURL != "" {
					it.PosterURL = info.PosterURL
				}
			}
		}
		out = append(out, it)
	}
	return out, remainingJobs
}

func warmRemainingDoubanCache(hc *http.Client, jobs []doubanLookupJob, cache *doubanRatingCache, doubanWebBase, doubanBase, doubanMobileBase string) {
	if cache == nil || len(jobs) == 0 {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, j := range jobs {
		if bgCtx.Err() != nil {
			break
		}
		now := time.Now()
		if _, hit := cache.get(j.key, now); hit {
			continue
		}
		lCtx, lCancel := context.WithTimeout(bgCtx, 7*time.Second)
		info, cacheable := lookupDoubanMovie(lCtx, hc, doubanWebBase, doubanBase, doubanMobileBase, j.title, j.altTitle, j.year, now)
		lCancel()
		if cacheable {
			cache.set(j.key, info)
		}
		select {
		case <-bgCtx.Done():
			break
		case <-time.After(400 * time.Millisecond):
		}
	}
	cache.save()
}

func lookupDoubanMovie(ctx context.Context, hc *http.Client, doubanWebBase, doubanBase, doubanMobileBase, title, altTitle, year string, now time.Time) (doubanInfo, bool) {
	// 1. 首选豆瓣影视网页搜索 (www.douban.com/search?cat=1002)：单次请求即返回 ID/中文名/原名/年份/评分/评价数/海报，抗限流最强
	if info, ok := searchDoubanWebMovie(ctx, hc, doubanWebBase, title, year, now); ok && (info.ID != "" || info.IsTV) {
		return info, true
	}
	if altTitle != "" && !strings.EqualFold(altTitle, title) {
		if info, ok := searchDoubanWebMovie(ctx, hc, doubanWebBase, altTitle, year, now); ok && (info.ID != "" || info.IsTV) {
			return info, true
		}
	}

	// 2. 二级回退：豆瓣移动版聚合搜索 API
	if info, ok := searchDoubanRexxarWeixin(ctx, hc, doubanMobileBase, title, year, now); ok && (info.ID != "" || info.IsTV) {
		return info, true
	}
	if altTitle != "" && !strings.EqualFold(altTitle, title) {
		if info, ok := searchDoubanRexxarWeixin(ctx, hc, doubanMobileBase, altTitle, year, now); ok && (info.ID != "" || info.IsTV) {
			return info, true
		}
	}

	// 3. 三级回退：PC 端 subject_suggest + rexxar 详情接口
	cand, ok := searchDoubanSuggestBest(ctx, hc, doubanBase, title, year)
	if cand == nil && altTitle != "" && !strings.EqualFold(altTitle, title) {
		cand, ok = searchDoubanSuggestBest(ctx, hc, doubanBase, altTitle, year)
	}
	if cand == nil {
		return doubanInfo{FetchedAt: now}, ok
	}
	if cand.Type == "tv" || cand.Episode != "" {
		return doubanInfo{IsTV: true, FetchedAt: now}, true
	}

	info := doubanInfo{
		ID:            cand.ID,
		Title:         strings.TrimSpace(cand.Title),
		OriginalTitle: cleanSubTitle(cand.SubTitle),
		Year:          strings.TrimSpace(cand.Year),
		PosterURL:     strings.TrimSpace(cand.Img),
		URL:           fmt.Sprintf("https://movie.douban.com/subject/%s/", cand.ID),
		FetchedAt:     now,
	}
	if cand.ID != "" {
		if detail := fetchDoubanRexxarDetail(ctx, hc, doubanMobileBase, cand.ID); detail != nil {
			if detail.Rating.Value > 0 {
				info.Rating = detail.Rating.Value
				info.Votes = detail.Rating.Count
			}
			if detail.Title != "" {
				info.Title = detail.Title
			}
			if detail.OriginalTitle != "" {
				info.OriginalTitle = detail.OriginalTitle
			}
			if detail.Year != "" {
				info.Year = detail.Year
			}
			if len(detail.Genres) > 0 {
				info.Genres = detail.Genres
			}
			if detail.Pic.Normal != "" {
				info.PosterURL = detail.Pic.Normal
			}
		}
	}
	return info, true
}

func randomDoubanBID() string {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	buf := make([]byte, 11)
	_, _ = rand.Read(buf)
	for i := range buf {
		buf[i] = letters[int(buf[i])%len(letters)]
	}
	return string(buf)
}

func searchDoubanWebMovie(ctx context.Context, hc *http.Client, webBase, query, wantYear string, now time.Time) (doubanInfo, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return doubanInfo{FetchedAt: now}, true
	}
	endpoint := fmt.Sprintf("%s/search?cat=1002&q=%s", webBase, url.QueryEscape(q))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return doubanInfo{}, false
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	req.Header.Set("Cookie", "bid="+randomDoubanBID())
	resp, err := hc.Do(req)
	if err != nil {
		return doubanInfo{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return doubanInfo{}, false
	}
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return doubanInfo{}, false
	}
	page := string(rawBytes)
	// 若被反爬拦截返回验证页，不当作合法空结果缓存
	if strings.Contains(page, "sec.douban.com") || strings.Contains(page, "检测到有异常请求") {
		return doubanInfo{}, false
	}

	blocks := strings.Split(page, `<div class="result">`)
	if len(blocks) <= 1 {
		return doubanInfo{FetchedAt: now}, true
	}

	wantY, _ := strconv.Atoi(wantYear)
	normQ := normalizeForLocalMatch(q)
	var bestMovie *doubanInfo
	var fallbackMovie *doubanInfo
	var exactTV bool

	for _, blk := range blocks[1:] {
		if len(blk) > 3500 {
			blk = blk[:3500]
		}
		mSID := reDoubanResultSID.FindStringSubmatch(blk)
		if len(mSID) != 2 {
			continue
		}
		sid := mSID[1]
		title := ""
		if mt := reDoubanResultTitle.FindStringSubmatch(blk); len(mt) == 2 {
			title = strings.TrimSpace(html.UnescapeString(mt[1]))
		}
		if title == "" {
			continue
		}
		kindTag := ""
		if mk := reDoubanResultType.FindStringSubmatch(blk); len(mk) == 2 {
			kindTag = strings.TrimSpace(mk[1])
		}

		origTitle := ""
		itemYear := ""
		if mc := reDoubanResultCast.FindStringSubmatch(blk); len(mc) == 2 {
			castText := strings.TrimSpace(html.UnescapeString(mc[1]))
			parts := strings.Split(castText, "/")
			if len(parts) > 0 {
				first := strings.TrimSpace(parts[0])
				if strings.HasPrefix(first, "原名:") || strings.HasPrefix(first, "原名：") {
					origTitle = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(first, "原名:"), "原名："))
				}
			}
			for i := len(parts) - 1; i >= 0; i-- {
				p := strings.TrimSpace(parts[i])
				if len(p) == 4 && (strings.HasPrefix(p, "19") || strings.HasPrefix(p, "20")) {
					if _, err := strconv.Atoi(p); err == nil {
						itemYear = p
						break
					}
				}
			}
		}

		isTV := strings.Contains(kindTag, "电视") || strings.Contains(kindTag, "剧")
		if isTV {
			if (normalizeForLocalMatch(title) == normQ || normalizeForLocalMatch(origTitle) == normQ) && (wantYear == "" || itemYear == wantYear) {
				exactTV = true
			}
			continue
		}
		if kindTag != "" && !strings.Contains(kindTag, "电影") {
			continue
		}

		var rating float64
		if mr := reDoubanResultRating.FindStringSubmatch(blk); len(mr) == 2 {
			rating, _ = strconv.ParseFloat(mr[1], 64)
		}
		var votes int
		if mv := reDoubanResultVotes.FindStringSubmatch(blk); len(mv) == 2 {
			votes, _ = strconv.Atoi(mv[1])
		}
		poster := ""
		if mp := reDoubanResultImg.FindStringSubmatch(blk); len(mp) == 2 {
			poster = strings.TrimSpace(mp[1])
		}

		cand := doubanInfo{
			ID:            sid,
			Title:         title,
			OriginalTitle: origTitle,
			Year:          itemYear,
			Rating:        rating,
			Votes:         votes,
			URL:           fmt.Sprintf("https://movie.douban.com/subject/%s/", sid),
			PosterURL:     poster,
			FetchedAt:     now,
		}

		if wantY > 0 {
			hy, _ := strconv.Atoi(itemYear)
			if hy == wantY {
				bestMovie = &cand
				break
			}
			if hy > 0 && absInt(hy-wantY) <= 1 && bestMovie == nil {
				c := cand
				bestMovie = &c
			}
			if fallbackMovie == nil && (normalizeForLocalMatch(title) == normQ || normalizeForLocalMatch(origTitle) == normQ) {
				c := cand
				fallbackMovie = &c
			}
		} else if bestMovie == nil {
			c := cand
			bestMovie = &c
			break
		}
	}

	if bestMovie != nil {
		return *bestMovie, true
	}
	if fallbackMovie != nil {
		return *fallbackMovie, true
	}
	if exactTV {
		return doubanInfo{IsTV: true, FetchedAt: now}, true
	}
	return doubanInfo{FetchedAt: now}, true
}

func searchDoubanRexxarWeixin(ctx context.Context, hc *http.Client, mobileBase, query, wantYear string, now time.Time) (doubanInfo, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return doubanInfo{FetchedAt: now}, true
	}
	endpoint := fmt.Sprintf("%s/rexxar/api/v2/search/weixin?q=%s&start=0&count=8", mobileBase, url.QueryEscape(q))
	var body []byte
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return doubanInfo{}, false
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148")
		req.Header.Set("Referer", "https://m.douban.com/search/")
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		resp, err := hc.Do(req)
		if err != nil {
			if attempt == 0 {
				select {
				case <-ctx.Done():
					return doubanInfo{}, false
				case <-time.After(200 * time.Millisecond):
				}
				continue
			}
			return doubanInfo{}, false
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return doubanInfo{}, false
		}
		b, rErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if rErr != nil {
			return doubanInfo{}, false
		}
		body = b
		break
	}

	var parsed struct {
		Items []struct {
			Layout     string          `json:"layout"`
			TargetType string          `json:"target_type"`
			TypeName   string          `json:"type_name"`
			Target     json.RawMessage `json:"target"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return doubanInfo{}, false
	}

	type subjTarget struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Year         string `json:"year"`
		CardSubtitle string `json:"card_subtitle"`
		CoverURL     string `json:"cover_url"`
		Rating       struct {
			Value float64 `json:"value"`
			Count int     `json:"count"`
		} `json:"rating"`
	}

	wantY, _ := strconv.Atoi(wantYear)
	normQ := normalizeForLocalMatch(q)
	var bestMovie *subjTarget
	var fallbackMovie *subjTarget
	var exactTV bool

	for _, it := range parsed.Items {
		if it.Layout != "subject" {
			continue
		}
		var t subjTarget
		if err := json.Unmarshal(it.Target, &t); err != nil || t.ID == "" {
			continue
		}
		isTV := it.TargetType == "tv" || strings.Contains(it.TypeName, "电视") || strings.Contains(it.TypeName, "剧")
		if isTV {
			if normalizeForLocalMatch(t.Title) == normQ && (wantYear == "" || t.Year == wantYear) {
				exactTV = true
			}
			continue
		}
		if it.TargetType != "movie" {
			continue
		}
		tc := t
		if wantY > 0 {
			hy, _ := strconv.Atoi(tc.Year)
			if hy == wantY {
				bestMovie = &tc
				break
			}
			if hy > 0 && absInt(hy-wantY) <= 1 && bestMovie == nil {
				bestMovie = &tc
			}
			if fallbackMovie == nil && normalizeForLocalMatch(tc.Title) == normQ {
				fallbackMovie = &tc
			}
		} else if bestMovie == nil {
			bestMovie = &tc
			break
		}
	}

	chosen := bestMovie
	if chosen == nil {
		chosen = fallbackMovie
	}
	if chosen == nil {
		if exactTV {
			return doubanInfo{IsTV: true, FetchedAt: now}, true
		}
		return doubanInfo{FetchedAt: now}, true
	}

	var genres []string
	if parts := strings.Split(chosen.CardSubtitle, "/"); len(parts) >= 2 {
		// card_subtitle 形如 "美国 / 喜剧 剧情 / 导演 / 主演" 或 "2022 / 中国大陆 / 剧情 家庭 / ..."
		genreIdx := 1
		if _, err := strconv.Atoi(strings.TrimSpace(parts[0])); err == nil && len(parts) >= 3 {
			genreIdx = 2
		}
		for _, g := range strings.Fields(parts[genreIdx]) {
			if len([]rune(g)) >= 1 && len([]rune(g)) <= 6 {
				genres = append(genres, g)
			}
		}
		if len(genres) > 3 {
			genres = genres[:3]
		}
	}

	poster := strings.TrimSpace(chosen.CoverURL)
	poster = strings.Replace(poster, "/h/120/", "/h/320/", 1)

	return doubanInfo{
		ID:            chosen.ID,
		Title:         strings.TrimSpace(chosen.Title),
		OriginalTitle: "",
		Year:          strings.TrimSpace(chosen.Year),
		Rating:        chosen.Rating.Value,
		Votes:         chosen.Rating.Count,
		URL:           fmt.Sprintf("https://movie.douban.com/subject/%s/", chosen.ID),
		Genres:        genres,
		PosterURL:     poster,
		FetchedAt:     now,
	}, true
}

type doubanSuggestHit struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	SubTitle string `json:"sub_title"`
	Year     string `json:"year"`
	Type     string `json:"type"`
	Episode  string `json:"episode"`
	Img      string `json:"img"`
}

func searchDoubanSuggestBest(ctx context.Context, hc *http.Client, doubanBase, query, wantYear string) (*doubanSuggestHit, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, true
	}
	endpoint := doubanBase + "/j/subject_suggest?q=" + url.QueryEscape(q)
	var body []byte
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, false
		}
		req.Header.Set("User-Agent", config.DefaultUserAgent)
		req.Header.Set("Referer", doubanBase+"/")
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		resp, err := hc.Do(req)
		if err != nil {
			if attempt == 0 {
				select {
				case <-ctx.Done():
					return nil, false
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}
			return nil, false
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			if attempt == 0 {
				select {
				case <-ctx.Done():
					return nil, false
				case <-time.After(300 * time.Millisecond):
				}
				continue
			}
			return nil, false
		}
		b, rErr := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
		_ = resp.Body.Close()
		if rErr != nil {
			return nil, false
		}
		body = b
		break
	}
	var hits []doubanSuggestHit
	if err := json.Unmarshal(body, &hits); err != nil {
		return nil, false
	}
	if len(hits) == 0 {
		return nil, true
	}

	wantY, _ := strconv.Atoi(wantYear)
	var bestMovie *doubanSuggestHit
	var exactTV *doubanSuggestHit
	normQ := normalizeForLocalMatch(q)

	for i := range hits {
		h := &hits[i]
		if h.Type == "tv" || h.Episode != "" {
			if exactTV == nil && (normalizeForLocalMatch(h.Title) == normQ || normalizeForLocalMatch(cleanSubTitle(h.SubTitle)) == normQ) {
				if wantYear == "" || h.Year == wantYear {
					exactTV = h
				}
			}
			continue
		}
		if h.Type != "movie" {
			continue
		}
		if wantY > 0 {
			hy, _ := strconv.Atoi(h.Year)
			if hy == wantY {
				return h, true
			}
			if hy > 0 && absInt(hy-wantY) <= 1 && bestMovie == nil {
				bestMovie = h
			}
			continue
		}
		if bestMovie == nil {
			bestMovie = h
		}
	}
	if bestMovie != nil {
		return bestMovie, true
	}
	// 当提供年份但豆瓣仅有无年份差异较大条目时，若片名精确一致仍接受
	for i := range hits {
		h := &hits[i]
		if h.Type == "movie" {
			if normalizeForLocalMatch(h.Title) == normQ || normalizeForLocalMatch(cleanSubTitle(h.SubTitle)) == normQ {
				return h, true
			}
		}
	}
	if exactTV != nil {
		return exactTV, true
	}
	return nil, true
}

type doubanRexxarDetail struct {
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title"`
	Year          string   `json:"year"`
	Genres        []string `json:"genres"`
	Rating        struct {
		Value float64 `json:"value"`
		Count int     `json:"count"`
	} `json:"rating"`
	Pic struct {
		Normal string `json:"normal"`
	} `json:"pic"`
}

func fetchDoubanRexxarDetail(ctx context.Context, hc *http.Client, mobileBase, id string) *doubanRexxarDetail {
	endpoint := fmt.Sprintf("%s/rexxar/api/v2/movie/%s", mobileBase, url.PathEscape(id))
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148")
		req.Header.Set("Referer", fmt.Sprintf("https://m.douban.com/movie/subject/%s/", id))
		req.Header.Set("Accept", "application/json, text/plain, */*")
		resp, err := hc.Do(req)
		if err != nil {
			if attempt == 0 {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			if attempt == 0 {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(300 * time.Millisecond):
				}
				continue
			}
			return nil
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if rErr != nil {
			return nil
		}
		var detail doubanRexxarDetail
		if err := json.Unmarshal(body, &detail); err != nil {
			return nil
		}
		return &detail
	}
	return nil
}

var (
	reNFOTitle         = regexp.MustCompile(`(?is)<title>\s*([^<]{1,120}?)\s*</title>`)
	reNFOOriginalTitle = regexp.MustCompile(`(?is)<originaltitle>\s*([^<]{1,120}?)\s*</originaltitle>`)
	reNFOIMDBID        = regexp.MustCompile(`(?is)<(?:imdbid|imdb_id|uniqueid[^>]*type=["']imdb["'][^>]*)>\s*(tt\d{6,10})\s*</(?:imdbid|imdb_id|uniqueid)>`)
	reEpisodeNFOFile   = regexp.MustCompile(`(?i)(?:S\d{1,2}E\d{1,3}|^season\d*\.nfo$)`)
)

type localLibEntry struct {
	norm      string   // 目录/文件名归一化
	nfoTitles []string // .nfo 中的 <title> / <originaltitle> 归一化
	imdbID    string   // .nfo 中的 tt 编号（小写）
	label     string
}

func parseNFOMetaBrief(nfoPath string) (titles []string, imdbID string) {
	f, err := os.Open(nfoPath)
	if err != nil {
		return nil, ""
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	if n == 0 {
		return nil, ""
	}
	text := string(buf[:n])
	// 严禁把单集剧集 NFO（<episodedetails>，如 <title>第 1 集</title>）当成片名索引，避免跨剧误报「已有」
	if strings.Contains(strings.ToLower(text), "<episodedetails") {
		return nil, ""
	}
	if m := reNFOTitle.FindStringSubmatch(text); len(m) == 2 {
		if t := normalizeForLocalMatch(html.UnescapeString(m[1])); len([]rune(t)) >= 2 {
			titles = append(titles, t)
		}
	}
	if m := reNFOOriginalTitle.FindStringSubmatch(text); len(m) == 2 {
		if t := normalizeForLocalMatch(html.UnescapeString(m[1])); len([]rune(t)) >= 2 {
			titles = append(titles, t)
		}
	}
	if m := reNFOIMDBID.FindStringSubmatch(text); len(m) == 2 {
		imdbID = strings.ToLower(strings.TrimSpace(m[1]))
	}
	return titles, imdbID
}

func buildLocalLibraryIndex(tasks []config.TaskConfig) []localLibEntry {
	var idx []localLibEntry
	seen := map[string]int{} // label -> idx pos

	addEntry := func(label, norm string, nfoTitles []string, imdbID string) {
		if pos, ok := seen[label]; ok {
			if len(nfoTitles) > 0 {
				idx[pos].nfoTitles = append(idx[pos].nfoTitles, nfoTitles...)
			}
			if idx[pos].imdbID == "" && imdbID != "" {
				idx[pos].imdbID = imdbID
			}
			return
		}
		seen[label] = len(idx)
		idx = append(idx, localLibEntry{
			norm:      norm,
			nfoTitles: nfoTitles,
			imdbID:    imdbID,
			label:     label,
		})
	}

	for _, t := range tasks {
		if !t.IsEnabled() || strings.TrimSpace(t.TargetDir) == "" {
			continue
		}
		ents, err := os.ReadDir(t.TargetDir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			name := e.Name()
			fullPath := filepath.Join(t.TargetDir, name)
			// 顶层直接散落的 .nfo 文件（如 单文件电影.nfo）
			if !e.IsDir() && strings.EqualFold(filepath.Ext(name), ".nfo") {
				nfoTitles, imdbID := parseNFOMetaBrief(fullPath)
				if len(nfoTitles) > 0 || imdbID != "" {
					base := strings.TrimSuffix(name, filepath.Ext(name))
					label := fmt.Sprintf("%s / %s", t.Name, base)
					addEntry(label, normalizeForLocalMatch(base), nfoTitles, imdbID)
				}
				continue
			}

			norm := normalizeForLocalMatch(name)
			label := fmt.Sprintf("%s / %s", t.Name, name)
			if len([]rune(norm)) >= 2 {
				addEntry(label, norm, nil, "")
			}

			if e.IsDir() {
				subEnts, sErr := os.ReadDir(fullPath)
				if sErr != nil {
					continue
				}
				nfoRead := 0
				for _, se := range subEnts {
					seName := se.Name()
					// 优先读取电影 NFO 或剧集根目录 tvshow.nfo；跳过单集 S01E01.nfo / season.nfo
					if !se.IsDir() && strings.EqualFold(filepath.Ext(seName), ".nfo") && nfoRead < 2 {
						if reEpisodeNFOFile.MatchString(seName) {
							continue
						}
						nfoTitles, imdbID := parseNFOMetaBrief(filepath.Join(fullPath, seName))
						if len(nfoTitles) > 0 || imdbID != "" {
							addEntry(label, norm, nfoTitles, imdbID)
							nfoRead++
						}
						continue
					}
					if se.IsDir() || strings.EqualFold(filepath.Ext(seName), ".strm") {
						sn := normalizeForLocalMatch(strings.TrimSuffix(seName, filepath.Ext(seName)))
						if len([]rune(sn)) >= 2 {
							subLabel := fmt.Sprintf("%s / %s/%s", t.Name, name, seName)
							addEntry(subLabel, sn, nil, "")
						}
					}
				}
			}
		}
	}
	return idx
}

func matchLocalLibraryIndex(idx []localLibEntry, title, origTitle, rawTitle, imdbID string) []string {
	if len(idx) == 0 {
		return nil
	}
	wantIMDB := strings.ToLower(strings.TrimSpace(imdbID))

	var needles []string
	for _, s := range []string{title, origTitle} {
		n := normalizeForLocalMatch(s)
		// 中文至少 2 字，纯英文至少 4 字符，避免 "it" / "up" 误命中大量本地目录
		minLen := 4
		if hasHan(n) {
			minLen = 2
		}
		if len([]rune(n)) >= minLen {
			needles = append(needles, n)
		}
	}
	rawNorm := normalizeForLocalMatch(rawTitle)

	if wantIMDB == "" && len(needles) == 0 && len([]rune(rawNorm)) < 2 {
		return nil
	}

	var hits []string
	seenHit := map[string]bool{}
	addHit := func(label string) {
		if !seenHit[label] {
			seenHit[label] = true
			hits = append(hits, label)
		}
	}

	for _, e := range idx {
		matched := false
		// 1. 精确 IMDB ID 命中（100% 准确，无视中英文译名差异）
		if wantIMDB != "" && e.imdbID != "" && wantIMDB == e.imdbID {
			matched = true
		}
		// 2. 片名/原名命中本地目录名或 .nfo 中文名/原名
		if !matched {
			for _, n := range needles {
				if e.norm != "" && strings.Contains(e.norm, n) {
					matched = true
					break
				}
				for _, nt := range e.nfoTitles {
					if nt == n || (len([]rune(n)) >= 3 && strings.Contains(nt, n)) || (len([]rune(nt)) >= 3 && strings.Contains(n, nt)) {
						matched = true
						break
					}
				}
				if matched {
					break
				}
			}
		}
		// 3. 资源原始完整标题（如 "以他人之名 En nombre de otro (2026)"）包含本地 .nfo 的标准中文名或外文原名（如 "En nombre de otro"）
		if !matched && rawNorm != "" {
			for _, nt := range e.nfoTitles {
				minLen := 8
				if hasHan(nt) {
					minLen = 3
				}
				if len([]rune(nt)) >= minLen && strings.Contains(rawNorm, nt) {
					matched = true
					break
				}
			}
		}
		if matched {
			addHit(e.label)
			if len(hits) >= 3 {
				break
			}
		}
	}
	return hits
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// isASCIIAlphaNumeric 检查是否为 ASCII 字母或数字（保留供后续扩展）。
func isASCIIAlphaNumeric(r rune) bool {
	return unicode.IsDigit(r) || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}
