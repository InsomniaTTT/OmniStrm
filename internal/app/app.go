// Package app 把配置、多数据源工厂、STRM 执行器和 cron 调度组装在一起。
package app

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"strm-gen/internal/alist"
	"strm-gen/internal/config"
	"strm-gen/internal/emby"
	"strm-gen/internal/notify"
	"strm-gen/internal/source"
	"strm-gen/internal/strm"
	"strm-gen/internal/tvbox"
	"strm-gen/internal/tvtracker"
	"strm-gen/internal/wishlist"
)

// 供 HTTP 层映射状态码的任务控制哨兵错误。
var (
	ErrTaskNotFound = errors.New("任务不存在")
	ErrTaskDisabled = errors.New("任务已禁用")
	ErrTaskRunning  = errors.New("任务正在运行中")
)

// TaskStatus 是任务的运行时状态（仅存内存）。
type TaskStatus struct {
	Running      bool                 `json:"running"`
	FullScan     bool                 `json:"full_scan,omitempty"`
	SubBackfill  bool                 `json:"sub_backfill,omitempty"`
	CurrentDir   string               `json:"current_dir,omitempty"`
	LastStart    *time.Time           `json:"last_start,omitempty"`
	LastEnd      *time.Time           `json:"last_end,omitempty"`
	LastError    string               `json:"last_error,omitempty"`
	Stats        *strm.Stats          `json:"stats,omitempty"`
	RecentEvents []strm.ActivityEvent `json:"recent_events,omitempty"`

	tracker *strm.ActivityTracker
}

// App 是应用核心，供 HTTP 层调用。
type App struct {
	cfgPath string
	log     *slog.Logger

	mu             sync.RWMutex
	cfg            *config.Config
	alistClient    *alist.Client
	embyClient     *emby.Client
	dlHTTPClient   *http.Client
	subRangeClient *http.Client
	subAPIClient   *http.Client
	runner         *strm.Runner
	wishlistMgr    *wishlist.Manager
	tvboxMgr       *tvbox.Manager
	daily4k        *notify.Daily4KRunner
	tvTracker      *tvtracker.Manager
	broadcast      *BroadcastManager
	deleteSync     *DeleteSyncManager

	updateMu sync.Mutex // 串行化配置更新（落盘 + 热加载），防止并发 PUT 导致磁盘与内存配置不一致

	sched            *cron.Cron
	entries          map[string]cron.EntryID
	daily4kEntryID   cron.EntryID
	tvTrackerEntryID cron.EntryID

	baselines    *baselineStore    // only_new 任务的持久化基线
	dirSnapshots *dirSnapshotStore // dir_diff 任务的持久化目录修改时间快照
	subMisses    *subMissStore     // 在线字幕检索未命中条目的冷却缓存

	statusMu sync.Mutex
	status   map[string]*TaskStatus

	followBarkMu      sync.Mutex
	followBarkPending []autoFollowBarkEntry
	followBarkTimer   *time.Timer

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed bool
}

type autoFollowBarkEntry struct {
	Title string
	IsTV  bool
}

const autoFollowBarkBatchWindow = 15 * time.Second

// New 加载配置并启动调度器。
func New(cfgPath string, log *slog.Logger) (*App, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{
		cfgPath:        cfgPath,
		log:            log,
		dlHTTPClient:   source.NewHTTPClient(10 * time.Minute),
		subRangeClient: source.NewHTTPClient(45 * time.Second),
		subAPIClient:   source.NewHTTPClient(25 * time.Second),
		runner:         strm.New(),
		sched:          cron.New(cron.WithSeconds()),
		entries:        map[string]cron.EntryID{},
		baselines:      newBaselineStore(filepath.Join(filepath.Dir(cfgPath), "baselines"), log),
		dirSnapshots:   newDirSnapshotStore(filepath.Join(filepath.Dir(cfgPath), "dir_snapshots"), log),
		subMisses:      newSubMissStore(filepath.Join(filepath.Dir(cfgPath), "sub_cache"), log),
		status:         map[string]*TaskStatus{},
		ctx:            ctx,
		cancel:         cancel,
	}
	source.InitDirAliasStore(filepath.Join(filepath.Dir(cfgPath), "dir_aliases.json"))
	a.applyConfig(cfg)
	a.wishlistMgr = wishlist.NewManager(filepath.Join(filepath.Dir(cfgPath), "wishes.json"), a, log)
	a.tvboxMgr = tvbox.NewManager(filepath.Join(filepath.Dir(cfgPath), "tvbox_shows.json"), a, log)
	a.daily4k = notify.NewDaily4KRunner(filepath.Join(filepath.Dir(cfgPath), "daily4k_notified.json"), a, log)
	a.tvTracker = tvtracker.NewManager(filepath.Join(filepath.Dir(cfgPath), "tv_tracker.json"), a, log)
	a.broadcast = NewBroadcastManager(filepath.Join(filepath.Dir(cfgPath), "broadcast_state.json"), a.Config, log)
	a.deleteSync = NewDeleteSyncManager(filepath.Join(filepath.Dir(cfgPath), "delete_sync_state.json"), a.Config, a.GetAlistClient, log)
	a.seedRecentBroadcastItems()
	go func() {
		n := a.deleteSync.RefreshIndex()
		a.log.Info("已建立 Webhook 删片同步只读路径索引", "indexed_strm", n)
	}()
	a.registerSystemCronJobs()
	a.sched.Start()
	return a, nil
}

// applyConfig 用新配置重建客户端与调度。
func (a *App) applyConfig(cfg *config.Config) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = cfg
	a.alistClient = alist.New(cfg.Alist.BaseURL, cfg.Alist.Token, cfg.Alist.WaitTime, cfg.Alist.UserAgent)
	a.embyClient = emby.New(cfg.Emby.URL, cfg.Emby.APIKey)

	for _, id := range a.entries {
		a.sched.Remove(id)
	}
	a.entries = map[string]cron.EntryID{}
	for _, t := range cfg.Tasks {
		if t.Cron == "" || !t.IsEnabled() {
			continue
		}
		taskID := t.ID
		entryID, err := a.sched.AddFunc(t.Cron, func() {
			if _, err := a.RunTask(a.ctx, taskID); err != nil {
				a.log.Warn("定时任务执行失败", "task", taskID, "err", err)
			}
		})
		if err != nil {
			a.log.Error("cron 表达式非法，任务未注册", "task", t.ID, "cron", t.Cron, "err", err)
			continue
		}
		a.entries[t.ID] = entryID
		a.log.Info("注册定时任务", "task", t.ID, "source_type", t.EffectiveSourceType(), "cron", t.Cron)
	}
	a.registerSystemCronJobsLocked()

	keepBaseline := make(map[string]bool)
	keepDirSnap := make(map[string]bool)
	keepStatus := make(map[string]bool, len(cfg.Tasks))
	for _, t := range cfg.Tasks {
		keepStatus[t.ID] = true
		if t.OnlyNew {
			keepBaseline[t.ID] = true
		}
		if t.DirDiff && t.EffectiveSourceType() == config.SourceOpenList {
			keepDirSnap[t.ID] = true
		}
	}
	a.baselines.Prune(keepBaseline)
	a.dirSnapshots.Prune(keepDirSnap)
	a.subMisses.Prune(keepStatus)

	a.statusMu.Lock()
	for id, st := range a.status {
		if !keepStatus[id] && !st.Running {
			delete(a.status, id)
		}
	}
	a.statusMu.Unlock()
}

func buildSource(
	alistClient *alist.Client,
	dlClient *http.Client,
	task config.TaskConfig,
	log *slog.Logger,
) (source.Source, error) {
	switch task.EffectiveSourceType() {
	case config.SourceOpenList:
		return source.NewOpenListSource(alistClient, dlClient, task, log), nil
	case config.SourceTree115:
		var olClient *alist.Client
		if config.IsOpenListTreeFile(task.TreeFile) {
			olClient = alistClient
		}
		return source.NewTree115Source(olClient, dlClient, task), nil
	case config.SourceLocalFS:
		return source.NewLocalFSSource(task, log), nil
	default:
		return nil, fmt.Errorf("未知数据源类型 %q", task.SourceType)
	}
}

type baselineKeyVersion int

const (
	baselineKeyCurrent baselineKeyVersion = iota
	baselineKeyV3OpenList
	baselineKeyV2OpenList
)

// baselineKey 计算多数据源基线配置指纹；仅纳入影响扫描范围或产物映射的字段。
// 名称、cron、启用状态、并发数、覆盖/删除策略、认证凭据、UA、限速、哨兵文件与符号链接开关不纳入指纹。
func baselineKey(alistCfg config.AlistConfig, t config.TaskConfig) uint64 {
	return baselineKeyForVersion(alistCfg, t, baselineKeyCurrent)
}

func normalizeGenericOutputForBaseline(t *config.TaskConfig) {
	if t.Mode == "" {
		t.Mode = config.ModeHTTPURL
	}
	switch t.Mode {
	case config.ModeHTTPURL:
		t.PublicURL = strings.TrimRight(strings.TrimSpace(t.PublicURL), "/")
		t.URLPrefix = ""
		t.PrefixTo = ""
		encode := t.EncodeEnabled()
		t.URLEncode = &encode
	case config.ModeRawPath:
		t.PublicURL = ""
		t.URLPrefix = ""
		t.PrefixTo = ""
		t.URLEncode = nil
	case config.ModePathReplace:
		t.PublicURL = ""
		isLocal := t.SourceType == config.SourceLocalFS
		t.URLPrefix = normalizeGenericPathPrefixForBaseline(t.URLPrefix, isLocal)
		if t.URLPrefix != "" && t.URLPrefix == t.SourceDir {
			t.URLPrefix = ""
		}
		t.PrefixTo = normalizeGenericPathPrefixForBaseline(t.PrefixTo, isLocal)
		encode := t.PathReplaceEncodeEnabled()
		t.URLEncode = &encode
	}
}

func normalizeGenericPathPrefixForBaseline(raw string, isLocalFS bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if config.IsHTTPPrefix(s) {
		return strings.TrimRight(s, "/")
	}
	if isLocalFS {
		return filepath.Clean(s)
	}
	if strings.HasPrefix(s, "/") {
		return path.Clean(s)
	}
	return strings.TrimRight(s, "/")
}

func baselineKeyForVersion(alistCfg config.AlistConfig, t config.TaskConfig, version baselineKeyVersion) uint64 {
	srcType := t.EffectiveSourceType()
	t.SourceType = srcType
	t.TargetDir = strings.TrimSpace(t.TargetDir)
	if t.TargetDir != "" {
		t.TargetDir = filepath.Clean(t.TargetDir)
	}
	t.Name = ""
	t.Cron = ""
	t.Enabled = nil
	t.Concurrency = 0
	t.Download.Concurrency = 0
	t.Overwrite = false
	t.DirDiff = false
	t.DirDiffDepth = 0
	t.SyncDelete = false
	t.MinVideosForDelete = 0
	t.HTTPAuth = nil
	t.SentinelFile = ""
	t.SkipSymlinks = nil
	t.CleanAdNames = nil
	t.AutoSubtitle = config.AutoSubtitleConfig{}
	alistCfg.WaitTime = 0
	alistCfg.Token = ""
	alistCfg.UserAgent = ""

	switch srcType {
	case config.SourceOpenList:
		alistCfg.BaseURL = config.NormalizeBaseURL(alistCfg.BaseURL)
		t.SourceDir = strings.TrimSpace(t.SourceDir)
		if strings.HasPrefix(t.SourceDir, "/") {
			t.SourceDir = path.Clean(t.SourceDir)
		}
		t.TreeFile = ""
		if t.Mode == "" {
			t.Mode = config.ModeAlistURL
		}
		if t.Mode == config.ModePathReplace {
			encode := t.EncodeEnabled()
			t.URLEncode = &encode
		} else {
			t.URLPrefix = ""
			t.PrefixTo = ""
			t.URLEncode = nil
			t.WithSign = false
		}
		if t.Mode != config.ModeAlistURL {
			t.PublicURL = ""
		} else {
			t.PublicURL = strings.TrimRight(strings.TrimSpace(t.PublicURL), "/")
		}

	case config.SourceTree115:
		t.TreeFile = strings.TrimSpace(t.TreeFile)
		if config.IsOpenListTreeFile(t.TreeFile) {
			alistCfg.BaseURL = config.NormalizeBaseURL(alistCfg.BaseURL)
		} else {
			alistCfg = config.AlistConfig{}
			if config.IsHTTPTreeFile(t.TreeFile) {
				// 忽略 URL 中的认证凭据与临时签名查询串，避免仅刷新凭据导致基线失效。
				t.TreeFile = source.SanitizeURLForLog(t.TreeFile)
			}
		}
		t.SourceDir = strings.TrimSpace(t.SourceDir)
		if strings.HasPrefix(t.SourceDir, "/") {
			t.SourceDir = path.Clean(t.SourceDir)
		}
		t.WithSign = false
		normalizeGenericOutputForBaseline(&t)

	case config.SourceLocalFS:
		alistCfg = config.AlistConfig{}
		t.SourceDir = strings.TrimSpace(t.SourceDir)
		if t.SourceDir != "" {
			t.SourceDir = filepath.Clean(t.SourceDir)
		}
		t.TreeFile = ""
		t.WithSign = false
		normalizeGenericOutputForBaseline(&t)
	}

	// 规范化后缀列表与伴生下载配置，避免等价书写或无关开关差异导致指纹漂移。
	videoExts := append([]string(nil), t.Exts()...)
	sort.Strings(videoExts)
	t.VideoExts = videoExts

	if len(t.ExcludePatterns) > 0 {
		ex := make([]string, 0, len(t.ExcludePatterns))
		for _, p := range t.ExcludePatterns {
			p = strings.ToLower(strings.TrimSpace(p))
			if p != "" {
				ex = append(ex, p)
			}
		}
		sort.Strings(ex)
		t.ExcludePatterns = ex
	}

	dlMap := t.DownloadExts()
	dlExts := make([]string, 0, len(dlMap))
	for e := range dlMap {
		dlExts = append(dlExts, e)
	}
	sort.Strings(dlExts)
	t.Download = config.DownloadConfig{
		Enable:   len(dlExts) > 0,
		OtherExt: dlExts,
	}

	var payload any
	switch version {
	case baselineKeyV3OpenList:
		// v3.x 序列化结构包含无 omitempty 的 cd2 字段（输出 cd2: {}），保留兼容以平滑迁移 openlist 基线。
		payload = struct {
			Alist config.AlistConfig `yaml:"alist"`
			CD2   struct{}           `yaml:"cd2"`
			Task  config.TaskConfig  `yaml:"task"`
		}{Alist: alistCfg, Task: t}
	case baselineKeyV2OpenList:
		// v2 的 YAML 字段顺序和空值也参与哈希，保留原始结构以兼容旧快照。
		type legacyTask struct {
			ID          string                `yaml:"id"`
			Name        string                `yaml:"name"`
			Enabled     *bool                 `yaml:"enabled"`
			Cron        string                `yaml:"cron"`
			SourceDir   string                `yaml:"source_dir"`
			TargetDir   string                `yaml:"target_dir"`
			Mode        string                `yaml:"mode"`
			PublicURL   string                `yaml:"public_url"`
			URLPrefix   string                `yaml:"url_prefix"`
			PrefixTo    string                `yaml:"prefix_to"`
			URLEncode   *bool                 `yaml:"url_encode"`
			WithSign    bool                  `yaml:"with_sign"`
			Overwrite   bool                  `yaml:"overwrite"`
			Concurrency int                   `yaml:"concurrency"`
			VideoExts   []string              `yaml:"video_exts"`
			SyncDelete  bool                  `yaml:"sync_delete"`
			OnlyNew     bool                  `yaml:"only_new"`
			Download    config.DownloadConfig `yaml:"download"`
		}
		payload = struct {
			Alist config.AlistConfig `yaml:"alist"`
			Task  legacyTask         `yaml:"task"`
		}{Alist: alistCfg, Task: legacyTask{
			ID: t.ID, SourceDir: t.SourceDir, TargetDir: t.TargetDir, Mode: t.Mode,
			PublicURL: t.PublicURL, URLPrefix: t.URLPrefix, PrefixTo: t.PrefixTo,
			URLEncode: t.URLEncode, WithSign: t.WithSign, VideoExts: t.VideoExts,
			OnlyNew: t.OnlyNew, Download: t.Download,
		}}
	default:
		payload = struct {
			Alist config.AlistConfig `yaml:"alist"`
			Task  config.TaskConfig  `yaml:"task"`
		}{alistCfg, t}
	}
	data, _ := yaml.Marshal(payload)
	h := fnv.New64a()
	_, _ = h.Write(data)
	return h.Sum64()
}

// Config 返回当前配置副本。注意是浅拷贝（与 live 配置共享底层切片），调用方只读使用，不得修改。
func (a *App) Config() config.Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return *a.cfg
}

func copyBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneAuthConfig(a config.AuthConfig) config.AuthConfig {
	a.Enabled = copyBoolPtr(a.Enabled)
	return a
}

func (a *App) cloneConfigLocked() config.Config {
	cp := *a.cfg
	cp.Server.Auth = cloneAuthConfig(a.cfg.Server.Auth)
	cp.Notify.NotifyOnIngest = copyBoolPtr(a.cfg.Notify.NotifyOnIngest)
	cp.Notify.Daily4K.Enable = copyBoolPtr(a.cfg.Notify.Daily4K.Enable)
	cp.Notify.Daily4K.HideLocal = copyBoolPtr(a.cfg.Notify.Daily4K.HideLocal)
	cp.TVTracker.Enable = copyBoolPtr(a.cfg.TVTracker.Enable)
	cp.DeleteSync.RemoveEmptyDir = copyBoolPtr(a.cfg.DeleteSync.RemoveEmptyDir)
	if len(a.cfg.TVBox.AutoSync.Categories) > 0 {
		cp.TVBox.AutoSync.Categories = append([]string(nil), a.cfg.TVBox.AutoSync.Categories...)
	}
	if len(a.cfg.TVBox.Sites) > 0 {
		cp.TVBox.Sites = append([]config.TVBoxSite(nil), a.cfg.TVBox.Sites...)
	}
	cp.Tasks = make([]config.TaskConfig, len(a.cfg.Tasks))
	for i, t := range a.cfg.Tasks {
		t.Enabled = copyBoolPtr(t.Enabled)
		t.URLEncode = copyBoolPtr(t.URLEncode)
		t.SkipSymlinks = copyBoolPtr(t.SkipSymlinks)
		t.CleanAdNames = copyBoolPtr(t.CleanAdNames)
		t.HTTPAuth = t.HTTPAuth.Clone()
		if len(t.VideoExts) > 0 {
			t.VideoExts = append([]string(nil), t.VideoExts...)
		}
		if len(t.ExcludePatterns) > 0 {
			t.ExcludePatterns = append([]string(nil), t.ExcludePatterns...)
		}
		if len(t.Download.OtherExt) > 0 {
			t.Download.OtherExt = append([]string(nil), t.Download.OtherExt...)
		}
		cp.Tasks[i] = t
	}
	return cp
}

// UpdateConfig 校验、落盘并热加载新配置；完整保留现有认证配置，防止普通配置接口覆盖或绕过认证策略。
func (a *App) UpdateConfig(cfg *config.Config) error {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()

	a.mu.RLock()
	preservedAuth := cloneAuthConfig(a.cfg.Server.Auth)
	a.mu.RUnlock()
	cfg.Server.Auth = preservedAuth

	if err := config.Save(a.cfgPath, cfg); err != nil {
		return err
	}
	a.applyConfig(cfg)
	return nil
}

// UpdateAuthConfig 原子修改 server.auth 配置并持久化热加载。
func (a *App) UpdateAuthConfig(mutator func(*config.AuthConfig) error) error {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()

	a.mu.RLock()
	next := a.cloneConfigLocked()
	a.mu.RUnlock()

	if err := mutator(&next.Server.Auth); err != nil {
		return err
	}
	if err := config.Save(a.cfgPath, &next); err != nil {
		return err
	}
	a.applyConfig(&next)
	return nil
}

// NextRuns 返回各任务的下一次定时触发时间。
func (a *App) NextRuns() map[string]time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := map[string]time.Time{}
	for taskID, entryID := range a.entries {
		e := a.sched.Entry(entryID)
		if !e.Next.IsZero() {
			out[taskID] = e.Next
		}
	}
	return out
}

type preparedRun struct {
	alistCfg    config.AlistConfig
	subCfg      config.SubtitleGlobalConfig
	task        config.TaskConfig
	alistClient *alist.Client
	dlClient    *http.Client
	runner      *strm.Runner
	status      *TaskStatus
	tracker     *strm.ActivityTracker
	forceFull   bool
	subOnly     bool
	forceRetry  bool
}

// prepareTask 同步校验任务状态并原子占位 Running=true 与 wg.Add(1)，防止并发触发 TOCTOU 或与 Close 竞态。
func (a *App) prepareTask(taskID string, forceFull bool) (preparedRun, error) {
	return a.prepareTaskInternal(taskID, forceFull, false, false)
}

func (a *App) prepareTaskInternal(taskID string, forceFull, subOnly, forceRetry bool) (preparedRun, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.closed {
		return preparedRun{}, context.Canceled
	}
	t := a.cfg.Task(taskID)
	if t == nil {
		return preparedRun{}, fmt.Errorf("%w: %q", ErrTaskNotFound, taskID)
	}
	if !t.IsEnabled() {
		return preparedRun{}, fmt.Errorf("%w: %q", ErrTaskDisabled, taskID)
	}

	tracker := strm.NewActivityTracker()
	a.statusMu.Lock()
	st := a.status[taskID]
	if st == nil {
		st = &TaskStatus{}
		a.status[taskID] = st
	}
	if st.Running {
		a.statusMu.Unlock()
		return preparedRun{}, fmt.Errorf("%w: %q", ErrTaskRunning, taskID)
	}
	now := time.Now()
	st.Running = true
	st.FullScan = forceFull
	st.SubBackfill = subOnly
	st.CurrentDir = ""
	st.LastStart = &now
	st.LastError = ""
	st.Stats = nil
	st.RecentEvents = nil
	st.tracker = tracker
	a.statusMu.Unlock()

	a.wg.Add(1)
	taskCopy := *t
	taskCopy.HTTPAuth = t.HTTPAuth.Clone()
	if len(t.ExcludePatterns) > 0 {
		taskCopy.ExcludePatterns = append([]string(nil), t.ExcludePatterns...)
	}
	return preparedRun{
		alistCfg:    a.cfg.Alist,
		subCfg:      a.cfg.Subtitle,
		task:        taskCopy,
		alistClient: a.alistClient,
		dlClient:    a.dlHTTPClient,
		runner:      a.runner,
		status:      st,
		tracker:     tracker,
		forceFull:   forceFull,
		subOnly:     subOnly,
		forceRetry:  forceRetry,
	}, nil
}

// saveBaselineIfCurrent 在持读锁下校验当前配置仍启用 only_new 且指纹未漂移后再落盘基线，
// 防止热加载删除或关闭 only_new 期间由在途任务把已作废的基线重新写回磁盘。
func (a *App) saveBaselineIfCurrent(taskID string, key uint64, entries []string) error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cur := a.cfg.Task(taskID)
	if cur == nil || !cur.OnlyNew || baselineKey(a.cfg.Alist, *cur) != key {
		return nil
	}
	return a.baselines.Save(taskID, key, entries)
}

func (a *App) saveDirSnapshotIfCurrent(taskID string, key uint64, dirs map[string]source.DirSnapEntry) error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cur := a.cfg.Task(taskID)
	if cur == nil || !cur.DirDiff || cur.EffectiveSourceType() != config.SourceOpenList || dirSnapshotKey(a.cfg.Alist, *cur) != key {
		return nil
	}
	return a.dirSnapshots.Save(taskID, key, dirs)
}

func (a *App) executeTask(ctx context.Context, prep preparedRun) (stats *strm.Stats, err error) {
	defer a.wg.Done()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopCancel := context.AfterFunc(a.ctx, cancel)
	defer stopCancel()

	startTime := time.Now()
	tracker := prep.tracker
	log := a.log.With("task", prep.task.ID, "source_type", prep.task.EffectiveSourceType())
	missView := a.subMisses.ForTask(prep.task.ID)
	defer func() {
		missView.Flush()
		tracker.SetCurrentDir("")
		elapsed := time.Since(startTime).Round(100 * time.Millisecond)
		if err != nil {
			tracker.Emit(strm.EventError, "", fmt.Sprintf("任务异常结束（耗时 %s）: %v", elapsed, err))
		} else if stats != nil {
			if prep.subOnly {
				tracker.Emit(strm.EventInfo, "", fmt.Sprintf(
					"存量中文字幕补全完成（耗时 %s）：检查 STRM %d 部，已有/冷却跳过 %d 部，新下载中文字幕 %d 部",
					elapsed, stats.Scanned, stats.Skipped, stats.SubDownloaded,
				))
			} else {
				tracker.Emit(strm.EventInfo, "", fmt.Sprintf(
					"任务完成（耗时 %s）：检查目录 %d，跳过未变目录 %d，有效视频 %d，新增 STRM %d，跳过已有 %d，伴生下载 %d，在线中字 %d，过滤 %d，失败 %d",
					elapsed, stats.DirsScanned, stats.DirsSkipped, stats.Scanned, stats.Created,
					stats.Skipped, stats.Downloaded, stats.SubDownloaded, stats.Filtered, stats.Failed,
				))
			}
		}

		snap := tracker.Snapshot()
		a.statusMu.Lock()
		end := time.Now()
		prep.status.Running = false
		prep.status.CurrentDir = ""
		prep.status.LastEnd = &end
		prep.status.RecentEvents = snap.RecentEvents
		if err != nil {
			prep.status.LastError = err.Error()
			if stats != nil {
				prep.status.Stats = stats
			}
		} else {
			prep.status.Stats = stats
		}
		a.statusMu.Unlock()

		if err != nil {
			log.Error("任务失败", "err", err)
		} else if stats != nil {
			log.Info("任务完成", "sub_only", prep.subOnly, "dirs_scanned", stats.DirsScanned, "dirs_skipped", stats.DirsSkipped,
				"scanned", stats.Scanned, "created", stats.Created, "skipped", stats.Skipped,
				"filtered", stats.Filtered, "deleted", stats.Deleted, "downloaded", stats.Downloaded,
				"sub_downloaded", stats.SubDownloaded, "failed", stats.Failed, "baseline_skipped", stats.BaselineSkipped)
		}
	}()

	subRT := &strm.SubtitleRuntime{
		MediaClient:  a.subRangeClient,
		APIClient:    a.subAPIClient,
		GlobalCfg:    prep.subCfg,
		AlistBaseURL: prep.alistCfg.BaseURL,
		UserAgent:    prep.alistCfg.UserAgent,
		MissStore:    missView,
	}

	if prep.subOnly {
		modeNote := "自动跳过近期已探测无字幕的冷却条目"
		if prep.forceRetry {
			modeNote = "强制重试全部缺字幕条目（忽略冷却缓存）"
		}
		tracker.Emit(strm.EventInfo, prep.task.TargetDir, "开始盘点本地存量 STRM 并补全缺失中文字幕（"+modeNote+"）")
		log.Info("存量字幕补全开始", "target", prep.task.TargetDir, "force_retry", prep.forceRetry)
		stats = &strm.Stats{}
		err = prep.runner.BackfillSubtitles(runCtx, prep.task, subRT, strm.BackfillOptions{
			MaxAttempts: 0,
			ForceRetry:  prep.forceRetry,
		}, stats, tracker, log)
		return stats, err
	}

	src, err := buildSource(prep.alistClient, prep.dlClient, prep.task, log)
	if err != nil {
		return nil, err
	}

	var dirSnapKey uint64
	if olSrc, ok := src.(*source.OpenListSource); ok && prep.task.DirDiff {
		dirSnapKey = dirSnapshotKey(prep.alistCfg, prep.task)
		if prep.forceFull {
			olSrc.ConfigureDirDiff(nil, true)
			tracker.Emit(strm.EventInfo, prep.task.SourceDir, "开始强制全量重扫（忽略历史目录快照并将刷新快照）")
		} else if prevDirs, loaded := a.dirSnapshots.Load(prep.task.ID, dirSnapKey); loaded {
			olSrc.ConfigureDirDiff(prevDirs, false)
			tracker.Emit(strm.EventInfo, prep.task.SourceDir, fmt.Sprintf("开始目录对比增量扫描（已加载 %d 个历史目录快照，仅进入新增或修改时间变化的目录）", len(prevDirs)))
		} else {
			olSrc.ConfigureDirDiff(nil, false)
			tracker.Emit(strm.EventInfo, prep.task.SourceDir, "首次建立目录对比快照：本次将扫描完整目录树，后续运行仅扫描变动目录")
		}
	} else {
		tracker.Emit(strm.EventInfo, prep.task.SourceDir, "开始扫描任务")
	}

	var baseline []string
	var key uint64
	if prep.task.OnlyNew {
		key = baselineKey(prep.alistCfg, prep.task)
		keys := []uint64{key}
		if prep.task.EffectiveSourceType() == config.SourceOpenList {
			keys = append(keys,
				baselineKeyForVersion(prep.alistCfg, prep.task, baselineKeyV3OpenList),
				baselineKeyForVersion(prep.alistCfg, prep.task, baselineKeyV2OpenList),
			)
		}
		if old, ok := a.baselines.Load(prep.task.ID, keys...); ok {
			baseline = old
		} else {
			entries, videos, err := prep.runner.Snapshot(runCtx, src, prep.task)
			if err != nil {
				return nil, fmt.Errorf("建立基线快照失败: %w", err)
			}
			if err := a.saveBaselineIfCurrent(prep.task.ID, key, entries); err != nil {
				return nil, fmt.Errorf("保存基线快照失败: %w", err)
			}
			log.Info("已建立基线快照，后续仅处理新增/变化的文件", "files", len(entries), "videos", videos)
			tracker.Emit(strm.EventInfo, "", fmt.Sprintf("已建立 only_new 基线快照（共 %d 个文件 / %d 部视频）", len(entries), videos))
			return &strm.Stats{Scanned: videos}, nil
		}
	}
	log.Info("任务开始", "source", prep.task.SourceDir, "target", prep.task.TargetDir, "mode", prep.task.Mode, "dir_diff", prep.task.DirDiff, "force_full", prep.forceFull)
	res, err := prep.runner.RunWithOptions(runCtx, src, prep.task, baseline, subRT, tracker, log)
	if res != nil {
		stats = res.Stats
	}
	if err != nil {
		return stats, err
	}

	if olSrc, ok := src.(*source.OpenListSource); ok && prep.task.DirDiff {
		if nextDirs, ok := olSrc.BuildNextDirSnapshot(res.FailedFullIDs); ok {
			if saveErr := a.saveDirSnapshotIfCurrent(prep.task.ID, dirSnapKey, nextDirs); saveErr != nil {
				log.Warn("保存目录修改时间快照失败", "err", saveErr)
			}
		}
	}

	if prep.task.OnlyNew {
		if stats.Failed > 0 {
			log.Warn("任务存在失败项，基线暂不更新，失败文件将在下次运行时重试", "failed", stats.Failed)
		} else if err := a.saveBaselineIfCurrent(prep.task.ID, key, res.Baseline); err != nil {
			return stats, fmt.Errorf("更新基线快照失败: %w", err)
		}
	}
	if a.deleteSync != nil && prep.task.EffectiveSourceType() == config.SourceOpenList {
		selfDeleted := prep.task.SyncDelete && stats != nil && stats.Deleted > 0
		a.deleteSync.SyncTaskIndex(prep.task, selfDeleted)
	}
	return stats, nil
}

// StartTask 同步占位并异步启动一次任务（默认启用增量目录对比），供 HTTP 手动触发使用。
func (a *App) StartTask(taskID string) error {
	return a.StartTaskWithOptions(taskID, false)
}

// StartTaskWithOptions 同步占位并异步启动任务；forceFull 为 true 时忽略历史目录对比快照强制全量重扫。
func (a *App) StartTaskWithOptions(taskID string, forceFull bool) error {
	prep, err := a.prepareTask(taskID, forceFull)
	if err != nil {
		return err
	}
	go func() {
		if _, err := a.executeTask(a.ctx, prep); err != nil {
			a.log.Warn("手动触发任务结束", "task", taskID, "err", err)
		}
	}()
	return nil
}

// StartSubtitleBackfill 同步占位并异步启动本地存量无字幕 STRM 的一键中文字幕补全任务。
func (a *App) StartSubtitleBackfill(taskID string, forceRetry bool) error {
	prep, err := a.prepareTaskInternal(taskID, false, true, forceRetry)
	if err != nil {
		return err
	}
	go func() {
		if _, err := a.executeTask(a.ctx, prep); err != nil {
			a.log.Warn("手动触发存量字幕补全结束", "task", taskID, "err", err)
		}
	}()
	return nil
}

// RunSubtitleBackfill 同步执行指定任务的本地存量中文字幕补全。
func (a *App) RunSubtitleBackfill(ctx context.Context, taskID string, forceRetry bool) (*strm.Stats, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prep, err := a.prepareTaskInternal(taskID, false, true, forceRetry)
	if err != nil {
		return nil, err
	}
	return a.executeTask(ctx, prep)
}

// RunTask 同步执行一次任务；同一任务并发执行会被拒绝。
func (a *App) RunTask(ctx context.Context, taskID string) (*strm.Stats, error) {
	return a.RunTaskWithOptions(ctx, taskID, false)
}

// RunTaskWithOptions 同步执行一次任务，可选强制全量扫描。
func (a *App) RunTaskWithOptions(ctx context.Context, taskID string, forceFull bool) (*strm.Stats, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prep, err := a.prepareTask(taskID, forceFull)
	if err != nil {
		return nil, err
	}
	return a.executeTask(ctx, prep)
}

// Statuses 返回全部任务状态（运行中任务自动注入实时进度与最新变更事件摘要）。
func (a *App) Statuses() map[string]TaskStatus {
	a.statusMu.Lock()
	raw := make(map[string]TaskStatus, len(a.status))
	for k, v := range a.status {
		cp := *v
		if len(v.RecentEvents) > 0 {
			cp.RecentEvents = append([]strm.ActivityEvent(nil), v.RecentEvents...)
		}
		raw[k] = cp
	}
	a.statusMu.Unlock()

	for k, cp := range raw {
		if cp.Running && cp.tracker != nil {
			live := cp.tracker.Snapshot()
			cp.CurrentDir = live.CurrentDir
			statsCopy := live.Stats
			cp.Stats = &statsCopy
			cp.RecentEvents = live.RecentEvents
			raw[k] = cp
		}
	}
	return raw
}

// TaskLogsSnapshot 描述任务实时/最近一次运行的详细事件日志视图。
type TaskLogsSnapshot struct {
	TaskID      string               `json:"task_id"`
	Running     bool                 `json:"running"`
	FullScan    bool                 `json:"full_scan,omitempty"`
	SubBackfill bool                 `json:"sub_backfill,omitempty"`
	CurrentDir  string               `json:"current_dir,omitempty"`
	LastStart  *time.Time           `json:"last_start,omitempty"`
	LastEnd    *time.Time           `json:"last_end,omitempty"`
	LastError  string               `json:"last_error,omitempty"`
	Stats      *strm.Stats          `json:"stats,omitempty"`
	Events     []strm.ActivityEvent `json:"events"`
}

// TaskLogs 返回指定任务在 afterSeq 之后的实时扫描与更新事件列表。
func (a *App) TaskLogs(taskID string, afterSeq int64) (*TaskLogsSnapshot, error) {
	a.mu.RLock()
	exists := a.cfg.Task(taskID) != nil
	a.mu.RUnlock()
	if !exists {
		return nil, fmt.Errorf("%w: %q", ErrTaskNotFound, taskID)
	}

	a.statusMu.Lock()
	st := a.status[taskID]
	if st == nil {
		a.statusMu.Unlock()
		return &TaskLogsSnapshot{TaskID: taskID, Events: []strm.ActivityEvent{}}, nil
	}
	running := st.Running
	fullScan := st.FullScan
	subBackfill := st.SubBackfill
	lastStart := st.LastStart
	lastEnd := st.LastEnd
	lastErr := st.LastError
	savedStats := st.Stats
	tracker := st.tracker
	a.statusMu.Unlock()

	out := &TaskLogsSnapshot{
		TaskID:      taskID,
		Running:     running,
		FullScan:    fullScan,
		SubBackfill: subBackfill,
		LastStart:   lastStart,
		LastEnd:   lastEnd,
		LastError: lastErr,
		Stats:     savedStats,
		Events:    []strm.ActivityEvent{},
	}
	if tracker != nil {
		evs, curDir, liveStats := tracker.EventsAfter(afterSeq)
		out.Events = evs
		if running {
			out.CurrentDir = curDir
			sc := liveStats
			out.Stats = &sc
		}
	}
	return out, nil
}

// SourceTestRequest 描述统一源连通性测试请求参数。
type SourceTestRequest struct {
	SourceType   string                 `json:"source_type"`
	Mode         string                 `json:"mode"`
	BaseURL      string                 `json:"base_url"`
	Token        string                 `json:"token"`
	UserAgent    string                 `json:"user_agent"`
	TreeFile     string                 `json:"tree_file"`
	HTTPAuth     *config.HTTPAuthConfig `json:"http_auth,omitempty"`
	PublicURL    string                 `json:"public_url"`
	SourceDir    string                 `json:"source_dir"`
	SentinelFile string                 `json:"sentinel_file"`
}

// SourceTestResult 返回源探测诊断结果。
type SourceTestResult struct {
	Status  string         `json:"status"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// TestSource 探测任意数据源连通性或挂载/目录树可用性，不写入任何状态。
func TestSource(ctx context.Context, req SourceTestRequest) (*SourceTestResult, error) {
	switch strings.TrimSpace(req.SourceType) {
	case "", config.SourceOpenList:
		baseURL := config.NormalizeBaseURL(req.BaseURL)
		if baseURL == "" {
			return nil, fmt.Errorf("base_url 不能为空")
		}
		if err := config.ValidateHTTPURL(baseURL); err != nil {
			return nil, fmt.Errorf("base_url 非法，%w", err)
		}
		token := strings.TrimSpace(req.Token)
		if token == "" {
			return nil, fmt.Errorf("token 不能为空")
		}
		ua := strings.TrimSpace(req.UserAgent)
		if ua == "" {
			ua = config.DefaultUserAgent
		}
		c := alist.New(baseURL, token, 0, ua)
		bp, err := c.Me(ctx)
		if err != nil {
			return nil, err
		}
		details := map[string]any{"base_path": bp}
		msg := "OpenList 连接成功"
		if dir := strings.TrimSpace(req.SourceDir); dir != "" {
			if !strings.HasPrefix(dir, "/") {
				return nil, fmt.Errorf("source_dir %q 必须以 / 开头", dir)
			}
			cleanDir := path.Clean(dir)
			items, err := c.List(ctx, cleanDir, false)
			if err != nil {
				return nil, fmt.Errorf("OpenList 账号认证成功，但源目录 %s 探测失败: %w", cleanDir, err)
			}
			details["dir_entries"] = len(items)
			msg = fmt.Sprintf("OpenList 连接成功，源目录 %s 一级条目 %d 个", cleanDir, len(items))
		}
		return &SourceTestResult{
			Status:  "ok",
			Message: msg,
			Details: details,
		}, nil

	case config.SourceTree115:
		treeFile := strings.TrimSpace(req.TreeFile)
		if treeFile == "" {
			return nil, fmt.Errorf("tree_file 不能为空")
		}
		dir := strings.TrimSpace(req.SourceDir)
		if !strings.HasPrefix(dir, "/") {
			return nil, fmt.Errorf("source_dir 必须为以 / 开头的树内路径")
		}
		if err := config.ValidateHTTPAuth(req.HTTPAuth); err != nil {
			return nil, err
		}
		mode := strings.TrimSpace(req.Mode)
		pubURL := strings.TrimSpace(req.PublicURL)
		if mode == config.ModeHTTPURL {
			if pubURL == "" {
				return nil, fmt.Errorf("http_url 模式必须配置 public_url")
			}
			if err := config.ValidateHTTPPrefixURL(pubURL); err != nil {
				return nil, fmt.Errorf("public_url %w", err)
			}
		} else if pubURL != "" {
			if err := config.ValidateHTTPPrefixURL(pubURL); err != nil {
				return nil, fmt.Errorf("public_url %w", err)
			}
		}

		var olClient *alist.Client
		if config.IsOpenListTreeFile(treeFile) {
			if _, err := config.ParseOpenListTreePath(treeFile); err != nil {
				return nil, fmt.Errorf("tree_file 非法: %w", err)
			}
			baseURL := config.NormalizeBaseURL(req.BaseURL)
			token := strings.TrimSpace(req.Token)
			if baseURL == "" || token == "" {
				return nil, fmt.Errorf("使用 openlist:// 目录树需要先配置全局 OpenList 连接（base_url 与 token）")
			}
			if err := config.ValidateHTTPURL(baseURL); err != nil {
				return nil, fmt.Errorf("base_url 非法，%w", err)
			}
			ua := strings.TrimSpace(req.UserAgent)
			if ua == "" {
				ua = config.DefaultUserAgent
			}
			olClient = alist.New(baseURL, token, 0, ua)
		}

		probeTask := config.TaskConfig{
			SourceType: config.SourceTree115,
			TreeFile:   treeFile,
			SourceDir:  dir,
			HTTPAuth:   req.HTTPAuth.Clone(),
		}
		probeRes, err := source.ProbeTreeFile(ctx, olClient, source.NewHTTPClient(15*time.Second), probeTask)
		if err != nil {
			return nil, err
		}
		if probeRes.Entries == 0 {
			return nil, fmt.Errorf("目录树中 %s 下没有可扫描条目", path.Clean(dir))
		}
		details := map[string]any{
			"source_kind":  probeRes.SourceKind,
			"matched_file": probeRes.MatchedFile,
			"size":         probeRes.Size,
			"tree_entries": probeRes.Entries,
		}
		if !probeRes.ModTime.IsZero() {
			details["mod_time"] = probeRes.ModTime.Format(time.RFC3339)
		}
		displayName := probeRes.MatchedFile
		if probeRes.SourceKind == "local" {
			displayName = filepath.Base(probeRes.MatchedFile)
		}
		msg := fmt.Sprintf("已匹配目录树 %s，%s 下有 %d 个可扫描条目", displayName, path.Clean(dir), probeRes.Entries)
		return &SourceTestResult{
			Status:  "ok",
			Message: msg,
			Details: details,
		}, nil

	case config.SourceLocalFS:
		dir := strings.TrimSpace(req.SourceDir)
		if dir == "" || !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("source_dir 必须为本地绝对路径")
		}
		mount := source.DetectMountInfo(dir)
		fi, err := os.Stat(dir)
		if err != nil {
			if source.IsRemoteStaleError(mount.Remote, err) {
				return nil, fmt.Errorf("网络挂载 %s 已失效: %w", dir, err)
			}
			return nil, fmt.Errorf("源目录 %s 不存在或不可读: %w", dir, err)
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("源路径 %s 不是目录", dir)
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			if source.IsRemoteStaleError(mount.Remote, err) {
				return nil, fmt.Errorf("网络挂载 %s 已失效: %w", dir, err)
			}
			return nil, fmt.Errorf("读取目录 %s 失败: %w", dir, err)
		}
		details := map[string]any{
			"top_entries":         len(ents),
			"sentinel_configured": false,
			"mount_type":          string(mount.Kind),
			"mount_remote":        mount.Remote,
		}
		if sf := strings.TrimSpace(req.SentinelFile); sf != "" {
			if _, err := os.Stat(sf); err != nil {
				if source.IsRemoteStaleError(mount.Remote, err) {
					return nil, fmt.Errorf("网络挂载 %s 已失效（哨兵 %s）: %w", dir, sf, err)
				}
				return nil, fmt.Errorf("哨兵文件缺失 (%s)，疑似挂载未就绪: %w", sf, err)
			}
			details["sentinel_configured"] = true
			details["sentinel_ok"] = true
		} else if len(ents) == 0 {
			return nil, fmt.Errorf("目录 %s 当前为空，疑似 NFS/SMB 未挂载", dir)
		}
		return &SourceTestResult{
			Status:  "ok",
			Message: fmt.Sprintf("目录可读，一级条目 %d 个，挂载类型：%s", len(ents), mount.String()),
			Details: details,
		}, nil

	default:
		return nil, fmt.Errorf("不支持的 source_type: %q", req.SourceType)
	}
}

// TestAlist 用给定连接参数探测 OpenList 服务器（验证令牌与连通性）。
func TestAlist(ctx context.Context, baseURL, token, userAgent string) error {
	_, err := TestSource(ctx, SourceTestRequest{
		SourceType: config.SourceOpenList,
		BaseURL:    baseURL,
		Token:      token,
		UserAgent:  userAgent,
	})
	return err
}

// Close 停止调度器，取消并等待全部在途任务收敛退出。
func (a *App) Close() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	a.mu.Unlock()

	if a.wishlistMgr != nil {
		a.wishlistMgr.Close()
	}
	if a.tvboxMgr != nil {
		a.tvboxMgr.Close()
	}
	a.stopAutoFollowBarkTimer()
	a.cancel()
	<-a.sched.Stop().Done()
	a.wg.Wait()
}

// Wishlist 返回许愿中心管理器。
func (a *App) Wishlist() *wishlist.Manager {
	return a.wishlistMgr
}

// TVBox 返回内置 reality TV 采集与去广告代理管理器。
func (a *App) TVBox() *tvbox.Manager {
	return a.tvboxMgr
}

// Daily4K 返回每日 4K 新片早报管理器。
func (a *App) Daily4K() *notify.Daily4KRunner {
	return a.daily4k
}

// TVTracker 返回高清美剧（TV Series）追更管理器。
func (a *App) TVTracker() *tvtracker.Manager {
	return a.tvTracker
}

// Broadcast 返回手动汇总推送（差量播报）管理器。
func (a *App) Broadcast() *BroadcastManager {
	return a.broadcast
}

// DeleteSync 返回纯 Webhook 驱动的 Emby 删片同步管理器。
func (a *App) DeleteSync() *DeleteSyncManager {
	return a.deleteSync
}

func (a *App) seedRecentBroadcastItems() {
	if a.broadcast == nil {
		return
	}
	cutoff := time.Now().Add(-4 * time.Hour)
	var seeds []BroadcastItem
	if a.tvboxMgr != nil {
		for _, sh := range a.tvboxMgr.ListTracked() {
			if sh.AddedBy == "manual" && sh.LastSyncAt.After(cutoff) {
				seeds = append(seeds, BroadcastItem{
					Key:      "ev:tv:" + normBroadcastKey(sh.Title),
					Title:    fmt.Sprintf("%s（%d 集/期）", sh.Title, sh.EpisodeCount),
					Category: "综艺追剧 (reality TV)",
					Kind:     "tv",
					Detail:   sh.Remarks,
					AddedAt:  sh.LastSyncAt,
				})
			}
		}
	}
	if a.wishlistMgr != nil {
		for _, it := range a.wishlistMgr.List() {
			if it.Status == wishlist.StatusDone && it.TargetTaskID != "" && !isPrivateIngestTarget(it) && it.UpdatedAt.After(cutoff) {
				disp := strings.TrimSpace(it.Title)
				if idx := strings.Index(disp, " · "); idx > 0 {
					disp = strings.TrimSpace(disp[:idx])
				}
				kind := "movie"
				if isTVTarget(it.TargetPath, it.TargetLabel) {
					kind = "tv"
				}
				seeds = append(seeds, BroadcastItem{
					Key:      "ev:" + kind + ":" + normBroadcastKey(disp),
					Title:    disp,
					Category: it.TargetLabel,
					Kind:     kind,
					Detail:   it.SizeText,
					AddedAt:  it.UpdatedAt,
				})
			}
		}
	}
	a.broadcast.SeedRecentItems(seeds)
}

// Daily4KNextRun 返回每日 4K 新片早报的下一次定时触发时间。
func (a *App) Daily4KNextRun() *time.Time {
	a.mu.RLock()
	id := a.daily4kEntryID
	a.mu.RUnlock()
	if id == 0 {
		return nil
	}
	n := a.sched.Entry(id).Next
	if n.IsZero() {
		return nil
	}
	return &n
}

// TVTrackerNextRun 返回美剧 4K 追更的下一次定时巡检时间。
func (a *App) TVTrackerNextRun() *time.Time {
	a.mu.RLock()
	id := a.tvTrackerEntryID
	a.mu.RUnlock()
	if id == 0 {
		return nil
	}
	n := a.sched.Entry(id).Next
	if n.IsZero() {
		return nil
	}
	return &n
}

func (a *App) registerSystemCronJobs() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.registerSystemCronJobsLocked()
}

func (a *App) registerSystemCronJobsLocked() {
	if a.daily4kEntryID != 0 {
		a.sched.Remove(a.daily4kEntryID)
		a.daily4kEntryID = 0
	}
	if a.tvTrackerEntryID != 0 {
		a.sched.Remove(a.tvTrackerEntryID)
		a.tvTrackerEntryID = 0
	}
	if a.cfg == nil {
		return
	}

	// 1. 每日 4K 新片早报定时任务（默认 09:00）
	if a.daily4k != nil && a.cfg.Notify.Daily4K.EffectiveEnable() && notify.HasAnyChannel(a.cfg.Notify) {
		expr, err := notify.ParseDailyCron(a.cfg.Notify.Daily4K.EffectiveTime())
		if err != nil {
			a.log.Error("每日 4K 早报时间配置非法", "time", a.cfg.Notify.Daily4K.Time, "err", err)
		} else if id, err := a.sched.AddFunc(expr, func() {
			ctx, cancel := context.WithTimeout(a.ctx, 90*time.Second)
			defer cancel()
			if _, err := a.daily4k.Run(ctx, false, false); err != nil {
				a.log.Warn("每日 4K 早报执行失败", "err", err)
			}
		}); err == nil {
			a.daily4kEntryID = id
			a.log.Info("注册每日 4K 新片早报任务", "time", a.cfg.Notify.Daily4K.EffectiveTime(), "cron", expr)
		}
	}

	// 2. 高清美剧（TV Series）定时巡检追更任务（默认每 3 小时）
	if a.tvTracker != nil && a.cfg.TVTracker.EffectiveEnable() {
		hrs := a.cfg.TVTracker.EffectiveIntervalHours()
		expr := fmt.Sprintf("0 15 */%d * * *", hrs)
		if hrs == 1 {
			expr = "0 15 * * * *"
		} else if hrs >= 24 {
			expr = "0 15 0 * * *"
		}
		if id, err := a.sched.AddFunc(expr, func() {
			ctx, cancel := context.WithTimeout(a.ctx, 3*time.Minute)
			defer cancel()
			if _, err := a.tvTracker.CheckAll(ctx, ""); err != nil {
				a.log.Warn("美剧定时巡检失败", "err", err)
			}
		}); err == nil {
			a.tvTrackerEntryID = id
			a.log.Info("注册美剧 4K 定时追更任务", "interval_hours", hrs, "cron", expr)
		}
	}
}

// Recent4K 实现 notify.Daily4KHooks 接口。
func (a *App) Recent4K(ctx context.Context, days int, forceRefresh bool) *wishlist.Recent4KResponse {
	return a.wishlistMgr.Recent4K(ctx, days, forceRefresh)
}

// SubmitWish 实现 tvtracker.Hooks 接口。
func (a *App) SubmitWish(ctx context.Context, req wishlist.SubmitRequest) (*wishlist.WishItem, error) {
	return a.wishlistMgr.Submit(ctx, req)
}

// isPrivateIngestTarget 判断目标存放目录或任务是否属于私密目录（如 Xxx / xxxx），命中时静默跳过入库播报。
func isPrivateIngestTarget(item wishlist.WishItem) bool {
	hay := strings.ToLower(item.TargetTaskID + " " + item.TargetPath + " " + item.TargetLabel)
	return strings.Contains(hay, "xxx")
}

// buildIngestNotifyMessage 构造面向微信好友的入库上新消息（标题直接展示片名，正文不含后台管理地址）。
func buildIngestNotifyMessage(item wishlist.WishItem) (notify.Message, string) {
	displayTitle := strings.TrimSpace(item.Title)
	if idx := strings.Index(displayTitle, " · "); idx > 0 {
		displayTitle = strings.TrimSpace(displayTitle[:idx])
	}
	if displayTitle == "" {
		displayTitle = item.Title
	}
	// 限制标题内片名长度，避免微信通知卡片截断片名
	shortTitle := displayTitle
	if r := []rune(shortTitle); len(r) > 36 {
		shortTitle = string(r[:36]) + "…"
	}

	cat := strings.TrimSpace(item.TargetLabel)
	if idx := strings.Index(cat, " (/"); idx > 0 {
		cat = strings.TrimSpace(cat[:idx])
	}
	if cat == "" {
		cat = item.TargetPath
	}

	isTV := strings.Contains(strings.ToLower(item.TargetPath+" "+item.TargetLabel), "tv") ||
		strings.Contains(item.TargetLabel, "剧") ||
		strings.Contains(strings.ToLower(item.TargetPath), "reality")
	title := fmt.Sprintf("🎬 新片入库：《%s》", shortTitle)
	if isTV {
		title = fmt.Sprintf("📺 剧集更新：《%s》", shortTitle)
	}

	var mdLines []string
	mdLines = append(mdLines, fmt.Sprintf("**片名**：%s", displayTitle))
	if cat != "" {
		mdLines = append(mdLines, fmt.Sprintf("**分类**：%s", cat))
	}
	if item.SizeText != "" {
		mdLines = append(mdLines, fmt.Sprintf("**体积**：%s", item.SizeText))
	}
	mdLines = append(mdLines, "已入库 Emby 并自动匹配中文字幕，打开 **Infuse / 网易爆米花 / Emby** 即可直接观看！")

	return notify.Message{
		Title:    title,
		Body:     fmt.Sprintf("《%s》已入库 Emby，打开 Infuse / 爆米花即可观看", shortTitle),
		Markdown: strings.Join(mdLines, "\n\n"),
		URL:      "", // 明确置空，不向微信好友暴露后台地址
		Group:    "OmniStrm-Ready",
		Scope:    notify.ScopeAudience,
	}, displayTitle
}

// OnIngestDone 实现 wishlist.Hooks 与 tvbox.Hooks 接口：
// 1. 绝不自动向 Server酱 逐条发推送（节省每天免费额度），改为记入待汇总播报差异清单，由右上角「推送上新」一键打包发送；
// 2. 若属于自动追更新集/新期（夸克自动追更、综艺自动追更等），自动向管理员 Bark 推送即时提醒。
func (a *App) OnIngestDone(ctx context.Context, item wishlist.WishItem) {
	if isPrivateIngestTarget(item) {
		a.log.Info("跳过私密目录的入库记录与推送", "task", item.TargetTaskID, "path", item.TargetPath)
		return
	}
	if a.broadcast != nil {
		a.broadcast.RecordIngest(item)
	}

	// 自动追更产生的更新自动推送到管理员 Bark（个人实时提醒，不消耗 Server酱额度）；
	// 同一时间窗口（15 秒内）多条追更自动合并成 1 条通知，避免连弹多条刷屏。
	isAutoUpdate := item.Source == "auto_follow" || (item.AutoFollow && item.FollowNewCnt > 0)
	if !isAutoUpdate {
		return
	}
	if !notify.HasAdminChannel(a.Config().Notify) {
		return
	}
	a.enqueueAutoFollowBark(item)
}

func (a *App) stopAutoFollowBarkTimer() {
	a.followBarkMu.Lock()
	if a.followBarkTimer != nil {
		a.followBarkTimer.Stop()
		a.followBarkTimer = nil
	}
	a.followBarkPending = nil
	a.followBarkMu.Unlock()
}

func (a *App) enqueueAutoFollowBark(item wishlist.WishItem) {
	displayTitle := strings.TrimSpace(item.Title)
	if displayTitle == "" {
		displayTitle = "新影视资源"
	}
	shortTitle := displayTitle
	if rs := []rune(shortTitle); len(rs) > 48 {
		shortTitle = string(rs[:48]) + "…"
	}
	isTV := strings.Contains(strings.ToLower(item.TargetPath+" "+item.TargetLabel), "tv") ||
		strings.Contains(item.TargetLabel, "剧") ||
		strings.Contains(strings.ToLower(item.TargetPath), "reality")

	a.followBarkMu.Lock()
	defer a.followBarkMu.Unlock()

	dup := false
	for _, existing := range a.followBarkPending {
		if existing.Title == shortTitle {
			dup = true
			break
		}
	}
	if !dup {
		a.followBarkPending = append(a.followBarkPending, autoFollowBarkEntry{
			Title: shortTitle,
			IsTV:  isTV,
		})
	}
	if a.followBarkTimer != nil {
		a.followBarkTimer.Stop()
	}
	a.followBarkTimer = time.AfterFunc(autoFollowBarkBatchWindow, a.flushAutoFollowBark)
}

func (a *App) flushAutoFollowBark() {
	a.followBarkMu.Lock()
	entries := a.followBarkPending
	a.followBarkPending = nil
	a.followBarkTimer = nil
	a.followBarkMu.Unlock()

	if len(entries) == 0 {
		return
	}
	cfg := a.Config().Notify
	if !notify.HasAdminChannel(cfg) {
		return
	}

	var title, body string
	if len(entries) == 1 {
		e := entries[0]
		if e.IsTV {
			title = fmt.Sprintf("📺 剧集更新：《%s》", e.Title)
		} else {
			title = fmt.Sprintf("🎬 新片入库：《%s》", e.Title)
		}
		body = fmt.Sprintf("《%s》已入库 Emby，打开 Infuse / 爆米花即可观看", e.Title)
	} else {
		allTV := true
		var lines []string
		for _, e := range entries {
			if !e.IsTV {
				allTV = false
			}
			lines = append(lines, "• "+e.Title)
		}
		if allTV {
			title = fmt.Sprintf("📺 追更上新：%d 项已入库 Emby", len(entries))
		} else {
			title = fmt.Sprintf("🎬 影视上新：%d 项已入库 Emby", len(entries))
		}
		body = strings.Join(lines, "\n") + "\n\n已入库 Emby，打开 Infuse / 爆米花即可观看"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	msg := notify.Message{
		Title: title,
		Body:  body,
		URL:   "", // 留空不自动跳转，方便直接在 Bark 内查看完整清单
		Group: "OmniStrm-Ready",
		Scope: notify.ScopeAdmin,
	}
	res := notify.Send(ctx, nil, cfg, msg)
	if errStr := notify.FormatErrors(res); errStr != "" {
		a.log.Warn("自动追更合并 Bark 提醒发送失败", "count", len(entries), "err", errStr)
	} else {
		a.log.Info("已发送自动追更合并 Bark 提醒", "count", len(entries), "title", title)
	}
}

// TestIngestBroadcast 发送一条真实格式的「入库上新微信播报」测试消息（优先复用最近一条非私密已入库片名，不含后台地址）。
func (a *App) TestIngestBroadcast(ctx context.Context, override config.NotifyConfig) ([]notify.ChannelResult, string, error) {
	cfg := a.Config().Notify
	if strings.TrimSpace(override.ServerChanKeys) != "" {
		cfg.ServerChanKeys = override.ServerChanKeys
	}
	if strings.TrimSpace(override.WeComWebhook) != "" {
		cfg.WeComWebhook = override.WeComWebhook
	}
	if strings.TrimSpace(override.PushPlusToken) != "" {
		cfg.PushPlusToken = override.PushPlusToken
		cfg.PushPlusTopic = override.PushPlusTopic
	}
	if !notify.HasAudienceChannel(cfg) {
		return nil, "", fmt.Errorf("请先填写 Server酱 SendKey（或企业微信/PushPlus）")
	}

	sample := wishlist.WishItem{
		Title:       "示例新片 (2026)",
		TargetLabel: "电影 (Movie)",
		TargetPath:  "/115/Movie",
		SizeText:    "18.6 GB",
	}
	if a.wishlistMgr != nil {
		for _, it := range a.wishlistMgr.List() {
			if it.Status == wishlist.StatusDone && it.TargetTaskID != "" && !isPrivateIngestTarget(it) {
				sample = it
				break
			}
		}
	}
	msg, displayTitle := buildIngestNotifyMessage(sample)
	results := notify.Send(ctx, nil, cfg, msg)
	return results, displayTitle, nil
}

// GetConfig 实现 wishlist.Hooks 接口。
func (a *App) GetConfig() config.Config {
	return a.Config()
}

// GetAlistClient 实现 wishlist.Hooks 接口。
func (a *App) GetAlistClient() *alist.Client {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.alistClient
}

// RunTaskSync 实现 wishlist.Hooks 接口，同步执行关联任务增量扫描与字幕补全。
func (a *App) RunTaskSync(ctx context.Context, taskID string) error {
	_, err := a.RunTask(ctx, taskID)
	return err
}

// RefreshEmby 实现 wishlist.Hooks 接口，通知 Emby 刷新媒体库。
func (a *App) RefreshEmby(ctx context.Context) error {
	a.mu.RLock()
	ec := a.embyClient
	a.mu.RUnlock()
	if ec == nil || !ec.Configured() {
		return nil
	}
	return ec.RefreshLibrary(ctx)
}

// SaveQuarkCookie 原子更新并持久化刷新后的夸克网页 Cookie（供网页扫码登录与 Set-Cookie 自动续期调用）。
func (a *App) SaveQuarkCookie(cookie string) error {
	ck := strings.TrimSpace(cookie)
	if ck == "" {
		return nil
	}
	a.updateMu.Lock()
	defer a.updateMu.Unlock()

	a.mu.RLock()
	if strings.TrimSpace(a.cfg.Wishlist.QuarkCookie) == ck {
		a.mu.RUnlock()
		return nil
	}
	next := a.cloneConfigLocked()
	a.mu.RUnlock()

	next.Wishlist.QuarkCookie = ck
	if err := config.Save(a.cfgPath, &next); err != nil {
		return err
	}
	a.applyConfig(&next)
	a.log.Info("夸克网页 Cookie 已自动更新并持久化")
	return nil
}
