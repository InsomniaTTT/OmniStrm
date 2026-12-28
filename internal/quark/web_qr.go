package quark

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"strm-gen/internal/config"
)

const quarkWebClientID = "532"

// WebQRStartResult 是发起夸克网页扫码登录返回的结果。
type WebQRStartResult struct {
	Token     string `json:"token"`
	QRDataURL string `json:"qr_data_url"`
	LoginURL  string `json:"login_url"`
}

// WebQRPollResult 描述夸克网页扫码的实时状态。
type WebQRPollResult struct {
	Status  string     `json:"status"` // "pending" | "scanned" | "expired" | "ok"
	Message string     `json:"message"`
	Cookie  string     `json:"-"` // 敏感凭据仅后端落盘，不经 HTTP JSON 回传
	Quota   *QuotaInfo `json:"quota,omitempty"`
}

// StartWebQR 向夸克官方 CAS 申请网页登录二维码，并直接生成 data:image/png;base64,... 图片。
func StartWebQR(ctx context.Context) (*WebQRStartResult, error) {
	reqID := fmt.Sprintf("%d", time.Now().UnixMilli())
	u := fmt.Sprintf("https://uop.quark.cn/cas/ajax/getTokenForQrcodeLogin?client_id=%s&v=1.2&request_id=%s",
		quarkWebClientID, reqID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Referer", quarkReferer)

	hc := &http.Client{Timeout: 12 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
		Data    struct {
			Members struct {
				Token string `json:"token"`
			} `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析夸克二维码响应失败: %w", err)
	}
	tok := strings.TrimSpace(parsed.Data.Members.Token)
	if parsed.Status != 2000000 || tok == "" {
		return nil, fmt.Errorf("夸克未返回登录令牌: status=%d msg=%s", parsed.Status, parsed.Message)
	}

	loginURL := fmt.Sprintf("https://su.quark.cn/4_eMHBJ?token=%s&client_id=%s&ssb=weblogin&uc_param_str=&uc_biz_str=S%%3Acustom%%7COPT%%3ASAREA%%400%%7COPT%%3AIMMERSIVE%%401%%7COPT%%3ABACK_BTN_STYLE%%400",
		url.QueryEscape(tok), quarkWebClientID)
	pngBytes, err := qrcode.Encode(loginURL, qrcode.Medium, 256)
	if err != nil {
		return nil, fmt.Errorf("生成二维码图片失败: %w", err)
	}
	return &WebQRStartResult{
		Token:     tok,
		QRDataURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes),
		LoginURL:  loginURL,
	}, nil
}

// PollWebQR 查询夸克网页二维码扫码状态；确认登录后自动换取完整网页 Cookie（含 __puus / __pus）。
func PollWebQR(ctx context.Context, token string) (*WebQRPollResult, error) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, fmt.Errorf("缺少扫码 token")
	}
	reqID := fmt.Sprintf("%d", time.Now().UnixMilli())
	u := fmt.Sprintf("https://uop.quark.cn/cas/ajax/getServiceTicketByQrcodeToken?client_id=%s&v=1.2&token=%s&request_id=%s",
		quarkWebClientID, url.QueryEscape(tok), reqID)

	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Timeout: 15 * time.Second, Jar: jar}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Referer", quarkReferer)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
		Data    struct {
			Members struct {
				ServiceTicket string `json:"service_ticket"`
			} `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析扫码状态失败: %w", err)
	}

	switch parsed.Status {
	case 50004001:
		return &WebQRPollResult{Status: "pending", Message: "等待手机夸克 App 扫描二维码…"}, nil
	case 50004003:
		return &WebQRPollResult{Status: "scanned", Message: "已扫码，请在手机夸克 App 上点击「确认登录」…"}, nil
	case 50004002:
		return &WebQRPollResult{Status: "expired", Message: "二维码已过期，请点击刷新二维码重试"}, nil
	case 2000000:
		st := strings.TrimSpace(parsed.Data.Members.ServiceTicket)
		if st == "" {
			return nil, fmt.Errorf("夸克未返回 service_ticket")
		}
		cookieStr, quota, err := exchangeTicketForCookie(ctx, hc, jar, st)
		if err != nil {
			return nil, err
		}
		msg := "网页 Cookie 已自动获取并开启 12 小时自动续期"
		if quota != nil && quota.TotalText != "" {
			msg = fmt.Sprintf("登录成功（%s · 剩余 %s / 总 %s），已自动保存并开启续期", quota.MemberType, quota.FreeText, quota.TotalText)
		}
		return &WebQRPollResult{
			Status:  "ok",
			Message: msg,
			Cookie:  cookieStr,
			Quota:   quota,
		}, nil
	default:
		return &WebQRPollResult{
			Status:  "pending",
			Message: fmt.Sprintf("等待确认 (status=%d %s)", parsed.Status, parsed.Message),
		}, nil
	}
}

func exchangeTicketForCookie(ctx context.Context, hc *http.Client, jar *cookiejar.Jar, st string) (string, *QuotaInfo, error) {
	// 1. 用 service_ticket 换取 pan.quark.cn 会话 Cookie (__pus / __kps / __uid / __kp)
	infoURL := fmt.Sprintf("https://pan.quark.cn/account/info?st=%s&lw=scan", url.QueryEscape(st))
	req1, err := http.NewRequestWithContext(ctx, http.MethodGet, infoURL, nil)
	if err != nil {
		return "", nil, err
	}
	req1.Header.Set("User-Agent", config.DefaultUserAgent)
	req1.Header.Set("Referer", quarkReferer)
	resp1, err := hc.Do(req1)
	if err != nil {
		return "", nil, fmt.Errorf("兑换夸克登录票据失败: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp1.Body, 1<<20))
	_ = resp1.Body.Close()

	// 2. 触发 drive-pc.quark.cn 接口下发 __puus 核心凭证并顺带读取容量
	memURL := quarkDriveBase + "/member?pr=ucpro&fr=pc&uc_param_str=&fetch_subscribe=true&_ch=home"
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, memURL, nil)
	if err != nil {
		return "", nil, err
	}
	req2.Header.Set("User-Agent", config.DefaultUserAgent)
	req2.Header.Set("Referer", quarkReferer)
	resp2, err := hc.Do(req2)
	if err != nil {
		return "", nil, fmt.Errorf("换取夸克网盘凭证失败: %w", err)
	}
	memBody, _ := io.ReadAll(io.LimitReader(resp2.Body, 1<<20))
	_ = resp2.Body.Close()

	// 3. 合并 pan.quark.cn 与 drive-pc.quark.cn 两个域下所有有效 Cookie
	merged := map[string]string{}
	for _, rawU := range []string{"https://pan.quark.cn/", "https://drive-pc.quark.cn/"} {
		if pu, err := url.Parse(rawU); err == nil {
			for _, c := range jar.Cookies(pu) {
				if c.Name != "" && c.Value != "" {
					merged[c.Name] = c.Value
				}
			}
		}
	}
	if len(merged) == 0 {
		return "", nil, fmt.Errorf("未能从夸克响应中提取到有效 Cookie")
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+merged[k])
	}
	cookieStr := strings.Join(parts, "; ")

	// 解析容量信息（若成功返回）
	var quota *QuotaInfo
	var env struct {
		Code int `json:"code"`
		Data struct {
			MemberType    string `json:"member_type"`
			TotalCapacity int64  `json:"total_capacity"`
			UseCapacity   int64  `json:"use_capacity"`
		} `json:"data"`
	}
	if json.Unmarshal(memBody, &env) == nil && env.Code == 0 && env.Data.TotalCapacity > 0 {
		free := env.Data.TotalCapacity - env.Data.UseCapacity
		if free < 0 {
			free = 0
		}
		quota = &QuotaInfo{
			MemberType: env.Data.MemberType,
			TotalText:  formatBytes(env.Data.TotalCapacity),
			FreeText:   formatBytes(free),
		}
	}
	return cookieStr, quota, nil
}
