package tvbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStripM3U8Ads_RealModuPattern(t *testing.T) {
	// 复现 R4S 实测抓到的魔都资源真实中插菠菜广告结构（主片 20261102/jLgdHCNf + 中插 20261218/8XVYoBgJ）
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-MEDIA-SEQUENCE:0\n")
	for i := 0; i < 40; i++ {
		sb.WriteString("#EXTINF:4.0,\nhttps://bf.modujx17.com/20261102/jLgdHCNf/1295kb/hls/segA.ts\n")
	}
	sb.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	for i := 0; i < 5; i++ {
		sb.WriteString("#EXTINF:3.0,\n/20261218/8XVYoBgJ/10123kb/hls/adSeg.ts\n")
	}
	sb.WriteString("#EXT-X-DISCONTINUITY\n")
	for i := 0; i < 40; i++ {
		sb.WriteString("#EXTINF:4.0,\nhttps://bf.modujx17.com/20261102/jLgdHCNf/1295kb/hls/segB.ts\n")
	}
	sb.WriteString("#EXT-X-ENDLIST\n")

	cleaned, dropped := StripM3U8Ads(sb.String(), "https://play.modujx17.com/20261102/jLgdHCNf/1295kb/hls/index.m3u8")
	if dropped != 5 {
		t.Fatalf("expected 5 ad segments stripped, got %d", dropped)
	}
	if strings.Contains(cleaned, "8XVYoBgJ") || strings.Contains(cleaned, "adSeg.ts") {
		t.Fatalf("ad segment leaked into cleaned m3u8:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, "segA.ts") || !strings.Contains(cleaned, "segB.ts") {
		t.Fatalf("main show segments lost!")
	}
}

func TestParsePlayEpisodes_PrefersM3U8OverWebPlayer(t *testing.T) {
	from := "hnyun$$$hnm3u8"
	urls := "第1集$https://player.example.com/share/123#第2集$https://player.example.com/share/124$$$20261226期$https://cdn.example.com/1.m3u8#20261227期$https://cdn.example.com/2.m3u8"
	eps := ParsePlayEpisodes(from, urls)
	if len(eps) != 2 {
		t.Fatalf("expected 2 m3u8 episodes, got %+v", eps)
	}
	if eps[0].Name != "20261226期" || eps[1].URL != "https://cdn.example.com/2.m3u8" {
		t.Fatalf("unexpected episodes: %+v", eps)
	}
}

func TestPlayHMACSignAndVerify(t *testing.T) {
	sig := SignPlayParams("secret123", "mdzy", "92178", 3)
	if !VerifyPlayParams("secret123", "mdzy", "92178", 3, sig) {
		t.Fatalf("valid sig rejected")
	}
	if VerifyPlayParams("secret123", "mdzy", "92178", 4, sig) {
		t.Fatalf("tampered epIdx accepted!")
	}
}

func TestPrivateVodSecurityAndSaveStrm(t *testing.T) {
	for _, bad := range []string{
		"http://127.0.0.1:8080/a.m3u8",
		"http://192.168.1.1/a.m3u8",
		"http://localhost/test.m3u8",
		"file:///etc/passwd",
	} {
		if err := ValidatePublicHTTPURL(bad); err == nil {
			t.Fatalf("expected SSRF url %q to be rejected", bad)
		}
	}
	if err := ValidatePublicHTTPURL("https://cdn.example.com/hls/index.m3u8"); err != nil {
		t.Fatalf("expected public url to pass: %v", err)
	}

	tmp := t.TempDir()
	out, err := SavePrivateStrm(tmp, "测试:片名/2026*4K", "https://cdn.example.com/hls/index.m3u8")
	if err != nil {
		t.Fatalf("SavePrivateStrm error: %v", err)
	}
	if filepath.Dir(out) != tmp || !strings.HasSuffix(out, ".strm") {
		t.Fatalf("unexpected strm path: %s", out)
	}
	raw, err := os.ReadFile(out)
	if err != nil || strings.TrimSpace(string(raw)) != "https://cdn.example.com/hls/index.m3u8" {
		t.Fatalf("unexpected strm content: %q err=%v", string(raw), err)
	}
}
