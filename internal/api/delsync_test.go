package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"strm-gen/internal/app"
	"strm-gen/internal/config"
)

func TestEmbyWebhookEndpointAuthAndFormats(t *testing.T) {
	tmp := t.TempDir()
	movieDir := filepath.Join(tmp, "Movie")
	subDir := filepath.Join(movieDir, "Demo.2026")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	strmPath := filepath.Join(subDir, "Demo.2026.strm")
	if err := os.WriteFile(strmPath, []byte("http://10.0.0.1:5244/d/115/Movie/Demo.2026/Demo.2026.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	en := true
	disabled := false
	cfgPath := filepath.Join(tmp, "config.yaml")
	cfg := &config.Config{
		Server: config.ServerConfig{
			Listen: ":0",
			Auth:   config.AuthConfig{Enabled: &disabled},
		},
		Alist: config.AlistConfig{
			BaseURL: "http://127.0.0.1:5244",
			Token:   "alist-tok",
		},
		DeleteSync: config.DeleteSyncConfig{
			Enable:          true,
			Mode:            "confirm",
			WebhookToken:    "secret-wh-token",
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
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	a, err := app.New(cfgPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.DeleteSync().RefreshIndex()

	srv := New(a)

	// 1. Missing / invalid token returns 401
	reqBad := httptest.NewRequest(http.MethodPost, "/api/emby/webhook?token=wrong", bytes.NewBufferString(`{"Event":"system.webhooktest"}`))
	wBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusUnauthorized {
		t.Fatalf("bad token status = %d, want 401", wBad.Code)
	}

	// 2. JSON test event succeeds
	reqTest := httptest.NewRequest(http.MethodPost, "/api/emby/webhook", bytes.NewBufferString(`{"Event":"system.webhooktest","Source":"OmniStrm.Webhook"}`))
	reqTest.Header.Set("X-Webhook-Token", "secret-wh-token")
	reqTest.Header.Set("Content-Type", "application/json")
	wTest := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wTest, reqTest)
	if wTest.Code != http.StatusOK {
		t.Fatalf("test webhook status = %d, body=%s", wTest.Code, wTest.Body.String())
	}

	// 3. Emby official multipart/form-data ("data" field) library.deleted queues pending item
	_ = os.Remove(strmPath)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("data", `{"Event":"library.deleted","Item":{"Name":"Demo 2026","Path":"/media/Movie/Demo.2026/Demo.2026.strm","Type":"Movie"}}`)
	_ = mw.Close()

	reqDel := httptest.NewRequest(http.MethodPost, "/api/emby/webhook?token=secret-wh-token", &mpBuf)
	reqDel.Header.Set("Content-Type", mw.FormDataContentType())
	wDel := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusOK {
		t.Fatalf("multipart delete status = %d, body=%s", wDel.Code, wDel.Body.String())
	}
	var res app.WebhookHandleResult
	if err := json.Unmarshal(wDel.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "queued" || res.Queued != 1 {
		t.Fatalf("multipart delete result = %+v, want queued=1", res)
	}
}
