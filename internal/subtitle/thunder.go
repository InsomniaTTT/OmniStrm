package subtitle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
)

const (
	thunderOracleAPI  = "https://api-shoulei-ssl.xunlei.com/oracle/subtitle"
	thunderUserAgent  = "MeiamSub.Thunder"
	maxSubtitleBytes  = 16 << 20 // 单个字幕下载上限 16MB
)

type thunderOracleResp struct {
	Code   int                 `json:"code"`
	Result string              `json:"result"`
	Data   []thunderOracleItem `json:"data"`
}

type thunderOracleItem struct {
	GCID             string   `json:"gcid"`
	CID              string   `json:"cid"`
	URL              string   `json:"url"`
	Ext              string   `json:"ext"`
	Name             string   `json:"name"`
	Duration         int64    `json:"duration"`
	Languages        []string `json:"languages"`
	Source           int      `json:"source"`
	Score            int      `json:"score"`
	FingerprintScore float64  `json:"fingerprintf_score"`
	ExtraName        string   `json:"extra_name"`
}

// ThunderClient 封装迅雷影音在线字幕检索与下载客户端。
type ThunderClient struct {
	httpClient *http.Client
	endpoint   string
}

// NewThunderClient 创建迅雷字幕客户端。
func NewThunderClient(hc *http.Client) *ThunderClient {
	return &ThunderClient{
		httpClient: hc,
		endpoint:   thunderOracleAPI,
	}
}

// Search 按视频 60KB CID 特征码 + 文件名检索迅雷字幕库；
// 若带广告前缀的原始文件名返回为空，自动清洗出纯净片名二次检索。
func (c *ThunderClient) Search(ctx context.Context, cid, videoName string) ([]Candidate, error) {
	items, err := c.queryOnce(ctx, cid, videoName)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		cleanQ := CleanSearchQuery(videoName)
		if cleanQ != "" && !strings.EqualFold(cleanQ, videoName) {
			if retryItems, retryErr := c.queryOnce(ctx, cid, cleanQ); retryErr == nil {
				items = retryItems
			}
		}
	}

	out := make([]Candidate, 0, len(items))
	hasCID := strings.TrimSpace(cid) != ""
	for idx, it := range items {
		dlURL := strings.TrimSpace(it.URL)
		if dlURL == "" {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(it.Ext), "."))
		if ext == "" {
			ext = inferSubtitleExt(dlURL, it.Name)
		}
		cidMatched := hasCID && (strings.EqualFold(it.CID, cid) || strings.EqualFold(it.GCID, cid) || it.FingerprintScore > 0)
		out = append(out, Candidate{
			Provider:       "迅雷",
			ID:             it.CID,
			Name:           strings.TrimSpace(it.Name),
			ExtraName:      strings.TrimSpace(it.ExtraName),
			Format:         ext,
			DownloadURL:    dlURL,
			Languages:      it.Languages,
			DurationMs:     it.Duration,
			CIDMatch:       cidMatched,
			QueriedWithCID: hasCID,
			RankIndex:      idx,
			UpstreamPts:    it.Score,
		})
	}
	return out, nil
}

func (c *ThunderClient) queryOnce(ctx context.Context, cid, queryName string) ([]thunderOracleItem, error) {
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if strings.TrimSpace(cid) != "" {
		q.Set("cid", strings.TrimSpace(cid))
	}
	if strings.TrimSpace(queryName) != "" {
		q.Set("name", strings.TrimSpace(queryName))
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", thunderUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("迅雷接口 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var parsed thunderOracleResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析迅雷字幕响应失败: %w", err)
	}
	if parsed.Code != 0 && len(parsed.Data) == 0 {
		return nil, nil
	}
	return parsed.Data, nil
}

// Download 下载候选字幕原始字节。
func (c *ThunderClient) Download(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", thunderUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载字幕 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSubtitleBytes {
		return nil, fmt.Errorf("字幕文件超过 16MB 安全上限")
	}
	return data, nil
}

func inferSubtitleExt(rawURL, name string) string {
	if u, err := url.Parse(rawURL); err == nil {
		if ext := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), ".")); isKnownSubOrArchiveExt(ext) {
			return ext
		}
	}
	if ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")); isKnownSubOrArchiveExt(ext) {
		return ext
	}
	return "srt"
}

func isKnownSubOrArchiveExt(ext string) bool {
	switch ext {
	case "ass", "ssa", "srt", "zip":
		return true
	default:
		return false
	}
}
