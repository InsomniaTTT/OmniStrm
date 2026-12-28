package quark

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	streamFirstChunkBytes  = int64(1 * 1024 * 1024) // 首片 1 MB 极速起播
	streamNormalChunkBytes = int64(3584 * 1024)     // 3.5 MB 常规分片（严格小于夸克 5MB 突发窗口）
	streamDefaultWorkers   = 4                      // 单路并发分片数（实测可达 3.5~5 MB/s）
	streamGlobalMaxWorkers = 8                      // 全局并发上限，保护 R4S 内存
	streamMaxRetries       = 3                      // 单分片网络抖动重试次数
	streamUpstreamUA       = "Lavf/60.3.100"
	streamMetaCacheTTL     = 30 * time.Minute
	streamRawURLCacheTTL   = 10 * time.Minute
)

// DeriveStreamToken 从服务端密钥派生夸克流代理访问令牌（32 位十六进制），避免暴露原始密钥。
func DeriveStreamToken(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("strm-gen:quark-stream:v1:" + secret))
	return hex.EncodeToString(sum[:16])
}

type streamFileMeta struct {
	TotalSize   int64
	ContentType string
	FetchedAt   time.Time
}

type cachedRawURL struct {
	URL       string
	FetchedAt time.Time
}

// StreamStats 汇总夸克分片流代理的实时运行指标。
type StreamStats struct {
	ActiveStreams int64   `json:"active_streams"`
	TotalMB       float64 `json:"total_mb"`
	TotalChunks   int64   `json:"total_chunks"`
	Workers       int     `json:"workers"`
	ChunkMB       float64 `json:"chunk_mb"`
}

// StreamProxy 提供夸克 302 CDN 的轻量内存分片并发加速转发。
// 纯字节搬运、零转码，将单连接 sp=100 (100 KB/s) 提升至 3.5~5 MB/s 稳定 4K 播放。
type StreamProxy struct {
	workers       int
	chunkSize     int64
	firstChunk    int64
	allowAnyHost  bool // 仅限单元测试 mock 服务使用
	client        *http.Client
	globalSem     chan struct{}
	log           *slog.Logger
	metaMu        sync.RWMutex
	metaCache     map[string]streamFileMeta
	urlMu         sync.RWMutex
	urlCache      map[string]cachedRawURL
	alistClient   *http.Client
	activeStreams atomic.Int64
	totalBytes    atomic.Int64
	totalChunks   atomic.Int64
}

// NewStreamProxy 创建夸克分片加速代理实例。
func NewStreamProxy(logger *slog.Logger) *StreamProxy {
	if logger == nil {
		logger = slog.Default()
	}
	tr := &http.Transport{
		Proxy: nil, // 直连夸克 CDN
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     false, // 必须 HTTP/1.1 独立连接，确保每片命中 5MB 突发窗口
		DisableKeepAlives:     true,  // 每片独立短连接，彻底规避单连接 sp=100 限速
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConns:          0,
	}
	return &StreamProxy{
		workers:    streamDefaultWorkers,
		chunkSize:  streamNormalChunkBytes,
		firstChunk: streamFirstChunkBytes,
		client:     &http.Client{Transport: tr},
		globalSem:  make(chan struct{}, streamGlobalMaxWorkers),
		log:        logger,
		metaCache:  make(map[string]streamFileMeta),
		urlCache:   make(map[string]cachedRawURL),
		alistClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// Stats 返回当前运行统计。
func (p *StreamProxy) Stats() StreamStats {
	return StreamStats{
		ActiveStreams: p.activeStreams.Load(),
		TotalMB:       float64(p.totalBytes.Load()) / (1024 * 1024),
		TotalChunks:   p.totalChunks.Load(),
		Workers:       p.workers,
		ChunkMB:       float64(p.chunkSize) / (1024 * 1024),
	}
}

// VerifyToken 校验请求令牌是否匹配任意允许的派生令牌。
func VerifyStreamToken(provided string, validTokens ...string) bool {
	provided = strings.TrimSpace(provided)
	if provided == "" {
		return false
	}
	for _, vt := range validTokens {
		vt = strings.TrimSpace(vt)
		if vt != "" && len(provided) == len(vt) && subtle.ConstantTimeCompare([]byte(provided), []byte(vt)) == 1 {
			return true
		}
	}
	return false
}

func isAllowedQuarkStreamURL(raw string, allowAnyHost bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("非法的目标链接")
	}
	if !allowAnyHost {
		host := strings.ToLower(u.Hostname())
		if !strings.HasSuffix(host, ".drive.quark.cn") {
			return "", fmt.Errorf("仅允许加速 *.drive.quark.cn 夸克直链")
		}
	}
	return u.String(), nil
}

func streamMetaKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	return u.Host + u.Path
}

func (p *StreamProxy) probeMeta(ctx context.Context, targetURL string) (streamFileMeta, error) {
	key := streamMetaKey(targetURL)
	p.metaMu.RLock()
	if m, ok := p.metaCache[key]; ok && time.Since(m.FetchedAt) < streamMetaCacheTTL {
		p.metaMu.RUnlock()
		return m, nil
	}
	p.metaMu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return streamFileMeta{}, err
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("User-Agent", streamUpstreamUA)

	resp, err := p.client.Do(req)
	if err != nil {
		return streamFileMeta{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))

	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return streamFileMeta{}, fmt.Errorf("上游探测返回 HTTP %d", resp.StatusCode)
	}

	var total int64
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if idx := strings.LastIndex(cr, "/"); idx != -1 {
			if n, perr := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64); perr == nil && n > 0 {
				total = n
			}
		}
	}
	if total == 0 && resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	if total <= 0 {
		return streamFileMeta{}, fmt.Errorf("无法获取上游文件总大小")
	}

	ct := resp.Header.Get("Content-Type")
	if ct == "" || ct == "application/octet-stream" {
		ct = "video/mp4"
	}
	m := streamFileMeta{TotalSize: total, ContentType: ct, FetchedAt: time.Now()}
	p.metaMu.Lock()
	// 防止元信息缓存无限增长
	if len(p.metaCache) > 512 {
		now := time.Now()
		for k, v := range p.metaCache {
			if now.Sub(v.FetchedAt) >= streamMetaCacheTTL {
				delete(p.metaCache, k)
			}
		}
	}
	p.metaCache[key] = m
	p.metaMu.Unlock()
	return m, nil
}

func parseStreamRange(hdr string, total int64) (start, end int64, isRange bool, err error) {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		return 0, total - 1, false, nil
	}
	if !strings.HasPrefix(hdr, "bytes=") {
		return 0, 0, false, fmt.Errorf("unsupported range: %s", hdr)
	}
	spec := strings.TrimSpace(strings.TrimPrefix(hdr, "bytes="))
	if comma := strings.IndexByte(spec, ','); comma != -1 {
		spec = strings.TrimSpace(spec[:comma])
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false, fmt.Errorf("malformed range: %s", hdr)
	}
	if parts[0] == "" {
		n, perr := strconv.ParseInt(parts[1], 10, 64)
		if perr != nil || n <= 0 {
			return 0, 0, false, fmt.Errorf("invalid suffix range: %s", hdr)
		}
		if n > total {
			n = total
		}
		return total - n, total - 1, true, nil
	}
	start, err = strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || start >= total {
		return 0, 0, false, fmt.Errorf("range start out of bounds: %s", hdr)
	}
	if parts[1] == "" {
		end = total - 1
	} else {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || end < start {
			return 0, 0, false, fmt.Errorf("range end invalid: %s", hdr)
		}
		if end >= total {
			end = total - 1
		}
	}
	return start, end, true, nil
}

func (p *StreamProxy) fetchChunk(ctx context.Context, targetURL string, start, end int64) ([]byte, error) {
	// 全局并发槽位控制，避免多设备同时看片撑爆路由器内存
	select {
	case p.globalSem <- struct{}{}:
		defer func() { <-p.globalSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	expected := end - start + 1
	var lastErr error
	for attempt := 0; attempt < streamMaxRetries; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("User-Agent", streamUpstreamUA)

		resp, err := p.client.Do(req)
		if err != nil {
			lastErr = err
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 250 * time.Millisecond):
			}
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("chunk %d-%d HTTP %d", start, end, resp.StatusCode)
			if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusPreconditionFailed {
				return nil, lastErr
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 300 * time.Millisecond):
			}
			continue
		}

		buf := make([]byte, 0, expected)
		tmp := make([]byte, 64*1024)
		var readErr error
		for {
			n, rerr := resp.Body.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				readErr = rerr
				break
			}
		}
		_ = resp.Body.Close()

		if readErr == nil && int64(len(buf)) == expected {
			p.totalChunks.Add(1)
			return buf, nil
		}
		if readErr != nil {
			lastErr = readErr
		} else {
			lastErr = fmt.Errorf("short chunk %d-%d: got %d want %d", start, end, len(buf), expected)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 250 * time.Millisecond):
		}
	}
	return nil, lastErr
}

type streamChunkJob struct {
	start int64
	end   int64
	done  chan streamChunkRes
}

type streamChunkRes struct {
	data []byte
	err  error
}

// ServeStream 处理播放器的 GET/HEAD/OPTIONS 拉流请求（通过 ?k=&u= 传入已解析的夸克 CDN 链接）。
func (p *StreamProxy) ServeStream(w http.ResponseWriter, r *http.Request, validTokens ...string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Range, Origin, Accept, Content-Type")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Content-Type, Accept-Ranges, X-Quark-Turbo")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	q := r.URL.Query()
	if !VerifyStreamToken(q.Get("k"), validTokens...) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	targetURL, err := isAllowedQuarkStreamURL(q.Get("u"), p.allowAnyHost)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	p.serveResolvedURL(w, r, targetURL)
}

// ServeAlistPath 通过 Alist 路径（如 /quark/RealityTV/.../*.mp4）实时解析夸克 CDN 直链并分片加速。
// 让直连 Emby (:18096) 与经过 MediaLinker (:8099/:52741) 的所有客户端都能自动加速。
func (p *StreamProxy) ServeAlistPath(w http.ResponseWriter, r *http.Request, token, alistBaseURL, alistToken, rawPath string, validTokens ...string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Range, Origin, Accept, Content-Type")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Content-Type, Accept-Ranges, X-Quark-Turbo")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if !VerifyStreamToken(token, validTokens...) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	cleanPath := "/" + strings.TrimLeft(strings.TrimSpace(rawPath), "/")
	if strings.Contains(cleanPath, "..") || !strings.HasPrefix(strings.ToLower(cleanPath), "/quark/") {
		http.Error(w, "only /quark/ paths are allowed", http.StatusForbidden)
		return
	}

	rawURL, err := p.resolveAlistRawURL(r.Context(), alistBaseURL, alistToken, cleanPath)
	if err != nil {
		p.log.Warn("解析夸克 Alist 路径失败", "path", cleanPath, "err", err)
		http.Error(w, "alist resolve failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	targetURL, err := isAllowedQuarkStreamURL(rawURL, p.allowAnyHost)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	p.serveResolvedURL(w, r, targetURL)
}

func (p *StreamProxy) resolveAlistRawURL(ctx context.Context, alistBaseURL, alistToken, filePath string) (string, error) {
	p.urlMu.RLock()
	if c, ok := p.urlCache[filePath]; ok && time.Since(c.FetchedAt) < streamRawURLCacheTTL {
		p.urlMu.RUnlock()
		return c.URL, nil
	}
	p.urlMu.RUnlock()

	base := strings.TrimRight(strings.TrimSpace(alistBaseURL), "/")
	if base == "" {
		return "", fmt.Errorf("未配置 Alist 地址")
	}
	payload, _ := json.Marshal(map[string]string{"path": filePath})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/fs/get", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(alistToken) != "" {
		req.Header.Set("Authorization", strings.TrimSpace(alistToken))
	}
	resp, err := p.alistClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			RawURL string `json:"raw_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("Alist 响应解析失败: %w", err)
	}
	if out.Code != 200 || strings.TrimSpace(out.Data.RawURL) == "" {
		return "", fmt.Errorf("Alist code=%d msg=%s", out.Code, out.Message)
	}
	p.urlMu.Lock()
	if len(p.urlCache) > 512 {
		now := time.Now()
		for k, v := range p.urlCache {
			if now.Sub(v.FetchedAt) >= streamRawURLCacheTTL {
				delete(p.urlCache, k)
			}
		}
	}
	p.urlCache[filePath] = cachedRawURL{URL: out.Data.RawURL, FetchedAt: time.Now()}
	p.urlMu.Unlock()
	return out.Data.RawURL, nil
}

func (p *StreamProxy) serveResolvedURL(w http.ResponseWriter, r *http.Request, targetURL string) {
	// 清除 http.Server 的 180s WriteTimeout，避免长电影在播放 3 分钟后被强制断开
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	meta, err := p.probeMeta(ctx, targetURL)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("夸克流探测失败", "err", err)
		}
		http.Error(w, "upstream probe failed: "+err.Error(), http.StatusBadGateway)
		return
	}

	start, end, isRange, err := parseStreamRange(r.Header.Get("Range"), meta.TotalSize)
	if err != nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", meta.TotalSize))
		http.Error(w, err.Error(), http.StatusRequestedRangeNotSatisfiable)
		return
	}
	reqLen := end - start + 1

	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(reqLen, 10))
	w.Header().Set("X-Quark-Turbo", "1")
	if isRange {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, meta.TotalSize))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}

	if r.Method == http.MethodHead {
		return
	}

	// 小区间快速通道（如 MP4 尾部 moov 探测或头部元数据读取 <= chunkSize）
	if reqLen <= p.chunkSize {
		data, ferr := p.fetchChunk(ctx, targetURL, start, end)
		if ferr != nil {
			return
		}
		n, _ := w.Write(data)
		p.totalBytes.Add(int64(n))
		_ = rc.Flush()
		return
	}

	active := p.activeStreams.Add(1)
	defer p.activeStreams.Add(-1)
	tStart := time.Now()
	var written int64

	p.log.Info("夸克分片加速开始",
		"active", active,
		"range", fmt.Sprintf("%d-%d", start, end),
		"mb", fmt.Sprintf("%.1f", float64(reqLen)/1048576),
		"ua", r.UserAgent(),
	)

	// 严格限定滑动预读窗口，单路内存占用约 14~18 MB
	windowSize := p.workers + 1
	jobQueue := make(chan *streamChunkJob, windowSize)
	ordered := make(chan *streamChunkJob, windowSize)

	var wg sync.WaitGroup
	for i := 0; i < p.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case job, ok := <-jobQueue:
					if !ok {
						return
					}
					data, ferr := p.fetchChunk(ctx, targetURL, job.start, job.end)
					job.done <- streamChunkRes{data: data, err: ferr}
				}
			}
		}()
	}

	go func() {
		defer close(jobQueue)
		defer close(ordered)
		offset := start
		first := true
		for offset <= end {
			csize := p.chunkSize
			if first && p.firstChunk > 0 && p.firstChunk < p.chunkSize {
				csize = p.firstChunk
				first = false
			}
			cend := offset + csize - 1
			if cend > end {
				cend = end
			}
			job := &streamChunkJob{
				start: offset,
				end:   cend,
				done:  make(chan streamChunkRes, 1),
			}
			select {
			case <-ctx.Done():
				return
			case ordered <- job:
			}
			select {
			case <-ctx.Done():
				return
			case jobQueue <- job:
			}
			offset = cend + 1
		}
	}()

	for job := range ordered {
		select {
		case <-ctx.Done():
			cancel()
			wg.Wait()
			p.logStreamEnd(written, tStart, "client_closed")
			return
		case res := <-job.done:
			if res.err != nil {
				if ctx.Err() == nil {
					p.log.Warn("夸克分片拉取失败", "range", fmt.Sprintf("%d-%d", job.start, job.end), "err", res.err)
				}
				cancel()
				wg.Wait()
				return
			}
			n, werr := w.Write(res.data)
			written += int64(n)
			p.totalBytes.Add(int64(n))
			_ = rc.Flush()
			if werr != nil {
				cancel()
				wg.Wait()
				p.logStreamEnd(written, tStart, "seek_or_close")
				return
			}
		}
	}

	cancel()
	wg.Wait()
	p.logStreamEnd(written, tStart, "eof")
}

func (p *StreamProxy) logStreamEnd(written int64, tStart time.Time, reason string) {
	dt := time.Since(tStart).Seconds()
	if written >= 1024*1024 && dt > 0.1 {
		mb := float64(written) / 1048576
		p.log.Info("夸克分片加速结束",
			"reason", reason,
			"mb", fmt.Sprintf("%.2f", mb),
			"sec", fmt.Sprintf("%.2f", dt),
			"speed_mbs", fmt.Sprintf("%.2f", mb/dt),
		)
	}
}
