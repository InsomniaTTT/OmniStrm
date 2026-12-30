package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
	"strm-gen/internal/wishlist"
)

// Daily4KHooks 提供每日 4K 早报运行所需的配置与数据源钩子。
type Daily4KHooks interface {
	GetConfig() config.Config
	Recent4K(ctx context.Context, days int, forceRefresh bool) *wishlist.Recent4KResponse
}

// Daily4KState 描述每日早报的最近一次运行状态，供前端展示。
type Daily4KState struct {
	LastRunAt     *time.Time      `json:"last_run_at,omitempty"`
	LastSentAt    *time.Time      `json:"last_sent_at,omitempty"`
	LastMatched   int             `json:"last_matched"`
	LastNewCount  int             `json:"last_new_count"`
	NotifiedTotal int             `json:"notified_total"`
	LastError     string          `json:"last_error,omitempty"`
	LastChannels  []ChannelResult `json:"last_channels,omitempty"`
}

// Daily4KRunResult 是手动/定时执行一次早报的返回详情。
type Daily4KRunResult struct {
	MatchedCount int                    `json:"matched_count"`
	NewCount     int                    `json:"new_count"`
	Pushed       bool                   `json:"pushed"`
	DryRun       bool                   `json:"dry_run"`
	Items        []wishlist.Recent4KItem `json:"items"`
	Channels     []ChannelResult        `json:"channels,omitempty"`
	Message      string                 `json:"message"`
}

// Daily4KRunner 负责每日 4K 新片早报筛选、去重持久化与多渠道推送。
type Daily4KRunner struct {
	statePath string
	hooks     Daily4KHooks
	hc        *http.Client
	log       *slog.Logger

	mu       sync.Mutex
	notified map[string]time.Time
	state    Daily4KState
}

type daily4KPersist struct {
	Notified map[string]time.Time `json:"notified"`
	State    Daily4KState         `json:"state"`
}

// NewDaily4KRunner 创建每日早报管理器并加载历史已推送去重记录。
func NewDaily4KRunner(statePath string, hooks Daily4KHooks, log *slog.Logger) *Daily4KRunner {
	r := &Daily4KRunner{
		statePath: statePath,
		hooks:     hooks,
		hc:        NewHTTPClient(15 * time.Second),
		log:       log,
		notified:  map[string]time.Time{},
	}
	r.load()
	return r
}

func (r *Daily4KRunner) load() {
	if r.statePath == "" {
		return
	}
	raw, err := os.ReadFile(r.statePath)
	if err != nil {
		return
	}
	var p daily4KPersist
	if err := json.Unmarshal(raw, &p); err == nil {
		if p.Notified != nil {
			r.notified = p.Notified
		}
		r.state = p.State
	}
}

func (r *Daily4KRunner) saveLocked() {
	if r.statePath == "" {
		return
	}
	// 自动清理 60 天以前的旧去重键
	cutoff := time.Now().Add(-60 * 24 * time.Hour)
	for k, ts := range r.notified {
		if ts.Before(cutoff) {
			delete(r.notified, k)
		}
	}
	r.state.NotifiedTotal = len(r.notified)
	_ = os.MkdirAll(filepath.Dir(r.statePath), 0o755)
	raw, err := json.MarshalIndent(daily4KPersist{
		Notified: r.notified,
		State:    r.state,
	}, "", "  ")
	if err != nil {
		return
	}
	tmp := r.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, r.statePath)
	}
}

// State 返回当前早报运行状态快照。
func (r *Daily4KRunner) State() Daily4KState {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.state
	st.NotifiedTotal = len(r.notified)
	return st
}

// ParseDailyCron 把 "HH:MM" 转换为 robfig/cron 6 段表达式（如 "09:00" -> "0 0 9 * * *"）。
func ParseDailyCron(hhmm string) (string, error) {
	s := strings.TrimSpace(hhmm)
	if s == "" {
		s = "09:00"
	}
	var hh, mm int
	if n, err := fmt.Sscanf(s, "%d:%d", &hh, &mm); err != nil || n != 2 || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return "", fmt.Errorf("无效的时间格式 %q", hhmm)
	}
	return fmt.Sprintf("0 %d %d * * *", mm, hh), nil
}

func movieDigestKey(it wishlist.Recent4KItem) string {
	if id := strings.TrimSpace(it.DoubanID); id != "" {
		return "douban:" + id
	}
	name := strings.ToLower(strings.TrimSpace(it.MovieTitle))
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(it.Title))
	}
	return "title:" + name + "|" + strings.TrimSpace(it.Year)
}

// FilterDigestItems 按配置筛选出符合早报条件的影片，并按电影去重（同片多源只保留最高分一条）。
func FilterDigestItems(items []wishlist.Recent4KItem, cfg config.Daily4KConfig, now time.Time) []wishlist.Recent4KItem {
	curYear := now.Year()
	yearScope := cfg.EffectiveYearScope()
	minRating := cfg.EffectiveMinRating()
	hideLocal := cfg.EffectiveHideLocal()

	bestByMovie := map[string]wishlist.Recent4KItem{}
	for _, it := range items {
		if hideLocal && len(it.ExistingLocal) > 0 {
			continue
		}
		if minRating > 0 && it.DoubanRating < minRating {
			continue
		}
		if yearScope != "all" {
			y, _ := strconv.Atoi(strings.TrimSpace(it.Year))
			if yearScope == "thisyear" && y < curYear {
				continue
			}
			if yearScope == "recent2y" && y != 0 && y < curYear-1 {
				continue
			}
		}
		k := movieDigestKey(it)
		prev, exists := bestByMovie[k]
		if !exists || betterDigestCandidate(it, prev) {
			bestByMovie[k] = it
		}
	}

	out := make([]wishlist.Recent4KItem, 0, len(bestByMovie))
	for _, it := range bestByMovie {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DoubanRating != out[j].DoubanRating {
			return out[i].DoubanRating > out[j].DoubanRating
		}
		if out[i].PublishUnix != out[j].PublishUnix {
			return out[i].PublishUnix > out[j].PublishUnix
		}
		return out[i].Score > out[j].Score
	})
	return out
}

func betterDigestCandidate(a, b wishlist.Recent4KItem) bool {
	if (a.Kind == "115") != (b.Kind == "115") {
		return a.Kind == "115"
	}
	if a.DoubanRating != b.DoubanRating {
		return a.DoubanRating > b.DoubanRating
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.PublishUnix > b.PublishUnix
}

// Run 执行一次每日 4K 新片早报。
// force=true 时忽略历史已推送去重（用于测试验证）；dryRun=true 时仅返回命中片单而不发送推送。
func (r *Daily4KRunner) Run(ctx context.Context, force, dryRun bool) (*Daily4KRunResult, error) {
	cfg := r.hooks.GetConfig()
	dcfg := cfg.Notify.Daily4K
	now := time.Now()

	if !dryRun && !HasAnyChannel(cfg.Notify) {
		return nil, fmt.Errorf("尚未配置任何推送渠道（请在系统设置 → 消息推送中填写 Bark 或微信群 Webhook）")
	}

	resp := r.hooks.Recent4K(ctx, dcfg.EffectiveDays(), true)
	matched := FilterDigestItems(resp.Items, dcfg, now)

	r.mu.Lock()
	var toSend []wishlist.Recent4KItem
	for _, it := range matched {
		if force {
			toSend = append(toSend, it)
			continue
		}
		if _, seen := r.notified[movieDigestKey(it)]; !seen {
			toSend = append(toSend, it)
		}
	}
	r.mu.Unlock()

	res := &Daily4KRunResult{
		MatchedCount: len(matched),
		NewCount:     len(toSend),
		DryRun:       dryRun,
		Items:        toSend,
	}

	if dryRun {
		res.Message = fmt.Sprintf("预览完成：按条件命中 %d 部（其中未推送新片 %d 部）", len(matched), len(toSend))
		return res, nil
	}

	if len(toSend) == 0 && !dcfg.SendWhenEmpty {
		r.mu.Lock()
		r.state.LastRunAt = &now
		r.state.LastMatched = len(matched)
		r.state.LastNewCount = 0
		r.state.LastError = ""
		r.saveLocked()
		r.mu.Unlock()
		res.Message = fmt.Sprintf("共命中 %d 部，但均已推送过（今日无新增，已静默跳过）", len(matched))
		return res, nil
	}

	msg := buildDaily4KMessage(toSend, dcfg, cfg.Notify.PublicURL)
	// 新片早报默认只推管理员个人通道（Bark），避免在未入库前打扰微信好友；若未配 Bark 则回退全通道
	if HasAdminChannel(cfg.Notify) {
		msg.Scope = ScopeAdmin
	}
	channels := Send(ctx, r.hc, cfg.Notify, msg)
	res.Channels = channels
	ok := AnyOK(channels)
	errStr := FormatErrors(channels)

	r.mu.Lock()
	r.state.LastRunAt = &now
	r.state.LastMatched = len(matched)
	r.state.LastNewCount = len(toSend)
	r.state.LastChannels = channels
	r.state.LastError = errStr
	if ok {
		r.state.LastSentAt = &now
		res.Pushed = true
		for _, it := range toSend {
			r.notified[movieDigestKey(it)] = now
		}
	}
	r.saveLocked()
	r.mu.Unlock()

	if !ok {
		return res, fmt.Errorf("所有推送渠道均失败：%s", errStr)
	}
	if errStr != "" {
		res.Message = fmt.Sprintf("已推送 %d 部新片（部分渠道异常：%s）", len(toSend), errStr)
	} else {
		res.Message = fmt.Sprintf("已向 %d 个渠道推送 %d 部 4K 新片", len(channels), len(toSend))
	}
	if r.log != nil {
		r.log.Info("每日 4K 新片早报完成", "matched", len(matched), "new", len(toSend), "pushed", res.Pushed)
	}
	return res, nil
}

func shortSourceName(g, fallback string) string {
	switch g {
	case "pan115":
		return "115秒存"
	case "cn_magnet":
		return "中文磁力"
	case "tpb":
		return "海盗湾"
	default:
		if fallback != "" {
			return fallback
		}
		return "4K"
	}
}

func buildDaily4KMessage(items []wishlist.Recent4KItem, cfg config.Daily4KConfig, publicURL string) Message {
	minR := cfg.EffectiveMinRating()
	if len(items) == 0 {
		title := "🎬 今日 4K 新片早报：暂无新增"
		body := fmt.Sprintf("按当前条件（近 %d 天 · 豆瓣 ≥ %.1f · 排除已有）暂未发现新上架的 4K 电影。", cfg.EffectiveDays(), minR)
		return Message{Title: title, Body: body, Markdown: body, URL: publicURL, Group: "strm-gen-4k"}
	}

	title := fmt.Sprintf("🎬 今日 4K 新片上新（%d 部 · 豆瓣≥%.1f）", len(items), minR)
	const maxShow = 12
	var plainLines, mdLines []string
	for i, it := range items {
		if i >= maxShow {
			more := fmt.Sprintf("……还有 %d 部，打开控制台查看全部", len(items)-maxShow)
			plainLines = append(plainLines, more)
			mdLines = append(mdLines, "> "+more)
			break
		}
		name := it.MovieTitle
		if name == "" {
			name = it.Title
		}
		yr := ""
		if it.Year != "" {
			yr = "(" + it.Year + ")"
		}
		src := shortSourceName(it.SourceGroup, it.Source)
		extra := []string{src}
		if it.SizeText != "" {
			extra = append(extra, it.SizeText)
		}
		for _, tg := range it.Tags {
			if tg == "杜比视界" || tg == "HDR" || tg == "中字" || tg == "蓝光原盘" {
				extra = append(extra, tg)
				if len(extra) >= 3 {
					break
				}
			}
		}
		ratingStr := ""
		if it.DoubanRating > 0 {
			ratingStr = fmt.Sprintf(" ★%.1f", it.DoubanRating)
		}
		plainLines = append(plainLines, fmt.Sprintf("%d. %s%s%s · %s", i+1, name, yr, ratingStr, strings.Join(extra, "/")))
		mdLines = append(mdLines, fmt.Sprintf("%d. **%s**%s%s · `%s`", i+1, name, yr, ratingStr, strings.Join(extra, " · ")))
	}

	return Message{
		Title:    title,
		Body:     strings.Join(plainLines, "\n"),
		Markdown: strings.Join(mdLines, "\n"),
		URL:      publicURL,
		Group:    "strm-gen-4k",
	}
}
