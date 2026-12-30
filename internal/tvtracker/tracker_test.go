package tvtracker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"strm-gen/internal/config"
	"strm-gen/internal/wishlist"
)

func TestParseSeasonEpisodeAndFolderMeta(t *testing.T) {
	cases := []struct {
		name   string
		defS   int
		wantS  int
		wantE  int
		wantOK bool
	}{
		{"Fallout.S02E06.2160p.AMZN.WEB-DL.DDP5.1.HDR.H.265.mkv", 0, 2, 6, true},
		{"Severance.2x09.2160p.ATVP.WEB-DL.strm", 0, 2, 9, true},
		{"agatha.all.along.s01e05.dv.2160p.web.h265-successfulcrab.strm", 0, 1, 5, true},
		{"EP07.2160p.strm", 1, 1, 7, true},
		{"Fallout.S02.Complete.2160p.WEB-DL", 0, 0, 0, false},
	}
	for _, tc := range cases {
		s, e, ok := ParseSeasonEpisode(tc.name, tc.defS)
		if ok != tc.wantOK || s != tc.wantS || e != tc.wantE {
			t.Errorf("ParseSeasonEpisode(%q) = (%d,%d,%v), want (%d,%d,%v)", tc.name, s, e, ok, tc.wantS, tc.wantE, tc.wantOK)
		}
	}

	title, season := parseFolderShowMeta("Fallout.S01.2024.2160p.AMZN.WEB-DL.H.265", nil)
	if title != "Fallout" || season != 1 {
		t.Fatalf("unexpected folder meta: title=%q season=%d", title, season)
	}
}

type mockTVHooks struct {
	cfg        config.Config
	submitted  []wishlist.SubmitRequest
}

func (m *mockTVHooks) GetConfig() config.Config { return m.cfg }
func (m *mockTVHooks) SubmitWish(ctx context.Context, req wishlist.SubmitRequest) (*wishlist.WishItem, error) {
	m.submitted = append(m.submitted, req)
	return &wishlist.WishItem{ID: "wish_test_1", Title: req.Title}, nil
}

func TestTVTrackerCheckNotifyAndAutoModes(t *testing.T) {
	tmp := t.TempDir()
	strmRoot := filepath.Join(tmp, "TV_Series")
	showDir := filepath.Join(strmRoot, "Fallout.S02")
	_ = os.MkdirAll(showDir, 0o755)
	// 本地已有 S02E01, S02E02
	_ = os.WriteFile(filepath.Join(showDir, "Fallout.S02E01.2160p.strm"), []byte("http://x"), 0o644)
	_ = os.WriteFile(filepath.Join(showDir, "Fallout.S02E02.2160p.strm"), []byte("http://x"), 0o644)

	tpbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id":        "101",
				"name":      "Fallout.S02E02.2160p.AMZN.WEB-DL.HDR.H265",
				"info_hash": "1111111111111111111111111111111111111111",
				"seeders":   "200",
				"size":      "4500000000",
				"status":    "vip",
			},
			{
				"id":        "102",
				"name":      "Fallout.S02E03.1080p.AMZN.WEB-DL.H264",
				"info_hash": "2222222222222222222222222222222222222222",
				"seeders":   "150",
				"size":      "2100000000",
				"status":    "member",
			},
			{
				"id":        "103",
				"name":      "Fallout.S02E03.2160p.AMZN.WEB-DL.DV.HDR.H265",
				"info_hash": "3333333333333333333333333333333333333333",
				"seeders":   "90",
				"size":      "4900000000",
				"status":    "vip",
			},
		})
	}))
	defer tpbSrv.Close()

	eztvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"torrents":[]}`))
	}))
	defer eztvSrv.Close()

	barkSent := 0
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		barkSent++
		_, _ = w.Write([]byte(`{"code":200,"message":"ok"}`))
	}))
	defer barkSrv.Close()

	hooks := &mockTVHooks{
		cfg: config.Config{
			Notify: config.NotifyConfig{
				BarkURL:   barkSrv.URL + "/key",
				PublicURL: "https://omnistrm.example.com",
			},
			TVTracker: config.TVTrackerConfig{
				DefaultMode:   "notify",
				TargetRoot115: "/115/TVSeries",
				LocalStrmRoot: strmRoot,
				PreferQuality: "2160p",
				MinSeeders:    3,
			},
		},
	}

	mgr := NewManager(filepath.Join(tmp, "tv_tracker.json"), hooks, nil)
	mgr.hc = tpbSrv.Client()
	mgr.notifyHC = barkSrv.Client()
	mgr.tpbBaseURL = tpbSrv.URL
	mgr.eztvBaseURL = eztvSrv.URL

	// 1. 扫描本地库应发现 Fallout.S02（2 集）
	lib := mgr.ScanLibrary()
	if len(lib) != 1 || lib[0].LocalCount != 2 || lib[0].LastEpisode != "S02E02" {
		t.Fatalf("unexpected library scan: %+v", lib)
	}

	// 2. 添加追更（默认 notify 模式）
	sh, err := mgr.AddShow(context.Background(), AddShowRequest{
		Title:        "辐射",
		EnglishTitle: "Fallout",
		IMDBID:       "tt12637874",
		FolderName:   "Fallout.S02",
		Season:       2,
	})
	if err != nil {
		t.Fatalf("AddShow failed: %v", err)
	}

	// 3. 巡检：跳过已有的 S02E02，仅发现 S02E03，优先选中 2160p DV HDR 版本，发送提醒但不自动提交
	sum, err := mgr.CheckAll(context.Background(), sh.ID)
	if err != nil {
		t.Fatalf("CheckAll failed: %v", err)
	}
	if sum.NewPending != 1 || sum.AutoSubmitted != 0 || sum.NotifiedCount != 1 || barkSent != 1 {
		t.Fatalf("unexpected notify check summary: %+v barkSent=%d", sum, barkSent)
	}
	if len(hooks.submitted) != 0 {
		t.Fatalf("expected 0 auto submits in notify mode, got %d", len(hooks.submitted))
	}
	st := mgr.State()
	if len(st.Shows[0].Pending) != 1 || st.Shows[0].Pending[0].EpCode != "S02E03" || st.Shows[0].Pending[0].Best.Quality != "2160p" {
		t.Fatalf("expected S02E03 2160p best candidate, got %+v", st.Shows[0].Pending)
	}

	// 4. 切换为自动模式并再次巡检，应自动提交 S02E03 到 /115/TVSeries/Fallout.S02
	autoMode := "auto"
	mgr.UpdateShow(sh.ID, UpdateShowRequest{Mode: &autoMode})
	sum2, err := mgr.CheckAll(context.Background(), sh.ID)
	if err != nil {
		t.Fatalf("auto CheckAll failed: %v", err)
	}
	if sum2.AutoSubmitted != 1 || len(hooks.submitted) != 1 || hooks.submitted[0].TargetPath != "/115/TVSeries/Fallout.S02" {
		t.Fatalf("unexpected auto submit result: sum=%+v submitted=%+v", sum2, hooks.submitted)
	}
}
