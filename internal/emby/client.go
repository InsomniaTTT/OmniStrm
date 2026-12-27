// Package emby 提供面向 Emby/Jellyfin 媒体服务器的连通性校验与媒体库即时刷新客户端。
package emby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ServerInfo 保存 Emby 服务端基础信息。
type ServerInfo struct {
	ServerName string `json:"ServerName"`
	Version    string `json:"Version"`
}

// Client 封装 Emby HTTP API 客户端。
type Client struct {
	baseURL string
	apiKey  string
	hc      *http.Client
}

// New 创建 Emby 客户端。
func New(baseURL, apiKey string) *Client {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u != "" && !strings.Contains(u, "://") {
		u = "http://" + u
	}
	return &Client{
		baseURL: u,
		apiKey:  strings.TrimSpace(apiKey),
		hc:      &http.Client{Timeout: 15 * time.Second},
	}
}

// Configured 返回是否已配置有效的 Emby 地址与 API Key。
func (c *Client) Configured() bool {
	return c != nil && c.baseURL != "" && c.apiKey != ""
}

// Test 测试 Emby 地址与 API Key 是否有效，返回服务器名称与版本。
func (c *Client) Test(ctx context.Context) (*ServerInfo, error) {
	if !c.Configured() {
		return nil, fmt.Errorf("未配置 Emby 地址或 API Key")
	}
	endpoint := fmt.Sprintf("%s/emby/System/Info?api_key=%s", c.baseURL, url.QueryEscape(c.apiKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("Emby API Key 认证失败 (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Emby 响应异常 HTTP %d", resp.StatusCode)
	}
	var info ServerInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("解析 Emby 响应失败: %w", err)
	}
	return &info, nil
}

// RefreshLibrary 通知 Emby 立即扫描媒体库，使新生成的 .strm 与中文字幕秒速入库。
func (c *Client) RefreshLibrary(ctx context.Context) error {
	if !c.Configured() {
		return nil
	}
	endpoint := fmt.Sprintf("%s/emby/Library/Refresh?api_key=%s", c.baseURL, url.QueryEscape(c.apiKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("通知 Emby 刷新媒体库失败 (HTTP %d)", resp.StatusCode)
	}
	return nil
}
