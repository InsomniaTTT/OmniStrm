package tvbox

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"strm-gen/internal/config"
	"strm-gen/internal/source"
	"strm-gen/internal/wishlist"
)

// TrackedShow 记录已入库到 reality TV 的一部综艺或剧集（只增不删，支持自动追更与手动移除）。
type TrackedShow struct {
	Key          string    `json:"key"` // "<site_key>:<vod_id>"
	SiteKey      string    `json:"site_key"`
	SiteName     string    `json:"site_name"`
	VodID        string    `json:"vod_id"`
	Title        string    `json:"title"`
	TypeName     string    `json:"type_name"`
	Year         string    `json:"year,omitempty"`
	Area         string    `json:"area,omitempty"`
	Pic          string    `json:"pic,omitempty"`
	Remarks      string    `json:"remarks,omitempty"`
	FolderName   string    `json:"folder_name"`
	EpisodeCount int       `json:"episode_count"`
	AutoFollow   bool      `json:"auto_follow"`
	AddedBy      string    `json:"added_by"` // "manual" | "auto_sync"
	CreatedAt    time.Time `json:"created_at"`
	LastSyncAt   time.Time `json:"last_sync_at"`
}

// SyncSummary 汇总一次追更或最新综艺自动同步的产出结果。
type SyncSummary struct {
	CheckedShows int `json:"checked_shows"`
	AddedShows   int `json:"added_shows"`
	NewEpisodes  int `json:"new_episodes"`
}

// Hooks 解耦 tvbox 管理器与 app 核心。
type Hooks interface {
	GetConfig() config.Config
	RefreshEmby(ctx context.Context) error
	OnIngestDone(ctx context.Context, item wishlist.WishItem)
}

type cachedEpList struct {
	episodes []Episode
	expires  time.Time
}

// Manager 管理 reality TV 采集源检索、内置 M3U8 去广告代理、追更列表持久化与定时自动同步。
type Manager struct {
	storePath string
	hooks     Hooks
	log       *slog.Logger
	hc        *http.Client

	mu    sync.Mutex
	shows map[string]*TrackedShow

	epMu    sync.Mutex
	epCache map[string]cachedEpList

	syncMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewManager 创建 TVBox 追剧管理器并启动定时追更与自动同步协程。
func NewManager(storePath string, hooks Hooks, log *slog.Logger) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		storePath: storePath,
		hooks:     hooks,
		log:       log,
		hc:        wishlist.NewIPv4HTTPClient(15 * time.Second),
		shows:     map[string]*TrackedShow{},
		epCache:   map[string]cachedEpList{},
		ctx:       ctx,
		cancel:    cancel,
	}
	m.load()
	m.wg.Add(1)
	go m.bgLoop()
	return m
}

// Close 停止后台定时追更协程。
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
}

// EffectiveSites 返回当前生效的 TVBox 采集源列表（若未配置则使用内置实测可用的 7 源默认列表）。
func (m *Manager) EffectiveSites() []config.TVBoxSite {
	cfg := m.hooks.GetConfig()
	if len(cfg.TVBox.Sites) > 0 {
		return cfg.TVBox.Sites
	}
	return DefaultSites()
}

// EffectiveTargetDir 返回 reality TV 的本地 STRM 输出目录。
func (m *Manager) EffectiveTargetDir() string {
	cfg := m.hooks.GetConfig()
	if d := strings.TrimSpace(cfg.TVBox.TargetDir); d != "" {
		return filepath.Clean(d)
	}
	return "/data/strm/reality TV"
}

// EffectiveSecret 返回内置 M3U8 代理签名密钥（自动派生自配置，无需用户手工填写）。
func (m *Manager) EffectiveSecret() string {
	cfg := m.hooks.GetConfig()
	if s := strings.TrimSpace(cfg.TVBox.ProxySecret); s != "" {
		return s
	}
	if h := strings.TrimSpace(cfg.Server.Auth.PasswordHash); h != "" {
		return "tvbox:" + h
	}
	if tk := strings.TrimSpace(cfg.Alist.Token); tk != "" {
		return "tvbox:" + tk
	}
	return "strm-gen-tvbox-default-secret"
}

// Search 并发搜索全部已启用的 TVBox JSON 采集源。
func (m *Manager) Search(ctx context.Context, keyword string) ([]VodItem, []string) {
	return SearchAllSites(ctx, m.hc, m.EffectiveSites(), keyword)
}

// ImportSites 从开源 TVBox JSON 订阅链接解析苹果 CMS 源列表。
func (m *Manager) ImportSites(ctx context.Context, configURL string) ([]config.TVBoxSite, error) {
	return ImportFromTVBoxConfig(ctx, m.hc, configURL)
}

// TestSite 测试单个采集源连通性。
func (m *Manager) TestSite(ctx context.Context, site config.TVBoxSite) (int, error) {
	return TestSite(ctx, m.hc, site)
}

// ListTracked 返回按最近更新时间倒序排列的所有已入库追剧列表。
func (m *Manager) ListTracked() []TrackedShow {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]TrackedShow, 0, len(m.shows))
	for _, s := range m.shows {
		out = append(out, *s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].LastSyncAt.After(out[j].LastSyncAt)
	})
	return out
}

// AddByID 手动按站点与 vod_id 拉取剧集详情并立即生成 Emby 规范目录（tvshow.nfo + poster.jpg + Season 1/*.strm & .nfo）。
func (m *Manager) AddByID(ctx context.Context, siteKey, vodID string, autoFollow bool) (*TrackedShow, int, error) {
	site, ok := m.findSite(siteKey)
	if !ok {
		return nil, 0, fmt.Errorf("未找到采集源 %q", siteKey)
	}
	vod, err := FetchDetail(ctx, m.hc, site, vodID)
	if err != nil {
		return nil, 0, err
	}
	show, newEps, err := m.writeShowToDisk(ctx, *vod, autoFollow, "manual")
	if err != nil {
		return nil, 0, err
	}
	if newEps > 0 {
		go func(sh TrackedShow, added int) {
			m.triggerEmbyRefresh()
			nCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			title := sh.Title
			if sh.EpisodeCount > 0 {
				title = fmt.Sprintf("%s（%d 集/期）", sh.Title, sh.EpisodeCount)
			}
			m.hooks.OnIngestDone(nCtx, wishlist.WishItem{
				Title:       title,
				Source:      "manual",
				TargetLabel: "综艺追剧 (reality TV)",
				TargetPath:  m.EffectiveTargetDir(),
				SizeText:    sh.Remarks,
			})
		}(*show, newEps)
	}
	return show, newEps, nil
}

// SetFollow 切换单部剧集的自动追更开关。
func (m *Manager) SetFollow(key string, follow bool) (*TrackedShow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.shows[key]
	if !ok {
		return nil, false
	}
	s.AutoFollow = follow
	m.saveLocked()
	cp := *s
	return &cp, true
}

// RemoveShow 手动移除已入库剧集（绝不自动清理；仅在用户主动操作时移除，deleteFiles=true 时同时删除本地目录并刷新 Emby）。
func (m *Manager) RemoveShow(key string, deleteFiles bool) error {
	m.mu.Lock()
	s, ok := m.shows[key]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("未找到该剧集记录")
	}
	folder := s.FolderName
	delete(m.shows, key)
	m.saveLocked()
	m.mu.Unlock()

	if deleteFiles && folder != "" {
		root := filepath.Clean(m.EffectiveTargetDir())
		target := filepath.Join(root, folder)
		rel, err := filepath.Rel(root, target)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			_ = os.RemoveAll(target)
			go m.triggerEmbyRefresh()
		}
	}
	return nil
}

// SyncNow 手动或定时执行：1) 为所有追更中的剧集补新集；2) 若开启 auto_sync，则自动同步最新热门综艺/剧集前 N 部（只增不删）。
func (m *Manager) SyncNow(ctx context.Context, includeAutoLatest bool) (*SyncSummary, error) {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()

	sum := &SyncSummary{}
	cfg := m.hooks.GetConfig()

	// 1. 按站点批量追更已有剧集的新更新集数（一次请求查 20 部，避免逐部串行耗时）
	tracked := m.ListTracked()
	bySite := map[string][]*TrackedShow{}
	for _, s := range tracked {
		if !s.AutoFollow {
			continue
		}
		sc := s
		bySite[s.SiteKey] = append(bySite[s.SiteKey], &sc)
	}
	checkedKeys := map[string]bool{}
	for siteKey, list := range bySite {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		site, ok := m.findSite(siteKey)
		if !ok {
			continue
		}
		ids := make([]string, 0, len(list))
		byID := make(map[string]*TrackedShow, len(list))
		for _, s := range list {
			ids = append(ids, s.VodID)
			byID[s.VodID] = s
			sum.CheckedShows++
		}
		batchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		vods, err := FetchDetailsBatch(batchCtx, m.hc, site, ids)
		cancel()
		if err != nil {
			m.log.Debug("TVBox 批量追更检查失败", "site", site.Name, "err", err)
			continue
		}
		for _, vod := range vods {
			s := byID[vod.VodID]
			if s == nil {
				continue
			}
			checkedKeys[s.Key] = true
			updatedShow, addedEps, wErr := m.writeShowToDisk(ctx, vod, s.AutoFollow, s.AddedBy)
			if wErr == nil && addedEps > 0 {
				sum.NewEpisodes += addedEps
				m.log.Info("TVBox 追更发现新集", "show", s.Title, "new_eps", addedEps)
				if s.AddedBy == "manual" && updatedShow != nil {
					go func(sh TrackedShow, added int) {
						m.triggerEmbyRefresh()
						nCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
						defer cancel()
						m.hooks.OnIngestDone(nCtx, wishlist.WishItem{
							Title:       fmt.Sprintf("%s（新增 %d 期）", sh.Title, added),
							Source:      "auto_follow",
							TargetLabel: "综艺追剧 (reality TV)",
							TargetPath:  m.EffectiveTargetDir(),
							SizeText:    sh.Remarks,
						})
					}(*updatedShow, addedEps)
				}
			}
		}
	}

	// 2. 自动同步最新热门综艺/指定分类前 N 部（严格只增不删，永不自动删除旧剧）
	if includeAutoLatest && cfg.TVBox.AutoSync.Enable {
		cats := cfg.TVBox.AutoSync.Categories
		if len(cats) == 0 {
			cats = DefaultAutoSyncCategories()
		}
		limit := cfg.TVBox.AutoSync.Limit
		if limit <= 0 {
			limit = 30
		}
		hours := cfg.TVBox.AutoSync.RecentHours
		if hours <= 0 {
			hours = 168 // 最近 7 天更新
		}

		// 已入库的规范化片名集合，避免同一部综艺从魔都和红牛重复建两个目录
		existingTitles := map[string]bool{}
		m.mu.Lock()
		for _, s := range m.shows {
			existingTitles[normTitleKey(s.Title)] = true
		}
		m.mu.Unlock()

		syncedThisRound := 0
		for _, site := range m.EffectiveSites() {
			if !site.Enabled || syncedThisRound >= limit {
				continue
			}
			for pg := 1; pg <= 5 && syncedThisRound < limit; pg++ {
				if err := ctx.Err(); err != nil {
					return sum, err
				}
				items, err := ListRecent(ctx, m.hc, site, hours, pg)
				if err != nil || len(items) == 0 {
					break
				}
				for _, vod := range items {
					if syncedThisRound >= limit {
						break
					}
					if !matchAnyCategory(vod.TypeName, cats) {
						continue
					}
					key := showKey(site.Key, vod.VodID)
					normT := normTitleKey(vod.Title)

					m.mu.Lock()
					_, existsKey := m.shows[key]
					m.mu.Unlock()
					if !existsKey && existingTitles[normT] {
						continue // 已有其他源收录同名剧集，跳过重复建目录
					}
					if checkedKeys[key] {
						syncedThisRound++
						continue // 刚在追更阶段检查过，无需重复落盘
					}

					_, addedEps, wErr := m.writeShowToDisk(ctx, vod, true, "auto_sync")
					if wErr != nil {
						continue
					}
					existingTitles[normT] = true
					syncedThisRound++
					if !existsKey {
						sum.AddedShows++
					}
					sum.NewEpisodes += addedEps
				}
			}
			// 若主力源已经采满所需数量，不再重复打备用源
			if syncedThisRound >= limit {
				break
			}
		}
	}

	if sum.AddedShows > 0 || sum.NewEpisodes > 0 {
		m.log.Info("reality TV 同步完成，通知 Emby 刷新媒体库",
			"added_shows", sum.AddedShows, "new_episodes", sum.NewEpisodes)
		go m.triggerEmbyRefresh()
	}
	return sum, nil
}

// ServeCleanM3U8 为内置 /api/vod/m3u8 代理路由提供实时去广告 M3U8 文本。
func (m *Manager) ServeCleanM3U8(ctx context.Context, siteKey, vodID string, epIdx int) (string, int, error) {
	if epIdx <= 0 {
		return "", 0, fmt.Errorf("非法集号 %d", epIdx)
	}
	eps, err := m.getCachedEpisodes(ctx, siteKey, vodID)
	if err != nil {
		return "", 0, err
	}
	if epIdx > len(eps) {
		return "", 0, fmt.Errorf("集号 %d 超出总集数 %d", epIdx, len(eps))
	}
	targetM3U8 := eps[epIdx-1].URL
	return FetchCleanM3U8(ctx, m.hc, targetM3U8)
}

// PreviewEpisodeItem 是试播弹窗分集下拉选项。
type PreviewEpisodeItem struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
}

// PreviewResult 返回单集试播地址与源流诊断信息（供用户入库前确认能否在当前浏览器直播）。
type PreviewResult struct {
	PlayURL       string               `json:"play_url"`
	EpisodeIndex  int                  `json:"episode_index"`
	EpisodeName   string               `json:"episode_name"`
	TotalEpisodes int                  `json:"total_episodes"`
	Episodes      []PreviewEpisodeItem `json:"episodes"`
	AdsStripped   int                  `json:"ads_stripped"`
	Segments      int                  `json:"segments"`
	Encrypted     bool                 `json:"encrypted"`
	TSHost        string               `json:"ts_host,omitempty"`
	Warning       string               `json:"warning,omitempty"`
}

// PreviewEpisode 预检指定集数的 M3U8 清单并返回签名后的同源相对试播链接。
func (m *Manager) PreviewEpisode(ctx context.Context, siteKey, vodID string, epIdx int) (*PreviewResult, error) {
	if epIdx <= 0 {
		epIdx = 1
	}
	eps, err := m.getCachedEpisodes(ctx, siteKey, vodID)
	if err != nil {
		return nil, err
	}
	if len(eps) == 0 {
		return nil, fmt.Errorf("该节目暂无可播放的 M3U8 集数")
	}
	if epIdx > len(eps) {
		epIdx = 1
	}
	cleaned, dropped, err := FetchCleanM3U8(ctx, m.hc, eps[epIdx-1].URL)
	if err != nil {
		return nil, err
	}

	var encrypted bool
	var tsHost, warning string
	segments := 0
	for _, raw := range strings.Split(cleaned, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-KEY:") && !strings.Contains(strings.ToUpper(line), "METHOD=NONE") {
			encrypted = true
		}
		if !strings.HasPrefix(line, "#") {
			segments++
			if tsHost == "" {
				if u, uErr := url.Parse(line); uErr == nil && u.Host != "" {
					tsHost = u.Host
					if portStr := u.Port(); portStr != "" {
						if p, pErr := strconv.Atoi(portStr); pErr == nil && p > 0 && p < 1024 && p != 80 && p != 443 {
							warning = fmt.Sprintf("视频分片使用非标低端口 :%d，部分浏览器（如 Safari）可能拦截", p)
						}
					}
				}
			}
		}
	}

	maxList := len(eps)
	if maxList > 60 {
		maxList = 60
	}
	epItems := make([]PreviewEpisodeItem, 0, maxList)
	for i := 0; i < maxList; i++ {
		epItems = append(epItems, PreviewEpisodeItem{Index: eps[i].Index, Name: eps[i].Name})
	}

	sig := SignPlayParams(m.EffectiveSecret(), siteKey, vodID, epIdx)
	playURL := fmt.Sprintf("/api/vod/play.m3u8?site=%s&id=%s&ep=%d&sig=%s",
		url.QueryEscape(siteKey), url.QueryEscape(vodID), epIdx, sig)

	return &PreviewResult{
		PlayURL:       playURL,
		EpisodeIndex:  epIdx,
		EpisodeName:   eps[epIdx-1].Name,
		TotalEpisodes: len(eps),
		Episodes:      epItems,
		AdsStripped:   dropped,
		Segments:      segments,
		Encrypted:     encrypted,
		TSHost:        tsHost,
		Warning:       warning,
	}, nil
}

func (m *Manager) getCachedEpisodes(ctx context.Context, siteKey, vodID string) ([]Episode, error) {
	key := showKey(siteKey, vodID)
	m.epMu.Lock()
	if ce, ok := m.epCache[key]; ok && time.Now().Before(ce.expires) {
		m.epMu.Unlock()
		return ce.episodes, nil
	}
	m.epMu.Unlock()

	site, ok := m.findSite(siteKey)
	if !ok {
		return nil, fmt.Errorf("未找到采集源 %q", siteKey)
	}
	vod, err := FetchDetail(ctx, m.hc, site, vodID)
	if err != nil {
		return nil, err
	}
	m.epMu.Lock()
	m.epCache[key] = cachedEpList{
		episodes: vod.Episodes,
		expires:  time.Now().Add(30 * time.Minute),
	}
	m.epMu.Unlock()
	return vod.Episodes, nil
}

func (m *Manager) writeShowToDisk(ctx context.Context, vod VodItem, autoFollow bool, addedBy string) (*TrackedShow, int, error) {
	targetRoot := m.EffectiveTargetDir()
	key := showKey(vod.SiteKey, vod.VodID)

	m.mu.Lock()
	existing := m.shows[key]
	folderName := ""
	if existing != nil && existing.FolderName != "" {
		folderName = existing.FolderName
	}
	m.mu.Unlock()

	if folderName == "" {
		folderName = buildSafeShowFolder(vod.Title, vod.Year)
	}

	showDir := filepath.Join(targetRoot, folderName)
	seasonDir := filepath.Join(showDir, "Season 1")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		return nil, 0, fmt.Errorf("创建剧集目录失败: %w", err)
	}

	// 1. 写入 tvshow.nfo（让 Emby 即使对冷门国产综艺也能 100% 识别中文标题、简介与分类）
	nfoPath := filepath.Join(showDir, "tvshow.nfo")
	if _, err := os.Stat(nfoPath); os.IsNotExist(err) {
		_ = writeFileAtomic(nfoPath, buildTVShowNFO(vod))
	}

	// 2. 下载海报封面 poster.jpg（仅首次入库或集数变化时尝试，超时控制在 5s 避免拖慢整轮同步）
	posterPath := filepath.Join(showDir, "poster.jpg")
	if vod.Pic != "" && (existing == nil || existing.EpisodeCount != len(vod.Episodes)) {
		if _, err := os.Stat(posterPath); os.IsNotExist(err) {
			pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = m.downloadPoster(pCtx, vod.Pic, posterPath)
			cancel()
		}
	}

	// 3. 写入每一集 .strm 与对应集名 .nfo（内置去广告代理地址或直链）
	cfg := m.hooks.GetConfig()
	useDirect := strings.EqualFold(strings.TrimSpace(cfg.TVBox.ProxyMode), "direct")
	proxyBase := strings.TrimRight(strings.TrimSpace(cfg.TVBox.ProxyBaseURL), "/")
	if proxyBase == "" {
		proxyBase = "http://192.168.1.10:15000"
	}
	secret := m.EffectiveSecret()

	epFmt := "%s S01E%02d"
	if len(vod.Episodes) >= 100 {
		epFmt = "%s S01E%03d"
	}

	newEps := 0
	for _, ep := range vod.Episodes {
		baseName := fmt.Sprintf(epFmt, folderName, ep.Index)
		strmPath := filepath.Join(seasonDir, baseName+".strm")
		epNfoPath := filepath.Join(seasonDir, baseName+".nfo")

		var content string
		if useDirect {
			content = ep.URL
		} else {
			sig := SignPlayParams(secret, vod.SiteKey, vod.VodID, ep.Index)
			content = fmt.Sprintf("%s/api/vod/play.m3u8?site=%s&id=%s&ep=%d&sig=%s",
				proxyBase, url.QueryEscape(vod.SiteKey), url.QueryEscape(vod.VodID), ep.Index, sig)
		}

		if _, err := os.Stat(strmPath); os.IsNotExist(err) {
			if err := writeFileAtomic(strmPath, []byte(content+"\n")); err != nil {
				return nil, newEps, err
			}
			newEps++
		}
		if _, err := os.Stat(epNfoPath); os.IsNotExist(err) {
			_ = writeFileAtomic(epNfoPath, buildEpisodeNFO(ep))
		}
	}

	// 更新内存分集缓存，播放时直接命中
	m.epMu.Lock()
	m.epCache[key] = cachedEpList{
		episodes: vod.Episodes,
		expires:  time.Now().Add(30 * time.Minute),
	}
	m.epMu.Unlock()

	now := time.Now()
	m.mu.Lock()
	s := m.shows[key]
	if s == nil {
		s = &TrackedShow{
			Key:        key,
			SiteKey:    vod.SiteKey,
			SiteName:   vod.SiteName,
			VodID:      vod.VodID,
			FolderName: folderName,
			AddedBy:    addedBy,
			CreatedAt:  now,
		}
		m.shows[key] = s
	}
	s.Title = vod.Title
	s.TypeName = vod.TypeName
	s.Year = vod.Year
	s.Area = vod.Area
	s.Pic = vod.Pic
	s.Remarks = vod.Remarks
	s.EpisodeCount = len(vod.Episodes)
	s.AutoFollow = autoFollow
	s.LastSyncAt = now
	m.saveLocked()
	cp := *s
	m.mu.Unlock()
	return &cp, newEps, nil
}

func (m *Manager) bgLoop() {
	defer m.wg.Done()
	// 启动 30 秒后若开启了 auto_sync 且尚未有剧集，自动跑一次初始化同步
	initTimer := time.NewTimer(30 * time.Second)
	followTicker := time.NewTicker(1 * time.Hour)
	autoTicker := time.NewTicker(2 * time.Hour)
	defer initTimer.Stop()
	defer followTicker.Stop()
	defer autoTicker.Stop()

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-initTimer.C:
			if m.hooks.GetConfig().TVBox.AutoSync.Enable && len(m.ListTracked()) == 0 {
				sCtx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
				_, _ = m.SyncNow(sCtx, true)
				cancel()
			}
		case <-followTicker.C:
			sCtx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
			_, _ = m.SyncNow(sCtx, false)
			cancel()
		case <-autoTicker.C:
			if m.hooks.GetConfig().TVBox.AutoSync.Enable {
				sCtx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
				_, _ = m.SyncNow(sCtx, true)
				cancel()
			}
		}
	}
}

func (m *Manager) triggerEmbyRefresh() {
	ctx, cancel := context.WithTimeout(m.ctx, 20*time.Second)
	defer cancel()
	_ = m.hooks.RefreshEmby(ctx)
}

func (m *Manager) downloadPoster(ctx context.Context, picURL, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, picURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	resp, err := m.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || len(data) < 256 {
		return fmt.Errorf("poster invalid")
	}
	return writeFileAtomic(dst, data)
}

func (m *Manager) findSite(siteKey string) (config.TVBoxSite, bool) {
	for _, s := range m.EffectiveSites() {
		if strings.EqualFold(s.Key, siteKey) {
			return s, true
		}
	}
	return config.TVBoxSite{}, false
}

func (m *Manager) load() {
	if m.storePath == "" {
		return
	}
	raw, err := os.ReadFile(m.storePath)
	if err != nil {
		return
	}
	var list []*TrackedShow
	if err := json.Unmarshal(raw, &list); err == nil {
		for _, s := range list {
			if s != nil && s.Key != "" {
				m.shows[s.Key] = s
			}
		}
	}
}

func (m *Manager) saveLocked() {
	if m.storePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.storePath), 0o755)
	list := make([]*TrackedShow, 0, len(m.shows))
	for _, s := range m.shows {
		list = append(list, s)
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(m.storePath, raw)
}

func showKey(siteKey, vodID string) string {
	return strings.ToLower(strings.TrimSpace(siteKey)) + ":" + strings.TrimSpace(vodID)
}

func buildSafeShowFolder(title, year string) string {
	clean := source.CleanAdSegment(title, false)
	repl := strings.NewReplacer("/", " ", "\\", " ", ":", "：", "*", "", "?", "", "\"", "", "<", "", ">", "", "|", "")
	clean = strings.Join(strings.Fields(repl.Replace(clean)), " ")
	if clean == "" {
		clean = "Unknown Show"
	}
	y := strings.TrimSpace(year)
	if len(y) == 4 && y[0] >= '1' && y[0] <= '2' && !strings.Contains(clean, y) {
		return fmt.Sprintf("%s (%s)", clean, y)
	}
	return clean
}

func matchAnyCategory(typeName string, patterns []string) bool {
	low := strings.ToLower(strings.TrimSpace(typeName))
	if low == "" {
		return false
	}
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" && strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func normTitleKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.Is(unicode.Han, r) || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func buildTVShowNFO(v VodItem) []byte {
	type tvshowXML struct {
		XMLName xml.Name `xml:"tvshow"`
		Title   string   `xml:"title"`
		Plot    string   `xml:"plot,omitempty"`
		Year    string   `xml:"year,omitempty"`
		Genre   string   `xml:"genre,omitempty"`
		Studio  string   `xml:"studio,omitempty"`
		Thumb   string   `xml:"thumb,omitempty"`
	}
	doc := tvshowXML{
		Title:  v.Title,
		Plot:   v.Blurb,
		Year:   v.Year,
		Genre:  v.TypeName,
		Studio: v.SiteName,
		Thumb:  v.Pic,
	}
	out, _ := xml.MarshalIndent(doc, "", "  ")
	return append([]byte(xml.Header), out...)
}

func buildEpisodeNFO(ep Episode) []byte {
	type epXML struct {
		XMLName xml.Name `xml:"episodedetails"`
		Title   string   `xml:"title"`
		Season  int      `xml:"season"`
		Episode int      `xml:"episode"`
	}
	out, _ := xml.MarshalIndent(epXML{
		Title:   ep.Name,
		Season:  1,
		Episode: ep.Index,
	}, "", "  ")
	return append([]byte(xml.Header), out...)
}

func writeFileAtomic(target string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, target)
}
