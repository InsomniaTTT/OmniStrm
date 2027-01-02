package wishlist

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"strm-gen/internal/config"
)

func TestSearchPanSouAndRankingDedup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    0,
			"message": "success",
			"data": map[string]any{
				"total": 4,
				"merged_by_type": map[string]any{
					"115": []map[string]any{
						{
							"url":      "https://115.com/s/swzjt593ztd?password=u796",
							"password": "u796",
							"note":     "沙丘2（2024）4K REMUX 国语双语特效字幕 [28.5G]",
							"datetime": "2024-07-24T14:15:00Z",
							"source":   "tg:Lsp115",
						},
					},
					"magnet": []map[string]any{
						{
							"url":      "magnet:?xt=urn:btih:FFB52F163C7BE7D6595E5BB7688DAC997144E455",
							"note":     "沙丘2.2024.HDCAM.抢先版[1.2G]",
							"datetime": "2024-03-02T00:00:00Z",
							"source":   "plugin:clxiong",
						},
						{
							"url":      "magnet:?xt=urn:btih:0323F80B2BAAD56BFF928E3D4F5EF4EF9CECF912",
							"note":     "沙丘2.Dune.Part.Two.2024.2160p.WEB-DL.国语中字[16.8G]",
							"datetime": "2024-04-10T00:00:00Z",
							"source":   "plugin:clxiong",
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	items, err := searchPanSou(context.Background(), srv.Client(), srv.URL, "沙丘2")
	if err != nil {
		t.Fatalf("searchPanSou error: %v", err)
	}
	ranked := rankAndDedupResults(items, &MediaMeta{Query: "沙丘2", Year: "2024"})
	if len(ranked) != 2 {
		t.Fatalf("expected CAM filtered leaving 2 items, got %d: %+v", len(ranked), ranked)
	}
	if ranked[0].Kind != "115" || ranked[0].Quality != "4K" {
		t.Fatalf("expected 115 4K instant share to rank #1, got %+v", ranked[0])
	}
	if ranked[1].Source != "磁力熊" || ranked[1].SizeBytes < 15<<30 {
		t.Fatalf("expected clxiong 16.8G magnet as #2, got %+v", ranked[1])
	}
}

func TestFindLocalMatches(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, "Dune.Part.Two.2024.2160p.WEB-DL"), 0o755)
	en := true
	tasks := []config.TaskConfig{
		{ID: "movie", Name: "电影", Enabled: &en, TargetDir: tmp},
	}
	hits := FindLocalMatches(tasks, &MediaMeta{
		Query:         "沙丘2",
		Title:         "沙丘2",
		OriginalTitle: "Dune: Part Two",
	})
	if len(hits) != 1 {
		t.Fatalf("expected 1 local match, got %v", hits)
	}
}

func TestSplitQueryAndYearAndBuildPanSouQueries(t *testing.T) {
	cases := []struct {
		in       string
		wantBase string
		wantYear string
	}{
		{"harrypotter2026", "harrypotter", "2026"},
		{"后会有期2026", "后会有期", "2026"},
		{"Harry Potter (2026)", "Harry Potter", "2026"},
		{"2012", "2012", ""},
		{"1917", "1917", ""},
	}
	for _, tc := range cases {
		gotBase, gotYear := SplitQueryAndYear(tc.in)
		if gotBase != tc.wantBase || gotYear != tc.wantYear {
			t.Fatalf("SplitQueryAndYear(%q) = (%q, %q), want (%q, %q)", tc.in, gotBase, gotYear, tc.wantBase, tc.wantYear)
		}
	}

	qs := buildPanSouQueries("harrypotter2026", "harrypotter", &MediaMeta{
		Title:         "哈利·波特与魔法石",
		OriginalTitle: "Harry Potter",
		Year:          "2026",
	})
	if len(qs) < 2 || qs[0] != "哈利·波特与魔法石" {
		t.Fatalf("unexpected PanSou queries for harrypotter2026: %v", qs)
	}
	foundEng := false
	for _, s := range qs {
		if s == "Harry Potter" {
			foundEng = true
		}
	}
	if !foundEng {
		t.Fatalf("expected spaced English title 'Harry Potter' in %v", qs)
	}

	qs2 := buildPanSouQueries("后会有期2026", "后会有期", &MediaMeta{
		Title: "后会友期",
		Year:  "2026",
	})
	if len(qs2) < 2 || qs2[0] != "后会友期" || qs2[1] != "后会有期" {
		t.Fatalf("unexpected PanSou queries for 后会有期2026: %v", qs2)
	}
}

func TestSearchSkeletonBucketing_HarryPotter2026(t *testing.T) {
	// 1. 验证前置年份栏目标题不会切出纯 "2026"
	mt, yr := extractMovieTitleAndYear("2026 4K｜后会友期 更新至第12期")
	if mt != "后会友期" || yr != "2026" {
		t.Fatalf("extractMovieTitleAndYear leading year failed: got (%q, %q)", mt, yr)
	}

	// 2. 验证系列合集识别
	for _, colTitle := range []string{
		"名称: 哈利波特合集",
		"哈利波特系列八部全集1080P中英字幕.95.72GB【电影系列合集】",
		"名称: 哈利·波特系列（全8部）Max满屏版",
		"Harry Potter Complete Collection 2001-2011 2160p",
	} {
		if !isCollectionResource(colTitle) {
			t.Fatalf("expected %q to be detected as collection", colTitle)
		}
	}
	if isCollectionResource("哈利·波特与魔法石 (2001) 4K REMUX") {
		t.Fatalf("single movie must not be detected as collection")
	}

	// 3. 验证实体骨架归桶：2001 影版与 2026 剧版严格分离，美版 Sorcerer 合并入 2001 魔法石，密室归入 2002 密室
	coreCN := normalizeForLocalMatch("哈利·波特")
	coreEng := normalizeForLocalMatch("Harry Potter")
	skel := []searchSkeletonEntity{
		{
			DoubanID: "36343738", Title: "哈利·波特与魔法石", SubTitle: "Harry Potter and the Philosopher's Stone", Year: "2026", IsTV: true,
			NormTitle: normalizeForLocalMatch("哈利·波特与魔法石"),
			NormSub:   normalizeForLocalMatch("Harry Potter and the Philosopher's Stone"),
			SubTokens: append(splitSubtitleTokens("哈利·波特与魔法石", coreCN), splitSubtitleTokens("Harry Potter and the Philosopher's Stone", coreEng)...),
		},
		{
			DoubanID: "1295038", Title: "哈利·波特与魔法石", SubTitle: "Harry Potter and the Sorcerer's Stone", Year: "2001",
			NormTitle: normalizeForLocalMatch("哈利·波特与魔法石"),
			NormSub:   normalizeForLocalMatch("Harry Potter and the Sorcerer's Stone"),
			SubTokens: append(splitSubtitleTokens("哈利·波特与魔法石", coreCN), splitSubtitleTokens("Harry Potter and the Sorcerer's Stone", coreEng)...),
		},
		{
			DoubanID: "1296996", Title: "哈利·波特与密室", SubTitle: "Harry Potter and the Chamber of Secrets", Year: "2002",
			NormTitle: normalizeForLocalMatch("哈利·波特与密室"),
			NormSub:   normalizeForLocalMatch("Harry Potter and the Chamber of Secrets"),
			SubTokens: append(splitSubtitleTokens("哈利·波特与密室", coreCN), splitSubtitleTokens("Harry Potter and the Chamber of Secrets", coreEng)...),
		},
	}

	check := func(raw, wantID string) {
		t.Helper()
		et, ey := extractMovieTitleAndYear(raw)
		hit := matchSkeletonEntity(raw, et, ey, coreCN, coreEng, skel)
		gotID := ""
		if hit != nil {
			gotID = hit.DoubanID
		}
		if gotID != wantID {
			t.Fatalf("matchSkeletonEntity(%q) = %q, want %q", raw, gotID, wantID)
		}
	}

	check("Harry.Potter.and.the.Sorcerers.Stone.2001.2160p.UHD.BluRay", "1295038")
	check("哈利·波特与魔法石 (2001) 4K HDR 国英双语", "1295038")
	check("哈利·波特与魔法石 2026 S01E01 4K", "36343738")
	check("Harry.Potter.S01E01.2160p.HMAX.WEB-DL.DDP5.1.ENG.Atmos.ITA.H265-TBK", "36343738")
	check("Harry Potter 2026 S01E01 PROPER 1080P AMZN WEB-RIP", "36343738")
	check("📺 Harry Potter (2026)", "36343738")
	check("Harry Potter Wizards of Baking S03E02 1080p AMZN WEB-DL", "")
	check("Harry.Potter.and.the.Chamber.of.Secrets.2002.2160p.REMUX", "1296996")
	check("哈利波特与密室 4K 蓝光原盘", "1296996")
}

func TestLocalLibraryIndex_NFOMatching(t *testing.T) {
	tmp := t.TempDir()
	// 1. 英文目录名 Clayface，Emby .nfo 含中文名「泥面人」+ IMDB ID
	clayDir := filepath.Join(tmp, "Clayface.2026.2160p.WEB-DL")
	_ = os.MkdirAll(clayDir, 0o755)
	_ = os.WriteFile(filepath.Join(clayDir, "Clayface.2026.nfo"), []byte(`<?xml version="1.0"?><movie><title>泥面人</title><originaltitle>Clayface</originaltitle><imdbid>tt34890576</imdbid></movie>`), 0o644)

	// 2. 英文目录名 Proxies，Emby .nfo 含中文译名「以他之名」+ 西语原名「En nombre de otro」+ IMDB ID
	proxDir := filepath.Join(tmp, "Proxies.2026.2160p.NF.WEB-DL")
	_ = os.MkdirAll(proxDir, 0o755)
	_ = os.WriteFile(filepath.Join(proxDir, "Proxies.2026.nfo"), []byte(`<?xml version="1.0"?><movie><title>以他之名</title><originaltitle>En nombre de otro</originaltitle><imdbid>tt38973703</imdbid></movie>`), 0o644)

	en := true
	tasks := []config.TaskConfig{{ID: "movie", Name: "电影", Enabled: &en, TargetDir: tmp}}
	idx := buildLocalLibraryIndex(tasks)

	if hits := matchLocalLibraryIndex(idx, "泥面人", "", "泥面人 (2026) 4K HDR", ""); len(hits) == 0 {
		t.Fatalf("expected 泥面人 to match Clayface .nfo, got none")
	}
	if hits := matchLocalLibraryIndex(idx, "以他人之名", "", "以他人之名 En nombre de otro (2026)", ""); len(hits) == 0 {
		t.Fatalf("expected 以他人之名 (En nombre de otro) to match Proxies .nfo, got none")
	}
	if hits := matchLocalLibraryIndex(idx, "完全无关的电影", "", "Unrelated Movie (2026)", "tt99999999"); len(hits) != 0 {
		t.Fatalf("unexpected false positive match: %v", hits)
	}

	// 3. 验证单集 <episodedetails> NFO（如 Alice.in.Borderland.S02E01.nfo <title>第 1 集</title>）绝不误命中其他剧集
	aliceDir := filepath.Join(tmp, "Alice.in.Borderland.S02.2160p")
	_ = os.MkdirAll(aliceDir, 0o755)
	_ = os.WriteFile(filepath.Join(aliceDir, "Alice.in.Borderland.S02E01.nfo"), []byte(`<?xml version="1.0"?><episodedetails><title>第 1 集</title><imdbid>tt13702212</imdbid></episodedetails>`), 0o644)
	idx2 := buildLocalLibraryIndex(tasks)
	if hits := matchLocalLibraryIndex(idx2, "哈利·波特与魔法石", "", "哈利·波特与魔法石 (2026) 更第 1 集", ""); len(hits) != 0 {
		t.Fatalf("episode NFO should never cause false local match, got %v", hits)
	}

	// 4. 验证豆瓣标题重合度守卫：绝不把《寻找哈利：魔法背后的匠心》错配给《哈利·波特与魔法石》
	if isDoubanTitleReasonableMatch("哈利·波特与魔法石", "寻找哈利：魔法背后的匠心", "Finding Harry: The Craft Behind the Magic") {
		t.Fatalf("should reject documentary '寻找哈利：魔法背后的匠心' as match for '哈利·波特与魔法石'")
	}
	if !isDoubanTitleReasonableMatch("哈利·波特与魔法石", "哈利·波特与魔法石", "Harry Potter and the Philosopher's Stone") {
		t.Fatalf("should accept exact title match")
	}
}

func TestRankAndDedupResults_PreservesTPBWhenPanSouOverflows(t *testing.T) {
	var raw []SearchResult
	// 模拟 PanSou 返回 90 条高分 115 分享
	for i := 0; i < 90; i++ {
		raw = append(raw, SearchResult{
			Kind:        "115",
			Source:      "115秒存·tg",
			SourceGroup: "pan115",
			Title:       "哈利波特 4K 国英双语 " + string(rune('A'+(i%26))),
			URL:         "https://115.com/s/sw" + string(rune('a'+(i%26))) + string(rune('0'+(i%10))) + string(rune('a'+((i/10)%26))),
		})
	}
	// 模拟海盗湾返回 1 条 4K VIP 0 做种美剧种子
	raw = append(raw, SearchResult{
		Kind:        "magnet",
		Source:      "海盗湾 TPB",
		SourceGroup: "tpb",
		Title:       "Harry.Potter.S01E01.2160p.HMAX.WEB-DL.DDP5.1.ENG.Atmos.ITA.H265-TBK",
		URL:         "magnet:?xt=urn:btih:5b241c67440271f85d9eec6071d43b3d66f0b485",
		InfoHash:    "5b241c67440271f85d9eec6071d43b3d66f0b485",
		Seeders:     0,
		Tags:        []string{"VIP认证"},
		IMDBID:      "tt13918446",
	})

	ranked := rankAndDedupResults(raw, &MediaMeta{Query: "HarryPotter2026", Year: "2026", IMDBID: "tt13918446"})
	foundTPB := false
	for _, r := range ranked {
		if r.SourceGroup == "tpb" {
			foundTPB = true
		}
	}
	if !foundTPB {
		t.Fatalf("expected TPB result to be preserved despite 90 high-score PanSou items, got %d results with 0 TPB", len(ranked))
	}
}

func TestExternalRatings_IMDbDatasetAndRottenTomatoes(t *testing.T) {
	tmp := t.TempDir()
	gzPath := filepath.Join(tmp, "imdb_ratings.tsv.gz")
	f, err := os.Create(gzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	_, _ = gw.Write([]byte("tconst\taverageRating\tnumVotes\ntt15239678\t8.5\t580000\ntt0000001\t5.1\t5\n"))
	_ = gw.Close()
	_ = f.Close()

	store := NewExternalRatingsStore(tmp, nil)
	r, votes, ok := store.LookupIMDbByID("tt15239678")
	if !ok || r != 8.5 || votes != 580000 {
		t.Fatalf("LookupIMDbByID(tt15239678) = (%v, %v, %v), want (8.5, 580000, true)", r, votes, ok)
	}
	if _, _, okLow := store.LookupIMDbByID("tt0000001"); okLow {
		t.Fatalf("expected low-vote entry (<20) to be skipped")
	}

	rtHTML := `
	<search-page-media-row release-year="2024" tomatometer-is-certified="true" tomatometer-score="92">
		<a href="https://www.rottentomatoes.com/m/dune_part_two" slot="title">Dune: Part Two</a>
	</search-page-media-row>
	<search-page-media-row release-year="1984" tomatometer-score="37">
		<a href="https://www.rottentomatoes.com/m/dune" slot="title">Dune</a>
	</search-page-media-row>`
	sc, pct, u, cert, hit := parseRottenTomatoesSearchHTML(rtHTML, "Dune: Part Two", "2024")
	if !hit || sc != 92 || pct != "92%" || !cert || u != "https://www.rottentomatoes.com/m/dune_part_two" {
		t.Fatalf("parseRottenTomatoesSearchHTML failed: sc=%d pct=%q u=%q cert=%v hit=%v", sc, pct, u, cert, hit)
	}
}

func TestAdultSourceAndTitleFiltering(t *testing.T) {
	if !isBlockedAdultSource("plugin:u3c3") {
		t.Fatalf("expected plugin:u3c3 to be blocked")
	}
	if isBlockedAdultSource("tg:QukanMovie") {
		t.Fatalf("normal movie source should not be blocked")
	}
	for _, bad := range []string{
		"SONE-412 4K 无码流出",
		"FC2-PPV-4512345 2160p",
		"韩国伦理片 2026 4K HDR",
		"Brazzers.2026.2160p.XXX.MP4",
	} {
		if isLikely4KMovie(bad, bad, true) {
			t.Fatalf("expected adult title %q to be rejected", bad)
		}
	}
	if !isLikely4KMovie("Dune Part Two (2024) 2160p WEB-DL HDR", "", false) {
		t.Fatalf("normal 4K movie should pass filter")
	}
}

func TestExpandAdultQueriesAndParseSukebeiRSS(t *testing.T) {
	qs := expandAdultQueries("ssis001")
	if len(qs) != 2 || qs[0] != "SSIS-001" || qs[1] != "SSIS001" {
		t.Fatalf("expandAdultQueries(ssis001) = %v, want [SSIS-001 SSIS001]", qs)
	}

	qsSpace := expandAdultQueries("hongkong doll")
	foundCompact := false
	for _, s := range qsSpace {
		if s == "hongkongdoll" {
			foundCompact = true
		}
	}
	if !foundCompact {
		t.Fatalf("expected compact variant 'hongkongdoll' in %v", qsSpace)
	}

	qsCN := expandAdultQueries("国产无码 波多野结衣")
	foundTrad := false
	for _, s := range qsCN {
		if s == "國產無碼 波多野結衣" {
			foundTrad = true
		}
	}
	if !foundTrad {
		t.Fatalf("expected Traditional Chinese variant '國產無碼 波多野結衣' in %v", qsCN)
	}

	rssXML := []byte(`<rss xmlns:nyaa="https://sukebei.nyaa.si/xmlns/nyaa" version="2.0"><channel><item>
		<title>SSIS-001 4K UHD</title>
		<pubDate>Fri, 01 Jan 2027 11:34:21 -0000</pubDate>
		<nyaa:seeders>42</nyaa:seeders>
		<nyaa:infoHash>d164601aa4d5847550f0424d46a0ae7aa260597d</nyaa:infoHash>
		<nyaa:size>4.2 GiB</nyaa:size>
		<nyaa:trusted>Yes</nyaa:trusted>
	</item></channel></rss>`)
	items, err := parseSukebeiRSS(rssXML)
	if err != nil || len(items) != 1 {
		t.Fatalf("parseSukebeiRSS failed: items=%d err=%v", len(items), err)
	}
	if items[0].SourceGroup != "sukebei" || items[0].Seeders != 42 || items[0].SizeBytes < 4<<30 {
		t.Fatalf("unexpected sukebei item: %+v", items[0])
	}

	csvJSON := []byte(`{"torrents":[{"infohash":"07f90810875556cc4bd5c7c9682646a42911c444","name":"HongKongDoll 玩偶姐姐 4K 15部合集","size_bytes":8021756356,"created_unix":1765336531,"seeders":10}]}`)
	dhtItems, err := parseTorrentsCSVJSON(csvJSON)
	if err != nil || len(dhtItems) != 1 {
		t.Fatalf("parseTorrentsCSVJSON failed: items=%d err=%v", len(dhtItems), err)
	}
	if dhtItems[0].SourceGroup != "dht" || dhtItems[0].Seeders != 10 || dhtItems[0].SizeBytes != 8021756356 {
		t.Fatalf("unexpected dht item: %+v", dhtItems[0])
	}

	// 验证 PanSou 常规电影噪音过滤 & 私密中文排序加权
	psItems := filterPanSouForAdult([]SearchResult{
		{Kind: "magnet", Title: "2025年国产电影《比如父子》HD国语中字"},
		{Kind: "quark", Title: "三国第一部 4K 夸克"},
		{Kind: "magnet", Title: "SSIS-387 [无码破解] 河北彩花"},
	})
	if len(psItems) != 1 || psItems[0].Title != "SSIS-387 [无码破解] 河北彩花" {
		t.Fatalf("filterPanSouForAdult failed: got %+v", psItems)
	}

	ranked := rankAndDedupResults([]SearchResult{
		{Kind: "magnet", SourceGroup: "tpb", Title: "English Only Clip 1080p", InfoHash: "1111111111111111111111111111111111111111", Seeders: 15, SizeBytes: 1 << 30},
		{Kind: "magnet", SourceGroup: "sukebei", Title: "[中文字幕] 国产精选 Cam 1080p", InfoHash: "2222222222222222222222222222222222222222", Seeders: 15, SizeBytes: 180 << 20},
	}, &MediaMeta{Query: "国产", MediaType: "adult"})
	if len(ranked) != 2 || ranked[0].SourceGroup != "sukebei" {
		t.Fatalf("expected Chinese adult cam result to be preserved and ranked #1, got %+v", ranked)
	}

	// 验证 Knaben JSON 解析（自动跳过普通 Movies，保留成人/国产磁力）
	knabenJSON := []byte(`{"hits":[
		{"title":"蜘蛛侠：英雄无归[中文字幕] 2021 2160p","bytes":20000000000,"date":"2024-09-25T22:10:24+00:00","hash":"8c16bf4558310f5a27bceda8d7db7ce8210103b9","seeders":100,"category":"Movies","cachedOrigin":"LimeTorrents"},
		{"title":"蜜桃传媒国产AV剧情新作","bytes":502949472,"date":"2026-09-25T13:43:52+00:00","hash":"EEBD5C801C6862EEE3D2764472C3944728447692","seeders":24,"category":"Other","cachedOrigin":"LimeTorrents"}
	]}`)
	kItems, err := parseKnabenJSON(knabenJSON)
	if err != nil || len(kItems) != 1 || kItems[0].SourceGroup != "knaben" || kItems[0].Seeders != 24 {
		t.Fatalf("parseKnabenJSON failed: items=%+v err=%v", kItems, err)
	}

	// 验证 JavDB 搜索页与详情页解析（优先中文字幕 + 无码破解）
	jLinks := parseJavDBSearchLinks(`<a href="/v/ZY5eq">1</a><a href="/v/ZY5eq">dup</a><a href="/v/4vQJb">2</a>`, 5)
	if len(jLinks) != 2 || jLinks[0] != "/v/ZY5eq" || jLinks[1] != "/v/4vQJb" {
		t.Fatalf("parseJavDBSearchLinks failed: %v", jLinks)
	}
	jDetail := `<title> SSIS-001 テスト | JavDB </title><strong class="current-title">三上悠亞 中文標題</strong>
		<div class="item odd" data-rank="0" data-type="magnet" data-size="6480" data-date="20231118">
			<a href="magnet:?xt=urn:btih:fcef4eb87ac04a85c5285f8377b2856e9e40b9f1&amp;dn=SSIS-001-UC">
			<span class="name">SSIS-001-UC.torrent.无码破解</span>
			<span class="tag">高清</span><span class="tag">字幕</span>
			<span class="meta">6.33GB, 1個文件</span></a>
		<div class="buttons"></div>`
	jItems := parseJavDBDetailPage(jDetail, 4)
	if len(jItems) != 1 || jItems[0].SourceGroup != "javdb" || jItems[0].PublishTime != "2023-11-18" || jItems[0].SizeBytes < 6<<30 {
		t.Fatalf("parseJavDBDetailPage failed: %+v", jItems)
	}
}
