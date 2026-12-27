package strm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"strm-gen/internal/config"
	"strm-gen/internal/source"
)

type memMissStore struct {
	mu     sync.Mutex
	misses map[string]bool
}

func (m *memMissStore) ShouldSkip(rel string, _ int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.misses[rel]
}

func (m *memMissStore) RecordMiss(rel string) {
	m.mu.Lock()
	if m.misses == nil {
		m.misses = map[string]bool{}
	}
	m.misses[rel] = true
	m.mu.Unlock()
}

func (m *memMissStore) ClearHit(rel string) {
	m.mu.Lock()
	delete(m.misses, rel)
	m.mu.Unlock()
}

type fakeMediaSource struct {
	items   []source.MediaItem
	baseURL string
}

func (f *fakeMediaSource) Type() string                     { return config.SourceOpenList }
func (f *fakeMediaSource) HealthCheck(context.Context) error { return nil }
func (f *fakeMediaSource) Walk(_ context.Context, emit func(source.MediaItem) error) (int, error) {
	for _, it := range f.items {
		if err := emit(it); err != nil {
			return 0, err
		}
	}
	return 0, nil
}
func (f *fakeMediaSource) StrmContent(_ context.Context, item source.MediaItem) (string, error) {
	return f.baseURL + "/video/" + item.Name, nil
}
func (f *fakeMediaSource) OpenCompanion(_ context.Context, item source.MediaItem) (io.ReadCloser, int64, error) {
	body := strings.Repeat("1\n00:01:00,000 --> 00:01:03,000\n网盘自带伴生中文字幕\n\n", 10)
	return io.NopCloser(strings.NewReader(body)), int64(len(body)), nil
}

type rewriteTransport struct {
	targetURL string
	base      http.RoundTripper
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Host, "xunlei.com") {
		cloned := req.Clone(req.Context())
		u, _ := http.NewRequest(req.Method, rt.targetURL+req.URL.Path+"?"+req.URL.RawQuery, nil)
		cloned.URL = u.URL
		cloned.Host = u.Host
		return rt.base.RoundTrip(cloned)
	}
	return rt.base.RoundTrip(req)
}

func makeValidASS() string {
	var sb strings.Builder
	sb.WriteString("[Script Info]\nTitle: TestSub\n\n[Events]\n")
	for i := 1; i <= 55; i++ {
		sb.WriteString(fmt.Sprintf("Dialogue: 0,0:%02d:01.00,0:%02d:04.00,Default,,0,0,0,,这是第%d句中英双语字幕测试台词\\NBilingual subtitle line number %d\n", (i*2)%59, (i*2)%59, i, i))
	}
	return sb.String()
}

func TestSubtitleAutoNewAndBackfillOldResources(t *testing.T) {
	videoPayload := make([]byte, 128*1024)
	for i := range videoPayload {
		videoPayload[i] = byte((i*13 + 7) & 0xff)
	}
	validASS := makeValidASS()

	var rangeHits atomic.Int32
	var thunderQueries atomic.Int32

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/video/"):
			rangeHits.Add(1)
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rng, "-")
			s, _ := strconv.Atoi(parts[0])
			e, _ := strconv.Atoi(parts[1])
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(videoPayload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(videoPayload[s : e+1])

		case r.URL.Path == "/oracle/subtitle":
			thunderQueries.Add(1)
			qName := r.URL.Query().Get("name")
			if strings.Contains(qName, "NoSubObscure") {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": []map[string]any{
					{
						"cid":       "SUB1",
						"name":      qName + ".简英双语.ass",
						"ext":       "ass",
						"url":       srvURL + "/dl/best.ass",
						"duration":  6_600_000,
						"languages": []string{"简体&英语"},
					},
				},
			})

		case r.URL.Path == "/dl/best.ass":
			_, _ = w.Write([]byte(validASS))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	targetDir := t.TempDir()

	// 预先在本地放置 2 部存量旧 .strm（1 部能找到字幕 OldHit，1 部冷门无字幕 NoSubObscure）
	// 以及 1 个蓝光原盘 BDMV/STREAM/00371.strm 碎片（必须自动跳过，不发 Range 也不下字幕）
	oldHitDir := filepath.Join(targetDir, "OldHit (2022)")
	oldMissDir := filepath.Join(targetDir, "NoSubObscure (1999)")
	bdmvDir := filepath.Join(targetDir, "Fast.and.Furious.BluRay", "BDMV", "STREAM")
	_ = os.MkdirAll(oldHitDir, 0o755)
	_ = os.MkdirAll(oldMissDir, 0o755)
	_ = os.MkdirAll(bdmvDir, 0o755)
	oldHitStrm := filepath.Join(oldHitDir, "OldHit.2022.1080p.strm")
	oldMissStrm := filepath.Join(oldMissDir, "NoSubObscure.1999.strm")
	bdmvStrm := filepath.Join(bdmvDir, "00371.strm")
	_ = os.WriteFile(oldHitStrm, []byte(srv.URL+"/video/OldHit.2022.1080p.mkv"), 0o644)
	_ = os.WriteFile(oldMissStrm, []byte(srv.URL+"/video/NoSubObscure.1999.mkv"), 0o644)
	_ = os.WriteFile(bdmvStrm, []byte(srv.URL+"/video/00371.m2ts"), 0o644)

	// 本次扫描同时发现 2 部新片：NewNoSub（无伴生字幕，需自动在线下载）与 NewWithCompanion（已有网盘自带 .srt，不应浪费请求在线下载）
	companionText := strings.Repeat("1\n00:01:00,000 --> 00:01:03,000\n网盘自带伴生中文字幕\n\n", 10)
	fakeSrc := &fakeMediaSource{
		baseURL: srv.URL,
		items: []source.MediaItem{
			{RelPath: "NewNoSub (2025)/NewNoSub.2025.2160p.mkv", Name: "NewNoSub.2025.2160p.mkv", FullID: "/115/Movie/NewNoSub.mkv", Size: int64(len(videoPayload))},
			{RelPath: "NewWithComp (2025)/NewWithComp.2025.mkv", Name: "NewWithComp.2025.mkv", FullID: "/115/Movie/NewWithComp.mkv", Size: int64(len(videoPayload))},
			{RelPath: "NewWithComp (2025)/NewWithComp.2025.chs.srt", Name: "NewWithComp.2025.chs.srt", FullID: "/115/Movie/NewWithComp.srt", Size: int64(len(companionText))},
		},
	}

	task := config.TaskConfig{
		ID:          "movie",
		SourceType:  config.SourceOpenList,
		SourceDir:   "/115/Movie",
		TargetDir:   targetDir,
		Mode:        config.ModeAlistURL,
		Concurrency: 4,
		Download: config.DownloadConfig{
			Enable:      true,
			Subtitle:    true,
			Concurrency: 2,
		},
		AutoSubtitle: config.AutoSubtitleConfig{
			Enable:    true,
			Backfill:  true,
			Prefer:    "bilingual",
			RetryDays: 7,
		},
	}

	apiHC := &http.Client{
		Transport: &rewriteTransport{targetURL: srv.URL, base: http.DefaultTransport},
	}
	missStore := &memMissStore{}
	subRT := &SubtitleRuntime{
		MediaClient:  srv.Client(),
		APIClient:    apiHC,
		GlobalCfg:    config.SubtitleGlobalConfig{WaitMs: 200},
		AlistBaseURL: srv.URL,
		MissStore:    missStore,
	}

	tracker := NewActivityTracker()
	runner := New()
	res, err := runner.RunWithOptions(context.Background(), fakeSrc, task, nil, subRT, tracker, slog.Default())
	if err != nil {
		t.Fatalf("RunWithOptions error: %v", err)
	}

	// 新片 NewNoSub + 旧片 OldHit 共应下载 2 份在线中文字幕；NewWithComp 已有伴生字幕绝不重复下载
	if res.Stats.SubDownloaded != 2 {
		t.Fatalf("expected SubDownloaded=2 (1 new + 1 backfilled old), got %d", res.Stats.SubDownloaded)
	}
	newSubFile := filepath.Join(targetDir, "NewNoSub (2025)", "NewNoSub.2025.2160p.zh-CN.ass")
	oldSubFile := filepath.Join(oldHitDir, "OldHit.2022.1080p.zh-CN.ass")
	if _, err := os.Stat(newSubFile); err != nil {
		t.Fatalf("expected new movie subtitle at %s: %v", newSubFile, err)
	}
	if _, err := os.Stat(oldSubFile); err != nil {
		t.Fatalf("expected backfilled old movie subtitle at %s: %v", oldSubFile, err)
	}

	// 再次执行独立 BackfillSubtitles：已有字幕的跳过，NoSubObscure 命中冷却缓存跳过 -> 0 次 Range 请求！
	prevRanges := rangeHits.Load()
	stats2 := &Stats{}
	if err := runner.BackfillSubtitles(context.Background(), task, subRT, BackfillOptions{ForceRetry: false}, stats2, tracker, slog.Default()); err != nil {
		t.Fatalf("second BackfillSubtitles error: %v", err)
	}
	if rangeHits.Load() != prevRanges {
		t.Fatalf("expected 0 new 115 Range hits due to local subtitle + negative cooldown cache, got %d -> %d", prevRanges, rangeHits.Load())
	}
}
