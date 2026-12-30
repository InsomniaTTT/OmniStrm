package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strm-gen/internal/config"
	"strm-gen/internal/wishlist"
)

func TestBroadcastManagerDiffAndPrivateSkip(t *testing.T) {
	tmp := t.TempDir()
	movieDir := filepath.Join(tmp, "Movie")
	tvDir := filepath.Join(tmp, "TV_Series")
	xxxDir := filepath.Join(tmp, "Xxx")
	_ = os.MkdirAll(filepath.Join(movieDir, "OldMovie (2024)"), 0o755)
	_ = os.WriteFile(filepath.Join(movieDir, "OldMovie (2024)", "a.strm"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(tvDir, "Fallout.S02"), 0o755)
	_ = os.WriteFile(filepath.Join(tvDir, "Fallout.S02", "S02E01.strm"), []byte("x"), 0o644)
	_ = os.MkdirAll(xxxDir, 0o755)

	en := true
	cfg := config.Config{
		Tasks: []config.TaskConfig{
			{ID: "movie", Name: "电影 (Movie)", Enabled: &en, TargetDir: movieDir},
			{ID: "tv-series", Name: "剧集 (TVSeries)", Enabled: &en, TargetDir: tvDir},
			{ID: "xxx", Name: "Xxx", Enabled: &en, TargetDir: xxxDir},
		},
	}

	bm := NewBroadcastManager(filepath.Join(tmp, "broadcast.json"), func() config.Config { return cfg }, nil)

	// 初始基线应为 0 差异（不把老片全推）
	d0 := bm.ComputeDiff()
	if d0.Count != 0 {
		t.Fatalf("expected 0 initial diff, got %+v", d0)
	}

	// 新增 1 部新电影 + 美剧新增 1 集 + 私密目录新增 1 部（应被屏蔽） + 手动事件记录 1 部综艺
	_ = os.MkdirAll(filepath.Join(movieDir, "NewFilm.2026.2160p.WEB-DL"), 0o755)
	_ = os.WriteFile(filepath.Join(movieDir, "NewFilm.2026.2160p.WEB-DL", "f.strm"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(tvDir, "Fallout.S02", "S02E02.strm"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(xxxDir, "SecretItem"), 0o755)
	_ = os.WriteFile(filepath.Join(xxxDir, "SecretItem", "s.strm"), []byte("x"), 0o644)

	bm.RecordIngest(wishlist.WishItem{Title: "后会友期（6 期）", TargetLabel: "综艺追剧 (reality TV)", TargetPath: "/data/strm/reality TV"})
	bm.RecordIngest(wishlist.WishItem{Title: "不应出现", TargetTaskID: "xxx", TargetLabel: "Xxx", TargetPath: "/115/Xxx"})

	d1 := bm.ComputeDiff()
	if d1.Count != 3 || d1.MovieCount != 1 || d1.TVCount != 2 {
		t.Fatalf("expected 3 diff items (1 movie, 2 tv), got %+v", d1)
	}
	if strings.Contains(d1.PreviewMarkdown, "SecretItem") || strings.Contains(d1.PreviewMarkdown, "不应出现") {
		t.Fatalf("private item leaked into broadcast preview: %s", d1.PreviewMarkdown)
	}

	// 重置基线后应归零
	bm.ResetBaseline()
	if d2 := bm.ComputeDiff(); d2.Count != 0 {
		t.Fatalf("expected 0 diff after reset, got %+v", d2)
	}
}
