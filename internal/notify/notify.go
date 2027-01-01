// Package notify 提供 Bark（管理员 iPhone 提醒）与 Server酱 / 企业微信群 / PushPlus（入库完成微信播报）多渠道推送与每日 4K 新片早报。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
)

// TargetScope 控制消息路由到哪一类推送通道。
type TargetScope string

const (
	ScopeAll      TargetScope = ""         // 全部已配置渠道（测试推送 / 兜底）
	ScopeAdmin    TargetScope = "admin"    // 仅管理员个人渠道（Bark：接收 4K 新片早报与美剧发现提醒）
	ScopeAudience TargetScope = "audience" // 仅微信播报渠道（Server酱多 SendKey / 企业微信群 / PushPlus：入库 Emby 可看后推送）
)

// Message 描述一条待推送的通知消息。
type Message struct {
	Title    string      // 通知标题
	Body     string      // 纯文本/简洁正文（用于 Bark）
	Markdown string      // Markdown 正文（用于 Server酱/企业微信/PushPlus，留空时回退 Body）
	URL      string      // 点击跳转链接（可选，留空自动使用配置的 PublicURL）
	Group    string      // Bark 分组名（如 "strm-gen"）
	Scope    TargetScope // 路由范围：ScopeAll | ScopeAdmin | ScopeAudience
}

// ChannelResult 表示单个推送渠道的执行结果。
type ChannelResult struct {
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// NewHTTPClient 创建强制优先 IPv4 的推送 HTTP 客户端。
func NewHTTPClient(timeout time.Duration) *http.Client {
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
			MaxIdleConns:        16,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 8 * time.Second,
		},
	}
}

// splitEntries 支持换行、逗号、分号（含中文标点）拆分多个 Bark 地址或 Server酱 SendKey 并去重。
func splitEntries(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';' || r == '，' || r == '；'
	})
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// HasAdminChannel 判断是否已配置管理员个人提醒渠道（Bark）。
func HasAdminChannel(cfg config.NotifyConfig) bool {
	return len(splitEntries(cfg.BarkURL)) > 0
}

// HasAudienceChannel 判断是否已配置入库完成微信播报渠道（Server酱 / 企业微信群 / PushPlus）。
func HasAudienceChannel(cfg config.NotifyConfig) bool {
	return len(splitEntries(cfg.ServerChanKeys)) > 0 ||
		strings.TrimSpace(cfg.WeComWebhook) != "" ||
		strings.TrimSpace(cfg.PushPlusToken) != ""
}

// HasAnyChannel 判断是否已配置至少一个推送渠道。
func HasAnyChannel(cfg config.NotifyConfig) bool {
	return HasAdminChannel(cfg) || HasAudienceChannel(cfg)
}

// Send 并发向命中的推送渠道发送消息，支持按 Scope 区分「管理员 Bark」与「入库完成微信播报」。
func Send(ctx context.Context, hc *http.Client, cfg config.NotifyConfig, msg Message) []ChannelResult {
	if hc == nil {
		hc = NewHTTPClient(15 * time.Second)
	}
	if strings.TrimSpace(msg.URL) == "" && msg.Scope != ScopeAudience {
		msg.URL = strings.TrimSpace(cfg.PublicURL)
	}
	if strings.TrimSpace(msg.Group) == "" {
		msg.Group = "OmniStrm"
	}
	if strings.TrimSpace(msg.Markdown) == "" {
		msg.Markdown = msg.Body
	}
	if strings.TrimSpace(msg.Body) == "" {
		msg.Body = msg.Markdown
	}

	wantAdmin := msg.Scope == ScopeAll || msg.Scope == ScopeAdmin
	wantAudience := msg.Scope == ScopeAll || msg.Scope == ScopeAudience

	type job struct {
		name string
		fn   func(context.Context) error
	}
	var jobs []job

	if wantAdmin {
		barks := splitEntries(cfg.BarkURL)
		for i, b := range barks {
			b := b
			label := "Bark"
			if len(barks) > 1 {
				label = fmt.Sprintf("Bark #%d", i+1)
			}
			jobs = append(jobs, job{
				name: label,
				fn:   func(c context.Context) error { return sendBark(c, hc, b, msg) },
			})
		}
	}

	if wantAudience {
		scKeys := splitEntries(cfg.ServerChanKeys)
		for i, k := range scKeys {
			k := k
			label := "Server酱"
			if len(scKeys) > 1 {
				label = fmt.Sprintf("Server酱 #%d", i+1)
			}
			jobs = append(jobs, job{
				name: label,
				fn:   func(c context.Context) error { return sendServerChan(c, hc, k, msg) },
			})
		}
		if wecom := strings.TrimSpace(cfg.WeComWebhook); wecom != "" {
			jobs = append(jobs, job{
				name: "企业微信群",
				fn:   func(c context.Context) error { return sendWeCom(c, hc, wecom, msg) },
			})
		}
		if ppTok := strings.TrimSpace(cfg.PushPlusToken); ppTok != "" {
			topic := strings.TrimSpace(cfg.PushPlusTopic)
			chName := "PushPlus 微信"
			if topic != "" {
				chName = "PushPlus 微信群组"
			}
			jobs = append(jobs, job{
				name: chName,
				fn:   func(c context.Context) error { return sendPushPlus(c, hc, ppTok, topic, msg) },
			})
		}
	}

	if len(jobs) == 0 {
		return nil
	}

	results := make([]ChannelResult, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		i, j := i, j
		wg.Add(1)
		go func() {
			defer wg.Done()
			cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			err := j.fn(cCtx)
			if err != nil {
				results[i] = ChannelResult{Channel: j.name, OK: false, Error: err.Error()}
			} else {
				results[i] = ChannelResult{Channel: j.name, OK: true}
			}
		}()
	}
	wg.Wait()
	return results
}

// AnyOK 判断推送结果中是否至少有一个渠道发送成功。
func AnyOK(results []ChannelResult) bool {
	for _, r := range results {
		if r.OK {
			return true
		}
	}
	return false
}

// FormatErrors 汇总失败渠道的错误信息。
func FormatErrors(results []ChannelResult) string {
	var errs []string
	for _, r := range results {
		if !r.OK {
			errs = append(errs, fmt.Sprintf("%s: %s", r.Channel, r.Error))
		}
	}
	return strings.Join(errs, "；")
}

// normalizeBarkEndpoint 支持完整地址（https://api.day.app/xxx 或自建域名）、带示例后缀的地址（/xxx/title/body?group=...）或纯 Device Key。
func normalizeBarkEndpoint(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("Bark 地址为空")
	}
	if !strings.Contains(s, "://") {
		s = "https://api.day.app/" + strings.TrimLeft(s, "/")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("Bark 地址格式非法")
	}
	// 用户常直接复制 Bark 首页示例链接 https://api.day.app/<Key>/这里改成...，自动截断多余路径段，仅保留 /<Key>
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) > 1 && segs[0] != "" && !strings.EqualFold(segs[0], "push") {
		u.Path = "/" + segs[0]
	}
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func sendBark(ctx context.Context, hc *http.Client, rawEndpoint string, msg Message) error {
	endpoint, err := normalizeBarkEndpoint(rawEndpoint)
	if err != nil {
		return err
	}
	// 不传 Bark 顶层 url 字段：避免 iOS 点击通知时直接跳转浏览器，导致用户看不到 Bark 正文内容；
	// 如消息显式附带了控制台链接，改为附在正文末尾，点进 Bark 看完内容后再按需点击链接。
	bodyText := strings.TrimSpace(msg.Body)
	if u := strings.TrimSpace(msg.URL); u != "" && !strings.Contains(bodyText, u) {
		if bodyText != "" {
			bodyText += "\n\n控制台：" + u
		} else {
			bodyText = u
		}
	}
	payload := map[string]any{
		"title": msg.Title,
		"body":  bodyText,
		"group": msg.Group,
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Code != 0 && parsed.Code != 200 {
		return fmt.Errorf("code=%d %s", parsed.Code, parsed.Message)
	}
	return nil
}

var (
	serverChanBaseURL = "https://sctapi.ftqq.com"
	reSCTPKey         = regexp.MustCompile(`^sctp(\d+)t`)
)

func buildServerChanEndpoint(rawKey string) string {
	s := strings.TrimSpace(rawKey)
	if strings.HasPrefix(strings.ToLower(s), "http://") || strings.HasPrefix(strings.ToLower(s), "https://") {
		return s
	}
	if m := reSCTPKey.FindStringSubmatch(s); len(m) == 2 && serverChanBaseURL == "https://sctapi.ftqq.com" {
		return fmt.Sprintf("https://%s.push.ft07.com/send/%s.send", m[1], url.PathEscape(s))
	}
	return fmt.Sprintf("%s/%s.send", strings.TrimRight(serverChanBaseURL, "/"), url.PathEscape(s))
}

func sendServerChan(ctx context.Context, hc *http.Client, rawKey string, msg Message) error {
	endpoint := buildServerChanEndpoint(rawKey)
	// Server酱面向亲友微信播报，绝不附带后台管理地址（PublicURL）
	desp := msg.Markdown
	payload := map[string]string{
		"title": msg.Title,
		"desp":  desp,
	}
	if short := strings.TrimSpace(msg.Body); short != "" {
		runes := []rune(short)
		if len(runes) > 64 {
			short = string(runes[:64])
		}
		payload["short"] = short
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Errno   int    `json:"errno"`
		Errmsg  string `json:"errmsg"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		if parsed.Code != 0 {
			return fmt.Errorf("code=%d %s", parsed.Code, parsed.Message)
		}
		if parsed.Errno != 0 {
			return fmt.Errorf("errno=%d %s", parsed.Errno, parsed.Errmsg)
		}
	}
	return nil
}

func sendWeCom(ctx context.Context, hc *http.Client, webhookURL string, msg Message) error {
	content := msg.Markdown
	if msg.Title != "" && !strings.Contains(content, msg.Title) {
		content = fmt.Sprintf("### %s\n%s", msg.Title, content)
	}
	if msg.URL != "" && !strings.Contains(content, msg.URL) {
		content += fmt.Sprintf("\n\n[👉 打开 OmniStrm 查看并入库](%s)", msg.URL)
	}
	if len(content) > 3900 {
		runes := []rune(content)
		if len(runes) > 1200 {
			content = string(runes[:1200]) + "\n……"
		}
	}
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"content": content,
		},
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(webhookURL), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.ErrCode != 0 {
		return fmt.Errorf("errcode=%d %s", parsed.ErrCode, parsed.ErrMsg)
	}
	return nil
}

var pushPlusEndpoint = "https://www.pushplus.plus/send"

func sendPushPlus(ctx context.Context, hc *http.Client, token, topic string, msg Message) error {
	content := msg.Markdown
	if msg.URL != "" && !strings.Contains(content, msg.URL) {
		content += fmt.Sprintf("\n\n[👉 打开 OmniStrm 查看并入库](%s)", msg.URL)
	}
	payload := map[string]any{
		"token":    token,
		"title":    msg.Title,
		"content":  content,
		"template": "markdown",
	}
	if topic != "" {
		payload["topic"] = topic
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pushPlusEndpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Code != 0 && parsed.Code != 200 {
		return fmt.Errorf("code=%d %s", parsed.Code, parsed.Msg)
	}
	return nil
}
