package subtitle

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"
)

func buildValidSRT(lines int, maxMin int, bilingual bool) string {
	var sb strings.Builder
	for i := 1; i <= lines; i++ {
		minIdx := (i * maxMin) / max(lines, 1)
		h := minIdx / 60
		m := minIdx % 60
		sb.WriteString(fmt.Sprintf("%d\r\n%02d:%02d:01,000 --> %02d:%02d:04,500\r\n", i, h, m, h, m))
		sb.WriteString(fmt.Sprintf("这是第 %d 句完整的中文测试对白，用于验证字幕质量校验逻辑。\r\n", i))
		if bilingual {
			sb.WriteString(fmt.Sprintf("This is line number %d bilingual English dialogue text.\r\n", i))
		}
		sb.WriteString("\r\n")
	}
	return sb.String()
}

func TestComputeFileAndRemoteCID_RedirectReuse(t *testing.T) {
	// 构造 200KB 模拟视频数据，确保本地三段 SHA1 与远程 302 -> CDN Range 三段 SHA1 完全一致，且源站仅触发 1 次 302。
	videoBytes := make([]byte, 200*1024)
	for i := range videoBytes {
		videoBytes[i] = byte((i*31 + 17) & 0xff)
	}
	tmpDir := t.TempDir()
	localVideo := filepath.Join(tmpDir, "sample.mkv")
	if err := os.WriteFile(localVideo, videoBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	wantCID, wantSize, err := ComputeFileCID(localVideo)
	if err != nil {
		t.Fatalf("ComputeFileCID error: %v", err)
	}
	if len(wantCID) != 40 || wantSize != int64(len(videoBytes)) {
		t.Fatalf("unexpected local CID=%s size=%d", wantCID, wantSize)
	}

	var alistRedirects atomic.Int32
	var cdnRanges atomic.Int32

	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnRanges.Add(1)
		rng := r.Header.Get("Range")
		if !strings.HasPrefix(rng, "bytes=") {
			http.Error(w, "missing range", http.StatusBadRequest)
			return
		}
		parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		if end >= len(videoBytes) {
			end = len(videoBytes) - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(videoBytes)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(videoBytes[start : end+1])
	}))
	defer cdnSrv.Close()

	alistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alistRedirects.Add(1)
		http.Redirect(w, r, cdnSrv.URL+"/115cdn/sample.mkv", http.StatusFound)
	}))
	defer alistSrv.Close()

	gotCID, gotSize, err := ComputeRemoteCID(context.Background(), alistSrv.Client(), alistSrv.URL+"/d/115/Movie/sample.mkv", "", nil, 0)
	if err != nil {
		t.Fatalf("ComputeRemoteCID error: %v", err)
	}
	if gotCID != wantCID || gotSize != wantSize {
		t.Fatalf("CID mismatch: got (%s, %d), want (%s, %d)", gotCID, gotSize, wantCID, wantSize)
	}
	if alistRedirects.Load() != 1 {
		t.Fatalf("expected Alist /d/ to be hit only 1 time via CDN URL reuse, got %d", alistRedirects.Load())
	}
	if cdnRanges.Load() != 3 {
		t.Fatalf("expected 3 CDN range reads (3x20KB), got %d", cdnRanges.Load())
	}
}

func TestDecodeAndValidate_EncodingsAndGuards(t *testing.T) {
	srtUTF8 := buildValidSRT(60, 110, true)

	// 1. GB18030 自动转 UTF-8 + 双语识别
	gbBytes, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(srtUTF8))
	if err != nil {
		t.Fatal(err)
	}
	res, err := DecodeAndValidate(gbBytes, "srt", 4<<30)
	if err != nil {
		t.Fatalf("GB18030 valid subtitle rejected: %v", err)
	}
	if res.Encoding != "GB18030" || !res.IsBilingual || res.CueCount != 60 {
		t.Fatalf("unexpected GB18030 validation result: %+v", res)
	}
	if !strings.Contains(string(res.Content), "完整的中文测试对白") {
		t.Fatalf("transcoded UTF-8 content corrupted")
	}

	// 2. UTF-16LE 带 BOM 自动转 UTF-8
	u16Bytes, err := xunicode.UTF16(xunicode.LittleEndian, xunicode.UseBOM).NewEncoder().Bytes([]byte(srtUTF8))
	if err != nil {
		t.Fatal(err)
	}
	res16, err := DecodeAndValidate(u16Bytes, "srt", 4<<30)
	if err != nil || res16.Encoding != "UTF-16LE" {
		t.Fatalf("UTF-16LE failed: res=%+v err=%v", res16, err)
	}

	// 3. 拦截正片命中 3 分钟短视频/MV 歌词字幕（实测《消失的她》狗头萝莉陷阱）
	shortMV := buildValidSRT(55, 3, false)
	if _, err := DecodeAndValidate([]byte(shortMV), "srt", 10<<30); err == nil {
		t.Fatalf("expected 3-minute MV subtitle to be rejected for 10GB movie")
	}

	// 4. 拦截仅 8 行台词的 Forced / 广告假字幕
	forcedStub := buildValidSRT(8, 95, false)
	if _, err := DecodeAndValidate([]byte(forcedStub), "srt", 5<<30); err == nil {
		t.Fatalf("expected 8-cue stub subtitle to be rejected for 5GB movie")
	}
}

func TestRankCandidates_MultiSubtitleRules(t *testing.T) {
	video := "消失的她.Lost.in.the.Stars.2023.2160p.WEB-DL.H265.mkv"
	cands := []Candidate{
		{
			Provider:       "迅雷",
			Name:           "狗头萝莉 - 消失的她.ass",
			Format:         "ass",
			DownloadURL:    "http://sub/mv.ass",
			Languages:      []string{"简体"},
			DurationMs:     185_000, // 3 分钟短视频，必须被硬性淘汰
			QueriedWithCID: true,
			RankIndex:      0,
		},
		{
			Provider:       "迅雷",
			Name:           "Lost.in.the.Stars.2023.1080p.WEB-DL.chs.srt",
			Format:         "srt",
			DownloadURL:    "http://sub/simp.srt",
			Languages:      []string{"简体"},
			DurationMs:     7_310_000,
			QueriedWithCID: true,
			RankIndex:      1,
		},
		{
			Provider:       "迅雷",
			Name:           "Lost.in.the.Stars.2023.2160p.WEB-DL.人人影视.简英双语.ass",
			Format:         "ass",
			DownloadURL:    "http://sub/bi.ass",
			Languages:      []string{"简体&英语"},
			DurationMs:     7_312_000,
			QueriedWithCID: true,
			RankIndex:      2,
		},
		{
			Provider:       "迅雷",
			Name:           "Lost.in.the.Stars.2023.English.srt",
			Format:         "srt",
			DownloadURL:    "http://sub/en.srt",
			Languages:      []string{"英语"}, // 纯外语，必须淘汰
			DurationMs:     7_312_000,
			QueriedWithCID: true,
			RankIndex:      3,
		},
	}

	ranked := RankCandidates(video, 15<<30, PreferBilingual, cands)
	if len(ranked) != 2 {
		t.Fatalf("expected MV and English-only candidates filtered out, got %d: %+v", len(ranked), ranked)
	}
	if ranked[0].DownloadURL != "http://sub/bi.ass" {
		t.Fatalf("expected bilingual ASS from trusted group to rank #1, got %+v", ranked[0])
	}

	// 剧集严格季集校验：S01E01 绝不能匹配 S01E02
	tvCands := []Candidate{
		{Provider: "迅雷", Name: "Severance.S01E02.简英.ass", Format: "ass", DownloadURL: "http://sub/e2.ass", Languages: []string{"简体&英语"}},
		{Provider: "迅雷", Name: "Severance.S01E01.简体.srt", Format: "srt", DownloadURL: "http://sub/e1.srt", Languages: []string{"简体"}},
	}
	tvRanked := RankCandidates("Severance.S01E01.2160p.mkv", 3<<30, PreferBilingual, tvCands)
	if len(tvRanked) != 1 || tvRanked[0].DownloadURL != "http://sub/e1.srt" {
		t.Fatalf("expected S01E02 strictly rejected for S01E01, got %+v", tvRanked)
	}
}

func TestHasLocalSubtitle_MultiEpisodeSafety(t *testing.T) {
	dir := t.TempDir()
	ep1 := filepath.Join(dir, "Dark.Matter.E1.strm")
	ep10Sub := filepath.Join(dir, "Dark.Matter.E10.zh-CN.srt")
	if err := os.WriteFile(ep1, []byte("http://alist/e1.mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep10Sub, []byte(strings.Repeat("字幕内容", 20)), 0o644); err != nil {
		t.Fatal(err)
	}
	if HasLocalSubtitle(ep1) {
		t.Fatalf("E1 must NOT falsely match E10's subtitle!")
	}

	ep1Sub := filepath.Join(dir, "Dark.Matter.E1.zh-CN.ass")
	if err := os.WriteFile(ep1Sub, []byte(strings.Repeat("字幕内容", 20)), 0o644); err != nil {
		t.Fatal(err)
	}
	if !HasLocalSubtitle(ep1) {
		t.Fatalf("E1 should detect Dark.Matter.E1.zh-CN.ass")
	}
}

func TestExtractBestSubFromZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f1, _ := zw.Create("Silo.S01E01.chs.srt")
	_, _ = f1.Write([]byte(buildValidSRT(50, 48, false)))
	f2, _ := zw.Create("Silo.S01E02.chs&eng.ass")
	wantContent := "[Script Info]\nTitle: Ep2\n\n[Events]\n"
	for i := 1; i <= 50; i++ {
		wantContent += fmt.Sprintf("Dialogue: 0,0:%02d:01.00,0:%02d:04.00,Default,,0,0,0,,第%d句中英双语台词\\NLine %d English subtitle\n", i%50, i%50, i, i)
	}
	_, _ = f2.Write([]byte(wantContent))
	_ = zw.Close()

	raw, ext, err := extractBestSubFromZip(buf.Bytes(), "Silo.S01E02.2160p.WEB-DL.mkv", PreferBilingual)
	if err != nil {
		t.Fatalf("extractBestSubFromZip error: %v", err)
	}
	if ext != "ass" || !strings.Contains(string(raw), "Title: Ep2") {
		t.Fatalf("expected S01E02.ass extracted from season pack zip, got ext=%s", ext)
	}
}
