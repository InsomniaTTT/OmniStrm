package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"strm-gen/internal/config"
	"strm-gen/internal/wishlist"
)

func TestSendMultiChannel(t *testing.T) {
	var barkGot, wecomGot, ppGot map[string]any

	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&barkGot)
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer barkSrv.Close()

	wecomSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&wecomGot)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer wecomSrv.Close()

	ppSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&ppGot)
		_, _ = w.Write([]byte(`{"code":200,"msg":"请求成功"}`))
	}))
	defer ppSrv.Close()

	oldPP := pushPlusEndpoint
	pushPlusEndpoint = ppSrv.URL
	defer func() { pushPlusEndpoint = oldPP }()

	cfg := config.NotifyConfig{
		PublicURL:     "https://omnistrm.example.com",
		BarkURL:       barkSrv.URL + "/mykey",
		WeComWebhook:  wecomSrv.URL + "/hook",
		PushPlusToken: "tok123",
		PushPlusTopic: "grp01",
	}

	res := Send(context.Background(), barkSrv.Client(), cfg, Message{
		Title:    "测试标题",
		Body:     "测试正文",
		Markdown: "**测试正文**",
	})
	if len(res) != 3 || !AnyOK(res) || FormatErrors(res) != "" {
		t.Fatalf("expected all 3 channels ok, got %+v", res)
	}
	if barkGot["url"] != nil || barkGot["title"] != "测试标题" {
		t.Fatalf("unexpected bark payload (url should be omitted so iOS opens Bark viewer first): %+v", barkGot)
	}
	if bodyStr, _ := barkGot["body"].(string); !strings.Contains(bodyStr, cfg.PublicURL) {
		t.Fatalf("expected bark body to retain console link, got: %q", bodyStr)
	}
	if wecomGot["msgtype"] != "markdown" {
		t.Fatalf("unexpected wecom payload: %+v", wecomGot)
	}
	if ppGot["topic"] != "grp01" || ppGot["token"] != "tok123" {
		t.Fatalf("unexpected pushplus payload: %+v", ppGot)
	}
}

func TestMultiBarkServerChanScopeRouting(t *testing.T) {
	barkHits := 0
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		barkHits++
		_, _ = w.Write([]byte(`{"code":200,"message":"ok"}`))
	}))
	defer barkSrv.Close()

	var scPaths []string
	var scDesps []string
	scSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scPaths = append(scPaths, r.URL.Path)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		scDesps = append(scDesps, body["desp"])
		_, _ = w.Write([]byte(`{"code":0,"message":"success"}`))
	}))
	defer scSrv.Close()

	oldSC := serverChanBaseURL
	serverChanBaseURL = scSrv.URL
	defer func() { serverChanBaseURL = oldSC }()

	cfg := config.NotifyConfig{
		PublicURL:      "https://omnistrm.example.com",
		BarkURL:        barkSrv.URL + "/k1\n" + barkSrv.URL + "/k2",
		ServerChanKeys: "SCT111AAA, SCT222BBB",
	}

	// 1. ScopeAdmin 仅推 Bark（2 个），绝不发 Server酱
	adminRes := Send(context.Background(), barkSrv.Client(), cfg, Message{Title: "新片提醒", Body: "ok", Scope: ScopeAdmin})
	if len(adminRes) != 2 || barkHits != 2 || len(scPaths) != 0 {
		t.Fatalf("ScopeAdmin routing wrong: res=%+v barkHits=%d scPaths=%v", adminRes, barkHits, scPaths)
	}

	// 2. ScopeAudience 仅推 Server酱（2 个），绝不重复发 Bark，且绝不泄露后台 PublicURL
	audRes := Send(context.Background(), scSrv.Client(), cfg, Message{Title: "🎬 新片入库：《测试电影》", Body: "已入库 Emby", Markdown: "**片名**：测试电影", Scope: ScopeAudience})
	if len(audRes) != 2 || barkHits != 2 || len(scPaths) != 2 {
		t.Fatalf("ScopeAudience routing wrong: res=%+v barkHits=%d scPaths=%v", audRes, barkHits, scPaths)
	}
	for _, d := range scDesps {
		if strings.Contains(d, "omnistrm.example.com") {
			t.Fatalf("ServerChan desp leaked admin PublicURL: %q", d)
		}
	}

	// 3. 验证复制 Bark 示例链接（含 /title/body?group=...）自动清洗为 /<Key>
	got, err := normalizeBarkEndpoint("https://api.day.app/MySampleKey123/title/body?group=example&ttl=600")
	if err != nil || got != "https://api.day.app/MySampleKey123" {
		t.Fatalf("unexpected normalized bark url: got=%q err=%v", got, err)
	}
}

type mockDailyHooks struct {
	cfg   config.Config
	items []wishlist.Recent4KItem
}

func (m *mockDailyHooks) GetConfig() config.Config { return m.cfg }
func (m *mockDailyHooks) Recent4K(ctx context.Context, days int, forceRefresh bool) *wishlist.Recent4KResponse {
	return &wishlist.Recent4KResponse{Days: days, Items: m.items}
}

func TestDaily4KFilterAndDedup(t *testing.T) {
	var sentCount int
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentCount++
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer barkSrv.Close()

	now := time.Now()
	curYear := now.Format("2006")
	hooks := &mockDailyHooks{
		cfg: config.Config{
			Notify: config.NotifyConfig{
				PublicURL: "https://omnistrm.example.com",
				BarkURL:   barkSrv.URL + "/devkey",
				Daily4K: config.Daily4KConfig{
					Time:      "09:00",
					Days:      30,
					YearScope: "thisyear",
					MinRating: 6.0,
				},
			},
		},
		items: []wishlist.Recent4KItem{
			{ID: "1", Kind: "115", SourceGroup: "pan115", MovieTitle: "好片A", Year: curYear, DoubanID: "1001", DoubanRating: 7.5},
			{ID: "2", Kind: "magnet", SourceGroup: "tpb", MovieTitle: "好片A", Year: curYear, DoubanID: "1001", DoubanRating: 7.5}, // 同片去重
			{ID: "3", Kind: "magnet", SourceGroup: "tpb", MovieTitle: "低分片", Year: curYear, DoubanID: "1002", DoubanRating: 5.2},  // 低于 6.0
			{ID: "4", Kind: "115", SourceGroup: "pan115", MovieTitle: "已有片", Year: curYear, DoubanID: "1003", DoubanRating: 8.1, ExistingLocal: []string{"Movie/已有片"}},
			{ID: "5", Kind: "115", SourceGroup: "pan115", MovieTitle: "老片", Year: "2020", DoubanID: "1004", DoubanRating: 8.5},
		},
	}

	runner := NewDaily4KRunner(filepath.Join(t.TempDir(), "daily4k.json"), hooks, nil)
	runner.hc = barkSrv.Client()

	// 第一次跑：仅命中 1 部《好片A》并推送
	res1, err := runner.Run(context.Background(), false, false)
	if err != nil {
		t.Fatalf("first run failed: %v", err)
	}
	if res1.MatchedCount != 1 || res1.NewCount != 1 || !res1.Pushed || sentCount != 1 {
		t.Fatalf("unexpected first run: %+v sentCount=%d", res1, sentCount)
	}
	if !strings.Contains(res1.Items[0].MovieTitle, "好片A") || res1.Items[0].Kind != "115" {
		t.Fatalf("expected 115 version of 好片A, got %+v", res1.Items[0])
	}

	// 第二次跑：应自动去重不重复推送
	res2, err := runner.Run(context.Background(), false, false)
	if err != nil {
		t.Fatalf("second run failed: %v", err)
	}
	if res2.NewCount != 0 || res2.Pushed || sentCount != 1 {
		t.Fatalf("expected dedup silent skip, got %+v sentCount=%d", res2, sentCount)
	}
}
