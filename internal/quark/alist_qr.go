// Package quark 提供 Alist QuarkTV（真 302 直链）扫码登录管理与夸克分享链接 0 秒转存客户端。
package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// TVStatus 描述 Alist 内 QuarkTV 302 存储的当前登录与挂载健康状态。
type TVStatus struct {
	Exists    bool   `json:"exists"`
	StorageID int    `json:"storage_id,omitempty"`
	MountPath string `json:"mount_path"`
	Driver    string `json:"driver,omitempty"`
	Healthy   bool   `json:"healthy"`
	Status    string `json:"status,omitempty"`
	QRDataURL string `json:"qr_data_url,omitempty"`
	Message   string `json:"message,omitempty"`
}

type alistStorage struct {
	ID              int    `json:"id"`
	MountPath       string `json:"mount_path"`
	Order           int    `json:"order"`
	Driver          string `json:"driver"`
	CacheExpiration int    `json:"cache_expiration"`
	Status          string `json:"status"`
	Addition        string `json:"addition"`
	Disabled        bool   `json:"disabled"`
	WebProxy        bool   `json:"web_proxy"`
	WebdavPolicy    string `json:"webdav_policy"`
	DownProxyURL    string `json:"down_proxy_url"`
	ExtractFolder   string `json:"extract_folder"`
	EnableSign      bool   `json:"enable_sign"`
}

var reQRDataURL = regexp.MustCompile(`data:image/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=]+`)

func extractQRDataURL(status string) string {
	return reQRDataURL.FindString(status)
}

func alistDoJSON(ctx context.Context, hc *http.Client, baseURL, token, method, path string, payload any) (int, string, json.RawMessage, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || strings.TrimSpace(token) == "" {
		return 0, "", nil, fmt.Errorf("未配置 OpenList/Alist 地址或令牌")
	}
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, "", nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bodyReader)
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Authorization", strings.TrimSpace(token))
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, "", nil, err
	}
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return resp.StatusCode, string(raw), nil, fmt.Errorf("Alist 返回非 JSON (HTTP %d)", resp.StatusCode)
	}
	return env.Code, env.Message, env.Data, nil
}

func findQuarkTVStorage(ctx context.Context, hc *http.Client, baseURL, token string) (*alistStorage, error) {
	code, msg, data, err := alistDoJSON(ctx, hc, baseURL, token, http.MethodGet, "/api/admin/storage/list", nil)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("读取 Alist 存储列表失败: %s", msg)
	}
	var parsed struct {
		Content []alistStorage `json:"content"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	// 优先匹配 QuarkTV 驱动（真 302），其次匹配 /quark 挂载点
	for i := range parsed.Content {
		st := &parsed.Content[i]
		if strings.EqualFold(st.Driver, "QuarkTV") {
			return st, nil
		}
	}
	for i := range parsed.Content {
		st := &parsed.Content[i]
		if strings.EqualFold(strings.TrimRight(st.MountPath, "/"), "/quark") {
			return st, nil
		}
	}
	return nil, nil
}

// GetAlistQuarkStatus 查询 Alist 内 QuarkTV 302 挂载的实时健康状态。
func GetAlistQuarkStatus(ctx context.Context, baseURL, token string) (*TVStatus, error) {
	hc := &http.Client{Timeout: 12 * time.Second}
	st, err := findQuarkTVStorage(ctx, hc, baseURL, token)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return &TVStatus{
			Exists:    false,
			MountPath: "/quark",
			Healthy:   false,
			Message:   "尚未在 Alist 创建 /quark (QuarkTV 302) 存储，点击扫码登录将自动创建",
		}, nil
	}
	qr := extractQRDataURL(st.Status)
	healthy := !st.Disabled && strings.EqualFold(strings.TrimSpace(st.Status), "work")
	msg := "302 直链挂载正常"
	if st.Disabled {
		msg = "存储已禁用"
	} else if qr != "" {
		msg = "等待手机夸克 App 扫码确认"
	} else if !healthy {
		msg = strings.TrimSpace(st.Status)
		if len(msg) > 120 {
			msg = msg[:120] + "…"
		}
	}
	return &TVStatus{
		Exists:    true,
		StorageID: st.ID,
		MountPath: st.MountPath,
		Driver:    st.Driver,
		Healthy:   healthy,
		Status:    st.Status,
		QRDataURL: qr,
		Message:   msg,
	}, nil
}

// StartAlistQuarkQR 在 Alist 创建或重置 QuarkTV 存储并拉取全新登录二维码（供 WebUI 直接展示扫码）。
func StartAlistQuarkQR(ctx context.Context, baseURL, token string) (*TVStatus, error) {
	hc := &http.Client{Timeout: 15 * time.Second}
	st, err := findQuarkTVStorage(ctx, hc, baseURL, token)
	if err != nil {
		return nil, err
	}

	emptyAddition := `{"root_folder_id":"0","refresh_token":"","device_id":"","query_token":""}`
	var qrFromResp string

	if st == nil {
		payload := map[string]any{
			"mount_path":       "/quark",
			"order":            1,
			"driver":           "QuarkTV",
			"cache_expiration": 30,
			"web_proxy":        false,
			"webdav_policy":    "302_redirect",
			"down_proxy_url":   "",
			"extract_folder":   "",
			"enable_sign":      false,
			"addition":         emptyAddition,
		}
		_, msg, _, err := alistDoJSON(ctx, hc, baseURL, token, http.MethodPost, "/api/admin/storage/create", payload)
		if err != nil {
			return nil, err
		}
		qrFromResp = extractQRDataURL(msg)
	} else {
		// 保留原有 root_folder_id，清空过期 token 以强制生成全新二维码
		addMap := map[string]any{
			"root_folder_id": "0",
			"refresh_token":  "",
			"device_id":      "",
			"query_token":    "",
		}
		if st.Addition != "" {
			var cur map[string]any
			if json.Unmarshal([]byte(st.Addition), &cur) == nil {
				if rf, ok := cur["root_folder_id"].(string); ok && rf != "" {
					addMap["root_folder_id"] = rf
				}
			}
		}
		addBytes, _ := json.Marshal(addMap)
		updatePayload := map[string]any{
			"id":               st.ID,
			"mount_path":       st.MountPath,
			"order":            st.Order,
			"driver":           "QuarkTV",
			"cache_expiration": st.CacheExpiration,
			"web_proxy":        false,
			"webdav_policy":    "302_redirect",
			"down_proxy_url":   st.DownProxyURL,
			"extract_folder":   st.ExtractFolder,
			"enable_sign":      st.EnableSign,
			"addition":         string(addBytes),
		}
		_, msg, _, err := alistDoJSON(ctx, hc, baseURL, token, http.MethodPost, "/api/admin/storage/update", updatePayload)
		if err != nil {
			return nil, err
		}
		qrFromResp = extractQRDataURL(msg)
	}

	status, err := GetAlistQuarkStatus(ctx, baseURL, token)
	if err != nil {
		return nil, err
	}
	if status.QRDataURL == "" && qrFromResp != "" {
		status.QRDataURL = qrFromResp
	}
	if status.QRDataURL == "" && !status.Healthy {
		return status, fmt.Errorf("Alist 未返回登录二维码：%s", status.Message)
	}
	return status, nil
}

// ConfirmAlistQuarkQR 在用户用手机夸克 App 扫码确认后，触发 Alist 重载 QuarkTV 完成 refresh_token 兑换。
func ConfirmAlistQuarkQR(ctx context.Context, baseURL, token string) (*TVStatus, error) {
	hc := &http.Client{Timeout: 15 * time.Second}
	st, err := findQuarkTVStorage(ctx, hc, baseURL, token)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("未找到 Alist /quark 存储，请先点击生成二维码")
	}
	_, _, _, _ = alistDoJSON(ctx, hc, baseURL, token, http.MethodPost, fmt.Sprintf("/api/admin/storage/disable?id=%d", st.ID), nil)
	code, msg, _, err := alistDoJSON(ctx, hc, baseURL, token, http.MethodPost, fmt.Sprintf("/api/admin/storage/enable?id=%d", st.ID), nil)
	if err != nil {
		return nil, err
	}
	status, err := GetAlistQuarkStatus(ctx, baseURL, token)
	if err != nil {
		return nil, err
	}
	if code != 200 && !status.Healthy {
		if status.QRDataURL != "" {
			status.Message = "尚未检测到扫码确认，请在手机夸克 App 点击「确认登录」后再点激活"
		} else {
			status.Message = msg
		}
	}
	return status, nil
}
