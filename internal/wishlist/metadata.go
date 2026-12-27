// Package wishlist 实现「许愿中心」的中文/英文影视元数据识别、多源聚合搜种（PanSou / 海盗湾 / EZTV / 蜜柑 RSS / Torznab）、
// 115 离线下载与分享秒存调度、以及完成后的自动增量 STRM + 字幕补全 + Emby 刷新闭环。
package wishlist

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"strm-gen/internal/config"
)

// MediaMeta 描述用户输入搜索词经豆瓣 + IMDB 解析后的影片信息与本地查重结果。
type MediaMeta struct {
	Query         string   `json:"query"`
	Title         string   `json:"title,omitempty"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          string   `json:"year,omitempty"`
	IMDBID        string   `json:"imdb_id,omitempty"`
	MediaType     string   `json:"media_type,omitempty"` // "movie" | "tv" | ""
	PosterURL     string   `json:"poster_url,omitempty"`
	ExistingLocal []string `json:"existing_local,omitempty"`
}

var (
	reIMDBID = regexp.MustCompile(`(?i)\b(tt\d{6,10})\b`)
	reAlpha  = regexp.MustCompile(`[a-zA-Z0-9]+`)
)

// ResolveMediaMeta 通过豆瓣联想 + IMDB 公开接口（免 API Key）将中文或英文片名解析为标准中英文名、年份与 IMDB ID。
func ResolveMediaMeta(ctx context.Context, hc *http.Client, rawQuery string) *MediaMeta {
	q := strings.TrimSpace(rawQuery)
	meta := &MediaMeta{Query: q}
	if q == "" {
		return meta
	}

	if m := reIMDBID.FindStringSubmatch(q); len(m) == 2 {
		meta.IMDBID = strings.ToLower(m[1])
	}

	// 1. 豆瓣联想：中文片名 -> 英文原名 + 年份 + 类型（国内直连 ~0.2s）
	if hasHan(q) {
		if db := fetchDoubanSuggest(ctx, hc, q); db != nil {
			meta.Title = db.Title
			meta.OriginalTitle = cleanSubTitle(db.SubTitle)
			meta.Year = db.Year
			meta.PosterURL = db.Img
			if db.Type == "tv" || db.Episode != "" {
				meta.MediaType = "tv"
			} else if db.Type == "movie" {
				meta.MediaType = "movie"
			}
		}
	}

	// 2. IMDB 公开联想：英文原名（或用户直接输入的英文片名） -> 精确 tt 编号
	if meta.IMDBID == "" {
		engQuery := meta.OriginalTitle
		if engQuery == "" && !hasHan(q) {
			engQuery = q
		}
		if engQuery != "" {
			if im := fetchIMDBSuggest(ctx, hc, engQuery, meta.Year); im != nil {
				meta.IMDBID = im.ID
				if meta.OriginalTitle == "" {
					meta.OriginalTitle = im.Label
				}
				if meta.Title == "" {
					meta.Title = im.Label
				}
				if meta.Year == "" && im.Year > 0 {
					meta.Year = fmt.Sprintf("%d", im.Year)
				}
				if meta.PosterURL == "" {
					meta.PosterURL = im.Poster
				}
				if meta.MediaType == "" {
					if strings.Contains(strings.ToLower(im.QID), "tv") {
						meta.MediaType = "tv"
					} else if strings.Contains(strings.ToLower(im.QID), "movie") {
						meta.MediaType = "movie"
					}
				}
			}
		}
	}

	if meta.Title == "" {
		meta.Title = q
	}
	return meta
}

type doubanItem struct {
	Title    string `json:"title"`
	SubTitle string `json:"sub_title"`
	Year     string `json:"year"`
	Type     string `json:"type"`
	Episode  string `json:"episode"`
	Img      string `json:"img"`
}

func fetchDoubanSuggest(ctx context.Context, hc *http.Client, q string) *doubanItem {
	endpoint := "https://movie.douban.com/j/subject_suggest?q=" + url.QueryEscape(q)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Referer", "https://movie.douban.com/")

	resp, err := hc.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return nil
	}
	var items []doubanItem
	if err := json.Unmarshal(body, &items); err != nil || len(items) == 0 {
		return nil
	}
	// 优先选带年份且是影视（movie/tv）的条目
	for i := range items {
		if items[i].Type == "movie" || items[i].Type == "tv" {
			return &items[i]
		}
	}
	return &items[0]
}

type imdbMatch struct {
	ID     string
	Label  string
	QID    string
	Year   int
	Poster string
}

func fetchIMDBSuggest(ctx context.Context, hc *http.Client, engQuery, wantYear string) *imdbMatch {
	clean := strings.ToLower(strings.TrimSpace(engQuery))
	clean = strings.NewReplacer(":", " ", "-", " ", "'", "", ".", " ").Replace(clean)
	clean = strings.Join(strings.Fields(clean), " ")
	if clean == "" {
		return nil
	}
	endpoint := "https://v3.sg.media-imdb.com/suggestion/x/" + url.PathEscape(clean) + ".json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := hc.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return nil
	}
	var parsed struct {
		D []struct {
			ID  string `json:"id"`
			L   string `json:"l"`
			QID string `json:"qid"`
			Y   int    `json:"y"`
			I   struct {
				ImageURL string `json:"imageUrl"`
			} `json:"i"`
		} `json:"d"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.D) == 0 {
		return nil
	}

	var best *imdbMatch
	for _, it := range parsed.D {
		if !strings.HasPrefix(it.ID, "tt") {
			continue
		}
		cand := &imdbMatch{
			ID:     it.ID,
			Label:  it.L,
			QID:    it.QID,
			Year:   it.Y,
			Poster: it.I.ImageURL,
		}
		if wantYear != "" && fmt.Sprintf("%d", it.Y) == wantYear {
			return cand
		}
		if best == nil {
			best = cand
		}
	}
	return best
}

// FindLocalMatches 扫描各已启用任务本地 TargetDir 的前 2 层目录/文件名，提示用户媒体库是否已有同名资源，避免重复下载。
func FindLocalMatches(tasks []config.TaskConfig, meta *MediaMeta) []string {
	if meta == nil {
		return nil
	}
	var needles []string
	addNeedle := func(s string) {
		n := normalizeForLocalMatch(s)
		if len([]rune(n)) >= 2 {
			needles = append(needles, n)
		}
	}
	addNeedle(meta.Query)
	addNeedle(meta.Title)
	addNeedle(meta.OriginalTitle)
	if len(needles) == 0 {
		return nil
	}

	var hits []string
	seen := map[string]bool{}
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
			norm := normalizeForLocalMatch(name)
			if matchAnyNeedle(norm, needles) {
				label := fmt.Sprintf("%s / %s", t.Name, name)
				if !seen[label] {
					seen[label] = true
					hits = append(hits, label)
					if len(hits) >= 6 {
						return hits
					}
				}
				continue
			}
			// 针对 My Collection 等两层分类目录检查一级子目录
			if e.IsDir() {
				subEnts, sErr := os.ReadDir(filepath.Join(t.TargetDir, name))
				if sErr != nil {
					continue
				}
				for _, se := range subEnts {
					sn := normalizeForLocalMatch(se.Name())
					if matchAnyNeedle(sn, needles) {
						label := fmt.Sprintf("%s / %s/%s", t.Name, name, se.Name())
						if !seen[label] {
							seen[label] = true
							hits = append(hits, label)
							if len(hits) >= 6 {
								return hits
							}
						}
					}
				}
			}
		}
	}
	return hits
}

func normalizeForLocalMatch(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range low {
		if unicode.Is(unicode.Han, r) || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func matchAnyNeedle(haystack string, needles []string) bool {
	if haystack == "" {
		return false
	}
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func cleanSubTitle(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.Index(s, "/"); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
