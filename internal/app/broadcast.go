package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"strm-gen/internal/config"
	"strm-gen/internal/notify"
	"strm-gen/internal/wishlist"
)

// BroadcastItem 表示一条待汇总推送给微信（Server酱）的新增电影或剧集更新记录。
type BroadcastItem struct {
	Key      string    `json:"key"`
	Title    string    `json:"title"`
	Category string    `json:"category"`
	Kind     string    `json:"kind"` // "movie" | "tv"
	Detail   string    `json:"detail,omitempty"`
	AddedAt  time.Time `json:"added_at"`
}

// BroadcastDiff 返回自上次推送以来的全部上新差异及预览文案。
type BroadcastDiff struct {
	Items           []BroadcastItem `json:"items"`
	Count           int             `json:"count"`
	MovieCount      int             `json:"movie_count"`
	TVCount         int             `json:"tv_count"`
	LastPushAt      *time.Time      `json:"last_push_at,omitempty"`
	HasChannel      bool            `json:"has_channel"`
	PreviewTitle    string          `json:"preview_title"`
	PreviewMarkdown string          `json:"preview_markdown"`
}

type broadcastPersist struct {
	Initialized  bool            `json:"initialized"`
	LastPushAt   *time.Time      `json:"last_push_at,omitempty"`
	BaselineDirs map[string]int  `json:"baseline_dirs"` // "<task_id>/<top_dir>" -> .strm 数量
	Events       []BroadcastItem `json:"events,omitempty"`
}

// BroadcastManager 负责维护「上次微信汇总推送」以来的影库新增与剧集更新差异，
// 配合顶栏右上角一键推送按钮，把多条上新打包为 1 条 Server酱消息发出（省免费额度、不含后台地址、自动跳过私密目录）。
type BroadcastManager struct {
	statePath string
	getCfg    func() config.Config
	log       *slog.Logger

	mu    sync.Mutex
	state broadcastPersist
}

// NewBroadcastManager 创建汇总推送管理器；首次启动自动以当前媒体库作为基线，避免把历史存量全量推送。
func NewBroadcastManager(statePath string, getCfg func() config.Config, log *slog.Logger) *BroadcastManager {
	b := &BroadcastManager{
		statePath: statePath,
		getCfg:    getCfg,
		log:       log,
		state: broadcastPersist{
			BaselineDirs: map[string]int{},
		},
	}
	b.load()
	if !b.state.Initialized {
		cfg := getCfg()
		b.state.BaselineDirs = snapshotLibraryDirs(cfg)
		b.state.Initialized = true
		b.saveLocked()
	}
	return b
}

func (b *BroadcastManager) load() {
	if b.statePath == "" {
		return
	}
	raw, err := os.ReadFile(b.statePath)
	if err != nil {
		return
	}
	var p broadcastPersist
	if err := json.Unmarshal(raw, &p); err == nil {
		if p.BaselineDirs == nil {
			p.BaselineDirs = map[string]int{}
		}
		b.state = p
	}
}

func (b *BroadcastManager) saveLocked() {
	if b.statePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(b.statePath), 0o755)
	raw, err := json.MarshalIndent(b.state, "", "  ")
	if err != nil {
		return
	}
	tmp := b.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, b.statePath)
	}
}

// RecordIngest 记录一条经由 OmniStrm 入库完成的新片/追更条目（自动跳过私密目录）。
func (b *BroadcastManager) RecordIngest(item wishlist.WishItem) {
	if isPrivateIngestTarget(item) {
		return
	}
	displayTitle := strings.TrimSpace(item.Title)
	if idx := strings.Index(displayTitle, " · "); idx > 0 {
		displayTitle = strings.TrimSpace(displayTitle[:idx])
	}
	if displayTitle == "" {
		return
	}
	cat := strings.TrimSpace(item.TargetLabel)
	if idx := strings.Index(cat, " (/"); idx > 0 {
		cat = strings.TrimSpace(cat[:idx])
	}
	if cat == "" {
		cat = item.TargetPath
	}

	kind := "movie"
	if isTVTarget(item.TargetPath, item.TargetLabel) {
		kind = "tv"
	}
	key := "ev:" + kind + ":" + normBroadcastKey(displayTitle)
	entry := BroadcastItem{
		Key:      key,
		Title:    displayTitle,
		Category: cat,
		Kind:     kind,
		Detail:   strings.TrimSpace(item.SizeText),
		AddedAt:  time.Now(),
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	replaced := false
	for i := range b.state.Events {
		if b.state.Events[i].Key == key {
			b.state.Events[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		b.state.Events = append([]BroadcastItem{entry}, b.state.Events...)
	}
	if len(b.state.Events) > 100 {
		b.state.Events = b.state.Events[:100]
	}
	b.saveLocked()
}

// SeedRecentItems 允许首次升级后把最近入库的条目补录进待推送列表（仅在尚无记录时）。
func (b *BroadcastManager) SeedRecentItems(items []BroadcastItem) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state.LastPushAt != nil || len(b.state.Events) > 0 {
		return
	}
	if len(items) == 0 {
		return
	}
	b.state.Events = append(b.state.Events, items...)
	b.saveLocked()
}

// ComputeDiff 计算自上次推送以来的全部差异（合并手动/自动入库事件与本地媒体库目录快照变化）。
func (b *BroadcastManager) ComputeDiff() BroadcastDiff {
	cfg := b.getCfg()
	curSnap := snapshotLibraryDirs(cfg)

	b.mu.Lock()
	events := append([]BroadcastItem(nil), b.state.Events...)
	baseSnap := make(map[string]int, len(b.state.BaselineDirs))
	for k, v := range b.state.BaselineDirs {
		baseSnap[k] = v
	}
	var lastPush *time.Time
	if b.state.LastPushAt != nil {
		cp := *b.state.LastPushAt
		lastPush = &cp
	}
	b.mu.Unlock()

	// 按 taskID 映射展示分类和类型
	taskMeta := map[string]struct {
		label string
		kind  string
	}{}
	for _, t := range cfg.Tasks {
		if !t.IsEnabled() || isPrivateTask(t) {
			continue
		}
		lbl := strings.TrimSpace(t.Name)
		if lbl == "" {
			lbl = t.ID
		}
		k := "movie"
		if isTVTarget(t.TargetDir+" "+t.SourceDir, t.Name+" "+t.ID) {
			k = "tv"
		}
		taskMeta[t.ID] = struct {
			label string
			kind  string
		}{label: lbl, kind: k}
	}

	seenNorm := map[string]bool{}
	out := make([]BroadcastItem, 0, len(events)+8)
	for _, ev := range events {
		norm := normBroadcastKey(ev.Title)
		if norm != "" {
			seenNorm[norm] = true
		}
		out = append(out, ev)
	}

	// 补充扫描自上次推送后本地 STRM 媒体库新增的目录或新增集数（覆盖在 115 App 直接转存扫库的新片）
	var dirKeys []string
	for k := range curSnap {
		dirKeys = append(dirKeys, k)
	}
	sort.Strings(dirKeys)
	now := time.Now()
	for _, dk := range dirKeys {
		curCnt := curSnap[dk]
		oldCnt, existed := baseSnap[dk]
		if existed && curCnt <= oldCnt {
			continue
		}
		slash := strings.IndexByte(dk, '/')
		if slash <= 0 {
			continue
		}
		tid, dirName := dk[:slash], dk[slash+1:]
		meta, ok := taskMeta[tid]
		if !ok {
			continue
		}
		cleanTitle := cleanDirDisplayTitle(dirName)
		norm := normBroadcastKey(cleanTitle)
		// 避免与已记录的入库事件重复列出同一部片/剧
		if norm != "" && matchesExistingNorm(norm, seenNorm) {
			continue
		}
		if norm != "" {
			seenNorm[norm] = true
		}
		detail := ""
		if existed && curCnt > oldCnt {
			detail = fmt.Sprintf("新增 %d 集/期（共 %d）", curCnt-oldCnt, curCnt)
		} else if meta.kind == "tv" && curCnt > 0 {
			detail = fmt.Sprintf("共 %d 集/期", curCnt)
		}
		out = append(out, BroadcastItem{
			Key:      "fs:" + dk,
			Title:    cleanTitle,
			Category: meta.label,
			Kind:     meta.kind,
			Detail:   detail,
			AddedAt:  now,
		})
	}

	movieCnt, tvCnt := 0, 0
	for _, it := range out {
		if it.Kind == "tv" {
			tvCnt++
		} else {
			movieCnt++
		}
	}

	msg := buildConsolidatedBroadcastMessage(out)
	return BroadcastDiff{
		Items:           out,
		Count:           len(out),
		MovieCount:      movieCnt,
		TVCount:         tvCnt,
		LastPushAt:      lastPush,
		HasChannel:      notify.HasAudienceChannel(cfg.Notify),
		PreviewTitle:    msg.Title,
		PreviewMarkdown: msg.Markdown,
	}
}

// PushDiff 将选中的差异项（selectedKeys 为空时推送全部差异）合并打包成 1 条消息推给 Server酱 / 微信播报渠道，并刷新基线。
func (b *BroadcastManager) PushDiff(ctx context.Context, selectedKeys []string) ([]notify.ChannelResult, int, error) {
	cfg := b.getCfg()
	if !notify.HasAudienceChannel(cfg.Notify) {
		return nil, 0, fmt.Errorf("尚未配置 Server酱 SendKey（请先在系统设置 → 消息推送中填写）")
	}

	diff := b.ComputeDiff()
	if len(diff.Items) == 0 {
		return nil, 0, fmt.Errorf("自上次推送以来暂无新增影片或剧集更新")
	}

	toSend := diff.Items
	if len(selectedKeys) > 0 {
		want := make(map[string]bool, len(selectedKeys))
		for _, k := range selectedKeys {
			want[k] = true
		}
		var filtered []BroadcastItem
		for _, it := range diff.Items {
			if want[it.Key] {
				filtered = append(filtered, it)
			}
		}
		toSend = filtered
	}
	if len(toSend) == 0 {
		return nil, 0, fmt.Errorf("请至少勾选一条要推送的内容")
	}

	msg := buildConsolidatedBroadcastMessage(toSend)
	results := notify.Send(ctx, nil, cfg.Notify, msg)
	if !notify.AnyOK(results) {
		return results, 0, fmt.Errorf("推送失败：%s", notify.FormatErrors(results))
	}

	// 推送成功后更新基线快照与上次推送时间，清空已处理事件
	now := time.Now()
	curSnap := snapshotLibraryDirs(cfg)
	b.mu.Lock()
	b.state.BaselineDirs = curSnap
	b.state.Events = nil
	b.state.LastPushAt = &now
	b.state.Initialized = true
	b.saveLocked()
	b.mu.Unlock()

	if b.log != nil {
		b.log.Info("已手动汇总推送上新到微信", "count", len(toSend), "channels", len(results))
	}
	return results, len(toSend), nil
}

// ResetBaseline 仅重置基线并清空待推送清单（不消耗推送额度）。
func (b *BroadcastManager) ResetBaseline() {
	cfg := b.getCfg()
	curSnap := snapshotLibraryDirs(cfg)
	now := time.Now()
	b.mu.Lock()
	b.state.BaselineDirs = curSnap
	b.state.Events = nil
	b.state.LastPushAt = &now
	b.state.Initialized = true
	b.saveLocked()
	b.mu.Unlock()
}

func buildConsolidatedBroadcastMessage(items []BroadcastItem) notify.Message {
	if len(items) == 0 {
		return notify.Message{
			Title:    "暂无待推送上新",
			Markdown: "自上次推送以来暂无新增影片或剧集更新。",
			Scope:    notify.ScopeAudience,
		}
	}

	var movies, tvs []BroadcastItem
	for _, it := range items {
		if it.Kind == "tv" {
			tvs = append(tvs, it)
		} else {
			movies = append(movies, it)
		}
	}

	// 标题直接放最醒目的内容（微信卡片一眼可见，且绝不附带后台管理网址）
	var title string
	if len(items) == 1 {
		it := items[0]
		t := truncateRunes(it.Title, 32)
		if it.Kind == "tv" {
			title = fmt.Sprintf("📺 剧集更新：《%s》", t)
		} else {
			title = fmt.Sprintf("🎬 新片入库：《%s》", t)
		}
	} else {
		var parts []string
		if len(movies) > 0 {
			parts = append(parts, fmt.Sprintf("%d 部新片", len(movies)))
		}
		if len(tvs) > 0 {
			parts = append(parts, fmt.Sprintf("%d 部剧集/综艺更新", len(tvs)))
		}
		title = fmt.Sprintf("🎬 影库上新：%s", strings.Join(parts, " · "))
	}

	var sections []string
	if len(movies) > 0 {
		lines := []string{fmt.Sprintf("### 🎬 新增电影（%d 部）", len(movies))}
		for _, m := range movies {
			extra := ""
			if m.Detail != "" {
				extra = " · " + m.Detail
			}
			lines = append(lines, fmt.Sprintf("- **《%s》**%s", m.Title, extra))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	if len(tvs) > 0 {
		lines := []string{fmt.Sprintf("### 📺 剧集 / 综艺更新（%d 部）", len(tvs))}
		for _, tv := range tvs {
			extra := ""
			if tv.Detail != "" {
				extra = " · " + tv.Detail
			}
			lines = append(lines, fmt.Sprintf("- **《%s》**%s", tv.Title, extra))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	sections = append(sections, "已全部入库 Emby 并匹配中文字幕，打开 **Infuse / 网易爆米花 / Emby** 即可观看！")

	var shortNames []string
	for i, it := range items {
		if i >= 3 {
			break
		}
		shortNames = append(shortNames, it.Title)
	}
	shortBody := strings.Join(shortNames, "、")
	if len(items) > 3 {
		shortBody += fmt.Sprintf(" 等 %d 项已入库 Emby", len(items))
	} else {
		shortBody += " 已入库 Emby"
	}

	return notify.Message{
		Title:    title,
		Body:     shortBody,
		Markdown: strings.Join(sections, "\n\n"),
		URL:      "", // 明确置空，绝不向微信好友暴露后台地址
		Group:    "OmniStrm-Ready",
		Scope:    notify.ScopeAudience,
	}
}

func isPrivateTask(t config.TaskConfig) bool {
	hay := strings.ToLower(t.ID + " " + t.Name + " " + t.SourceDir + " " + t.TargetDir)
	return strings.Contains(hay, "xxx")
}

func isTVTarget(pathStr, labelStr string) bool {
	low := strings.ToLower(pathStr + " " + labelStr)
	return strings.Contains(low, "tv") ||
		strings.Contains(low, "reality") ||
		strings.Contains(labelStr, "剧") ||
		strings.Contains(labelStr, "综艺")
}

func snapshotLibraryDirs(cfg config.Config) map[string]int {
	snap := map[string]int{}
	for _, t := range cfg.Tasks {
		if !t.IsEnabled() || isPrivateTask(t) {
			continue
		}
		root := strings.TrimSpace(t.TargetDir)
		if root == "" {
			continue
		}
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, ent := range ents {
			if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			if strings.Contains(strings.ToLower(ent.Name()), "xxx") {
				continue
			}
			cnt := countStrmFiles(filepath.Join(root, ent.Name()))
			snap[t.ID+"/"+ent.Name()] = cnt
		}
	}
	return snap
}

func countStrmFiles(dir string) int {
	n := 0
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
		if strings.EqualFold(filepath.Ext(d.Name()), ".strm") {
			n++
		}
		return nil
	})
	return n
}

var reDirTechTail = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(（])(?:2160p|1080p|720p|4k|uhd|web-?dl|webrip|blu-?ray|remux|hdr|dv|h\.?265|x265|h\.?264|x264)(?:$|[\s._\-\]\)）])`)

func cleanDirDisplayTitle(dirName string) string {
	s := strings.TrimSpace(dirName)
	if loc := reDirTechTail.FindStringIndex(s); loc != nil && loc[0] > 1 {
		s = s[:loc[0]]
	}
	s = strings.NewReplacer(".", " ", "_", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " -–—·:：")
	if s == "" {
		return dirName
	}
	return s
}

func normBroadcastKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func matchesExistingNorm(norm string, seen map[string]bool) bool {
	if seen[norm] {
		return true
	}
	if len([]rune(norm)) < 3 {
		return false
	}
	for k := range seen {
		if len([]rune(k)) >= 3 && (strings.Contains(k, norm) || strings.Contains(norm, k)) {
			return true
		}
	}
	return false
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
