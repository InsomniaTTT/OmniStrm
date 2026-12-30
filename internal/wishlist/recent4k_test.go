package wishlist

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"strm-gen/internal/config"
)

func TestExtractMovieTitleAndYear(t *testing.T) {
	cases := []struct {
		in       string
		wantName string
		wantYear string
	}{
		{
			in:       "🎭 勇敢传说 (2012) 4K · BluRay · ISO 原盘 · DIY · H.265 · 杜比全景声",
			wantName: "勇敢传说",
			wantYear: "2012",
		},
		{
			in:       "以他人之名 En nombre de otro (2026)",
			wantName: "以他人之名",
			wantYear: "2026",
		},
		{
			in:       "You.Can.See.Everything.2026.2160p.AMZN.WEB-DL.DV.HDR10+.DDP5.1.Atmos.H265.MP4-BTM",
			wantName: "You Can See Everything",
			wantYear: "2026",
		},
		{
			in:       "Batman Knightfall, Part 2 - Knightquest (2026) [2160p] [BluRay] [x265]",
			wantName: "Batman Knightfall, Part 2 - Knightquest",
			wantYear: "2026",
		},
		{
			in:       "沙丘2.Dune.Part.Two.2024.2160p.WEB-DL.国语中字[16.8G]",
			wantName: "沙丘2",
			wantYear: "2024",
		},
	}
	for _, tc := range cases {
		gotName, gotYear := extractMovieTitleAndYear(tc.in)
		if gotName != tc.wantName || gotYear != tc.wantYear {
			t.Errorf("extractMovieTitleAndYear(%q) = (%q, %q), want (%q, %q)", tc.in, gotName, gotYear, tc.wantName, tc.wantYear)
		}
	}
}

func TestSanitizeMagnetURL(t *testing.T) {
	good := "magnet:?xt=urn:btih:0323F80B2BAAD56BFF928E3D4F5EF4EF9CECF912&dn=test"
	u, h, ok := sanitizeMagnetURL(good, "test")
	if !ok || h != "0323f80b2baad56bff928e3d4f5ef4ef9cecf912" || u != good {
		t.Fatalf("unexpected valid magnet result: ok=%v h=%q u=%q", ok, h, u)
	}

	// TG 解析粘了 1080P 尾巴应跳过
	if _, _, ok := sanitizeMagnetURL("magnet:?xt=urn:btih:99cea6ab8b8e34f6e080963464d09dc5a51c796e1080P", "x"); ok {
		t.Fatalf("expected 1080P-suffixed magnet to be skipped")
	}

	// TG 解析粘了 Channel 尾巴应清洗回合法 40 位磁力
	u2, h2, ok2 := sanitizeMagnetURL("magnet:?xt=urn:btih:ca95306914fe854e812d0065da84b3e526eb2575Channel", "movie")
	if !ok2 || h2 != "ca95306914fe854e812d0065da84b3e526eb2575" || !strings.Contains(u2, "btih:ca95306914fe854e812d0065da84b3e526eb2575") {
		t.Fatalf("expected cleaned magnet, got ok=%v h=%q u=%q", ok2, h2, u2)
	}

	// 截断的短 hash 必须拒绝
	if _, _, ok := sanitizeMagnetURL("magnet:?xt=urn:btih:276a55bee95", "short"); ok {
		t.Fatalf("expected truncated hash to fail")
	}
}

func TestFetchRecent4KMoviesEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)

	// 1. Mock PanSou（含 115 4K 电影、过期旧片、剧集、中文磁力、Nyaa 动漫噪声）
	psSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"merged_by_type": map[string][]map[string]any{
					"115": {
						{
							"url":      "https://115cdn.com/s/swhr5sq3hkk?password=sf4k",
							"password": "sf4k",
							"note":     "🎭 勇敢传说 (2012) 4K · BluRay · ISO 原盘 · 国语 · 中文字幕 [42.5G]",
							"datetime": now.Add(-12 * time.Hour).Format(time.RFC3339),
							"source":   "tg:QukanMovie",
						},
						{
							"url":      "https://115cdn.com/s/swliisz364i?password=y1b1",
							"password": "y1b1",
							"note":     "📺 小丑回魂：欢迎来到德里镇 (2025) S01E01-E08（共8集） · 4K · 杜比视界",
							"datetime": now.Add(-6 * time.Hour).Format(time.RFC3339),
							"source":   "tg:QukanMovie",
						},
						{
							"url":      "https://115cdn.com/s/swold000001?password=abcd",
							"password": "abcd",
							"note":     "老电影 (2020) 4K REMUX",
							"datetime": now.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
							"source":   "tg:Channel_Shares_115",
						},
					},
					"magnet": {
						{
							"url":      "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
							"note":     "以他人之名 En nombre de otro (2026) 2160P WEB-DL 中字 [14.2G]",
							"datetime": now.Add(-5 * 24 * time.Hour).Format(time.RFC3339),
							"source":   "tg:dianying4k",
						},
						{
							"url":      "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
							"note":     "[DONGHUA] Swallowed Star - 256 [4K]",
							"datetime": now.Add(-2 * time.Hour).Format(time.RFC3339),
							"source":   "plugin:nyaa",
						},
					},
				},
			},
		})
	}))
	defer psSrv.Close()

	// 2. Mock TPB（数字与字符串双格式 + 含超期项）
	tpbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/precompiled/data_top100_48h_211.json":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":        85487874,
					"name":      "Dune.Part.Three.2026.2160p.NF.WEB-DL.DV.HDR.DDP5.1.Atmos.H265",
					"info_hash": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
					"seeders":   320,
					"size":      18500000000,
					"status":    "vip",
					"added":     now.Add(-24 * time.Hour).Unix(),
					"imdb":      "tt36787273",
				},
			})
		case "/precompiled/data_top100_211.json":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":        85000001,
					"name":      "Old.Movie.2025.2160p.BluRay",
					"info_hash": "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
					"seeders":   999,
					"size":      20000000000,
					"status":    "vip",
					"added":     now.Add(-40 * 24 * time.Hour).Unix(),
				},
			})
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer tpbSrv.Close()

	// 3. Mock Douban（chart + suggest + rexxar）
	dbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/j/search_subjects":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subjects": []map[string]any{
					{
						"id":    "37854570",
						"title": "以他人之名",
						"rate":  "8.4",
						"url":   "https://movie.douban.com/subject/37854570/",
						"cover": "https://img9.doubanio.com/p1.jpg",
					},
				},
			})
		case "/j/subject_suggest":
			q := r.URL.Query().Get("q")
			switch {
			case strings.Contains(q, "勇敢传说"):
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": "3036473", "title": "勇敢传说", "sub_title": "Brave", "year": "2012", "type": "movie", "img": "https://img.doubanio.com/brave.jpg"},
				})
			case strings.Contains(q, "Dune Part Three"):
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": "36787273", "title": "沙丘3", "sub_title": "Dune: Part Three", "year": "2026", "type": "movie", "img": "https://img.doubanio.com/dune3.jpg"},
				})
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		case "/rexxar/api/v2/movie/3036473":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":          "勇敢传说",
				"original_title": "Brave",
				"year":           "2012",
				"genres":         []string{"动画", "冒险"},
				"rating":         map[string]any{"value": 7.7, "count": 210000},
			})
		case "/rexxar/api/v2/movie/36787273":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":          "沙丘3",
				"original_title": "Dune: Part Three",
				"year":           "2026",
				"genres":         []string{"科幻", "剧情"},
				"rating":         map[string]any{"value": 8.6, "count": 55000},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dbSrv.Close()

	// 本地库已有《勇敢传说》
	tmpDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmpDir, "勇敢传说 (2012)"), 0o755)
	en := true
	cache := newDoubanRatingCache(filepath.Join(tmpDir, "douban_cache.json"))

	res := FetchRecent4KMovies(context.Background(), psSrv.Client(), Recent4KOptions{
		Days:                14,
		PanSouURL:           psSrv.URL,
		Tasks:               []config.TaskConfig{{ID: "movie", Name: "电影", Enabled: &en, TargetDir: tmpDir}},
		Now:                 now,
		Cache:               cache,
		TPBBaseURL:          tpbSrv.URL,
		DoubanBaseURL:       dbSrv.URL,
		DoubanMobileBaseURL: dbSrv.URL,
		DoubanWebBaseURL:    dbSrv.URL,
	})

	if res.SourceCounts["pan115"] != 1 || res.SourceCounts["cn_magnet"] != 1 || res.SourceCounts["tpb"] != 1 {
		t.Fatalf("unexpected source counts: %+v (items=%+v)", res.SourceCounts, res.Items)
	}

	byGroup := map[string]Recent4KItem{}
	for _, it := range res.Items {
		byGroup[it.SourceGroup] = it
	}
	if got := byGroup["pan115"]; got.DoubanRating != 7.7 || len(got.ExistingLocal) != 1 {
		t.Fatalf("expected pan115 Brave rating 7.7 + local match, got %+v", got)
	}
	if got := byGroup["cn_magnet"]; got.DoubanRating != 8.4 || got.DoubanID != "37854570" {
		t.Fatalf("expected cn_magnet chart-seeded rating 8.4, got %+v", got)
	}
	if got := byGroup["tpb"]; got.DoubanRating != 8.6 || got.MovieTitle != "沙丘3" {
		t.Fatalf("expected tpb Dune 3 matched to 沙丘3 8.6, got %+v", got)
	}
}

func TestSearchDoubanWebMovieHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`
<div class="result-list">
  <div class="result">
    <div class="pic"><a href="#" onclick="moreurl(this,{sid: 1309201})"><img src="https://img9.doubanio.com/view/photo/s_ratio_poster/public/p1971268235.jpg"></a></div>
    <div class="content">
      <div class="title">
        <h3><span>[电影]</span>&nbsp;<a href="#" onclick="moreurl(this,{sid: 1309201})">马达加斯加 </a></h3>
        <div class="rating-info">
          <span class="rating_nums">8.0</span>
          <span>(222676人评价)</span>
          <span class="subject-cast">原名:Madagascar / 埃里克·达尼尔 / 本·斯蒂勒 / 2005</span>
        </div>
      </div>
    </div>
  </div>
</div>`))
	}))
	defer srv.Close()

	info, ok := searchDoubanWebMovie(context.Background(), srv.Client(), srv.URL, "马达加斯加", "2005", time.Now())
	if !ok || info.ID != "1309201" || info.Rating != 8.0 || info.Votes != 222676 || info.OriginalTitle != "Madagascar" || info.Year != "2005" {
		t.Fatalf("unexpected web movie parse: ok=%v info=%+v", ok, info)
	}
}
