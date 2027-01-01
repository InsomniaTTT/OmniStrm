package wishlist

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/alist"
	"strm-gen/internal/cloud115"
	"strm-gen/internal/config"
	"strm-gen/internal/quark"
	"strm-gen/internal/source"
)

// WishStatus 描述单条许愿记录的闭环生命周期状态。
type WishStatus string

const (
	StatusDownloading WishStatus = "downloading" // 已推送 115 离线下载中
	StatusScanning    WishStatus = "scanning"    // 115 已完成，正在增量生成 STRM + 自动补中文字幕
	StatusRefreshing  WishStatus = "refreshing"  // 正在通知 Emby 刷新媒体库
	StatusDone        WishStatus = "done"        // 全闭环完成（已入库 Emby）
	StatusFailed      WishStatus = "failed"      // 转存/离线/入库失败
)

// WishItem 表示一条持久化的许愿与自动入库追踪记录。
type WishItem struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	Kind         string     `json:"kind"` // "115" | "magnet" | "ed2k"
	Source       string     `json:"source"`
	URL          string     `json:"url"`
	Password     string     `json:"password,omitempty"`
	InfoHash     string     `json:"info_hash,omitempty"`
	SizeText     string     `json:"size_text,omitempty"`
	TargetPath   string     `json:"target_path"`             // 115 存放路径，如 /115/Movie
	TargetTaskID string     `json:"target_task_id,omitempty"` // 关联的 strm-gen 任务 ID（如 movie）
	TargetLabel  string     `json:"target_label,omitempty"`
	Status       WishStatus `json:"status"`
	Progress     float64    `json:"progress"`
	Message      string     `json:"message,omitempty"`
	AutoFollow   bool       `json:"auto_follow,omitempty"`      // 夸克分享是否开启每 2 小时自动增量追更
	LastFollowAt *time.Time `json:"last_follow_at,omitempty"`   // 最近一次追更检查时间
	FollowNewCnt int        `json:"follow_new_count,omitempty"` // 累计追更补齐的新文件数
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// QuarkFollowSummary 描述一次夸克追更巡检的汇总结果。
type QuarkFollowSummary struct {
	Checked  int      `json:"checked"`
	Updated  int      `json:"updated"`
	NewFiles int      `json:"new_files"`
	Errors   []string `json:"errors,omitempty"`
}

// SubmitRequest 描述用户在前端选定资源与存放目录后发起的提交请求。
type SubmitRequest struct {
	Title        string `json:"title"`
	Kind         string `json:"kind"` // 可留空自动识别 "115" / "magnet" / "ed2k"
	Source       string `json:"source"`
	URL          string `json:"url"`
	Password     string `json:"password,omitempty"`
	SizeText     string `json:"size_text,omitempty"`
	TargetPath   string `json:"target_path"`
	TargetTaskID string `json:"target_task_id,omitempty"`
	TargetLabel  string `json:"target_label,omitempty"`
}

// TargetOption 描述供前端下拉/点击选择的目标存放位置。
type TargetOption struct {
	TaskID     string `json:"task_id,omitempty"`
	Label      string `json:"label"`
	SourcePath string `json:"source_path"`
	Cloud      string `json:"cloud"` // "115" | "quark"
}

// Hooks 解耦 wishlist 管理器与 app 核心（获取 Alist/115/Emby 客户端与触发增量任务）。
type Hooks interface {
	GetConfig() config.Config
	GetAlistClient() *alist.Client
	RunTaskSync(ctx context.Context, taskID string) error
	RefreshEmby(ctx context.Context) error
	SaveQuarkCookie(cookie string) error
	OnIngestDone(ctx context.Context, item WishItem)
}

// Manager 管理许愿单持久化、多源搜种、115 提交以及 115 离线进度轮询与入库闭环。
type Manager struct {
	storePath string
	hooks     Hooks
	log       *slog.Logger
	hc        *http.Client

	mu       sync.Mutex
	items    []*WishItem
	followMu sync.Mutex

	recent4kMu    sync.Mutex
	recent4kCache map[int]*Recent4KResponse
	doubanCache   *doubanRatingCache
	extRatings    *ExternalRatingsStore

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewManager 创建许愿中心管理器并启动后台 115 离线进度监听协程。
func NewManager(storePath string, hooks Hooks, log *slog.Logger) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	dbCachePath := ""
	cfgDir := ""
	if storePath != "" {
		cfgDir = filepath.Dir(storePath)
		dbCachePath = filepath.Join(cfgDir, "douban_cache.json")
	}
	m := &Manager{
		storePath:     storePath,
		hooks:         hooks,
		log:           log,
		hc:            NewIPv4HTTPClient(15 * time.Second),
		items:         make([]*WishItem, 0),
		recent4kCache: make(map[int]*Recent4KResponse),
		doubanCache:   newDoubanRatingCache(dbCachePath),
		extRatings:    NewExternalRatingsStore(cfgDir, log),
		ctx:           ctx,
		cancel:        cancel,
	}
	m.extRatings.StartBackgroundSync(ctx)
	m.load()
	m.wg.Add(3)
	go m.pollLoop()
	go m.quarkKeepAliveLoop()
	go m.quarkFollowLoop()
	return m
}

// Close 停止后台轮询协程。
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
}

// Search 执行多源聚合搜种（附带豆瓣评分、海报与本地库查重，供前端按影片聚合为海报墙）。
func (m *Manager) Search(ctx context.Context, query, category string) *SearchResponse {
	cfg := m.hooks.GetConfig()
	return SearchAll(ctx, m.hc, SearchOptions{
		Query:      query,
		Category:   category,
		PanSouURL:  cfg.Wishlist.PanSouURL,
		TorznabURL: cfg.Wishlist.TorznabURL,
		TorznabKey: cfg.Wishlist.TorznabKey,
		Tasks:      cfg.Tasks,
		Cache:      m.doubanCache,
		ExtRatings: m.extRatings,
	})
}

// Recent4K 获取最近 N 天内三个主力源（115 秒存 / 中文磁力 / 海盗湾）的 4K 电影发现列表（附带豆瓣评分，带 30 分钟内存缓存）。
func (m *Manager) Recent4K(ctx context.Context, days int, forceRefresh bool) *Recent4KResponse {
	if days <= 0 {
		days = defaultRecent4KDays
	}
	if days > 60 {
		days = 60
	}

	m.recent4kMu.Lock()
	if !forceRefresh {
		if cached, ok := m.recent4kCache[days]; ok && cached != nil && time.Since(cached.GeneratedAt) < recent4KCacheTTL {
			cp := *cached
			cp.FromCache = true
			if len(cached.Items) > 0 {
				now := time.Now()
				itemsCopy := make([]Recent4KItem, len(cached.Items))
				copy(itemsCopy, cached.Items)
				localIdx := buildLocalLibraryIndex(m.hooks.GetConfig().Tasks)
				for i := range itemsCopy {
					if m.doubanCache != nil && itemsCopy[i].DoubanID == "" {
						norm := normalizeForLocalMatch(itemsCopy[i].MovieTitle)
						if info, hit := m.doubanCache.get(norm+"|"+itemsCopy[i].Year, now); hit && info.ID != "" {
							itemsCopy[i].DoubanID = info.ID
							itemsCopy[i].DoubanRating = info.Rating
							itemsCopy[i].DoubanVotes = info.Votes
							itemsCopy[i].DoubanURL = info.URL
							itemsCopy[i].DoubanGenres = info.Genres
							if info.Title != "" {
								if itemsCopy[i].OriginalTitle == "" && !strings.EqualFold(itemsCopy[i].MovieTitle, info.Title) {
									itemsCopy[i].OriginalTitle = itemsCopy[i].MovieTitle
								}
								itemsCopy[i].MovieTitle = info.Title
							}
							if info.PosterURL != "" {
								itemsCopy[i].PosterURL = info.PosterURL
							}
						}
					}
					// 每次读取缓存也顺手用最新本地 STRM/.nfo 索引刷新「已有」标记，刚入库的片子立即可见变化
					itemsCopy[i].ExistingLocal = matchLocalLibraryIndex(localIdx, itemsCopy[i].MovieTitle, itemsCopy[i].OriginalTitle, itemsCopy[i].Title, itemsCopy[i].IMDBID)
				}
				if m.extRatings != nil {
					m.extRatings.EnrichRecent4K(ctx, nil, itemsCopy, false)
				}
				cp.Items = itemsCopy
			}
			m.recent4kMu.Unlock()
			return &cp
		}
	}
	m.recent4kMu.Unlock()

	cfg := m.hooks.GetConfig()
	res := FetchRecent4KMovies(ctx, m.hc, Recent4KOptions{
		Days:       days,
		PanSouURL:  cfg.Wishlist.PanSouURL,
		Tasks:      cfg.Tasks,
		Cache:      m.doubanCache,
		ExtRatings: m.extRatings,
	})

	m.recent4kMu.Lock()
	m.recent4kCache[days] = res
	m.recent4kMu.Unlock()
	return res
}

// Resolve115Client 优先使用配置中显式填写的 115 Cookie，留空时自动从 Alist 115 Cloud 存储读取。
func (m *Manager) Resolve115Client(ctx context.Context) (*cloud115.Client, string, error) {
	cfg := m.hooks.GetConfig()
	ol := m.hooks.GetAlistClient()
	cookie := strings.TrimSpace(cfg.Wishlist.Cookie115)
	mountRoot := "/115"
	if cookie == "" {
		if ol == nil {
			return nil, "", fmt.Errorf("未配置 115 Cookie 且 OpenList/Alist 客户端未就绪")
		}
		ck, mp, err := ol.Find115Cookie(ctx)
		if err != nil {
			return nil, "", err
		}
		cookie = ck
		if mp != "" {
			mountRoot = mp
		}
	}
	c115, err := cloud115.New(cookie, cfg.Alist.UserAgent)
	if err != nil {
		return nil, "", err
	}
	return c115, mountRoot, nil
}

// Quota 返回当前 115 离线可用空间信息。
func (m *Manager) Quota(ctx context.Context) (*cloud115.QuotaInfo, error) {
	c115, _, err := m.Resolve115Client(ctx)
	if err != nil {
		return nil, err
	}
	return c115.GetQuotaAndSign(ctx)
}

// Targets 返回可选存放位置列表（自动映射已配置的 OpenList 115 与夸克任务目录 + 兜底目录）。
func (m *Manager) Targets() []TargetOption {
	cfg := m.hooks.GetConfig()
	out := make([]TargetOption, 0, len(cfg.Tasks)+2)
	seenPath := map[string]bool{}
	for _, t := range cfg.Tasks {
		if !t.IsEnabled() || t.EffectiveSourceType() != config.SourceOpenList {
			continue
		}
		cloud := ""
		switch {
		case strings.HasPrefix(t.SourceDir, "/115"):
			cloud = "115"
		case strings.HasPrefix(strings.ToLower(t.SourceDir), "/quark"):
			cloud = "quark"
		default:
			continue
		}
		seenPath[t.SourceDir] = true
		out = append(out, TargetOption{
			TaskID:     t.ID,
			Label:      fmt.Sprintf("%s (%s)", t.Name, t.SourceDir),
			SourcePath: t.SourceDir,
			Cloud:      cloud,
		})
	}
	if !seenPath["/quark/RealityTV"] {
		out = append(out, TargetOption{
			Label:      "夸克 RealityTV (/quark/RealityTV · 302 4K 综艺)",
			SourcePath: "/quark/RealityTV",
			Cloud:      "quark",
		})
	}
	if !seenPath["/115/云下载"] {
		out = append(out, TargetOption{
			Label:      "115 云下载 (/115/云下载 · 仅存网盘不扫库)",
			SourcePath: "/115/云下载",
			Cloud:      "115",
		})
	}
	return out
}

// Submit 提交选中的 115 分享/磁力/电驴链接，或夸克分享链接（0 秒秒存）到用户指定目录。
func (m *Manager) Submit(ctx context.Context, req SubmitRequest) (*WishItem, error) {
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		return nil, fmt.Errorf("资源链接不能为空")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		switch {
		case quark.IsShareLink(rawURL):
			kind = "quark"
		case cloud115.IsShareLink(rawURL):
			kind = "115"
		case strings.HasPrefix(strings.ToLower(rawURL), "ed2k://"):
			kind = "ed2k"
		default:
			kind = "magnet"
		}
	}
	if kind != "115" && kind != "quark" && kind != "magnet" && kind != "ed2k" {
		return nil, fmt.Errorf("不支持的资源链接类型 %q（仅支持 115 / 夸克分享链 / magnet / ed2k）", kind)
	}

	targetPath := strings.TrimSpace(req.TargetPath)
	if targetPath == "" {
		if kind == "quark" {
			targetPath = "/quark/RealityTV"
		} else {
			targetPath = "/115/Movie"
		}
	}
	if kind == "quark" && !strings.HasPrefix(strings.ToLower(targetPath), "/quark") {
		targetPath = "/quark/RealityTV"
	}
	targetTaskID := strings.TrimSpace(req.TargetTaskID)
	targetLabel := strings.TrimSpace(req.TargetLabel)
	if targetTaskID == "" || (kind == "quark" && !strings.Contains(strings.ToLower(targetLabel), "quark") && !strings.Contains(strings.ToLower(targetLabel), "reality")) {
		targetTaskID = ""
		for _, t := range m.hooks.GetConfig().Tasks {
			if t.IsEnabled() && t.EffectiveSourceType() == config.SourceOpenList && strings.EqualFold(t.SourceDir, targetPath) {
				targetTaskID = t.ID
				targetLabel = t.Name
				break
			}
		}
	}
	if targetLabel == "" {
		targetLabel = targetPath
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = rawURL
		if len([]rune(title)) > 64 {
			title = string([]rune(title)[:64]) + "…"
		}
	}
	srcName := strings.TrimSpace(req.Source)
	if srcName == "" {
		srcName = "手动直贴"
	}

	now := time.Now()
	item := &WishItem{
		ID:           fmt.Sprintf("w_%d", now.UnixNano()),
		Title:        title,
		Kind:         kind,
		Source:       srcName,
		URL:          rawURL,
		Password:     strings.TrimSpace(req.Password),
		InfoHash:     cloud115.ExtractInfoHash(rawURL),
		SizeText:     strings.TrimSpace(req.SizeText),
		TargetPath:   targetPath,
		TargetTaskID: targetTaskID,
		TargetLabel:  targetLabel,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	if kind == "quark" {
		cfg := m.hooks.GetConfig()
		ck := strings.TrimSpace(cfg.Wishlist.QuarkCookie)
		if ck == "" {
			return nil, fmt.Errorf("尚未配置夸克网页 Cookie，无法自动秒存；请先到「数据源连接 → 夸克网盘」填入 Cookie，或点「复制」去夸克 App 手动保存到 /RealityTV")
		}
		qc, err := quark.New(ck, cfg.Alist.UserAgent)
		if err != nil {
			return nil, err
		}
		qc.SetOnCookieUpdated(func(newCK string) {
			_ = m.hooks.SaveQuarkCookie(newCK)
		})
		saveRes, err := qc.SaveShareLink(ctx, rawURL, item.Password, targetPath)
		if err != nil {
			return nil, err
		}
		// 若夸克分享根目录用了防和谐怪名（如 "口.合.口.合..."），自动注册本地目录别名映射，
		// 云端保持原名防和谐，本地 STRM 与 Emby 展示搜索词对应的干净剧名。
		if len(saveRes.RootNames) == 1 {
			if cleanName := source.ExtractCleanShowTitle(req.Title); cleanName != "" && !strings.EqualFold(cleanName, saveRes.RootNames[0]) {
				source.SetDirAlias(targetPath, saveRes.RootNames[0], cleanName)
			}
		}
		if saveRes.Title != "" && item.Title == rawURL {
			item.Title = saveRes.Title
		}
		item.AutoFollow = true
		item.Status = StatusScanning
		item.Progress = 100
		if saveRes.ItemCount == 0 && saveRes.SkippedCount > 0 {
			item.Message = fmt.Sprintf("目标目录 %s 已有全部 %d 个文件（已开启每 2 小时自动追更），正在刷新入库…", targetPath, saveRes.SkippedCount)
		} else {
			item.Message = fmt.Sprintf("已 0 秒秒存 %d 项到夸克 %s（已开启每 2 小时自动追更），正在刷新 Alist 302 并触发增量入库…", saveRes.ItemCount, targetPath)
		}
		m.upsert(item)
		go m.runPostDownloadPipeline(item.ID)
		return m.copyItem(item), nil
	}

	c115, mountRoot, err := m.Resolve115Client(ctx)
	if err != nil {
		return nil, err
	}
	targetCID, err := cloud115.ResolveFolderCID(ctx, m.hooks.GetAlistClient(), mountRoot, targetPath)
	if err != nil {
		return nil, fmt.Errorf("解析 115 目标目录 %s 失败: %w", targetPath, err)
	}

	if kind == "115" {
		saveRes, err := c115.ReceiveShareLink(ctx, rawURL, item.Password, targetCID)
		if err != nil {
			return nil, err
		}
		if saveRes.Title != "" && item.Title == rawURL {
			item.Title = saveRes.Title
		}
		item.Status = StatusScanning
		item.Progress = 100
		item.Message = fmt.Sprintf("已 0 秒秒存 %d 项到 %s，正在触发增量入库…", saveRes.ItemCount, targetPath)
		m.upsert(item)
		go m.runPostDownloadPipeline(item.ID)
		return m.copyItem(item), nil
	}

	offRes, err := c115.AddOfflineURL(ctx, rawURL, targetCID)
	if err != nil {
		return nil, err
	}
	if offRes.InfoHash != "" {
		item.InfoHash = offRes.InfoHash
	}
	if offRes.Name != "" && item.Title == rawURL {
		item.Title = offRes.Name
	}
	item.Status = StatusDownloading
	item.Progress = 0
	if offRes.AlreadyExists {
		item.Message = fmt.Sprintf("115 已有相同离线任务，正在同步进度（目标 %s）…", targetPath)
	} else {
		item.Message = fmt.Sprintf("已推送到 115 离线下载（目标 %s），等待完成…", targetPath)
	}
	m.upsert(item)
	// 立即异步检查一次（很多热门 4K 磁力 115 会 1 秒内秒离！）
	go func() {
		time.Sleep(2500 * time.Millisecond)
		m.pollOnce()
	}()
	return m.copyItem(item), nil
}

// List 返回按创建时间倒序排列的全部许愿追踪记录。
func (m *Manager) List() []WishItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WishItem, len(m.items))
	for i, it := range m.items {
		out[i] = *it
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// Delete 删除单条历史许愿记录（仅删记录，不影响网盘文件）。
func (m *Manager) Delete(id string) bool {
	m.mu.Lock()
	idx := -1
	for i, it := range m.items {
		if it.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return false
	}
	m.items = append(m.items[:idx], m.items[idx+1:]...)
	m.saveLocked()
	m.mu.Unlock()
	return true
}

// RetrySync 手动重新触发一条记录的「刷新 Alist 缓存 -> 增量 STRM + 补字幕 -> 刷新 Emby」后处理流程。
func (m *Manager) RetrySync(id string) error {
	m.mu.Lock()
	var found bool
	for _, it := range m.items {
		if it.ID == id {
			it.Status = StatusScanning
			it.Message = "手动触发重新扫描 STRM、补全字幕并刷新 Emby…"
			it.UpdatedAt = time.Now()
			found = true
			break
		}
	}
	if found {
		m.saveLocked()
	}
	m.mu.Unlock()
	if !found {
		return fmt.Errorf("许愿记录不存在")
	}
	go m.runPostDownloadPipeline(id)
	return nil
}

// SetAutoFollow 切换指定夸克许愿记录的自动增量追更开关。
func (m *Manager) SetAutoFollow(id string, follow bool) (*WishItem, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.ID == id {
			it.AutoFollow = follow
			it.UpdatedAt = time.Now()
			m.saveLocked()
			cp := *it
			return &cp, true
		}
	}
	return nil, false
}

// quarkFollowLoop 每 2 小时自动巡检全部开启追更的夸克分享链，发现新期/新集立即 0 秒增量转存并刷新 Emby。
func (m *Manager) quarkFollowLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(2 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
			sum, err := m.CheckQuarkFollowNow(ctx)
			cancel()
			if err != nil {
				m.log.Warn("夸克定时追更巡检异常", "err", err)
			} else if sum.NewFiles > 0 {
				m.log.Info("夸克定时追更完成", "checked", sum.Checked, "updated", sum.Updated, "new_files", sum.NewFiles)
			}
		}
	}
}

// CheckQuarkFollowNow 立即检查所有开启自动追更的夸克分享记录，只增量转存新增文件并触发 STRM + Emby 刷新。
func (m *Manager) CheckQuarkFollowNow(ctx context.Context) (*QuarkFollowSummary, error) {
	m.followMu.Lock()
	defer m.followMu.Unlock()

	sum := &QuarkFollowSummary{}
	cfg := m.hooks.GetConfig()
	ck := strings.TrimSpace(cfg.Wishlist.QuarkCookie)
	if ck == "" {
		return sum, fmt.Errorf("未配置夸克网页 Cookie，无法检查追更")
	}
	qc, err := quark.New(ck, cfg.Alist.UserAgent)
	if err != nil {
		return sum, err
	}
	qc.SetOnCookieUpdated(func(newCK string) {
		_ = m.hooks.SaveQuarkCookie(newCK)
	})

	m.mu.Lock()
	var targets []*WishItem
	for _, it := range m.items {
		if it.Kind == "quark" && it.AutoFollow {
			cp := *it
			targets = append(targets, &cp)
		}
	}
	m.mu.Unlock()

	for _, it := range targets {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		sum.Checked++
		tCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		res, sErr := qc.SyncShareIncremental(tCtx, it.URL, it.Password, it.TargetPath)
		cancel()
		now := time.Now()
		if sErr != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("%s: %v", it.Title, sErr))
			m.mu.Lock()
			for _, cur := range m.items {
				if cur.ID == it.ID {
					cur.LastFollowAt = &now
					cur.UpdatedAt = now
					break
				}
			}
			m.saveLocked()
			m.mu.Unlock()
			continue
		}

		// 维护本地目录别名（防和谐怪名 -> 干净片名）
		if len(res.RootNames) == 1 {
			if cleanName := source.ExtractCleanShowTitle(it.Title); cleanName != "" && !strings.EqualFold(cleanName, res.RootNames[0]) {
				source.SetDirAlias(it.TargetPath, res.RootNames[0], cleanName)
			}
		}

		m.mu.Lock()
		for _, cur := range m.items {
			if cur.ID == it.ID {
				cur.LastFollowAt = &now
				cur.UpdatedAt = now
				if res.ItemCount > 0 {
					cur.FollowNewCnt += res.ItemCount
					cur.Status = StatusScanning
					cur.Progress = 100
					cur.Message = fmt.Sprintf("追更发现 %d 个新文件（%s），已 0 秒增量转存到 %s，正在刷新 Emby…",
						res.ItemCount, strings.Join(res.SavedNames, "、"), it.TargetPath)
				}
				break
			}
		}
		m.saveLocked()
		m.mu.Unlock()

		if res.ItemCount > 0 {
			sum.Updated++
			sum.NewFiles += res.ItemCount
			m.log.Info("夸克追更发现新集", "title", it.Title, "new_files", res.ItemCount, "names", res.SavedNames)
			go m.runPostDownloadPipeline(it.ID)
		}
	}
	return sum, nil
}

func (m *Manager) pollLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.pollOnce()
		}
	}
}

// quarkKeepAliveLoop 每 12 小时自动向夸克网盘发一次轻量查询，保持网页 Cookie 活跃并自动持久化服务端刷新的 Set-Cookie。
func (m *Manager) quarkKeepAliveLoop() {
	defer m.wg.Done()
	// 启动 45 秒后先保活一次，之后每 12 小时保活一次
	select {
	case <-m.ctx.Done():
		return
	case <-time.After(45 * time.Second):
		m.keepAliveQuarkOnce()
	}
	ticker := time.NewTicker(12 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.keepAliveQuarkOnce()
		}
	}
}

func (m *Manager) keepAliveQuarkOnce() {
	cfg := m.hooks.GetConfig()
	ck := strings.TrimSpace(cfg.Wishlist.QuarkCookie)
	if ck == "" {
		return
	}
	qc, err := quark.New(ck, cfg.Alist.UserAgent)
	if err != nil {
		return
	}
	qc.SetOnCookieUpdated(func(newCK string) {
		if err := m.hooks.SaveQuarkCookie(newCK); err != nil {
			m.log.Warn("保存自动续期的夸克 Cookie 失败", "err", err)
		}
	})
	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	defer cancel()
	if q, err := qc.GetQuota(ctx); err != nil {
		m.log.Warn("夸克网页 Cookie 定时保活失败（可能已失效，请在 WebUI 重新扫码）", "err", err)
	} else {
		m.log.Debug("夸克网页 Cookie 保活正常", "member", q.MemberType, "free", q.FreeText)
	}
}

func (m *Manager) pollOnce() {
	m.mu.Lock()
	var downloading []*WishItem
	for _, it := range m.items {
		if it.Status == StatusDownloading {
			cp := *it
			downloading = append(downloading, &cp)
		}
	}
	m.mu.Unlock()
	if len(downloading) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(m.ctx, 20*time.Second)
	defer cancel()
	c115, _, err := m.Resolve115Client(ctx)
	if err != nil {
		return
	}
	tasks, err := c115.ListOfflineTasks(ctx)
	if err != nil {
		m.log.Debug("轮询 115 离线列表失败", "err", err)
		return
	}

	byHash := make(map[string]cloud115.OfflineTask, len(tasks))
	for _, t := range tasks {
		if t.InfoHash != "" {
			byHash[strings.ToLower(t.InfoHash)] = t
		}
	}

	var completedIDs []string
	m.mu.Lock()
	changed := false
	for _, it := range m.items {
		if it.Status != StatusDownloading {
			continue
		}
		var matched *cloud115.OfflineTask
		if it.InfoHash != "" {
			if t, ok := byHash[strings.ToLower(it.InfoHash)]; ok {
				matched = &t
			}
		}
		if matched == nil {
			// ed2k 或 hash 未回填时按标题前缀辅助匹配
			for i := range tasks {
				if tasks[i].Name != "" && strings.Contains(strings.ToLower(it.Title), strings.ToLower(tasks[i].Name)) {
					matched = &tasks[i]
					break
				}
			}
		}
		if matched == nil {
			continue
		}
		changed = true
		it.Progress = matched.PercentDone
		it.UpdatedAt = time.Now()
		switch {
		case matched.Status == 2 || matched.PercentDone >= 100:
			it.Progress = 100
			it.Status = StatusScanning
			it.Message = fmt.Sprintf("115 离线已完成（%s），正在刷新目录、生成 STRM 与中文字幕…", it.TargetPath)
			completedIDs = append(completedIDs, it.ID)
		case matched.Status == -1:
			it.Status = StatusFailed
			it.Message = "115 离线下载失败（可能冷门死种，建议改选 115 秒存或其它热门磁力）"
		default:
			it.Message = fmt.Sprintf("115 离线下载中 %.1f%%（目标 %s）", matched.PercentDone, it.TargetPath)
		}
	}
	if changed {
		m.saveLocked()
	}
	m.mu.Unlock()

	for _, id := range completedIDs {
		go m.runPostDownloadPipeline(id)
	}
}

func (m *Manager) runPostDownloadPipeline(wishID string) {
	item := m.getCopy(wishID)
	if item == nil {
		return
	}

	// 给 115 服务端留 2 秒落盘并强制刷新 Alist 对应目录缓存（绕过 Alist 30 分钟缓存 TTL）
	select {
	case <-m.ctx.Done():
		return
	case <-time.After(2 * time.Second):
	}

	if ol := m.hooks.GetAlistClient(); ol != nil && item.TargetPath != "" {
		rCtx, rCancel := context.WithTimeout(m.ctx, 20*time.Second)
		if strings.HasPrefix(strings.ToLower(item.TargetPath), "/quark/") {
			_, _ = ol.List(rCtx, "/quark", true)
		}
		_, _ = ol.List(rCtx, item.TargetPath, true)
		rCancel()
	}

	// 1. 触发关联任务增量扫描（dir_diff 只扫新目录 -> 生成 .strm -> 自动匹配中文字幕）
	if item.TargetTaskID != "" {
		m.updateStatus(wishID, StatusScanning, 100, fmt.Sprintf("正在增量扫描 %s、生成 STRM 并自动补全中文字幕…", item.TargetLabel))
		scanCtx, scanCancel := context.WithTimeout(m.ctx, 15*time.Minute)
		err := m.hooks.RunTaskSync(scanCtx, item.TargetTaskID)
		scanCancel()
		if err != nil {
			// 若该任务恰好正在运行中，等待 8 秒后再重试一次，避免并发冲突导致漏扫
			if strings.Contains(err.Error(), "运行中") {
				time.Sleep(8 * time.Second)
				retryCtx, retryCancel := context.WithTimeout(m.ctx, 15*time.Minute)
				err = m.hooks.RunTaskSync(retryCtx, item.TargetTaskID)
				retryCancel()
			}
			if err != nil {
				m.updateStatus(wishID, StatusFailed, 100, fmt.Sprintf("115 已落盘，但触发 STRM 扫描失败：%v（可点重试或稍后自动入库）", err))
				return
			}
		}
	}

	// 2. 通知 Emby 刷新媒体库
	m.updateStatus(wishID, StatusRefreshing, 100, "STRM 与中文字幕已就绪，正在通知 Emby 刷新媒体库…")
	eCtx, eCancel := context.WithTimeout(m.ctx, 20*time.Second)
	embyErr := m.hooks.RefreshEmby(eCtx)
	eCancel()

	if embyErr != nil {
		m.updateStatus(wishID, StatusDone, 100, fmt.Sprintf("已完成入库到 %s（Emby 通知异常：%v）", item.TargetPath, embyErr))
		return
	}
	if item.TargetTaskID == "" {
		m.updateStatus(wishID, StatusDone, 100, fmt.Sprintf("已保存到 %s（非媒体库目录，未触发 STRM 扫描）", item.TargetPath))
		return
	}
	m.updateStatus(wishID, StatusDone, 100, fmt.Sprintf("全闭环完成：已落盘 %s → 生成 STRM 与中文字幕 → 已通知 Emby 刷新入库", item.TargetPath))
	if doneCopy := m.getCopy(wishID); doneCopy != nil {
		nCtx, nCancel := context.WithTimeout(context.Background(), 20*time.Second)
		m.hooks.OnIngestDone(nCtx, *doneCopy)
		nCancel()
	}
}

func (m *Manager) upsert(item *WishItem) {
	m.mu.Lock()
	m.items = append(m.items, item)
	if len(m.items) > 100 {
		m.items = m.items[len(m.items)-100:]
	}
	m.saveLocked()
	m.mu.Unlock()
}

func (m *Manager) getCopy(id string) *WishItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.ID == id {
			cp := *it
			return &cp
		}
	}
	return nil
}

func (m *Manager) copyItem(it *WishItem) *WishItem {
	cp := *it
	return &cp
}

func (m *Manager) updateStatus(id string, st WishStatus, progress float64, msg string) {
	m.mu.Lock()
	for _, it := range m.items {
		if it.ID == id {
			it.Status = st
			it.Progress = progress
			it.Message = msg
			it.UpdatedAt = time.Now()
			break
		}
	}
	m.saveLocked()
	m.mu.Unlock()
}

func (m *Manager) load() {
	if m.storePath == "" {
		return
	}
	raw, err := os.ReadFile(m.storePath)
	if err != nil {
		return
	}
	var list []*WishItem
	if err := json.Unmarshal(raw, &list); err == nil {
		m.items = list
	}
}

func (m *Manager) saveLocked() {
	if m.storePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.storePath), 0o755)
	raw, err := json.MarshalIndent(m.items, "", "  ")
	if err != nil {
		return
	}
	tmp := m.storePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, m.storePath)
	}
}
