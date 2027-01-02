package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
	"strm-gen/internal/emby"
	"strm-gen/internal/tvbox"
	"strm-gen/internal/wishlist"
)

var rePrivateTaskHint = regexp.MustCompile(`(?i)xxx|adult|18\+|nsfw|私密`)

func (s *Server) wishSearchWithPrivateVOD(ctx context.Context, query, category string) *wishlist.SearchResponse {
	cfg := s.app.Config()
	isAdult := strings.EqualFold(strings.TrimSpace(category), "adult") || strings.EqualFold(strings.TrimSpace(category), "xxx")

	var enabledSites []config.TVBoxSite
	if isAdult {
		for _, st := range cfg.Wishlist.AdultVODSites {
			if st.Enabled && strings.TrimSpace(st.API) != "" {
				enabledSites = append(enabledSites, st)
			}
		}
	}
	if len(enabledSites) == 0 {
		return s.app.Wishlist().Search(ctx, query, category)
	}

	var (
		wg       sync.WaitGroup
		res      *wishlist.SearchResponse
		vodItems []tvbox.VodItem
		vodWarns []string
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		res = s.app.Wishlist().Search(ctx, query, category)
	}()
	go func() {
		defer wg.Done()
		vCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
		defer cancel()
		hc := wishlist.NewIPv4HTTPClient(12 * time.Second)
		vodItems, vodWarns = tvbox.SearchPrivateSites(vCtx, hc, enabledSites, query)
	}()
	wg.Wait()

	if res == nil {
		return &wishlist.SearchResponse{}
	}
	if len(vodWarns) > 0 {
		res.Warnings = append(res.Warnings, vodWarns...)
	}
	if len(vodItems) > 0 {
		converted := make([]wishlist.SearchResult, 0, len(vodItems))
		for i, it := range vodItems {
			if len(it.Episodes) == 0 {
				continue
			}
			eps := make([]wishlist.SearchEpisode, 0, len(it.Episodes))
			for _, ep := range it.Episodes {
				eps = append(eps, wishlist.SearchEpisode{Index: ep.Index, Name: ep.Name, URL: ep.URL})
			}
			var tags []string
			if it.TypeName != "" {
				tags = append(tags, it.TypeName)
			}
			if it.Remarks != "" {
				tags = append(tags, it.Remarks)
			}
			if len(eps) > 1 {
				tags = append(tags, fmt.Sprintf("%d 集/段", len(eps)))
			}
			pub := ""
			if len(it.VodTime) >= 10 {
				pub = it.VodTime[:10]
			}
			converted = append(converted, wishlist.SearchResult{
				ID:          fmt.Sprintf("vod%d", i+1),
				Kind:        "vod",
				Source:      "在线·" + it.SiteName,
				SourceGroup: "adult_vod",
				Title:       it.Title,
				Year:        it.Year,
				URL:         eps[0].URL,
				PosterURL:   it.Pic,
				Tags:        tags,
				PublishTime: pub,
				Score:       78,
				Episodes:    eps,
			})
		}
		if len(converted) > 0 {
			res.Results = append(converted, res.Results...)
			if res.SourceCounts == nil {
				res.SourceCounts = map[string]int{}
			}
			res.SourceCounts["adult_vod"] = len(converted)
		}
	}
	return res
}

func (s *Server) adultVodTest(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var site config.TVBoxSite
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&site); err != nil {
		writeError(w, http.StatusBadRequest, "请求体非法")
		return
	}
	if err := tvbox.ValidatePublicHTTPURL(site.API); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	hc := wishlist.NewIPv4HTTPClient(12 * time.Second)
	total, err := tvbox.TestSite(ctx, hc, site)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"total":   total,
		"message": fmt.Sprintf("连通正常，共 %d 部资源", total),
	})
}

func (s *Server) adultVodImport(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeError(w, http.StatusBadRequest, "请提供接口地址或 TVBox JSON 配置链接")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	hc := wishlist.NewIPv4HTTPClient(15 * time.Second)
	sites, err := tvbox.ImportPrivateSites(ctx, hc, req.URL)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": sites, "count": len(sites)})
}

func (s *Server) adultVodPreview(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeError(w, http.StatusBadRequest, "缺少播放流地址")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	hc := wishlist.NewIPv4HTTPClient(15 * time.Second)
	diag, err := tvbox.InspectStreamM3U8(ctx, hc, req.URL)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	playURL := req.URL
	if !diag.DirectMP4 {
		playURL = "/api/adult-vod/m3u8?u=" + url.QueryEscape(strings.TrimSpace(req.URL))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"play_url":     playURL,
		"direct_mp4":   diag.DirectMP4,
		"ads_stripped": diag.AdsStripped,
		"segments":     diag.Segments,
		"encrypted":    diag.Encrypted,
		"ts_host":      diag.TSHost,
		"warning":      diag.Warning,
	})
}

func (s *Server) adultVodServeM3U8(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("u"))
	if err := tvbox.ValidatePublicHTTPURL(rawURL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	hc := wishlist.NewIPv4HTTPClient(15 * time.Second)
	clean, _, err := tvbox.FetchCleanM3U8(ctx, hc, rawURL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(clean))
}

func (s *Server) adultVodSaveStrm(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeError(w, http.StatusBadRequest, "缺少片名或播放地址")
		return
	}

	cfg := s.app.Config()
	targetDir := strings.TrimSpace(cfg.Wishlist.AdultVODDir)
	if targetDir == "" {
		for _, t := range cfg.Tasks {
			if rePrivateTaskHint.MatchString(t.ID + " " + t.Name + " " + t.TargetDir) {
				targetDir = strings.TrimSpace(t.TargetDir)
				break
			}
		}
	}
	if targetDir == "" {
		writeError(w, http.StatusBadRequest, "未找到私密 STRM 目录，请先在「系统设置 → 搜种 & 字幕」填写私密在线源保存路径")
		return
	}

	outPath, err := tvbox.SavePrivateStrm(targetDir, req.Title, req.URL)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	// 仅静默刷新 Emby（如已配置），绝不触发任何 Bark / Server酱 / 微信推送
	if strings.TrimSpace(cfg.Emby.URL) != "" && strings.TrimSpace(cfg.Emby.APIKey) != "" {
		go func(u, key string) {
			c, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_ = emby.New(u, key).RefreshLibrary(c)
		}(cfg.Emby.URL, cfg.Emby.APIKey)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"path":   outPath,
	})
}
