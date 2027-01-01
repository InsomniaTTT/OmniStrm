package wishlist

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
)

const (
	imdbRatingsDatasetURL = "https://datasets.imdbws.com/title.ratings.tsv.gz"
	imdbDatasetMaxAge     = 24 * time.Hour
	extRatingHitTTL       = 24 * time.Hour
	extRatingMissTTL      = 6 * time.Hour
)

// ExternalRating 保存单部影片的 IMDb 与烂番茄（Rotten Tomatoes）评分与直达链接。
type ExternalRating struct {
	IMDBID      string    `json:"imdb_id,omitempty"`
	IMDbRating  float64   `json:"imdb_rating,omitempty"`
	IMDbVotes   int       `json:"imdb_votes,omitempty"`
	IMDbURL     string    `json:"imdb_url,omitempty"`
	RTScore     int       `json:"rt_score,omitempty"`
	RTPercent   string    `json:"rt_percent,omitempty"` // 如 "92%"，空串表示暂无烂番茄评分
	RTURL       string    `json:"rt_url,omitempty"`
	RTCertified bool      `json:"rt_certified,omitempty"`
	FetchedAt   time.Time `json:"fetched_at"`
}

type imdbScoreEntry struct {
	Rating10 uint16 // 评分 * 10（如 8.5 -> 85），极省内存
	Votes    uint32
}

// ExternalRatingsStore 管理 IMDb 官方每日评分库（title.ratings.tsv.gz，全量 O(1) 内存查询）
// 与烂番茄 Tomatometer 检索结果的持久化磁盘缓存。
type ExternalRatingsStore struct {
	imdbPath  string
	cachePath string
	rtBaseURL string // 默认 https://www.rottentomatoes.com，单测可覆盖
	log       *slog.Logger

	imdbMu     sync.RWMutex
	imdbScores map[uint32]imdbScoreEntry
	imdbLoaded bool

	cacheMu sync.RWMutex
	entries map[string]ExternalRating
	dirty   bool
}

// NewExternalRatingsStore 创建外部评分管理器并立即加载本地缓存与已下载的 IMDb 评分库。
func NewExternalRatingsStore(configDir string, log *slog.Logger) *ExternalRatingsStore {
	s := &ExternalRatingsStore{
		rtBaseURL:  "https://www.rottentomatoes.com",
		log:        log,
		imdbScores: map[uint32]imdbScoreEntry{},
		entries:    map[string]ExternalRating{},
	}
	if configDir != "" {
		s.imdbPath = filepath.Join(configDir, "imdb_ratings.tsv.gz")
		s.cachePath = filepath.Join(configDir, "ext_ratings_cache.json")
	}
	s.loadCache()
	if s.imdbPath != "" {
		if _, err := os.Stat(s.imdbPath); err == nil {
			_ = s.loadIMDbDatasetFile(s.imdbPath)
		}
	}
	return s
}

// StartBackgroundSync 在后台按需下载/更新 IMDb 官方每日评分库（非阻塞，每 24 小时检查一次）。
func (s *ExternalRatingsStore) StartBackgroundSync(ctx context.Context) {
	if s == nil || s.imdbPath == "" {
		return
	}
	go func() {
		s.syncIMDbDatasetIfStale(ctx)
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.syncIMDbDatasetIfStale(ctx)
			}
		}
	}()
}

func (s *ExternalRatingsStore) syncIMDbDatasetIfStale(ctx context.Context) {
	if st, err := os.Stat(s.imdbPath); err == nil && time.Since(st.ModTime()) < imdbDatasetMaxAge {
		s.imdbMu.RLock()
		loaded := s.imdbLoaded
		s.imdbMu.RUnlock()
		if !loaded {
			_ = s.loadIMDbDatasetFile(s.imdbPath)
		}
		return
	}
	dlCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	hc := newHTTP1IPv4Client(90 * time.Second)
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, imdbRatingsDatasetURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		if s.log != nil {
			s.log.Warn("下载 IMDb 官方评分库失败，稍后重试", "err", err)
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return
	}

	_ = os.MkdirAll(filepath.Dir(s.imdbPath), 0o755)
	tmp := s.imdbPath + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return
	}
	_, copyErr := io.Copy(f, io.LimitReader(resp.Body, 32<<20))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, s.imdbPath); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := s.loadIMDbDatasetFile(s.imdbPath); err != nil {
		if s.log != nil {
			s.log.Warn("解析 IMDb 官方评分库失败", "err", err)
		}
		return
	}
	if s.log != nil {
		s.imdbMu.RLock()
		cnt := len(s.imdbScores)
		s.imdbMu.RUnlock()
		s.log.Info("已更新 IMDb 官方评分库", "entries", cnt)
	}
}

func parseIMDbIDNum(id string) (uint32, bool) {
	s := strings.ToLower(strings.TrimSpace(id))
	if !strings.HasPrefix(s, "tt") {
		return 0, false
	}
	v, err := strconv.ParseUint(s[2:], 10, 32)
	if err != nil || v == 0 {
		return 0, false
	}
	return uint32(v), true
}

func (s *ExternalRatingsStore) loadIMDbDatasetFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()

	next := make(map[uint32]imdbScoreEntry, 450000)
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 64<<10), 256<<10)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if first {
			first = false
			continue
		}
		tab1 := strings.IndexByte(line, '\t')
		if tab1 <= 2 {
			continue
		}
		tab2 := strings.IndexByte(line[tab1+1:], '\t')
		if tab2 <= 0 {
			continue
		}
		tab2 += tab1 + 1

		idNum, ok := parseIMDbIDNum(line[:tab1])
		if !ok {
			continue
		}
		votes, err := strconv.ParseUint(line[tab2+1:], 10, 32)
		if err != nil || votes < 20 {
			// 过滤极冷门 <20 票条目，内存占用压到 ~10MB 且覆盖全部主流院线/流媒体影视
			continue
		}
		ratingF, err := strconv.ParseFloat(line[tab1+1:tab2], 64)
		if err != nil || ratingF <= 0 || ratingF > 10 {
			continue
		}
		next[idNum] = imdbScoreEntry{
			Rating10: uint16(ratingF*10 + 0.5),
			Votes:    uint32(votes),
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	s.imdbMu.Lock()
	s.imdbScores = next
	s.imdbLoaded = true
	s.imdbMu.Unlock()
	return nil
}

// LookupIMDbByID 从本地 IMDb 官方评分表中 O(1) 毫秒级查询精确评分与投票数。
func (s *ExternalRatingsStore) LookupIMDbByID(imdbID string) (rating float64, votes int, ok bool) {
	if s == nil {
		return 0, 0, false
	}
	idNum, valid := parseIMDbIDNum(imdbID)
	if !valid {
		return 0, 0, false
	}
	s.imdbMu.RLock()
	ent, found := s.imdbScores[idNum]
	s.imdbMu.RUnlock()
	if !found || ent.Rating10 == 0 {
		return 0, 0, false
	}
	return float64(ent.Rating10) / 10.0, int(ent.Votes), true
}

func (s *ExternalRatingsStore) loadCache() {
	if s.cachePath == "" {
		return
	}
	raw, err := os.ReadFile(s.cachePath)
	if err != nil {
		return
	}
	var m map[string]ExternalRating
	if json.Unmarshal(raw, &m) == nil && m != nil {
		s.entries = m
	}
}

func (s *ExternalRatingsStore) getCache(key string, now time.Time) (ExternalRating, bool) {
	if s == nil || key == "" {
		return ExternalRating{}, false
	}
	s.cacheMu.RLock()
	it, ok := s.entries[key]
	s.cacheMu.RUnlock()
	if !ok {
		return ExternalRating{}, false
	}
	ttl := extRatingHitTTL
	if it.IMDbRating == 0 && it.RTPercent == "" {
		ttl = extRatingMissTTL
	}
	if now.Sub(it.FetchedAt) > ttl {
		return ExternalRating{}, false
	}
	// 若之前缓存时本地 IMDb 数据集尚未下载完，现在立即 0ms 补齐评分
	if it.IMDBID != "" && it.IMDbRating == 0 {
		if r, v, hit := s.LookupIMDbByID(it.IMDBID); hit {
			it.IMDbRating = r
			it.IMDbVotes = v
			if it.IMDbURL == "" {
				it.IMDbURL = "https://www.imdb.com/title/" + it.IMDBID + "/"
			}
		}
	}
	return it, true
}

func (s *ExternalRatingsStore) setCache(key string, it ExternalRating) {
	if s == nil || key == "" {
		return
	}
	s.cacheMu.Lock()
	s.entries[key] = it
	s.dirty = true
	if len(s.entries) > 2000 {
		cutoff := time.Now().Add(-72 * time.Hour)
		for k, v := range s.entries {
			if v.FetchedAt.Before(cutoff) {
				delete(s.entries, k)
			}
		}
	}
	s.cacheMu.Unlock()
}

func (s *ExternalRatingsStore) saveCache() {
	if s == nil || s.cachePath == "" {
		return
	}
	s.cacheMu.Lock()
	if !s.dirty {
		s.cacheMu.Unlock()
		return
	}
	snap := make(map[string]ExternalRating, len(s.entries))
	for k, v := range s.entries {
		snap[k] = v
	}
	s.dirty = false
	s.cacheMu.Unlock()

	_ = os.MkdirAll(filepath.Dir(s.cachePath), 0o755)
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	tmp := s.cachePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, s.cachePath)
	}
}

var (
	reRTMediaRow   = regexp.MustCompile(`(?is)<search-page-media-row\b([^>]*)>(.*?)</search-page-media-row>`)
	reRTAttrScore  = regexp.MustCompile(`(?i)tomatometer-score="(\d{1,3})"`)
	reRTAttrCert   = regexp.MustCompile(`(?i)tomatometer-is-certified="true"`)
	reRTAttrRelYr  = regexp.MustCompile(`(?i)release-year="(\d{4})"`)
	reRTAttrStYr   = regexp.MustCompile(`(?i)start-year="(\d{4})"`)
	reRTTitleAnchor = regexp.MustCompile(`(?is)<a\b[^>]*href="(https?://[^"]*rottentomatoes\.com/(?:m|tv)/[^"]+)"[^>]*slot="title"[^>]*>\s*([^<]+?)\s*</a>`)
)

// parseRottenTomatoesSearchHTML 从烂番茄搜索页 HTML 的 <search-page-media-row> 提取最匹配影片的 Tomatometer 评分与链接。
func parseRottenTomatoesSearchHTML(body, engTitle, wantYear string) (score int, pct, rtURL string, certified bool, ok bool) {
	wantNorm := normalizeForLocalMatch(engTitle)
	if wantNorm == "" {
		return 0, "", "", false, false
	}
	wantY, _ := strconv.Atoi(strings.TrimSpace(wantYear))

	type cand struct {
		score     int
		url       string
		certified bool
		rank      int
	}
	var best *cand

	rows := reRTMediaRow.FindAllStringSubmatch(body, 25)
	for _, m := range rows {
		attrs, inner := m[1], m[2]
		sm := reRTAttrScore.FindStringSubmatch(attrs)
		if len(sm) != 2 {
			continue
		}
		scVal, err := strconv.Atoi(sm[1])
		if err != nil || scVal < 0 || scVal > 100 {
			continue
		}
		tm := reRTTitleAnchor.FindStringSubmatch(inner)
		if len(tm) != 3 {
			continue
		}
		link := strings.TrimSpace(tm[1])
		candTitle := strings.TrimSpace(html.UnescapeString(tm[2]))
		candNorm := normalizeForLocalMatch(candTitle)
		if candNorm == "" {
			continue
		}

		rowYear := ""
		if ym := reRTAttrRelYr.FindStringSubmatch(attrs); len(ym) == 2 {
			rowYear = ym[1]
		} else if ym := reRTAttrStYr.FindStringSubmatch(attrs); len(ym) == 2 {
			rowYear = ym[1]
		}
		rowY, _ := strconv.Atoi(rowYear)

		// 标题相似度校验：必须精确匹配或明显包含，防止匹配到毫不相干的片子
		rank := 0
		if candNorm == wantNorm {
			rank += 100
		} else if len(wantNorm) >= 6 && (strings.Contains(candNorm, wantNorm) || strings.Contains(wantNorm, candNorm)) {
			rank += 60
		} else {
			continue
		}

		// 年份校验
		if wantY > 0 && rowY > 0 {
			diff := absInt(wantY - rowY)
			if diff == 0 {
				rank += 50
			} else if diff == 1 {
				rank += 20
			} else {
				continue // 年份差 2 年以上，直接排除同名老片/重拍片
			}
		}

		c := &cand{
			score:     scVal,
			url:       link,
			certified: reRTAttrCert.MatchString(attrs),
			rank:      rank,
		}
		if best == nil || c.rank > best.rank {
			best = c
		}
	}
	if best == nil {
		return 0, "", "", false, false
	}
	return best.score, fmt.Sprintf("%d%%", best.score), best.url, best.certified, true
}

func fetchRottenTomatoesRating(ctx context.Context, hc *http.Client, baseURL, engTitle, wantYear string) (int, string, string, bool, bool) {
	q := strings.TrimSpace(engTitle)
	if q == "" || hasHan(q) || hc == nil {
		return 0, "", "", false, false
	}
	if baseURL == "" {
		baseURL = "https://www.rottentomatoes.com"
	}
	ep := strings.TrimRight(baseURL, "/") + "/search?search=" + url.QueryEscape(q)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
	if err != nil {
		return 0, "", "", false, false
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", "", false, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, "", "", false, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, "", "", false, false
	}
	return parseRottenTomatoesSearchHTML(string(body), q, wantYear)
}

func extRatingKey(origTitle, movieTitle, year, imdbID string) string {
	if id := strings.ToLower(strings.TrimSpace(imdbID)); id != "" {
		return "imdb:" + id
	}
	t := strings.TrimSpace(origTitle)
	if t == "" {
		t = strings.TrimSpace(movieTitle)
	}
	n := normalizeForLocalMatch(t)
	if n == "" {
		return ""
	}
	return n + "|" + strings.TrimSpace(year)
}

// pickEnglishTitleForExt 选择最适合查 IMDb / 烂番茄的英文原名。
func pickEnglishTitleForExt(origTitle, movieTitle, rawTitle string) string {
	if s := strings.TrimSpace(origTitle); s != "" && !hasHan(s) && hasLatinLetters(s) {
		return s
	}
	if s := strings.TrimSpace(movieTitle); s != "" && !hasHan(s) && hasLatinLetters(s) {
		return s
	}
	// 从中英双语资源标题中尝试提取英文片名（如 "以他人之名 En nombre de otro (2026)"）
	if rawTitle != "" {
		mt, _ := extractMovieTitleAndYear(rawTitle)
		if mt != "" && !hasHan(mt) && hasLatinLetters(mt) {
			return mt
		}
	}
	return ""
}

type extLookupJob struct {
	key      string
	engTitle string
	year     string
	imdbID   string
}

func (s *ExternalRatingsStore) lookupOne(ctx context.Context, hc *http.Client, job extLookupJob, now time.Time) ExternalRating {
	res := ExternalRating{
		IMDBID:    strings.ToLower(strings.TrimSpace(job.imdbID)),
		FetchedAt: now,
	}
	eng := strings.TrimSpace(job.engTitle)

	// 1. 若无 IMDB ID，先用免费公开的 IMDB Suggest 解析精确 tt 编号
	if res.IMDBID == "" && eng != "" && hc != nil {
		imCtx, cancel := context.WithTimeout(ctx, 2800*time.Millisecond)
		im := fetchIMDBSuggest(imCtx, hc, eng, job.year)
		cancel()
		if im != nil {
			res.IMDBID = strings.ToLower(strings.TrimSpace(im.ID))
			if im.Label != "" {
				eng = im.Label
			}
		}
	}

	// 2. O(1) 查本地 IMDb 官方每日评分表
	if res.IMDBID != "" {
		res.IMDbURL = "https://www.imdb.com/title/" + res.IMDBID + "/"
		if r, v, ok := s.LookupIMDbByID(res.IMDBID); ok {
			res.IMDbRating = r
			res.IMDbVotes = v
		}
	}

	// 3. 查烂番茄 Tomatometer（免 Key）
	if eng != "" && hc != nil {
		rtCtx, cancel := context.WithTimeout(ctx, 3200*time.Millisecond)
		sc, pct, rtURL, cert, ok := fetchRottenTomatoesRating(rtCtx, hc, s.rtBaseURL, eng, job.year)
		cancel()
		if ok {
			res.RTScore = sc
			res.RTPercent = pct
			res.RTURL = rtURL
			res.RTCertified = cert
		}
	}
	return res
}

// EnrichRecent4K 为近期 4K 电影列表并发补充 IMDb 评分与烂番茄 Tomatometer（缓存 0ms 命中，未命中限时 3.5s 查前 12 部、其余后台温热）。
func (s *ExternalRatingsStore) EnrichRecent4K(ctx context.Context, hc *http.Client, items []Recent4KItem, allowNetwork bool) {
	if s == nil || len(items) == 0 {
		return
	}
	now := time.Now()
	resolved := map[string]ExternalRating{}
	var pending []extLookupJob
	seenPending := map[string]bool{}

	for i := range items {
		it := &items[i]
		// 即使不联网，也先用本地 IMDb 评分表 0ms 补分
		if it.IMDBID != "" && it.IMDbRating == 0 {
			if r, v, ok := s.LookupIMDbByID(it.IMDBID); ok {
				it.IMDbRating = r
				it.IMDbVotes = v
				it.IMDbURL = "https://www.imdb.com/title/" + strings.ToLower(strings.TrimSpace(it.IMDBID)) + "/"
			}
		}
		ck := extRatingKey(it.OriginalTitle, it.MovieTitle, it.Year, it.IMDBID)
		if ck == "" {
			continue
		}
		if cached, hit := s.getCache(ck, now); hit {
			resolved[ck] = cached
			continue
		}
		if !allowNetwork || seenPending[ck] {
			continue
		}
		eng := pickEnglishTitleForExt(it.OriginalTitle, it.MovieTitle, it.Title)
		if eng == "" && it.IMDBID == "" {
			continue
		}
		seenPending[ck] = true
		pending = append(pending, extLookupJob{
			key:      ck,
			engTitle: eng,
			year:     it.Year,
			imdbID:   it.IMDBID,
		})
	}

	if allowNetwork && len(pending) > 0 && hc != nil {
		syncLimit := 12
		if len(pending) < syncLimit {
			syncLimit = len(pending)
		}
		syncJobs := pending[:syncLimit]
		bgJobs := pending[syncLimit:]

		dCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		jobCh := make(chan extLookupJob, len(syncJobs))
		for _, j := range syncJobs {
			jobCh <- j
		}
		close(jobCh)

		var mu sync.Mutex
		var wg sync.WaitGroup
		workers := 4
		if len(syncJobs) < workers {
			workers = len(syncJobs)
		}
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for jb := range jobCh {
					if dCtx.Err() != nil {
						return
					}
					res := s.lookupOne(dCtx, hc, jb, now)
					s.setCache(jb.key, res)
					mu.Lock()
					resolved[jb.key] = res
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		cancel()
		s.saveCache()

		if len(bgJobs) > 0 {
			go s.warmBackground(hc, bgJobs)
		}
	}

	for i := range items {
		it := &items[i]
		ck := extRatingKey(it.OriginalTitle, it.MovieTitle, it.Year, it.IMDBID)
		if ext, ok := resolved[ck]; ok {
			applyExtRatingToRecent4K(it, ext)
		}
	}
}

// EnrichSearchResults 为搜索结果补充 IMDb 与烂番茄评分（限时 3.5s 查前 8 张唯一卡片，不拖慢搜索）。
func (s *ExternalRatingsStore) EnrichSearchResults(ctx context.Context, hc *http.Client, results []SearchResult) {
	if s == nil || len(results) == 0 {
		return
	}
	now := time.Now()
	resolved := map[string]ExternalRating{}
	var pending []extLookupJob
	seenPending := map[string]bool{}

	for i := range results {
		r := &results[i]
		if r.GroupKind == "collection" || r.GroupKind == "other" {
			continue
		}
		if r.IMDBID != "" && r.IMDbRating == 0 {
			if rt, v, ok := s.LookupIMDbByID(r.IMDBID); ok {
				r.IMDbRating = rt
				r.IMDbVotes = v
				r.IMDbURL = "https://www.imdb.com/title/" + strings.ToLower(strings.TrimSpace(r.IMDBID)) + "/"
			}
		}
		ck := extRatingKey(r.OriginalTitle, r.MovieTitle, r.Year, r.IMDBID)
		if ck == "" {
			continue
		}
		if cached, hit := s.getCache(ck, now); hit {
			resolved[ck] = cached
			continue
		}
		if seenPending[ck] || len(pending) >= 8 {
			continue
		}
		eng := pickEnglishTitleForExt(r.OriginalTitle, r.MovieTitle, r.Title)
		if eng == "" && r.IMDBID == "" {
			continue
		}
		seenPending[ck] = true
		pending = append(pending, extLookupJob{
			key:      ck,
			engTitle: eng,
			year:     r.Year,
			imdbID:   r.IMDBID,
		})
	}

	if len(pending) > 0 && hc != nil {
		dCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		jobCh := make(chan extLookupJob, len(pending))
		for _, j := range pending {
			jobCh <- j
		}
		close(jobCh)

		var mu sync.Mutex
		var wg sync.WaitGroup
		workers := 4
		if len(pending) < workers {
			workers = len(pending)
		}
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for jb := range jobCh {
					if dCtx.Err() != nil {
						return
					}
					res := s.lookupOne(dCtx, hc, jb, now)
					s.setCache(jb.key, res)
					mu.Lock()
					resolved[jb.key] = res
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		cancel()
		s.saveCache()
	}

	for i := range results {
		r := &results[i]
		if r.GroupKind == "collection" || r.GroupKind == "other" {
			continue
		}
		ck := extRatingKey(r.OriginalTitle, r.MovieTitle, r.Year, r.IMDBID)
		if ext, ok := resolved[ck]; ok {
			applyExtRatingToSearchResult(r, ext)
		}
	}
}

func (s *ExternalRatingsStore) warmBackground(hc *http.Client, jobs []extLookupJob) {
	now := time.Now()
	for i, jb := range jobs {
		if i >= 24 {
			break
		}
		if _, hit := s.getCache(jb.key, now); hit {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res := s.lookupOne(ctx, hc, jb, time.Now())
		cancel()
		s.setCache(jb.key, res)
		time.Sleep(400 * time.Millisecond)
	}
	s.saveCache()
}

func applyExtRatingToRecent4K(it *Recent4KItem, ext ExternalRating) {
	if it.IMDBID == "" && ext.IMDBID != "" {
		it.IMDBID = ext.IMDBID
	}
	if ext.IMDbRating > 0 {
		it.IMDbRating = ext.IMDbRating
		it.IMDbVotes = ext.IMDbVotes
	}
	if ext.IMDbURL != "" {
		it.IMDbURL = ext.IMDbURL
	} else if it.IMDBID != "" && it.IMDbURL == "" {
		it.IMDbURL = "https://www.imdb.com/title/" + strings.ToLower(strings.TrimSpace(it.IMDBID)) + "/"
	}
	if ext.RTPercent != "" {
		it.RTScore = ext.RTScore
		it.RTPercent = ext.RTPercent
		it.RTURL = ext.RTURL
		it.RTCertified = ext.RTCertified
	}
}

func applyExtRatingToSearchResult(r *SearchResult, ext ExternalRating) {
	if r.IMDBID == "" && ext.IMDBID != "" {
		r.IMDBID = ext.IMDBID
	}
	if ext.IMDbRating > 0 {
		r.IMDbRating = ext.IMDbRating
		r.IMDbVotes = ext.IMDbVotes
	}
	if ext.IMDbURL != "" {
		r.IMDbURL = ext.IMDbURL
	} else if r.IMDBID != "" && r.IMDbURL == "" {
		r.IMDbURL = "https://www.imdb.com/title/" + strings.ToLower(strings.TrimSpace(r.IMDBID)) + "/"
	}
	if ext.RTPercent != "" {
		r.RTScore = ext.RTScore
		r.RTPercent = ext.RTPercent
		r.RTURL = ext.RTURL
		r.RTCertified = ext.RTCertified
	}
}
