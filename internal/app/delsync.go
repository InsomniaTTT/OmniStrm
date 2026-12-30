package app

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/alist"
	"strm-gen/internal/config"
	"strm-gen/internal/notify"
)

// StrmIndexEntry 记录单条本地 .strm 与远端 OpenList/115 原视频路径的只读映射。
// 仅用于在 Emby 触发 Webhook 删片（此时本地 .strm 已被 Emby 删除）时反查远端 115 路径，绝不主动扫盘删文件。
type StrmIndexEntry struct {
	LocalPath  string `json:"local_path"`
	TaskID     string `json:"task_id"`
	TaskName   string `json:"task_name"`
	SourceRoot string `json:"source_root"`
	RemotePath string `json:"remote_path"`
	Title      string `json:"title"`
}

// PendingDelete 表示等待管理员在 WebUI 手动一键确认删除的 115 远端条目。
type PendingDelete struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	ItemType   string    `json:"item_type,omitempty"`
	TaskID     string    `json:"task_id"`
	TaskName   string    `json:"task_name"`
	LocalPath  string    `json:"local_path"`
	SourceRoot string    `json:"source_root"`
	RemotePath string    `json:"remote_path"`
	Source     string    `json:"source"`
	Reason     string    `json:"reason,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// DeleteLogEntry 记录最近同步删片/忽略/拦截历史。
type DeleteLogEntry struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	TaskID     string    `json:"task_id,omitempty"`
	RemotePath string    `json:"remote_path"`
	Status     string    `json:"status"` // deleted | ignored | error | blocked
	Detail     string    `json:"detail,omitempty"`
	Source     string    `json:"source,omitempty"`
	RemovedDir string    `json:"removed_dir,omitempty"`
	At         time.Time `json:"at"`
}

// EmbyWebhookPayload 兼容 Emby 官方 Premiere Webhook、OmniStrm.Webhook 官方 SDK 插件与 Jellyfin Webhook 载荷。
type EmbyWebhookPayload struct {
	Event            string          `json:"Event"`
	NotificationType string          `json:"NotificationType"`
	Source           string          `json:"Source"`
	Title            string          `json:"Title"`
	ItemName         string          `json:"ItemName"`
	ItemPath         string          `json:"ItemPath"`
	ItemType         string          `json:"ItemType"`
	StrmContent      string          `json:"StrmContent"`
	Item             *EmbyWebhookObj `json:"Item"`
}

// EmbyWebhookObj 表示 Emby Webhook 载荷里的 Item 对象。
type EmbyWebhookObj struct {
	ID         string `json:"Id"`
	Name       string `json:"Name"`
	Path       string `json:"Path"`
	Type       string `json:"Type"`
	SeriesName string `json:"SeriesName"`
}

// WebhookHandleResult 返回 Webhook 接收接口的处理摘要。
type WebhookHandleResult struct {
	Status  string   `json:"status"` // ok | ignored | queued | deleted | circuit_breaker
	Action  string   `json:"action,omitempty"`
	Message string   `json:"message"`
	Matched int      `json:"matched"`
	Deleted int      `json:"deleted,omitempty"`
	Queued  int      `json:"queued,omitempty"`
	Paths   []string `json:"paths,omitempty"`
}

// DeleteSyncStateSnapshot 返回给 WebUI 的完整状态视图。
type DeleteSyncStateSnapshot struct {
	Enabled         bool             `json:"enabled"`
	Mode            string           `json:"mode"`
	MaxBatch        int              `json:"max_batch"`
	RemoveEmptyDir  bool             `json:"remove_empty_dir"`
	WebhookToken    string           `json:"webhook_token"`
	EmbyPathPrefix  string           `json:"emby_path_prefix"`
	LocalPathPrefix string           `json:"local_path_prefix"`
	IndexedCount    int              `json:"indexed_count"`
	LastIndexedAt   *time.Time       `json:"last_indexed_at,omitempty"`
	LastWebhookAt   *time.Time       `json:"last_webhook_at,omitempty"`
	LastWebhookInfo string           `json:"last_webhook_info,omitempty"`
	Pending         []PendingDelete  `json:"pending"`
	History         []DeleteLogEntry `json:"history"`
}

type deleteSyncDiskState struct {
	Index           map[string]StrmIndexEntry `json:"index"`
	Pending         []PendingDelete           `json:"pending"`
	History         []DeleteLogEntry          `json:"history"`
	LastIndexedAt   *time.Time                `json:"last_indexed_at,omitempty"`
	LastWebhookAt   *time.Time                `json:"last_webhook_at,omitempty"`
	LastWebhookInfo string                    `json:"last_webhook_info,omitempty"`
}

// DeleteSyncManager 负责纯 Webhook 驱动的 Emby → 115 同步删片管理。
// 严格遵循：绝不做定时扫盘删片（无方案 A），仅响应带密钥认证的 Emby/Jellyfin Webhook 事件。
type DeleteSyncManager struct {
	statePath string
	getCfg    func() config.Config
	getAlist  func() *alist.Client
	log       *slog.Logger

	mu              sync.Mutex
	index           map[string]StrmIndexEntry
	pending         []PendingDelete
	history         []DeleteLogEntry
	lastIndexedAt   *time.Time
	lastWebhookAt   *time.Time
	lastWebhookInfo string
	suppressed      map[string]time.Time // OmniStrm 自身 sync_delete 刚删除的本地路径抑制表（防止 Emby 扫库回环）
	inFlight        map[string]bool      // 正在执行远端删除的 remote_path 去重表（防止删整部美剧时 Episode/Season/Series 并发重复删）
	autoDeleteTimes []time.Time          // 60 秒滑动窗口内自动删计数，用于批量熔断
}

const (
	deleteHistoryMax     = 50
	selfDeleteSuppressTT = 15 * time.Minute
	burstWindow          = 60 * time.Second
)

// NewDeleteSyncManager 创建并加载持久化索引与待删队列。
func NewDeleteSyncManager(statePath string, getCfg func() config.Config, getAlist func() *alist.Client, log *slog.Logger) *DeleteSyncManager {
	if log == nil {
		log = slog.Default()
	}
	m := &DeleteSyncManager{
		statePath:  statePath,
		getCfg:     getCfg,
		getAlist:   getAlist,
		log:        log,
		index:      map[string]StrmIndexEntry{},
		suppressed: map[string]time.Time{},
		inFlight:   map[string]bool{},
	}
	m.load()
	return m
}

// GenerateWebhookToken 生成 32 位随机十六进制 Webhook 鉴权令牌。
func GenerateWebhookToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (m *DeleteSyncManager) load() {
	raw, err := os.ReadFile(m.statePath)
	if err != nil || len(raw) == 0 {
		return
	}
	var st deleteSyncDiskState
	if err := json.Unmarshal(raw, &st); err != nil {
		m.log.Warn("读取 delete_sync_state.json 失败，将重建索引", "err", err)
		return
	}
	if st.Index != nil {
		m.index = st.Index
	}
	m.pending = st.Pending
	m.history = st.History
	m.lastIndexedAt = st.LastIndexedAt
	m.lastWebhookAt = st.LastWebhookAt
	m.lastWebhookInfo = st.LastWebhookInfo
}

func (m *DeleteSyncManager) saveLocked() {
	if m.statePath == "" {
		return
	}
	if len(m.history) > deleteHistoryMax {
		m.history = m.history[:deleteHistoryMax]
	}
	st := deleteSyncDiskState{
		Index:           m.index,
		Pending:         m.pending,
		History:         m.history,
		LastIndexedAt:   m.lastIndexedAt,
		LastWebhookAt:   m.lastWebhookAt,
		LastWebhookInfo: m.lastWebhookInfo,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.statePath), 0o755)
	tmp := m.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, m.statePath)
	}
}

// VerifyToken 使用常量时间比对校验 Webhook 密钥。
func (m *DeleteSyncManager) VerifyToken(provided string) bool {
	expected := strings.TrimSpace(m.getCfg().DeleteSync.WebhookToken)
	provided = strings.TrimSpace(provided)
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// State 返回当前完整状态快照供 WebUI 展示。
func (m *DeleteSyncManager) State() DeleteSyncStateSnapshot {
	cfg := m.getCfg().DeleteSync
	m.mu.Lock()
	defer m.mu.Unlock()
	pend := append([]PendingDelete(nil), m.pending...)
	hist := append([]DeleteLogEntry(nil), m.history...)
	var lastIdx, lastWh *time.Time
	if m.lastIndexedAt != nil {
		t := *m.lastIndexedAt
		lastIdx = &t
	}
	if m.lastWebhookAt != nil {
		t := *m.lastWebhookAt
		lastWh = &t
	}
	return DeleteSyncStateSnapshot{
		Enabled:         cfg.Enable,
		Mode:            cfg.EffectiveMode(),
		MaxBatch:        cfg.EffectiveMaxBatch(),
		RemoveEmptyDir:  cfg.EffectiveRemoveEmptyDir(),
		WebhookToken:    cfg.WebhookToken,
		EmbyPathPrefix:  cfg.EffectiveEmbyPathPrefix(),
		LocalPathPrefix: cfg.EffectiveLocalPathPrefix(),
		IndexedCount:    len(m.index),
		LastIndexedAt:   lastIdx,
		LastWebhookAt:   lastWh,
		LastWebhookInfo: m.lastWebhookInfo,
		Pending:         pend,
		History:         hist,
	}
}

// RefreshIndex 只读扫描所有启用中的 OpenList 任务目录，刷新「本地 .strm → 远端 OpenList/115 路径」映射字典。
// 本函数绝不触发任何远端删除操作！
func (m *DeleteSyncManager) RefreshIndex() int {
	cfg := m.getCfg()
	next := make(map[string]StrmIndexEntry)
	for _, t := range cfg.Tasks {
		if !t.IsEnabled() || t.EffectiveSourceType() != config.SourceOpenList {
			continue
		}
		scanTaskStrmIndex(t, next)
	}
	now := time.Now()
	m.mu.Lock()
	m.index = next
	m.lastIndexedAt = &now
	m.saveLocked()
	cnt := len(m.index)
	m.mu.Unlock()
	return cnt
}

// SyncTaskIndex 在单个扫库任务结束后更新该任务的只读路径映射；
// 若任务刚通过 sync_delete 移除了本地 .strm，将其记入抑制表，防止 Emby 随后扫库触发误回环。
func (m *DeleteSyncManager) SyncTaskIndex(task config.TaskConfig, recordSelfDeleted bool) {
	if !task.IsEnabled() || task.EffectiveSourceType() != config.SourceOpenList {
		return
	}
	fresh := make(map[string]StrmIndexEntry)
	scanTaskStrmIndex(task, fresh)

	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()

	for lp, old := range m.index {
		if old.TaskID != task.ID {
			continue
		}
		if _, stillExists := fresh[lp]; !stillExists {
			if recordSelfDeleted {
				m.suppressed[lp] = now.Add(selfDeleteSuppressTT)
			}
			delete(m.index, lp)
		}
	}
	for lp, ent := range fresh {
		m.index[lp] = ent
		delete(m.suppressed, lp)
	}
	m.pruneSuppressedLocked(now)
	m.lastIndexedAt = &now
	m.saveLocked()
}

func (m *DeleteSyncManager) pruneSuppressedLocked(now time.Time) {
	for k, exp := range m.suppressed {
		if now.After(exp) {
			delete(m.suppressed, k)
		}
	}
}

func scanTaskStrmIndex(task config.TaskConfig, out map[string]StrmIndexEntry) {
	root := filepath.Clean(strings.TrimSpace(task.TargetDir))
	srcRoot := path.Clean(strings.TrimSpace(task.SourceDir))
	if root == "" || srcRoot == "" || !strings.HasPrefix(srcRoot, "/") {
		return
	}
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".strm") {
			return nil
		}
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return nil
		}
		remotePath, ok := ParseRemotePathFromStrm(string(raw), srcRoot)
		if !ok {
			return nil
		}
		cleanLocal := normalizeLocalKey(p)
		out[cleanLocal] = StrmIndexEntry{
			LocalPath:  cleanLocal,
			TaskID:     task.ID,
			TaskName:   task.Name,
			SourceRoot: srcRoot,
			RemotePath: remotePath,
			Title:      deriveTitleFromStrm(cleanLocal, remotePath),
		}
		return nil
	})
}

func normalizeLocalKey(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	return path.Clean(s)
}

// ParseRemotePathFromStrm 从 .strm 文件内容解析出 OpenList 远端路径（如 /115/Movie/Foo/Foo.mkv），
// 并严格校验其位于 sourceRoot 子目录下且不含路径穿越。
func ParseRemotePathFromStrm(content, sourceRoot string) (string, bool) {
	line := ""
	for _, rawLine := range strings.Split(content, "\n") {
		s := strings.TrimSpace(rawLine)
		if s != "" {
			line = s
			break
		}
	}
	if line == "" {
		return "", false
	}
	srcRoot := path.Clean(strings.TrimSpace(sourceRoot))
	if srcRoot == "" || srcRoot == "/" || !strings.HasPrefix(srcRoot, "/") {
		return "", false
	}

	var remote string
	low := strings.ToLower(line)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		u, err := url.Parse(line)
		if err != nil {
			return "", false
		}
		// u.EscapedPath 保留原始编码以便逐段 PathUnescape；直接取 u.Path 已经过标准解码
		p := u.Path
		if strings.HasPrefix(p, "/d/") {
			p = strings.TrimPrefix(p, "/d")
		} else if strings.HasPrefix(p, "/p/") {
			p = strings.TrimPrefix(p, "/p")
		} else {
			// 支持自定义前缀（例如 /api/quark/{tok}/d/... 或反代路径含 /d/...）
			if idx := strings.Index(p, "/d/"); idx >= 0 {
				p = p[idx+2:]
			}
		}
		if unesc, uErr := url.PathUnescape(p); uErr == nil && strings.HasPrefix(unesc, "/") {
			p = unesc
		}
		remote = p
	} else if strings.HasPrefix(line, "/") {
		remote = line
	} else {
		return "", false
	}

	if strings.Contains(remote, "\x00") {
		return "", false
	}
	for _, seg := range strings.Split(remote, "/") {
		if seg == ".." {
			return "", false
		}
	}
	remote = path.Clean(remote)
	if remote == srcRoot || !strings.HasPrefix(remote, srcRoot+"/") {
		return "", false
	}
	return remote, true
}

func deriveTitleFromStrm(localPath, remotePath string) string {
	base := strings.TrimSuffix(path.Base(localPath), path.Ext(localPath))
	if base != "" && base != "." && base != "/" {
		return base
	}
	return strings.TrimSuffix(path.Base(remotePath), path.Ext(remotePath))
}

// mapEmbyPathToLocal 将 Emby 容器内的路径（如 /media/Movie/...）映射为 OmniStrm 本地路径（/data/strm/Movie/...）。
func mapEmbyPathToLocal(embyPath string, cfg config.DeleteSyncConfig) string {
	p := normalizeLocalKey(embyPath)
	if p == "" || p == "." {
		return ""
	}
	embyPref := normalizeLocalKey(cfg.EffectiveEmbyPathPrefix())
	localPref := normalizeLocalKey(cfg.EffectiveLocalPathPrefix())
	if p == embyPref {
		return localPref
	}
	if strings.HasPrefix(p, embyPref+"/") {
		return localPref + strings.TrimPrefix(p, embyPref)
	}
	return p
}

// HandleWebhook 处理来自 Emby / Jellyfin / OmniStrm.Webhook 插件的删除事件回调。
func (m *DeleteSyncManager) HandleWebhook(ctx context.Context, payload EmbyWebhookPayload) WebhookHandleResult {
	now := time.Now()
	ev := strings.TrimSpace(payload.Event)
	if ev == "" {
		ev = strings.TrimSpace(payload.NotificationType)
	}
	evLow := strings.ToLower(ev)
	src := strings.TrimSpace(payload.Source)
	if src == "" {
		src = "emby_webhook"
	}

	// 支持测试 Webhook 连通性
	if evLow == "system.webhooktest" || evLow == "omnistrm.test" || evLow == "test" {
		m.mu.Lock()
		m.lastWebhookAt = &now
		m.lastWebhookInfo = fmt.Sprintf("收到测试事件 (%s)", src)
		m.saveLocked()
		m.mu.Unlock()
		return WebhookHandleResult{
			Status:  "ok",
			Action:  "test_received",
			Message: "Webhook 连通性测试成功",
		}
	}

	if evLow != "library.deleted" && evLow != "itemdeleted" && evLow != "item.deleted" {
		return WebhookHandleResult{
			Status:  "ignored",
			Action:  "event_not_delete",
			Message: fmt.Sprintf("忽略非删除事件: %s", ev),
		}
	}

	itemPath := strings.TrimSpace(payload.ItemPath)
	itemName := strings.TrimSpace(payload.ItemName)
	itemType := strings.TrimSpace(payload.ItemType)
	if payload.Item != nil {
		if strings.TrimSpace(payload.Item.Path) != "" {
			itemPath = strings.TrimSpace(payload.Item.Path)
		}
		if strings.TrimSpace(payload.Item.Name) != "" {
			itemName = strings.TrimSpace(payload.Item.Name)
		}
		if strings.TrimSpace(payload.Item.Type) != "" {
			itemType = strings.TrimSpace(payload.Item.Type)
		}
		if payload.Item.SeriesName != "" && itemName != "" && !strings.Contains(itemName, payload.Item.SeriesName) {
			itemName = payload.Item.SeriesName + " - " + itemName
		}
	}

	cfg := m.getCfg()
	dsCfg := cfg.DeleteSync

	m.mu.Lock()
	m.lastWebhookAt = &now
	m.lastWebhookInfo = fmt.Sprintf("%s · %s (%s)", ev, firstNonEmptyStr(itemName, path.Base(itemPath)), src)
	m.saveLocked()
	m.mu.Unlock()

	if !dsCfg.Enable {
		return WebhookHandleResult{
			Status:  "ignored",
			Action:  "disabled",
			Message: "Webhook 已到达，但「Emby 删片同步 115」开关未启用",
		}
	}
	if itemPath == "" {
		return WebhookHandleResult{
			Status:  "ignored",
			Action:  "empty_path",
			Message: "事件未包含媒体文件路径（Item.Path 为空）",
		}
	}

	localPath := mapEmbyPathToLocal(itemPath, dsCfg)
	targets, suppressedCnt := m.resolveTargets(localPath, payload.StrmContent, itemName, cfg)
	if len(targets) == 0 {
		if suppressedCnt > 0 {
			m.log.Info("忽略 OmniStrm 自身 sync_delete 触发的 Emby 删除回环", "path", localPath)
			return WebhookHandleResult{
				Status:  "ignored",
				Action:  "self_sync_delete",
				Message: "属于 OmniStrm 自身 sync_delete 清理，已自动忽略防回环",
			}
		}
		return WebhookHandleResult{
			Status:  "ignored",
			Action:  "not_indexed",
			Message: fmt.Sprintf("未在 OpenList/115 索引中找到对应 .strm（可能为非 115 目录或未建立索引）: %s", localPath),
		}
	}

	mode := dsCfg.EffectiveMode()
	maxBatch := dsCfg.EffectiveMaxBatch()

	// 检查自动删模式的 60 秒批量熔断保护（max_batch == 0 表示关闭熔断，支持整部美剧批量删除）
	trippedBreaker := false
	if mode == "auto" && maxBatch > 0 {
		m.mu.Lock()
		m.pruneBurstLocked(now)
		if len(m.autoDeleteTimes)+len(targets) > maxBatch {
			trippedBreaker = true
		}
		m.mu.Unlock()
	}

	if mode == "confirm" || trippedBreaker {
		reason := ""
		if trippedBreaker {
			reason = fmt.Sprintf("触发 60 秒批量熔断上限（阈值 %d 部），已自动转入人工确认", maxBatch)
		}
		added, titles, paths := m.enqueuePending(targets, itemType, src, reason, now)
		if added > 0 {
			m.notifyPendingBark(ctx, cfg.Notify, titles, trippedBreaker, maxBatch, targets)
		}
		if trippedBreaker {
			return WebhookHandleResult{
				Status:  "circuit_breaker",
				Action:  "queued_for_confirm",
				Message: fmt.Sprintf("触发批量熔断保护：已拦截 %d 条并转入待删列表等待人工确认", added),
				Matched: len(targets),
				Queued:  added,
				Paths:   paths,
			}
		}
		return WebhookHandleResult{
			Status:  "queued",
			Action:  "queued_for_confirm",
			Message: fmt.Sprintf("已加入待删确认列表（%d 条），请在 OmniStrm 确认后同步删除 115", added),
			Matched: len(targets),
			Queued:  added,
			Paths:   paths,
		}
	}

	// auto 模式且未触发熔断：直接移入 115 回收站（并发去重，防止删整部美剧时 Episode/Season/Series 同时触发重复删）
	var deletedPaths []string
	var deletedTitles []string
	var errs []string
	for _, entry := range targets {
		m.mu.Lock()
		if m.inFlight[entry.RemotePath] {
			m.mu.Unlock()
			continue
		}
		m.inFlight[entry.RemotePath] = true
		m.mu.Unlock()

		remDir, err := m.deleteRemote115(ctx, entry, dsCfg.EffectiveRemoveEmptyDir())

		m.mu.Lock()
		delete(m.inFlight, entry.RemotePath)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", entry.Title, err))
			m.appendHistoryLocked(DeleteLogEntry{
				ID:         GenerateWebhookToken()[:12],
				Title:      entry.Title,
				TaskID:     entry.TaskID,
				RemotePath: entry.RemotePath,
				Status:     "error",
				Detail:     err.Error(),
				Source:     src,
				At:         time.Now(),
			})
		} else {
			m.autoDeleteTimes = append(m.autoDeleteTimes, time.Now())
			delete(m.index, entry.LocalPath)
			deletedPaths = append(deletedPaths, entry.RemotePath)
			deletedTitles = append(deletedTitles, entry.Title)
			detail := "已移入 115 回收站（保留 30 天）"
			if remDir != "" {
				detail += "，并清理空目录 " + path.Base(remDir)
			}
			m.appendHistoryLocked(DeleteLogEntry{
				ID:         GenerateWebhookToken()[:12],
				Title:      entry.Title,
				TaskID:     entry.TaskID,
				RemotePath: entry.RemotePath,
				Status:     "deleted",
				Detail:     detail,
				Source:     src,
				RemovedDir: remDir,
				At:         time.Now(),
			})
		}
		m.saveLocked()
		m.mu.Unlock()
	}

	if len(deletedTitles) > 0 {
		m.notifyAutoDeletedBark(ctx, cfg.Notify, deletedTitles, targets)
	}
	msg := fmt.Sprintf("已自动同步移入 115 回收站 %d 条", len(deletedPaths))
	if len(errs) > 0 {
		msg += "，失败 " + fmt.Sprintf("%d 条: %s", len(errs), strings.Join(errs, "; "))
	}
	return WebhookHandleResult{
		Status:  "deleted",
		Action:  "auto_deleted",
		Message: msg,
		Matched: len(targets),
		Deleted: len(deletedPaths),
		Paths:   deletedPaths,
	}
}

func (m *DeleteSyncManager) pruneBurstLocked(now time.Time) {
	cutoff := now.Add(-burstWindow)
	kept := m.autoDeleteTimes[:0]
	for _, ts := range m.autoDeleteTimes {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	m.autoDeleteTimes = kept
}

func (m *DeleteSyncManager) resolveTargets(localPath, strmContent, itemName string, cfg config.Config) ([]StrmIndexEntry, int) {
	now := time.Now()
	m.mu.Lock()
	m.pruneSuppressedLocked(now)

	var matched []StrmIndexEntry
	suppressedCnt := 0

	// 1. 精确匹配单个 .strm 文件
	if ent, ok := m.index[localPath]; ok {
		if exp, sup := m.suppressed[localPath]; sup && now.Before(exp) {
			suppressedCnt++
		} else {
			if itemName != "" {
				ent.Title = itemName
			}
			matched = append(matched, ent)
		}
	} else {
		// 2. 目录前缀匹配（例如在 Emby 中删除整部影片目录或整季剧集目录）
		prefix := strings.TrimRight(localPath, "/") + "/"
		for lp, ent := range m.index {
			if strings.HasPrefix(lp, prefix) {
				if exp, sup := m.suppressed[lp]; sup && now.Before(exp) {
					suppressedCnt++
					continue
				}
				matched = append(matched, ent)
			}
		}
	}
	m.mu.Unlock()

	// 3. 兜底：若索引尚未覆盖但 Webhook 附带了 .strm 内容（或文件仍可读），按任务配置直接解析
	if len(matched) == 0 && suppressedCnt == 0 && strings.EqualFold(path.Ext(localPath), ".strm") {
		raw := strings.TrimSpace(strmContent)
		if raw == "" {
			if b, err := os.ReadFile(filepath.FromSlash(localPath)); err == nil {
				raw = string(b)
			}
		}
		if raw != "" {
			for _, t := range cfg.Tasks {
				if !t.IsEnabled() || t.EffectiveSourceType() != config.SourceOpenList {
					continue
				}
				tRoot := normalizeLocalKey(t.TargetDir)
				if !strings.HasPrefix(localPath, strings.TrimRight(tRoot, "/")+"/") {
					continue
				}
				if rp, ok := ParseRemotePathFromStrm(raw, t.SourceDir); ok {
					title := firstNonEmptyStr(itemName, deriveTitleFromStrm(localPath, rp))
					matched = append(matched, StrmIndexEntry{
						LocalPath:  localPath,
						TaskID:     t.ID,
						TaskName:   t.Name,
						SourceRoot: path.Clean(t.SourceDir),
						RemotePath: rp,
						Title:      title,
					})
					break
				}
			}
		}
	}

	sort.Slice(matched, func(i, j int) bool { return matched[i].RemotePath < matched[j].RemotePath })
	return matched, suppressedCnt
}

func (m *DeleteSyncManager) enqueuePending(targets []StrmIndexEntry, itemType, src, reason string, now time.Time) (int, []string, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing := make(map[string]bool, len(m.pending))
	for _, p := range m.pending {
		existing[p.RemotePath] = true
	}
	added := 0
	var titles, paths []string
	for _, ent := range targets {
		if existing[ent.RemotePath] {
			continue
		}
		existing[ent.RemotePath] = true
		p := PendingDelete{
			ID:         GenerateWebhookToken()[:12],
			Title:      ent.Title,
			ItemType:   itemType,
			TaskID:     ent.TaskID,
			TaskName:   ent.TaskName,
			LocalPath:  ent.LocalPath,
			SourceRoot: ent.SourceRoot,
			RemotePath: ent.RemotePath,
			Source:     src,
			Reason:     reason,
			CreatedAt:  now,
		}
		m.pending = append([]PendingDelete{p}, m.pending...)
		added++
		titles = append(titles, ent.Title)
		paths = append(paths, ent.RemotePath)
	}
	if added > 0 {
		m.saveLocked()
	}
	return added, titles, paths
}

// ConfirmPending 管理员手动确认后，将指定待删条目从 115 移入回收站。
func (m *DeleteSyncManager) ConfirmPending(ctx context.Context, id string) (*DeleteLogEntry, error) {
	m.mu.Lock()
	idx := -1
	for i, p := range m.pending {
		if p.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return nil, fmt.Errorf("待删条目不存在或已处理")
	}
	p := m.pending[idx]
	m.mu.Unlock()

	dsCfg := m.getCfg().DeleteSync
	entry := StrmIndexEntry{
		LocalPath:  p.LocalPath,
		TaskID:     p.TaskID,
		TaskName:   p.TaskName,
		SourceRoot: p.SourceRoot,
		RemotePath: p.RemotePath,
		Title:      p.Title,
	}
	remDir, err := m.deleteRemote115(ctx, entry, dsCfg.EffectiveRemoveEmptyDir())

	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		rec := DeleteLogEntry{
			ID:         GenerateWebhookToken()[:12],
			Title:      p.Title,
			TaskID:     p.TaskID,
			RemotePath: p.RemotePath,
			Status:     "error",
			Detail:     err.Error(),
			Source:     "manual_confirm",
			At:         time.Now(),
		}
		m.appendHistoryLocked(rec)
		m.saveLocked()
		return &rec, err
	}

	// 从 pending 中移除
	for i, cur := range m.pending {
		if cur.ID == id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	delete(m.index, p.LocalPath)
	detail := "已移入 115 回收站（保留 30 天）"
	if remDir != "" {
		detail += "，并清理空影片目录"
	}
	rec := DeleteLogEntry{
		ID:         GenerateWebhookToken()[:12],
		Title:      p.Title,
		TaskID:     p.TaskID,
		RemotePath: p.RemotePath,
		Status:     "deleted",
		Detail:     detail,
		Source:     "manual_confirm",
		RemovedDir: remDir,
		At:         time.Now(),
	}
	m.appendHistoryLocked(rec)
	m.saveLocked()
	return &rec, nil
}

// IgnorePending 管理员选择忽略待删条目（不删 115，仅移出待删列表）。
func (m *DeleteSyncManager) IgnorePending(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, p := range m.pending {
		if p.ID == id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			m.appendHistoryLocked(DeleteLogEntry{
				ID:         GenerateWebhookToken()[:12],
				Title:      p.Title,
				TaskID:     p.TaskID,
				RemotePath: p.RemotePath,
				Status:     "ignored",
				Detail:     "已手动忽略（保留 115 原文件）",
				Source:     "manual_ignore",
				At:         time.Now(),
			})
			m.saveLocked()
			return nil
		}
	}
	return fmt.Errorf("待删条目不存在")
}

// ClearPending 一键忽略全部待删条目（不动 115）。
func (m *DeleteSyncManager) ClearPending() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.pending)
	if n == 0 {
		return 0
	}
	m.pending = nil
	m.saveLocked()
	return n
}

func (m *DeleteSyncManager) appendHistoryLocked(e DeleteLogEntry) {
	m.history = append([]DeleteLogEntry{e}, m.history...)
	if len(m.history) > deleteHistoryMax {
		m.history = m.history[:deleteHistoryMax]
	}
}

// deleteRemote115 调用 Alist /api/fs/remove 删除远端视频文件，并按需清理无剩余视频的影片子目录。
// 严格禁止删除 SourceRoot 根目录，任何越界路径一律拒绝。
func (m *DeleteSyncManager) deleteRemote115(ctx context.Context, entry StrmIndexEntry, removeEmptyDir bool) (removedDir string, err error) {
	client := m.getAlist()
	if client == nil {
		return "", fmt.Errorf("OpenList/Alist 客户端未初始化")
	}
	srcRoot := path.Clean(strings.TrimSpace(entry.SourceRoot))
	remotePath := path.Clean(strings.TrimSpace(entry.RemotePath))
	if srcRoot == "" || srcRoot == "/" || !strings.HasPrefix(srcRoot, "/") {
		return "", fmt.Errorf("非法的源根目录 %q", entry.SourceRoot)
	}
	if remotePath == srcRoot || !strings.HasPrefix(remotePath, srcRoot+"/") {
		return "", fmt.Errorf("安全拦截：远端路径 %q 不在任务根目录 %q 内", remotePath, srcRoot)
	}

	parentDir := path.Dir(remotePath)
	fileName := path.Base(remotePath)
	if parentDir == "" || parentDir == "/" || fileName == "" || fileName == "." || fileName == ".." {
		return "", fmt.Errorf("安全拦截：非法远端文件路径 %q", remotePath)
	}

	if err := client.Remove(ctx, parentDir, []string{fileName}); err != nil {
		return "", fmt.Errorf("Alist 删除远端文件失败: %w", err)
	}

	// 若 parentDir 是源根目录下的子文件夹（如 /115/Movie/SomeMovie 或 /115/TVSeries/Show/Season 01），
	// 向上逐级清理已无剩余视频与子目录的空文件夹（绝不删除 srcRoot 根目录本身）。
	if removeEmptyDir && parentDir != srcRoot && strings.HasPrefix(parentDir, srcRoot+"/") {
		curDir := parentDir
		for curDir != srcRoot && strings.HasPrefix(curDir, srcRoot+"/") {
			items, lErr := client.List(ctx, curDir, true)
			if lErr != nil || hasRemainingMediaOrDirs(items) {
				break
			}
			upDir := path.Dir(curDir)
			folderName := path.Base(curDir)
			if upDir == "" || upDir == "/" || (upDir != srcRoot && !strings.HasPrefix(upDir, srcRoot+"/")) {
				break
			}
			if rErr := client.Remove(ctx, upDir, []string{folderName}); rErr != nil {
				break
			}
			removedDir = curDir
			_, _ = client.List(ctx, upDir, true)
			curDir = upDir
		}
	} else {
		_, _ = client.List(ctx, parentDir, true)
	}
	return removedDir, nil
}

func hasRemainingMediaOrDirs(items []alist.FsItem) bool {
	videoExtSet := make(map[string]bool, len(config.DefaultVideoExts))
	for _, e := range config.DefaultVideoExts {
		videoExtSet[strings.ToLower(e)] = true
	}
	for _, it := range items {
		if it.IsDir {
			return true
		}
		if videoExtSet[strings.ToLower(path.Ext(it.Name))] {
			return true
		}
	}
	return false
}

func isPrivateDeleteEntries(entries []StrmIndexEntry) bool {
	for _, e := range entries {
		hay := strings.ToLower(e.TaskID + " " + e.TaskName + " " + e.SourceRoot + " " + e.RemotePath)
		if strings.Contains(hay, "xxx") {
			return true
		}
	}
	return false
}

func (m *DeleteSyncManager) notifyPendingBark(ctx context.Context, ncfg config.NotifyConfig, titles []string, tripped bool, maxBatch int, entries []StrmIndexEntry) {
	if !notify.HasAdminChannel(ncfg) || len(titles) == 0 {
		return
	}
	if isPrivateDeleteEntries(entries) {
		titles = []string{"私密媒体项"}
	}
	first := titles[0]
	if r := []rune(first); len(r) > 32 {
		first = string(r[:32]) + "…"
	}
	var title, body string
	if tripped {
		title = fmt.Sprintf("⚠️ 删片同步熔断拦截（%d 部）", len(titles))
		body = fmt.Sprintf("60 秒内收到超过 %d 部删除事件，已拦截并移入 OmniStrm 待删列表等待确认：%s", maxBatch, first)
	} else if len(titles) == 1 {
		title = fmt.Sprintf("🗑️ Emby 已删片，待确认删 115：《%s》", first)
		body = "打开 OmniStrm → 系统设置 → Emby 删片同步，一键确认移入 115 回收站或忽略"
	} else {
		title = fmt.Sprintf("🗑️ Emby 已删 %d 部，待确认删 115", len(titles))
		body = fmt.Sprintf("包含《%s》等 %d 条，请到 OmniStrm 确认是否同步移入 115 回收站", first, len(titles))
	}
	_ = notify.Send(ctx, nil, ncfg, notify.Message{
		Title: title,
		Body:  body,
		URL:   ncfg.PublicURL,
		Group: "OmniStrm-DeleteSync",
		Scope: notify.ScopeAdmin,
	})
}

func (m *DeleteSyncManager) notifyAutoDeletedBark(ctx context.Context, ncfg config.NotifyConfig, titles []string, entries []StrmIndexEntry) {
	if !notify.HasAdminChannel(ncfg) || len(titles) == 0 {
		return
	}
	if isPrivateDeleteEntries(entries) {
		return
	}
	first := titles[0]
	if r := []rune(first); len(r) > 32 {
		first = string(r[:32]) + "…"
	}
	title := fmt.Sprintf("🗑️ 已同步移入 115 回收站：《%s》", first)
	body := "115 回收站保留 30 天，如误删可随时在 115 找回"
	if len(titles) > 1 {
		title = fmt.Sprintf("🗑️ 已同步移入 115 回收站（%d 部）", len(titles))
		body = fmt.Sprintf("包含《%s》等 %d 条，115 回收站保留 30 天可找回", first, len(titles))
	}
	_ = notify.Send(ctx, nil, ncfg, notify.Message{
		Title: title,
		Body:  body,
		URL:   ncfg.PublicURL,
		Group: "OmniStrm-DeleteSync",
		Scope: notify.ScopeAdmin,
	})
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
