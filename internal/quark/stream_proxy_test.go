package quark

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStreamProxyAuthAndHostGuard(t *testing.T) {
	p := NewStreamProxy(nil)
	tok := DeriveStreamToken("my-secret")

	// 缺令牌
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/quark/stream?u="+url.QueryEscape("https://dl-c.drive.quark.cn/a.mp4"), nil)
	p.ServeStream(rr, req, tok)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing token, got %d", rr.Code)
	}

	// 非夸克域名防 SSRF
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/quark/stream?k="+tok+"&u="+url.QueryEscape("http://127.0.0.1:8080/secret"), nil)
	p.ServeStream(rr, req, tok)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-quark host, got %d", rr.Code)
	}
}

func TestStreamProxyMultiChunkIntegrityAndRange(t *testing.T) {
	// 构造 2.5 MB 确定性字节流
	payload := make([]byte, 2500*1024)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}

	var rangeCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr := r.Header.Get("Range")
		start, end, isRange, err := parseStreamRange(hdr, int64(len(payload)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end-start+1 > 1 {
			rangeCalls.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		if isRange {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload[start : end+1])
	}))
	defer upstream.Close()

	p := NewStreamProxy(nil)
	p.allowAnyHost = true
	p.firstChunk = 128 * 1024
	p.chunkSize = 512 * 1024
	tok := DeriveStreamToken("test-secret")

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.ServeStream(w, r, tok)
	}))
	defer proxySrv.Close()

	streamURL := proxySrv.URL + "/api/quark/stream?k=" + tok + "&u=" + url.QueryEscape(upstream.URL+"/video.mp4")

	// 1. HEAD 请求
	headReq, _ := http.NewRequest(http.MethodHead, streamURL, nil)
	headResp, err := http.DefaultClient.Do(headReq)
	if err != nil {
		t.Fatalf("HEAD failed: %v", err)
	}
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || headResp.ContentLength != int64(len(payload)) {
		t.Fatalf("unexpected HEAD resp: code=%d len=%d", headResp.StatusCode, headResp.ContentLength)
	}

	// 2. 小区间（模拟 MP4 尾部 moov 探测）
	moovStart := len(payload) - 4096
	moovReq, _ := http.NewRequest(http.MethodGet, streamURL, nil)
	moovReq.Header.Set("Range", fmt.Sprintf("bytes=%d-", moovStart))
	moovResp, err := http.DefaultClient.Do(moovReq)
	if err != nil {
		t.Fatalf("moov GET failed: %v", err)
	}
	moovBody, _ := io.ReadAll(moovResp.Body)
	_ = moovResp.Body.Close()
	if moovResp.StatusCode != http.StatusPartialContent || !bytes.Equal(moovBody, payload[moovStart:]) {
		t.Fatalf("moov mismatch: code=%d len=%d", moovResp.StatusCode, len(moovBody))
	}

	// 3. 大区间开放 Range: bytes=1024-（模拟播放器顺序拉流）
	rangeCalls.Store(0)
	playReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, streamURL, nil)
	playReq.Header.Set("Range", "bytes=1024-")
	playResp, err := http.DefaultClient.Do(playReq)
	if err != nil {
		t.Fatalf("open-ended GET failed: %v", err)
	}
	got, err := io.ReadAll(playResp.Body)
	_ = playResp.Body.Close()
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}
	if playResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d", playResp.StatusCode)
	}
	wantCR := fmt.Sprintf("bytes 1024-%d/%d", len(payload)-1, len(payload))
	if gotCR := playResp.Header.Get("Content-Range"); gotCR != wantCR {
		t.Fatalf("Content-Range=%q want %q", gotCR, wantCR)
	}
	if !bytes.Equal(got, payload[1024:]) {
		t.Fatalf("streamed bytes mismatch: got %d want %d", len(got), len(payload)-1024)
	}
	if rangeCalls.Load() < 4 {
		t.Fatalf("expected multi-chunk range requests >= 4, got %d", rangeCalls.Load())
	}
	if !strings.EqualFold(playResp.Header.Get("X-Quark-Turbo"), "1") {
		t.Fatalf("missing X-Quark-Turbo header")
	}
}

func TestStreamProxyAlistPath(t *testing.T) {
	payload := bytes.Repeat([]byte("QUARK4K!"), 64*1024) // 512 KB
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, isRange, err := parseStreamRange(r.Header.Get("Range"), int64(len(payload)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		if isRange {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload[start : end+1])
	}))
	defer upstream.Close()

	var gotPath string
	alistMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		raw, _ := io.ReadAll(r.Body)
		if idx := strings.Index(string(raw), `"path":"`); idx != -1 {
			rest := string(raw)[idx+8:]
			if end := strings.Index(rest, `"`); end != -1 {
				gotPath = rest[:end]
			}
		}
		_ = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"code":200,"message":"success","data":{"raw_url":%q}}`, upstream.URL+"/file.mp4")
	}))
	defer alistMock.Close()

	p := NewStreamProxy(nil)
	p.allowAnyHost = true
	tok := DeriveStreamToken("sec")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/quark/{token}/d/{path...}", func(w http.ResponseWriter, r *http.Request) {
		p.ServeAlistPath(w, r, r.PathValue("token"), alistMock.URL, "t", r.PathValue("path"), tok)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. 非 /quark/ 路径应返回 403
	resp403, err := http.Get(srv.URL + "/api/quark/" + tok + "/d/115/Movie/a.mp4")
	if err != nil {
		t.Fatalf("get 403 failed: %v", err)
	}
	_ = resp403.Body.Close()
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for /115 path, got %d", resp403.StatusCode)
	}

	// 2. 中文+空格编码路径应正确解析并完整返回字节流
	resp, err := http.Get(srv.URL + "/api/quark/" + tok + "/d/quark/RealityTV/%E4%BA%94%E5%93%88/2026-12-06%20%E7%AC%AC1%E6%9C%9F.mp4")
	if err != nil {
		t.Fatalf("get quark path failed: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("unexpected resp code=%d len=%d", resp.StatusCode, len(got))
	}
	if gotPath != "/quark/RealityTV/五哈/2026-12-06 第1期.mp4" {
		t.Fatalf("decoded alist path mismatch: %q", gotPath)
	}
}
