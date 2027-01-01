// Package tvtracker 实现高清美剧（TV Series）定时追更：
// 扫描本地 STRM 剧集目录已有集数，并发检索海盗湾 TPB / EZTV / PanSou（115 秒存），
// 默认通过 Bark / 微信群推送新集提醒供手动一键入库，同时支持全局或单剧开启自动 115 离线/秒存入库。
package tvtracker

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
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
	"strm-gen/internal/notify"
	"strm-gen/internal/source"
	"strm-gen/internal/wishlist"
)

// Hooks 声明 tvtracker 依赖的外部能力，由 app.App 实现。
type Hooks interface {
	GetConfig() config.Config
	SubmitWish(ctx context.Context, req wishlist.SubmitRequest) (*wishlist.WishItem, error)
}

// EpisodeCandidate 表示某一集对应的单个可入库资源候选（海盗湾 / EZTV / 115 秒存 / 中文磁力）。
type EpisodeCandidate struct {
	Kind        string   `json:"kind"`         // "115" | "magnet"
	Source      string   `json:"source"`       // 例如 "海盗湾 TPB" / "EZTV 美剧" / "115秒存·QukanMovie"
	SourceGroup string   `json:"source_group"` // "tpb" | "eztv" | "pan115" | "cn_magnet"
	Title       string   `json:"title"`
	URL         string   `json:"url"`
	Password    string   `json:"password,omitempty"`
	InfoHash    string   `json:"info_hash,omitempty"`
	SizeBytes   int64    `json:"size_bytes,omitempty"`
	SizeText    string   `json:"size_text,omitempty"`
	Seeders     int      `json:"seeders,omitempty"`
	Quality     string   `json:"quality,omitempty"` // "2160p" | "1080p" | "720p"
	Tags        []string `json:"tags,omitempty"`
	PublishTime string   `json:"publish_time,omitempty"`
	Score       int      `json:"score"`
}

// PendingEpisode 表示某部追更美剧发现的一集更新记录。
type PendingEpisode struct {
	EpCode      string             `json:"ep_code"` // 例如 "S02E06"
	Season      int                `json:"season"`
	Episode     int                `json:"episode"`
	Status      string             `json:"status"` // "pending" | "submitted" | "ignored"
	Best        EpisodeCandidate   `json:"best"`
	Candidates  []EpisodeCandidate `json:"candidates,omitempty"`
	FoundAt     time.Time          `json:"found_at"`
	NotifiedAt  *time.Time         `json:"notified_at,omitempty"`
	SubmittedAt *time.Time         `json:"submitted_at,omitempty"`
	WishID      string             `json:"wish_id,omitempty"`
}

// TrackedSeries 描述一部正在追更的高清美剧。
type TrackedSeries struct {
	ID            string           `json:"id"`
	Title         string           `json:"title"`                   // 显示名称（中/英文）
	EnglishTitle  string           `json:"english_title,omitempty"` // 英文原名（海盗湾/EZTV 主搜索词）
	IMDBID        string           `json:"imdb_id,omitempty"`       // 例如 tt11280740
	FolderName    string           `json:"folder_name"`             // 115 与本地目录子文件夹名（例如 Fallout.S02）
	Season        int              `json:"season"`                  // 追更季号；0 表示自动跟踪最新季
	Quality       string           `json:"quality,omitempty"`       // "" 继承全局 | "2160p" | "2160p_only" | "1080p"
	Mode          string           `json:"mode,omitempty"`          // "" 继承全局 | "notify" | "auto"
	Enabled       bool             `json:"enabled"`
	LocalEpisodes []string         `json:"local_episodes,omitempty"` // 本地已识别集数（如 ["S01E01", ...]）
	LocalCount    int              `json:"local_count"`
	LastEpisode   string           `json:"last_episode,omitempty"` // 本地最新集（如 "S01E08"）
	Pending       []PendingEpisode `json:"pending,omitempty"`
	LastCheckAt   *time.Time       `json:"last_check_at,omitempty"`
	LastError     string           `json:"last_error,omitempty"`
	AddedAt       time.Time        `json:"added_at"`
}

// LibraryShow 表示扫描本地 TV_Series 目录发现的一部现有剧集（供一键导入追剧）。
type LibraryShow struct {
	FolderName    string   `json:"folder_name"`
	Title         string   `json:"title"`
	Season        int      `json:"season"`
	LocalEpisodes []string `json:"local_episodes"`
	LocalCount    int      `json:"local_count"`
	LastEpisode   string   `json:"last_episode,omitempty"`
	Tracked       bool     `json:"tracked"`
}

// StateView 是返回给前端的完整美剧追更状态快照。
type StateView struct {
	Config        config.TVTrackerConfig `json:"config"`
	TargetTaskID  string                 `json:"target_task_id"`
	TargetRoot115 string                 `json:"target_root_115"`
	LocalStrmRoot string                 `json:"local_strm_root"`
	Shows         []TrackedSeries        `json:"shows"`
	PendingCount  int                    `json:"pending_count"`
	LastCheckAt   *time.Time             `json:"last_check_at,omitempty"`
}

// AddShowRequest 描述新增追更美剧的请求参数。
type AddShowRequest struct {
	Query        string `json:"query,omitempty"`
	Title        string `json:"title,omitempty"`
	EnglishTitle string `json:"english_title,omitempty"`
	IMDBID       string `json:"imdb_id,omitempty"`
	FolderName   string `json:"folder_name,omitempty"`
	Season       int    `json:"season,omitempty"`
	Quality      string `json:"quality,omitempty"`
	Mode         string `json:"mode,omitempty"`
}

// UpdateShowRequest 描述修改单部追更剧集配置的请求参数。
type UpdateShowRequest struct {
	Title        *string `json:"title,omitempty"`
	EnglishTitle *string `json:"english_title,omitempty"`
	IMDBID       *string `json:"imdb_id,omitempty"`
	FolderName   *string `json:"folder_name,omitempty"`
	Season       *int    `json:"season,omitempty"`
	Quality      *string `json:"quality,omitempty"`
	Mode         *string `json:"mode,omitempty"`
	Enabled      *bool   `json:"enabled,omitempty"`
}

// CheckSummary 描述一次巡检的结果摘要。
type CheckSummary struct {
	CheckedShows   int      `json:"checked_shows"`
	NewPending     int      `json:"new_pending"`
	AutoSubmitted  int      `json:"auto_submitted"`
	NotifiedCount  int      `json:"notified_count"`
	Warnings       []string `json:"warnings,omitempty"`
	Message        string   `json:"message"`
}

// Manager 负责美剧追更状态持久化、本地目录扫描、多源查新、自动/手动入库与推送提醒。
type Manager struct {
	statePath string
	hooks     Hooks
	hc        *http.Client
	notifyHC  *http.Client
	log       *slog.Logger

	// 测试覆盖地址（生产留空）
	tpbBaseURL  string
	eztvBaseURL string

	mu          sync.Mutex
	shows       []TrackedSeries
	lastCheckAt *time.Time
}

type persistData struct {
	Shows       []TrackedSeries `json:"shows"`
	LastCheckAt *time.Time      `json:"last_check_at,omitempty"`
}

// newTVHTTPClient 创建强制 IPv4 + HTTP/1.1 的 HTTP 客户端，确保桥接容器访问 apibay.org/eztvx.to 不卡顿。
func newTVHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp4", addr)
			},
			ForceAttemptHTTP2:   false,
			TLSNextProto:        make(map[string]func(string, *tls.Conn) http.RoundTripper),
			MaxIdleConns:        16,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 8 * time.Second,
		},
	}
}

// NewManager 创建美剧追更管理器并加载持久化状态。
func NewManager(statePath string, hooks Hooks, log *slog.Logger) *Manager {
	m := &Manager{
		statePath: statePath,
		hooks:     hooks,
		hc:        newTVHTTPClient(20 * time.Second),
		notifyHC:  notify.NewHTTPClient(15 * time.Second),
		log:       log,
	}
	m.load()
	return m
}

func (m *Manager) load() {
	if m.statePath == "" {
		return
	}
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var p persistData
	if err := json.Unmarshal(raw, &p); err == nil {
		m.shows = p.Shows
		m.lastCheckAt = p.LastCheckAt
	}
}

func (m *Manager) saveLocked() {
	if m.statePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.statePath), 0o755)
	raw, err := json.MarshalIndent(persistData{
		Shows:       m.shows,
		LastCheckAt: m.lastCheckAt,
	}, "", "  ")
	if err != nil {
		return
	}
	tmp := m.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, m.statePath)
	}
}

// ResolvePaths 解析生效的 TVSeries 关联任务 ID、115 根目录与本地 STRM 根目录。
func (m *Manager) ResolvePaths(cfg config.Config) (taskID, root115, localRoot string) {
	tc := cfg.TVTracker
	var matched *config.TaskConfig
	if tid := strings.TrimSpace(tc.TargetTaskID); tid != "" {
		for i := range cfg.Tasks {
			if cfg.Tasks[i].ID == tid {
				matched = &cfg.Tasks[i]
				break
			}
		}
	}
	if matched == nil {
		for i := range cfg.Tasks {
			t := &cfg.Tasks[i]
			if !t.IsEnabled() || t.EffectiveSourceType() != config.SourceOpenList {
				continue
			}
			hay := strings.ToLower(t.ID + " " + t.Name + " " + t.SourceDir + " " + t.TargetDir)
			if strings.HasPrefix(t.SourceDir, "/115") && (strings.Contains(hay, "tvseries") || strings.Contains(hay, "tv_series") || strings.Contains(hay, "剧集")) {
				matched = t
				break
			}
		}
	}
	if matched != nil {
		taskID = matched.ID
		root115 = matched.SourceDir
		localRoot = matched.TargetDir
	}
	if strings.TrimSpace(tc.TargetRoot115) != "" {
		root115 = strings.TrimSpace(tc.TargetRoot115)
	}
	if strings.TrimSpace(tc.LocalStrmRoot) != "" {
		localRoot = strings.TrimSpace(tc.LocalStrmRoot)
	}
	if root115 == "" {
		root115 = "/115/TVSeries"
	}
	if localRoot == "" {
		localRoot = "/data/strm/TV_Series"
	}
	return taskID, strings.TrimRight(root115, "/"), localRoot
}

// State 返回包含刷新后本地集数的完整状态视图。
func (m *Manager) State() StateView {
	cfg := m.hooks.GetConfig()
	taskID, root115, localRoot := m.ResolvePaths(cfg)

	m.mu.Lock()
	defer m.mu.Unlock()

	outShows := make([]TrackedSeries, len(m.shows))
	pendingCnt := 0
	for i := range m.shows {
		sh := m.shows[i]
		eps := scanLocalEpisodesForShow(localRoot, sh.FolderName)
		sh.LocalEpisodes = eps
		sh.LocalCount = len(eps)
		if len(eps) > 0 {
			sh.LastEpisode = eps[len(eps)-1]
		}
		// 若待确认列表里的集数已在本地出现，自动标记为已入库
		localSet := make(map[string]bool, len(eps))
		for _, e := range eps {
			localSet[e] = true
		}
		for j := range sh.Pending {
			if sh.Pending[j].Status == "pending" && localSet[sh.Pending[j].EpCode] {
				sh.Pending[j].Status = "submitted"
			}
			if sh.Pending[j].Status == "pending" {
				pendingCnt++
			}
		}
		outShows[i] = sh
	}

	return StateView{
		Config:        cfg.TVTracker,
		TargetTaskID:  taskID,
		TargetRoot115: root115,
		LocalStrmRoot: localRoot,
		Shows:         outShows,
		PendingCount:  pendingCnt,
		LastCheckAt:   m.lastCheckAt,
	}
}

// ScanLibrary 扫描本地 TV Series 目录中的所有剧集文件夹，供用户一键勾选加入追剧。
func (m *Manager) ScanLibrary() []LibraryShow {
	cfg := m.hooks.GetConfig()
	_, _, localRoot := m.ResolvePaths(cfg)

	ents, err := os.ReadDir(localRoot)
	if err != nil {
		return nil
	}

	m.mu.Lock()
	trackedFolder := map[string]bool{}
	for _, s := range m.shows {
		trackedFolder[strings.ToLower(strings.TrimSpace(s.FolderName))] = true
	}
	m.mu.Unlock()

	out := make([]LibraryShow, 0, len(ents))
	for _, ent := range ents {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		fname := ent.Name()
		eps := scanLocalEpisodesForShow(localRoot, fname)
		title, season := parseFolderShowMeta(fname, eps)
		lastEp := ""
		if len(eps) > 0 {
			lastEp = eps[len(eps)-1]
		}
		out = append(out, LibraryShow{
			FolderName:    fname,
			Title:         title,
			Season:        season,
			LocalEpisodes: eps,
			LocalCount:    len(eps),
			LastEpisode:   lastEp,
			Tracked:       trackedFolder[strings.ToLower(fname)],
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out
}

// AddShow 新增一部追更美剧；若只提供剧名/文件夹名，自动解析英文原名与 IMDB ID。
func (m *Manager) AddShow(ctx context.Context, req AddShowRequest) (*TrackedSeries, error) {
	q := strings.TrimSpace(req.Query)
	title := strings.TrimSpace(req.Title)
	eng := strings.TrimSpace(req.EnglishTitle)
	imdb := strings.TrimSpace(req.IMDBID)
	folder := strings.TrimSpace(req.FolderName)

	if title == "" {
		title = q
	}
	if title == "" && folder != "" {
		title, _ = parseFolderShowMeta(folder, nil)
	}
	if title == "" && eng != "" {
		title = eng
	}
	if title == "" {
		return nil, fmt.Errorf("请输入美剧名称或 IMDB 编号")
	}

	// 自动解析 IMDB ID 与英文原名（提升海盗湾 + EZTV 命中率）
	lookup := q
	if lookup == "" {
		lookup = title
	}
	if imdb == "" || eng == "" {
		mCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		meta := wishlist.ResolveMediaMeta(mCtx, m.hc, lookup)
		cancel()
		if meta != nil {
			if imdb == "" && meta.IMDBID != "" {
				imdb = meta.IMDBID
			}
			if eng == "" && meta.OriginalTitle != "" && hasLatinLetters(meta.OriginalTitle) && !hasHan(meta.OriginalTitle) {
				eng = meta.OriginalTitle
			}
			if title == imdb && meta.Title != "" {
				title = meta.Title
			}
		}
	}
	if eng == "" && hasLatinLetters(title) && !hasHan(title) {
		eng = title
	}

	season := req.Season
	if season < 0 {
		season = 0
	}
	if folder == "" {
		base := eng
		if base == "" {
			base = title
		}
		folder = sanitizeFolderName(base)
		if season > 0 {
			folder = fmt.Sprintf("%s.S%02d", folder, season)
		}
	}

	cfg := m.hooks.GetConfig()
	_, _, localRoot := m.ResolvePaths(cfg)
	localEps := scanLocalEpisodesForShow(localRoot, folder)
	if season == 0 && len(localEps) > 0 {
		if s, _, ok := ParseSeasonEpisode(localEps[len(localEps)-1], 0); ok && s > 0 {
			season = s
		}
	}

	id := makeShowID(folder, imdb, title)
	now := time.Now()
	sh := TrackedSeries{
		ID:            id,
		Title:         title,
		EnglishTitle:  eng,
		IMDBID:        imdb,
		FolderName:    folder,
		Season:        season,
		Quality:       normalizeShowQuality(req.Quality),
		Mode:          normalizeShowMode(req.Mode),
		Enabled:       true,
		LocalEpisodes: localEps,
		LocalCount:    len(localEps),
		AddedAt:       now,
	}
	if len(localEps) > 0 {
		sh.LastEpisode = localEps[len(localEps)-1]
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.shows {
		if m.shows[i].ID == id || strings.EqualFold(m.shows[i].FolderName, folder) {
			return nil, fmt.Errorf("该剧集（%s）已在追更列表中", m.shows[i].Title)
		}
	}
	m.shows = append([]TrackedSeries{sh}, m.shows...)
	m.saveLocked()
	return &sh, nil
}

// UpdateShow 更新单部美剧的追更设置（模式、画质、季号、目录、开关等）。
func (m *Manager) UpdateShow(id string, req UpdateShowRequest) (*TrackedSeries, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.shows {
		if m.shows[i].ID != id {
			continue
		}
		if req.Title != nil && strings.TrimSpace(*req.Title) != "" {
			m.shows[i].Title = strings.TrimSpace(*req.Title)
		}
		if req.EnglishTitle != nil {
			m.shows[i].EnglishTitle = strings.TrimSpace(*req.EnglishTitle)
		}
		if req.IMDBID != nil {
			m.shows[i].IMDBID = strings.TrimSpace(*req.IMDBID)
		}
		if req.FolderName != nil && strings.TrimSpace(*req.FolderName) != "" {
			m.shows[i].FolderName = strings.TrimSpace(*req.FolderName)
		}
		if req.Season != nil && *req.Season >= 0 {
			m.shows[i].Season = *req.Season
		}
		if req.Quality != nil {
			m.shows[i].Quality = normalizeShowQuality(*req.Quality)
		}
		if req.Mode != nil {
			m.shows[i].Mode = normalizeShowMode(*req.Mode)
		}
		if req.Enabled != nil {
			m.shows[i].Enabled = *req.Enabled
		}
		m.saveLocked()
		cp := m.shows[i]
		return &cp, true
	}
	return nil, false
}

// RemoveShow 从追更列表移除剧集（绝不删除本地 STRM 或网盘文件）。
func (m *Manager) RemoveShow(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.shows {
		if m.shows[i].ID == id {
			m.shows = append(m.shows[:i], m.shows[i+1:]...)
			m.saveLocked()
			return true
		}
	}
	return false
}

// CheckAll 巡检全部已启用美剧（或当 onlyID 非空时仅巡检指定剧集）。
func (m *Manager) CheckAll(ctx context.Context, onlyID string) (*CheckSummary, error) {
	cfg := m.hooks.GetConfig()
	taskID, root115, localRoot := m.ResolvePaths(cfg)

	m.mu.Lock()
	var targets []TrackedSeries
	for _, s := range m.shows {
		if onlyID != "" {
			if s.ID == onlyID {
				targets = append(targets, s)
			}
			continue
		}
		if s.Enabled {
			targets = append(targets, s)
		}
	}
	m.mu.Unlock()

	sum := &CheckSummary{}
	if len(targets) == 0 {
		sum.Message = "暂无已启用的追更美剧"
		return sum, nil
	}

	type notifyItem struct {
		ShowTitle string
		EpCode    string
		Cand      EpisodeCandidate
		Auto      bool
	}
	var toNotify []notifyItem
	now := time.Now()

	for _, sh := range targets {
		sum.CheckedShows++
		localEps := scanLocalEpisodesForShow(localRoot, sh.FolderName)
		localSet := make(map[string]bool, len(localEps))
		maxLocalSeason := 0
		for _, ep := range localEps {
			localSet[ep] = true
			if s, _, ok := ParseSeasonEpisode(ep, 0); ok && s > maxLocalSeason {
				maxLocalSeason = s
			}
		}

		effQuality := sh.Quality
		if effQuality == "" {
			effQuality = cfg.TVTracker.EffectivePreferQuality()
		}
		effMode := sh.Mode
		if effMode == "" {
			effMode = cfg.TVTracker.EffectiveDefaultMode()
		}
		minSeeds := cfg.TVTracker.EffectiveMinSeeders()

		cands, warns := m.fetchShowCandidates(ctx, cfg, sh, maxLocalSeason)
		if len(warns) > 0 {
			sum.Warnings = append(sum.Warnings, fmt.Sprintf("%s: %s", sh.Title, strings.Join(warns, "; ")))
		}

		grouped := groupAndRankEpisodeCandidates(sh, cands, maxLocalSeason, effQuality, minSeeds)

		// 合并到 show.Pending，并决定推送提醒或自动入库
		m.mu.Lock()
		idx := -1
		for i := range m.shows {
			if m.shows[i].ID == sh.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			m.mu.Unlock()
			continue
		}
		cur := &m.shows[idx]
		cur.LocalEpisodes = localEps
		cur.LocalCount = len(localEps)
		if len(localEps) > 0 {
			cur.LastEpisode = localEps[len(localEps)-1]
		}
		cur.LastCheckAt = &now
		cur.LastError = strings.Join(warns, "; ")

		existingByEp := map[string]int{}
		for j := range cur.Pending {
			// 已落盘的自动标记为 submitted
			if cur.Pending[j].Status == "pending" && localSet[cur.Pending[j].EpCode] {
				cur.Pending[j].Status = "submitted"
			}
			existingByEp[cur.Pending[j].EpCode] = j
		}

		var autoJobs []struct {
			epCode string
			cand   EpisodeCandidate
		}

		epCodes := make([]string, 0, len(grouped))
		for code := range grouped {
			epCodes = append(epCodes, code)
		}
		sort.Strings(epCodes)

		for _, code := range epCodes {
			if localSet[code] {
				continue
			}
			ranked := grouped[code]
			if len(ranked) == 0 {
				continue
			}
			best := ranked[0]
			sNum, eNum, _ := ParseSeasonEpisode(code, 0)

			if exIdx, exists := existingByEp[code]; exists {
				ex := &cur.Pending[exIdx]
				if ex.Status == "submitted" || ex.Status == "ignored" {
					continue
				}
				// 更新更优候选（例如从 1080p 升级为 2160p）
				ex.Best = best
				ex.Candidates = ranked
				if effMode == "auto" {
					autoJobs = append(autoJobs, struct {
						epCode string
						cand   EpisodeCandidate
					}{code, best})
				} else if ex.NotifiedAt == nil {
					toNotify = append(toNotify, notifyItem{ShowTitle: cur.Title, EpCode: code, Cand: best, Auto: false})
					ex.NotifiedAt = &now
				}
				continue
			}

			pe := PendingEpisode{
				EpCode:     code,
				Season:     sNum,
				Episode:    eNum,
				Status:     "pending",
				Best:       best,
				Candidates: ranked,
				FoundAt:    now,
			}
			if effMode == "auto" {
				cur.Pending = append(cur.Pending, pe)
				existingByEp[code] = len(cur.Pending) - 1
				autoJobs = append(autoJobs, struct {
					epCode string
					cand   EpisodeCandidate
				}{code, best})
			} else {
				pe.NotifiedAt = &now
				cur.Pending = append(cur.Pending, pe)
				existingByEp[code] = len(cur.Pending) - 1
				sum.NewPending++
				toNotify = append(toNotify, notifyItem{ShowTitle: cur.Title, EpCode: code, Cand: best, Auto: false})
			}
		}

		sort.Slice(cur.Pending, func(a, b int) bool {
			if cur.Pending[a].Season != cur.Pending[b].Season {
				return cur.Pending[a].Season > cur.Pending[b].Season
			}
			return cur.Pending[a].Episode > cur.Pending[b].Episode
		})
		m.lastCheckAt = &now
		m.saveLocked()
		m.mu.Unlock()

		// 自动模式下依次提交 115 离线/秒存（释放锁后执行网络 I/O）
		for _, job := range autoJobs {
			targetPath := join115Path(root115, sh.FolderName)
			wishItem, err := m.hooks.SubmitWish(ctx, wishlist.SubmitRequest{
				Title:        fmt.Sprintf("%s %s · %s", sh.Title, job.epCode, job.cand.Title),
				Kind:         job.cand.Kind,
				Source:       job.cand.Source,
				URL:          job.cand.URL,
				Password:     job.cand.Password,
				SizeText:     job.cand.SizeText,
				TargetPath:   targetPath,
				TargetTaskID: taskID,
				TargetLabel:  fmt.Sprintf("剧集 (%s)", targetPath),
			})
			if err != nil {
				sum.Warnings = append(sum.Warnings, fmt.Sprintf("%s %s 自动提交失败: %v", sh.Title, job.epCode, err))
				continue
			}
			sum.AutoSubmitted++
			m.mu.Lock()
			for i := range m.shows {
				if m.shows[i].ID == sh.ID {
					for j := range m.shows[i].Pending {
						if m.shows[i].Pending[j].EpCode == job.epCode {
							m.shows[i].Pending[j].Status = "submitted"
							tNow := time.Now()
							m.shows[i].Pending[j].SubmittedAt = &tNow
							m.shows[i].Pending[j].NotifiedAt = &tNow
							if wishItem != nil {
								m.shows[i].Pending[j].WishID = wishItem.ID
							}
						}
					}
				}
			}
			m.saveLocked()
			m.mu.Unlock()
			toNotify = append(toNotify, notifyItem{ShowTitle: sh.Title, EpCode: job.epCode, Cand: job.cand, Auto: true})
		}
	}

	// 汇总发送一次管理员提醒（默认走 Bark，不打扰微信好友；入库 Emby 完成后由 wishlist 自动推 Server酱）
	if len(toNotify) > 0 && notify.HasAnyChannel(cfg.Notify) {
		var plainLines, mdLines []string
		autoCnt, manualCnt := 0, 0
		for _, it := range toNotify {
			tag := "待手动入库"
			if it.Auto {
				tag = "已自动提交115"
				autoCnt++
			} else {
				manualCnt++
			}
			qStr := it.Cand.Quality
			if qStr == "" {
				qStr = "HD"
			}
			extra := []string{qStr, it.Cand.Source}
			if it.Cand.SizeText != "" {
				extra = append(extra, it.Cand.SizeText)
			}
			plainLines = append(plainLines, fmt.Sprintf("· %s %s [%s] (%s)", it.ShowTitle, it.EpCode, tag, strings.Join(extra, "/")))
			mdLines = append(mdLines, fmt.Sprintf("- **%s %s** `%s` · %s", it.ShowTitle, it.EpCode, tag, strings.Join(extra, " · ")))
		}
		title := fmt.Sprintf("📺 美剧更新提醒（%d 集新资源）", len(toNotify))
		if autoCnt > 0 && manualCnt == 0 {
			title = fmt.Sprintf("📺 美剧已自动提交 115（%d 集）", autoCnt)
		}
		scope := notify.ScopeAll
		if notify.HasAdminChannel(cfg.Notify) {
			scope = notify.ScopeAdmin
		}
		res := notify.Send(ctx, m.notifyHC, cfg.Notify, notify.Message{
			Title:    title,
			Body:     strings.Join(plainLines, "\n"),
			Markdown: strings.Join(mdLines, "\n"),
			URL:      cfg.Notify.PublicURL,
			Group:    "strm-gen-tv",
			Scope:    scope,
		})
		if notify.AnyOK(res) {
			sum.NotifiedCount = len(toNotify)
		} else if errStr := notify.FormatErrors(res); errStr != "" {
			sum.Warnings = append(sum.Warnings, "推送失败: "+errStr)
		}
	}

	sum.Message = fmt.Sprintf("巡检 %d 部美剧：新发现 %d 集待入库，自动提交 %d 集", sum.CheckedShows, sum.NewPending, sum.AutoSubmitted)
	if m.log != nil {
		m.log.Info("美剧 4K 追更巡检完成", "shows", sum.CheckedShows, "new_pending", sum.NewPending, "auto_submitted", sum.AutoSubmitted)
	}
	return sum, nil
}

// SubmitPendingEpisode 手动将一条待确认剧集提交到 115 离线/秒存。
func (m *Manager) SubmitPendingEpisode(ctx context.Context, showID, epCode string, candIdx int) (*wishlist.WishItem, error) {
	cfg := m.hooks.GetConfig()
	taskID, root115, _ := m.ResolvePaths(cfg)

	m.mu.Lock()
	var sh TrackedSeries
	var cand EpisodeCandidate
	found := false
	for i := range m.shows {
		if m.shows[i].ID != showID {
			continue
		}
		sh = m.shows[i]
		for j := range m.shows[i].Pending {
			if strings.EqualFold(m.shows[i].Pending[j].EpCode, epCode) {
				pe := m.shows[i].Pending[j]
				cand = pe.Best
				if candIdx >= 0 && candIdx < len(pe.Candidates) {
					cand = pe.Candidates[candIdx]
				}
				found = true
				break
			}
		}
		break
	}
	m.mu.Unlock()

	if !found || cand.URL == "" {
		return nil, fmt.Errorf("未找到待入库剧集 %s", epCode)
	}

	targetPath := join115Path(root115, sh.FolderName)
	item, err := m.hooks.SubmitWish(ctx, wishlist.SubmitRequest{
		Title:        fmt.Sprintf("%s %s · %s", sh.Title, strings.ToUpper(epCode), cand.Title),
		Kind:         cand.Kind,
		Source:       cand.Source,
		URL:          cand.URL,
		Password:     cand.Password,
		SizeText:     cand.SizeText,
		TargetPath:   targetPath,
		TargetTaskID: taskID,
		TargetLabel:  fmt.Sprintf("剧集 (%s)", targetPath),
	})
	if err != nil {
		return nil, err
	}

	now := time.Now()
	m.mu.Lock()
	for i := range m.shows {
		if m.shows[i].ID == showID {
			for j := range m.shows[i].Pending {
				if strings.EqualFold(m.shows[i].Pending[j].EpCode, epCode) {
					m.shows[i].Pending[j].Status = "submitted"
					m.shows[i].Pending[j].SubmittedAt = &now
					if item != nil {
						m.shows[i].Pending[j].WishID = item.ID
					}
				}
			}
		}
	}
	m.saveLocked()
	m.mu.Unlock()
	return item, nil
}

// IgnorePendingEpisode 忽略某条待确认更新。
func (m *Manager) IgnorePendingEpisode(showID, epCode string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.shows {
		if m.shows[i].ID == showID {
			for j := range m.shows[i].Pending {
				if strings.EqualFold(m.shows[i].Pending[j].EpCode, epCode) {
					m.shows[i].Pending[j].Status = "ignored"
					m.saveLocked()
					return true
				}
			}
		}
	}
	return false
}

// --- 多源并发抓取（海盗湾 TPB + EZTV + PanSou）---

func (m *Manager) fetchShowCandidates(ctx context.Context, cfg config.Config, sh TrackedSeries, maxLocalSeason int) ([]EpisodeCandidate, []string) {
	var (
		mu    sync.Mutex
		all   []EpisodeCandidate
		warns []string
		wg    sync.WaitGroup
	)
	add := func(items []EpisodeCandidate, warn string) {
		mu.Lock()
		all = append(all, items...)
		if warn != "" {
			warns = append(warns, warn)
		}
		mu.Unlock()
	}

	tpbBase := m.tpbBaseURL
	if tpbBase == "" {
		tpbBase = "https://apibay.org"
	}
	eztvBase := m.eztvBaseURL
	if eztvBase == "" {
		eztvBase = "https://eztvx.to"
	}

	targetSeason := sh.Season
	if targetSeason == 0 {
		targetSeason = maxLocalSeason
	}

	// 1. 海盗湾 TPB（IMDB cat=200 全视频 + 4K 美剧专属 cat=212 + 英文剧名+季号三路并发，确保不漏 2160p UHD 剧集）
	if sh.IMDBID != "" || sh.EnglishTitle != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			type tpbJob struct{ q, cat string }
			var jobs []tpbJob
			if sh.IMDBID != "" {
				jobs = append(jobs, tpbJob{q: sh.IMDBID, cat: "200"})
			}
			if sh.EnglishTitle != "" {
				// 显式查 cat=212（UHD/4K TV Shows，例如 Harry.Potter.S01E01.2160p.HMAX.WEB-DL...）
				jobs = append(jobs, tpbJob{q: sh.EnglishTitle, cat: "212"})
				q := sh.EnglishTitle
				if targetSeason > 0 {
					q = fmt.Sprintf("%s S%02d", sh.EnglishTitle, targetSeason)
				}
				jobs = append(jobs, tpbJob{q: q, cat: "200"})
			}
			var (
				tMu     sync.Mutex
				tpbItems []EpisodeCandidate
				lastErr error
				okAny   bool
				tWG     sync.WaitGroup
			)
			for _, jb := range jobs {
				jb := jb
				tWG.Add(1)
				go func() {
					defer tWG.Done()
					cCtx, cancel := context.WithTimeout(ctx, 16*time.Second)
					items, err := fetchTPBTV(cCtx, m.hc, tpbBase, jb.q, jb.cat)
					cancel()
					tMu.Lock()
					if err != nil {
						lastErr = err
					} else {
						okAny = true
						tpbItems = append(tpbItems, items...)
					}
					tMu.Unlock()
				}()
			}
			tWG.Wait()
			if !okAny && lastErr != nil {
				add(nil, "海盗湾: "+lastErr.Error())
				return
			}
			add(tpbItems, "")
		}()
	}

	// 2. EZTV（按 IMDB ID 查结构化单集）
	if sh.IMDBID != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
			defer cancel()
			items, err := fetchEZTVShow(cCtx, m.hc, eztvBase, sh.IMDBID)
			if err != nil {
				add(nil, "EZTV: "+err.Error())
				return
			}
			add(items, "")
		}()
	}

	// 3. PanSou（115 秒存 + 中文磁力，优先抓带中字的 4K 单集）
	if psURL := strings.TrimRight(strings.TrimSpace(cfg.Wishlist.PanSouURL), "/"); psURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := sh.Title
			if targetSeason > 0 {
				q = fmt.Sprintf("%s S%02d", sh.Title, targetSeason)
			}
			cCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
			defer cancel()
			items, err := fetchPanSouTV(cCtx, m.hc, psURL, q)
			if err != nil {
				return // PanSou 仅作加分补全源，不刷屏告警
			}
			add(items, "")
		}()
	}

	wg.Wait()
	return all, warns
}

func fetchTPBTV(ctx context.Context, hc *http.Client, baseURL, query, cat string) ([]EpisodeCandidate, error) {
	endpoint := fmt.Sprintf("%s/q.php?q=%s&cat=%s", strings.TrimRight(baseURL, "/"), url.QueryEscape(query), url.QueryEscape(cat))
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
	out := make([]EpisodeCandidate, 0, len(raw))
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
			tags = append(tags, "VIP")
		}
		pub := ""
		if ts, err := strconv.ParseInt(it.Added, 10, 64); err == nil && ts > 0 {
			pub = time.Unix(ts, 0).Format("2006-01-02")
		}
		out = append(out, EpisodeCandidate{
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

func fetchEZTVShow(ctx context.Context, hc *http.Client, baseURL, imdbID string) ([]EpisodeCandidate, error) {
	numID := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(imdbID)), "tt")
	if numID == "" {
		return nil, nil
	}
	endpoint := fmt.Sprintf("%s/api/get-torrents?imdb_id=%s&limit=60&page=1", strings.TrimRight(baseURL, "/"), url.QueryEscape(numID))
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
			Title     string `json:"title"`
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
	out := make([]EpisodeCandidate, 0, len(parsed.Torrents))
	for _, it := range parsed.Torrents {
		if it.MagnetURL == "" {
			continue
		}
		name := strings.TrimSpace(it.Filename)
		if name == "" {
			name = strings.TrimSpace(it.Title)
		}
		sz, _ := strconv.ParseInt(it.SizeBytes, 10, 64)
		pub := ""
		if it.Released > 0 {
			pub = time.Unix(it.Released, 0).Format("2006-01-02")
		}
		out = append(out, EpisodeCandidate{
			Kind:        "magnet",
			Source:      "EZTV 美剧",
			SourceGroup: "eztv",
			Title:       name,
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

func fetchPanSouTV(ctx context.Context, hc *http.Client, baseURL, query string) ([]EpisodeCandidate, error) {
	payload, _ := json.Marshal(map[string]any{
		"kw":          query,
		"cloud_types": []string{"115", "magnet"},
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data struct {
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
		return nil, err
	}
	var out []EpisodeCandidate
	for kindKey, list := range parsed.Data.MergedByType {
		k := strings.ToLower(kindKey)
		if k != "115" && k != "magnet" {
			continue
		}
		for _, it := range list {
			u := strings.TrimSpace(it.URL)
			if u == "" {
				continue
			}
			title := strings.TrimSpace(it.Note)
			if idx := strings.IndexAny(title, "\r\n"); idx > 0 {
				title = strings.TrimSpace(title[:idx])
			}
			srcLabel := "中文磁力"
			srcGroup := "cn_magnet"
			if k == "115" {
				srcLabel = "115秒存"
				srcGroup = "pan115"
			}
			pub := ""
			if len(it.Datetime) >= 10 {
				pub = it.Datetime[:10]
			}
			out = append(out, EpisodeCandidate{
				Kind:        k,
				Source:      srcLabel,
				SourceGroup: srcGroup,
				Title:       title,
				URL:         u,
				Password:    strings.TrimSpace(it.Password),
				InfoHash:    cloud115.ExtractInfoHash(u),
				PublishTime: pub,
			})
		}
	}
	return out, nil
}

// --- 集数解析、目录扫描与候选评分 ---

var (
	reSEStandard = regexp.MustCompile(`(?i)\bS(\d{1,2})[.\s_-]?E(\d{1,3})\b`)
	reSEMulti    = regexp.MustCompile(`(?i)\bS(\d{1,2})[.\s_-]?E(\d{1,3})\s*[-~]\s*E?(\d{1,3})\b`)
	reSExFormat  = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reEpOnly     = regexp.MustCompile(`(?i)(?:\bEP?|第)\s*0?(\d{1,3})(?:\b|集)`)
	reSeasonOnly = regexp.MustCompile(`(?i)(?:\bS0?(\d{1,2})\b|\bSeason\s*0?(\d{1,2})\b|\bSezon\s*0?(\d{1,2})\b|第\s*(\d{1,2})\s*季)`)
	reJunkTV     = regexp.MustCompile(`(?i)\b(cam|ts|hdcam|telesync|sample|trailer|teaser)\b|\.exe$|\.zip$|\.rar$`)
	reFolderCut  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(（])(?:S\d{1,2}|Season\s*\d+|Sezon\s*\d+|2160p|1080p|720p|4k|web-?dl|webrip|blu-?ray|hdr|dv|h\.?265|x265|19\d{2}|20[0-3]\d)(?:$|[\s._\-\]\)）])`)
)

// ParseSeasonEpisode 从文件名或种子标题提取单集季/集号（如 S02E06 -> (2, 6, true)）。
func ParseSeasonEpisode(name string, defaultSeason int) (season, episode int, ok bool) {
	if m := reSEStandard.FindStringSubmatch(name); len(m) == 3 {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		if s > 0 && e > 0 {
			return s, e, true
		}
	}
	if m := reSExFormat.FindStringSubmatch(name); len(m) == 3 {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		if s > 0 && e > 0 && s <= 30 {
			return s, e, true
		}
	}
	if defaultSeason > 0 {
		if m := reEpOnly.FindStringSubmatch(name); len(m) == 2 {
			e, _ := strconv.Atoi(m[1])
			if e > 0 && e <= 200 {
				return defaultSeason, e, true
			}
		}
	}
	return 0, 0, false
}

// FormatEpCode 格式化为标准 S02E06 编码。
func FormatEpCode(season, episode int) string {
	return fmt.Sprintf("S%02dE%02d", season, episode)
}

func detectSeasonFromName(name string) int {
	if m := reSeasonOnly.FindStringSubmatch(name); len(m) >= 5 {
		for _, g := range m[1:] {
			if g != "" {
				if v, err := strconv.Atoi(g); err == nil && v > 0 {
					return v
				}
			}
		}
	}
	return 0
}

func scanLocalEpisodesForShow(localRoot, folderName string) []string {
	if localRoot == "" || folderName == "" {
		return nil
	}
	dir := filepath.Join(localRoot, folderName)
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	defSeason := detectSeasonFromName(folderName)
	seen := map[string]bool{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			if rel != "." && strings.Count(rel, string(filepath.Separator)) >= 2 {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".strm" && ext != ".mkv" && ext != ".mp4" && ext != ".ts" {
			return nil
		}
		curDef := defSeason
		if parentS := detectSeasonFromName(filepath.Base(filepath.Dir(p))); parentS > 0 {
			curDef = parentS
		}
		if s, e, ok := ParseSeasonEpisode(d.Name(), curDef); ok {
			seen[FormatEpCode(s, e)] = true
		}
		return nil
	})
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func parseFolderShowMeta(folder string, eps []string) (title string, season int) {
	season = detectSeasonFromName(folder)
	if season == 0 && len(eps) > 0 {
		if s, _, ok := ParseSeasonEpisode(eps[len(eps)-1], 0); ok {
			season = s
		}
	}
	clean := folder
	// 去除中括号广告/集数前缀
	clean = regexp.MustCompile(`\[[^\]]*\]|【[^】]*】`).ReplaceAllString(clean, " ")
	if loc := reFolderCut.FindStringIndex(clean); loc != nil && loc[0] > 1 {
		clean = clean[:loc[0]]
	}
	clean = strings.NewReplacer(".", " ", "_", " ").Replace(clean)
	clean = strings.Join(strings.Fields(clean), " ")
	clean = strings.Trim(clean, " -–—·:：")
	if clean == "" {
		clean = folder
	}
	return clean, season
}

func groupAndRankEpisodeCandidates(sh TrackedSeries, raw []EpisodeCandidate, maxLocalSeason int, preferQuality string, minSeeders int) map[string][]EpisodeCandidate {
	targetSeason := sh.Season
	if targetSeason == 0 {
		targetSeason = maxLocalSeason
	}

	type parsedCand struct {
		season  int
		episode int
		cand    EpisodeCandidate
	}
	var valid []parsedCand
	maxFoundSeason := 0

	for _, c := range raw {
		if reJunkTV.MatchString(c.Title) {
			continue
		}
		// 多集打包（S01E01-E08）不作为单集追更条目
		if reSEMulti.MatchString(c.Title) {
			continue
		}
		s, e, ok := ParseSeasonEpisode(c.Title, 0)
		if !ok || s <= 0 || e <= 0 {
			continue
		}
		isVIP := false
		for _, tg := range c.Tags {
			if tg == "VIP" {
				isVIP = true
				break
			}
		}
		// TPB 新发 4K VIP 剧集（cat=212）常被 apibay 报 0 做种但实际可秒离，放行 VIP 认证源
		if c.Kind != "115" && !isVIP && c.Seeders < minSeeders {
			continue
		}
		if !matchesShowTitle(c.Title, sh) {
			continue
		}
		qual, qScore := scoreCandidateQuality(c.Title, preferQuality)
		if qScore < 0 {
			continue
		}
		c.Quality = qual
		c.Score = qScore + scoreCandidateExtras(&c)
		if s > maxFoundSeason {
			maxFoundSeason = s
		}
		valid = append(valid, parsedCand{season: s, episode: e, cand: c})
	}

	// 若未指定季号且本地也无季号，自动锁定发现的最新一季
	if targetSeason == 0 {
		targetSeason = maxFoundSeason
	}

	grouped := map[string][]EpisodeCandidate{}
	seenKey := map[string]bool{}
	for _, p := range valid {
		if sh.Season > 0 && p.season != sh.Season {
			continue
		}
		if sh.Season == 0 && targetSeason > 0 && p.season < targetSeason {
			continue
		}
		code := FormatEpCode(p.season, p.episode)
		dedup := code + "|" + strings.ToLower(p.cand.InfoHash)
		if p.cand.InfoHash == "" {
			dedup = code + "|" + strings.ToLower(p.cand.URL)
		}
		if seenKey[dedup] {
			continue
		}
		seenKey[dedup] = true
		grouped[code] = append(grouped[code], p.cand)
	}

	for code, list := range grouped {
		sort.Slice(list, func(i, j int) bool {
			if list[i].Score != list[j].Score {
				return list[i].Score > list[j].Score
			}
			return list[i].Seeders > list[j].Seeders
		})
		if len(list) > 5 {
			list = list[:5]
		}
		grouped[code] = list
	}
	return grouped
}

func scoreCandidateQuality(title, prefer string) (quality string, score int) {
	low := strings.ToLower(title)
	is4K := strings.Contains(low, "2160p") || strings.Contains(low, "4k") || strings.Contains(low, "uhd")
	is1080 := strings.Contains(low, "1080p")
	is720 := strings.Contains(low, "720p")

	switch prefer {
	case "2160p_only":
		if !is4K {
			return "", -1
		}
		return "2160p", 400
	case "1080p":
		if is1080 {
			return "1080p", 300
		}
		if is4K {
			return "2160p", 240
		}
		if is720 {
			return "720p", 80
		}
		return "", -1
	default: // "2160p"（4K优先，可回退1080p）
		if is4K {
			return "2160p", 400
		}
		if is1080 {
			return "1080p", 200
		}
		if is720 {
			return "720p", 60
		}
		return "", -1
	}
}

func scoreCandidateExtras(c *EpisodeCandidate) int {
	low := strings.ToLower(c.Title)
	score := 0
	if c.Kind == "115" {
		score += 140
		c.Tags = appendUnique(c.Tags, "115秒存")
	}
	if strings.Contains(low, "dv") || strings.Contains(low, "dovi") || strings.Contains(low, "dolby.vision") || strings.Contains(c.Title, "杜比") {
		score += 35
		c.Tags = appendUnique(c.Tags, "杜比视界")
	}
	if strings.Contains(low, "hdr") {
		score += 25
		c.Tags = appendUnique(c.Tags, "HDR")
	}
	if strings.Contains(low, "web-dl") || strings.Contains(low, "webdl") || strings.Contains(low, "bluray") {
		score += 25
	}
	if strings.Contains(low, "atmos") {
		score += 10
	}
	if strings.Contains(c.Title, "中字") || strings.Contains(c.Title, "简繁") || strings.Contains(c.Title, "双语") {
		score += 70
		c.Tags = appendUnique(c.Tags, "中字")
	}
	for _, tg := range c.Tags {
		if tg == "VIP" {
			score += 20
		}
	}
	seedBonus := c.Seeders
	if seedBonus > 100 {
		seedBonus = 100
	}
	score += seedBonus
	return score
}

func matchesShowTitle(candTitle string, sh TrackedSeries) bool {
	normCand := normalizeTokens(candTitle)
	if sh.EnglishTitle != "" {
		tokens := significantWords(sh.EnglishTitle)
		if len(tokens) > 0 {
			matched := 0
			for _, tk := range tokens {
				if strings.Contains(normCand, tk) {
					matched++
				}
			}
			if matched == len(tokens) || (len(tokens) >= 3 && matched >= len(tokens)-1) {
				return true
			}
		}
	}
	if sh.Title != "" && hasHan(sh.Title) {
		if strings.Contains(strings.ToLower(candTitle), strings.ToLower(strings.TrimSpace(sh.Title))) {
			return true
		}
	}
	// 无英文名时回退 Title 英文词匹配
	if sh.EnglishTitle == "" && sh.Title != "" {
		tokens := significantWords(sh.Title)
		if len(tokens) > 0 {
			matched := 0
			for _, tk := range tokens {
				if strings.Contains(normCand, tk) {
					matched++
				}
			}
			return matched == len(tokens)
		}
	}
	return false
}

func normalizeTokens(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return " " + strings.Join(strings.Fields(b.String()), " ") + " "
}

func significantWords(s string) []string {
	stop := map[string]bool{"the": true, "a": true, "an": true, "of": true, "and": true, "in": true, "to": true}
	raw := strings.Fields(normalizeTokens(s))
	var out []string
	for _, w := range raw {
		if len(w) <= 1 {
			continue
		}
		if stop[w] && len(raw) > 2 {
			continue
		}
		out = append(out, " "+w+" ")
	}
	if len(out) == 0 && len(raw) > 0 {
		for _, w := range raw {
			out = append(out, " "+w+" ")
		}
	}
	return out
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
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

func sanitizeFolderName(name string) string {
	s := strings.TrimSpace(name)
	s = strings.NewReplacer("/", " ", "\\", " ", ":", " ", "*", "", "?", "", "\"", "", "<", "", ">", "", "|", "").Replace(s)
	s = strings.Join(strings.Fields(s), ".")
	if s == "" {
		return "Show"
	}
	return s
}

func makeShowID(folder, imdb, title string) string {
	h := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(folder) + "|" + strings.TrimSpace(imdb) + "|" + strings.TrimSpace(title))))
	return "tv_" + hex.EncodeToString(h[:6])
}

func normalizeShowQuality(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "2160p", "2160p_only", "1080p":
		return strings.ToLower(strings.TrimSpace(q))
	default:
		return ""
	}
}

func normalizeShowMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "notify", "auto":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return ""
	}
}

func join115Path(root, folder string) string {
	root = strings.TrimRight(strings.TrimSpace(root), "/")
	folder = strings.Trim(strings.TrimSpace(folder), "/")
	if folder == "" {
		return root
	}
	return path.Join(root, folder)
}
