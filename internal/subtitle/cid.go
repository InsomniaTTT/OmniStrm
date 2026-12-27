package subtitle

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"strm-gen/internal/config"
)

const (
	cidChunkSize     = 0x5000 // 20,480 字节 (20 KB)
	cidFullThreshold = 0xf000 // 61,440 字节 (60 KB)
)

// ComputeFileCID 计算本地视频文件的迅雷 60KB 三段抽样 SHA1 CID（全大写 40 位十六进制）。
func ComputeFileCID(localPath string) (cid string, totalSize int64, err error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	size := fi.Size()
	if size <= 0 {
		return "", 0, fmt.Errorf("视频文件大小为 0")
	}

	h := sha1.New()
	if size < cidFullThreshold {
		if _, err := io.Copy(h, io.LimitReader(f, cidFullThreshold)); err != nil {
			return "", size, err
		}
		return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), size, nil
	}

	buf := make([]byte, cidChunkSize)
	offsets := []int64{0, size / 3, size - cidChunkSize}
	for _, off := range offsets {
		if _, err := f.ReadAt(buf, off); err != nil {
			return "", size, fmt.Errorf("读取偏移 %d 失败: %w", off, err)
		}
		_, _ = h.Write(buf)
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), size, nil
}

// ComputeRemoteCID 通过 HTTP Range 三段读取（首 20KB + 1/3 处 20KB + 尾 20KB，合计仅 60KB 流量）
// 计算远程直链（如 OpenList/Alist 302 到 115 CDN）的迅雷 CID 特征码与真实视频总字节大小。
// 首段请求跟随 302 重定向后会复用最终 CDN 直链读取后两段，使 OpenList /d/ 接口每部影片仅触发 1 次重定向。
func ComputeRemoteCID(
	ctx context.Context,
	hc *http.Client,
	rawURL string,
	userAgent string,
	httpAuth *config.HTTPAuthConfig,
	knownSize int64,
) (cid string, totalSize int64, err error) {
	targetURL := strings.TrimSpace(rawURL)
	if !config.IsHTTPPrefix(targetURL) {
		return "", 0, fmt.Errorf("非 HTTP(S) 链接")
	}
	if strings.TrimSpace(userAgent) == "" {
		userAgent = config.DefaultUserAgent
	}

	firstEnd := int64(cidChunkSize - 1)
	if knownSize > 0 && knownSize < cidFullThreshold {
		firstEnd = knownSize - 1
	}

	chunk1, total, finalURL, err := fetchRangeChunk(ctx, hc, targetURL, userAgent, httpAuth, 0, firstEnd, true)
	if err != nil {
		return "", 0, err
	}
	if total <= 0 && knownSize > 0 {
		total = knownSize
	}
	if total <= 0 {
		return "", 0, fmt.Errorf("远端未返回有效视频总大小 (Content-Range 缺失)")
	}

	h := sha1.New()
	if total < cidFullThreshold {
		if int64(len(chunk1)) == total {
			_, _ = h.Write(chunk1)
			return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), total, nil
		}
		if int64(len(chunk1)) < total {
			rest, _, _, err := fetchRangeWithFallback(ctx, hc, finalURL, targetURL, userAgent, httpAuth, int64(len(chunk1)), total-1)
			if err != nil {
				return "", total, err
			}
			if int64(len(chunk1)+len(rest)) != total {
				return "", total, fmt.Errorf("小文件读取长度不符 (%d != %d)", len(chunk1)+len(rest), total)
			}
			_, _ = h.Write(chunk1)
			_, _ = h.Write(rest)
			return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), total, nil
		}
	}

	if len(chunk1) < cidChunkSize {
		return "", total, fmt.Errorf("首段 Range 返回不足 20KB (实际 %d 字节)", len(chunk1))
	}
	_, _ = h.Write(chunk1[:cidChunkSize])

	midStart := total / 3
	chunk2, _, _, err := fetchRangeWithFallback(ctx, hc, finalURL, targetURL, userAgent, httpAuth, midStart, midStart+cidChunkSize-1)
	if err != nil {
		return "", total, fmt.Errorf("中段 Range 读取失败: %w", err)
	}
	if len(chunk2) != cidChunkSize {
		return "", total, fmt.Errorf("中段 Range 长度不符 (实际 %d 字节)", len(chunk2))
	}
	_, _ = h.Write(chunk2)

	tailStart := total - cidChunkSize
	chunk3, _, _, err := fetchRangeWithFallback(ctx, hc, finalURL, targetURL, userAgent, httpAuth, tailStart, total-1)
	if err != nil {
		return "", total, fmt.Errorf("尾段 Range 读取失败: %w", err)
	}
	if len(chunk3) != cidChunkSize {
		return "", total, fmt.Errorf("尾段 Range 长度不符 (实际 %d 字节)", len(chunk3))
	}
	_, _ = h.Write(chunk3)

	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), total, nil
}

func fetchRangeWithFallback(
	ctx context.Context,
	hc *http.Client,
	directURL string,
	originURL string,
	userAgent string,
	httpAuth *config.HTTPAuthConfig,
	start, end int64,
) ([]byte, int64, string, error) {
	if directURL != "" && directURL != originURL {
		// 跨域 CDN 直链不附带源站自定义 HTTP 鉴权头，防止凭据外泄
		var authForDirect *config.HTTPAuthConfig
		if config.SameOriginURL(directURL, originURL) {
			authForDirect = httpAuth
		}
		if data, total, finalU, err := fetchRangeChunk(ctx, hc, directURL, userAgent, authForDirect, start, end, false); err == nil {
			return data, total, finalU, nil
		}
	}
	return fetchRangeChunk(ctx, hc, originURL, userAgent, httpAuth, start, end, false)
}

func fetchRangeChunk(
	ctx context.Context,
	hc *http.Client,
	reqURL string,
	userAgent string,
	httpAuth *config.HTTPAuthConfig,
	start, end int64,
	allowSmall200 bool,
) (data []byte, totalSize int64, finalURL string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	applyOptionalHTTPAuth(req, httpAuth)

	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	finalURL = reqURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	expectedLen := end - start + 1
	switch resp.StatusCode {
	case http.StatusPartialContent:
		totalSize, _ = parseContentRangeTotal(resp.Header.Get("Content-Range"))
		maxRead := max(expectedLen, cidFullThreshold) + 1
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRead))
		if readErr != nil {
			return nil, totalSize, finalURL, readErr
		}
		if int64(len(body)) > expectedLen {
			body = body[:expectedLen]
		}
		return body, totalSize, finalURL, nil

	case http.StatusOK:
		if !allowSmall200 {
			return nil, 0, finalURL, fmt.Errorf("远端忽略了 HTTP Range 请求 (HTTP 200)")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, cidFullThreshold+1))
		if readErr != nil {
			return nil, 0, finalURL, readErr
		}
		if len(body) > cidFullThreshold {
			return nil, 0, finalURL, fmt.Errorf("远端不支持 HTTP Range 分片读取 (返回 HTTP 200 全量流)")
		}
		return body, int64(len(body)), finalURL, nil

	default:
		return nil, 0, finalURL, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
}

// parseContentRangeTotal 从 "bytes 0-20479/20889284158" 中提取斜杠后的总字节数。
func parseContentRangeTotal(hdr string) (int64, bool) {
	idx := strings.LastIndexByte(strings.TrimSpace(hdr), '/')
	if idx < 0 {
		return 0, false
	}
	rawTotal := strings.TrimSpace(hdr[idx+1:])
	if rawTotal == "" || rawTotal == "*" {
		return 0, false
	}
	n, err := strconv.ParseInt(rawTotal, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func applyOptionalHTTPAuth(req *http.Request, authCfg *config.HTTPAuthConfig) {
	if authCfg == nil || authCfg.IsEmpty() {
		return
	}
	if h := strings.TrimSpace(authCfg.Header); h != "" {
		req.Header.Set("Authorization", h)
		return
	}
	if u := strings.TrimSpace(authCfg.Username); u != "" {
		req.SetBasicAuth(u, authCfg.Password)
	}
}
