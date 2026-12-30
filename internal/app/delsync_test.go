package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"strm-gen/internal/alist"
	"strm-gen/internal/config"
)

func TestParseRemotePathFromStrm(t *testing.T) {
	cases := []struct {
		name    string
		content string
		root    string
		want    string
		ok      bool
	}{
		{
			name:    "alist_url with percent-encoded brackets",
			content: "http://10.0.0.1:5244/d/115/Movie/Civil.War.2024%5BTGx%5D/Civil.War.2024.mkv\n",
			root:    "/115/Movie",
			want:    "/115/Movie/Civil.War.2024[TGx]/Civil.War.2024.mkv",
			ok:      true,
		},
		{
			name:    "alist_url with sign query",
			content: "https://alist.example.com/d/115/TVSeries/Show/S01E01.mp4?sign=abc123",
			root:    "/115/TVSeries",
			want:    "/115/TVSeries/Show/S01E01.mp4",
			ok:      true,
		},
		{
			name:    "alist_path raw",
			content: "/115/Movie/Foo/Foo.mkv",
			root:    "/115/Movie",
			want:    "/115/Movie/Foo/Foo.mkv",
			ok:      true,
		},
		{
			name:    "reject outside root",
			content: "http://10.0.0.1:5244/d/115/Other/Foo.mkv",
			root:    "/115/Movie",
			ok:      false,
		},
		{
			name:    "reject traversal",
			content: "http://10.0.0.1:5244/d/115/Movie/../Other/Foo.mkv",
			root:    "/115/Movie",
			ok:      false,
		},
		{
			name:    "reject root itself",
			content: "http://10.0.0.1:5244/d/115/Movie",
			root:    "/115/Movie",
			ok:      false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseRemotePathFromStrm(tc.content, tc.root)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ParseRemotePathFromStrm() = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestDeleteSyncWebhookConfirmAutoAndBreaker(t *testing.T) {
	tmp := t.TempDir()
	movieDir := filepath.Join(tmp, "Movie")
	subDir := filepath.Join(movieDir, "Civil.War.2024")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	strmPath := filepath.Join(subDir, "Civil.War.2024.strm")
	if err := os.WriteFile(strmPath, []byte("http://10.0.0.1:5244/d/115/Movie/Civil.War.2024/Civil.War.2024.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Mock Alist server capturing /api/fs/remove and /api/fs/list calls
	var mu sync.Mutex
	var removed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/remove":
			var req struct {
				Dir   string   `json:"dir"`
				Names []string `json:"names"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			for _, n := range req.Names {
				removed = append(removed, req.Dir+"/"+n)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success"})
		case "/api/fs/list":
			// Return only an .nfo so empty movie dir cleanup triggers
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{
					"content": []map[string]any{
						{"name": "movie.nfo", "is_dir": false, "size": 100},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	en := true
	cfg := config.Config{
		DeleteSync: config.DeleteSyncConfig{
			Enable:          true,
			Mode:            "confirm",
			MaxBatch:        1,
			WebhookToken:    "tok-test-123",
			EmbyPathPrefix:  "/media",
			LocalPathPrefix: filepath.ToSlash(tmp),
		},
		Tasks: []config.TaskConfig{
			{
				ID:         "movie",
				Name:       "电影",
				Enabled:    &en,
				SourceType: config.SourceOpenList,
				SourceDir:  "/115/Movie",
				TargetDir:  movieDir,
			},
		},
	}
	client := alist.New(srv.URL, "alist-tok", 0, "ua")
	mgr := NewDeleteSyncManager(filepath.Join(tmp, "delete_sync_state.json"), func() config.Config { return cfg }, func() *alist.Client { return client }, nil)

	if n := mgr.RefreshIndex(); n != 1 {
		t.Fatalf("RefreshIndex() = %d, want 1", n)
	}
	if !mgr.VerifyToken("tok-test-123") || mgr.VerifyToken("wrong") {
		t.Fatal("VerifyToken check failed")
	}

	// Emby deletes the .strm locally before firing webhook
	_ = os.Remove(strmPath)

	// 1. Confirm mode: webhook queues without calling Alist remove yet
	res := mgr.HandleWebhook(context.Background(), EmbyWebhookPayload{
		Event:  "library.deleted",
		Source: "OmniStrm.Webhook",
		Item: &EmbyWebhookObj{
			Name: "Civil War",
			Path: "/media/Movie/Civil.War.2024/Civil.War.2024.strm",
			Type: "Movie",
		},
	})
	if res.Status != "queued" || res.Queued != 1 {
		t.Fatalf("confirm mode result = %+v, want queued=1", res)
	}
	if len(removed) != 0 {
		t.Fatalf("confirm mode must not delete from 115 yet, got %v", removed)
	}

	// 2. Manual confirm executes Alist remove + empty movie subfolder cleanup
	st := mgr.State()
	if len(st.Pending) != 1 {
		t.Fatalf("pending len = %d, want 1", len(st.Pending))
	}
	rec, err := mgr.ConfirmPending(context.Background(), st.Pending[0].ID)
	if err != nil {
		t.Fatalf("ConfirmPending failed: %v", err)
	}
	if rec.Status != "deleted" || rec.RemovedDir != "/115/Movie/Civil.War.2024" {
		t.Fatalf("unexpected confirm record: %+v", rec)
	}
	if len(removed) != 2 || removed[0] != "/115/Movie/Civil.War.2024/Civil.War.2024.mkv" || removed[1] != "/115/Movie/Civil.War.2024" {
		t.Fatalf("unexpected Alist remove calls: %v", removed)
	}

	// 3. Auto mode circuit breaker trips when batch > MaxBatch (1)
	for _, f := range []string{"A.strm", "B.strm"} {
		p := filepath.Join(movieDir, "Batch", f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("http://10.0.0.1:5244/d/115/Movie/Batch/"+f+".mkv\n"), 0o644)
	}
	mgr.RefreshIndex()
	cfg.DeleteSync.Mode = "auto"
	res2 := mgr.HandleWebhook(context.Background(), EmbyWebhookPayload{
		Event: "library.deleted",
		Item: &EmbyWebhookObj{
			Name: "Batch",
			Path: "/media/Movie/Batch",
			Type: "Folder",
		},
	})
	if res2.Status != "circuit_breaker" || res2.Queued != 2 {
		t.Fatalf("circuit breaker result = %+v, want circuit_breaker with queued=2", res2)
	}

	// 4. MaxBatch == 0 disables circuit breaker (whole TV series deletion) and uses 1-shot folder delete!
	// Even if the HTTP request context is canceled immediately after HandleWebhook returns, async deletion succeeds.
	cfg.DeleteSync.MaxBatch = 0
	mu.Lock()
	removed = nil
	mu.Unlock()
	for _, ep := range []string{"S01E01.strm", "S01E02.strm", "S01E03.strm"} {
		p := filepath.Join(movieDir, "ShowX", "Season 01", ep)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("http://10.0.0.1:5244/d/115/Movie/ShowX/Season%2001/"+ep+".mkv\n"), 0o644)
	}
	mgr.RefreshIndex()
	reqCtx, cancelReq := context.WithCancel(context.Background())
	res3 := mgr.HandleWebhook(reqCtx, EmbyWebhookPayload{
		Event: "library.deleted",
		Item: &EmbyWebhookObj{
			Name: "ShowX",
			Path: "/media/Movie/ShowX",
			Type: "Series",
		},
	})
	cancelReq() // Simulate Emby HttpClient closing connection immediately
	if res3.Status != "deleted" || res3.Deleted != 3 {
		t.Fatalf("max_batch=0 TV series delete result = %+v, want deleted=3", res3)
	}
	// Wait briefly for async 1-shot folder delete to complete
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(removed)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	gotRemoved := append([]string(nil), removed...)
	mu.Unlock()
	if len(gotRemoved) != 1 || gotRemoved[0] != "/115/Movie/ShowX" {
		t.Fatalf("expected 1-shot folder delete of /115/Movie/ShowX, got %v", gotRemoved)
	}
}
