package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"strm-gen/internal/alist"
	"strm-gen/internal/config"
	"strm-gen/internal/strm"
)

func testDir(name, modified string) alist.FsItem {
	return alist.FsItem{Name: name, IsDir: true, Modified: modified}
}

func TestDirDiffPrunesUnchangedDirsAndHandlesChanges(t *testing.T) {
	a, remote, _ := newTestApp(t, false, "")
	updateTestConfig(t, a, func(cfg *config.Config) {
		cfg.Tasks[0].DirDiff = true
		cfg.Tasks[0].DirDiffDepth = 1
		cfg.Tasks[0].MinVideoSizeMB = 100
		cfg.Tasks[0].ExcludePatterns = []string{"更多无水印", "4ksj.net", "/sample/"}
		cfg.Tasks[0].SyncDelete = true
		cfg.Tasks[0].MinVideosForDelete = 1
		cfg.Tasks[0].Download = config.DownloadConfig{
			Enable:   true,
			Subtitle: true,
		}
	})

	const mb = 1024 * 1024

	// 初始状态：2 个电影目录（MovieA 含广告小视频和 Sample 目录，MovieB 正常）
	remote.set("/media",
		testDir("MovieA", "2026-12-20T10:00:00Z"),
		testDir("MovieB", "2026-12-21T10:00:00Z"),
	)
	remote.set("/media/MovieA",
		testVideo("MovieA.2026.mkv", 4096*mb),
		testVideo("【更多无水印蓝光原盘】.mp4", 5*mb),
		testVideo("trailer_small.mp4", 12*mb),
		testDir("Sample", "2026-12-20T10:00:00Z"),
	)
	remote.set("/media/MovieA/Sample",
		testVideo("sample-big.mkv", 200*mb),
	)
	remote.set("/media/MovieB",
		testVideo("MovieB.2026.mkv", 2048*mb),
	)

	// 第 1 次运行：首次建立目录修改时间快照（列 /media + /media/MovieA + /media/MovieB = 3 次，Sample 被排除词直接跳过不请求！）
	remote.mu.Lock()
	remote.requests = 0
	remote.mu.Unlock()

	stats1, err := a.RunTask(context.Background(), "media")
	if err != nil {
		t.Fatalf("首次运行失败: %v", err)
	}
	if remote.requests != 3 {
		t.Fatalf("首次运行期望 3 次列目录请求（Sample 目录应被剪枝跳过），实际 %d 次", remote.requests)
	}
	if stats1.Created != 2 || stats1.Filtered != 3 {
		t.Fatalf("首次运行统计不符: got %+v, want Created=2 Filtered=3", stats1)
	}
	requireSTRM(t, a, "MovieA/MovieA.2026", true)
	requireSTRM(t, a, "MovieB/MovieB.2026", true)
	requireSTRM(t, a, "MovieA/trailer_small", false)
	requireSTRM(t, a, "MovieA/Sample/sample-big", false)

	// 第 2 次运行：远端无任何变化 -> 仅请求 /media 1 次，MovieA 和 MovieB 全部跳过（0 次子目录 API 请求）！
	remote.mu.Lock()
	remote.requests = 0
	remote.mu.Unlock()

	stats2, err := a.RunTask(context.Background(), "media")
	if err != nil {
		t.Fatalf("第 2 次增量运行失败: %v", err)
	}
	if remote.requests != 1 {
		t.Fatalf("无变化增量运行期望仅 1 次根目录请求，实际 %d 次", remote.requests)
	}
	if stats2.DirsScanned != 1 || stats2.DirsSkipped != 2 || stats2.Created != 0 || stats2.Deleted != 0 {
		t.Fatalf("无变化增量统计不符: %+v", stats2)
	}
	// 验证 sync_delete 在剪枝跳过时绝不误删已有 strm
	requireSTRM(t, a, "MovieA/MovieA.2026", true)
	requireSTRM(t, a, "MovieB/MovieB.2026", true)

	// 第 3 次运行：新增 MovieC，MovieA 与 MovieB 未变 -> 仅请求 /media + /media/MovieC = 2 次！
	remote.set("/media",
		testDir("MovieA", "2026-12-20T10:00:00Z"),
		testDir("MovieB", "2026-12-21T10:00:00Z"),
		testDir("MovieC", "2026-12-27T01:00:00Z"),
	)
	remote.set("/media/MovieC",
		testVideo("MovieC.2026.mkv", 3000*mb),
		testVideo("www.4ksj.net_广告.mp4", 8*mb),
	)
	remote.mu.Lock()
	remote.requests = 0
	remote.mu.Unlock()

	stats3, err := a.RunTask(context.Background(), "media")
	if err != nil {
		t.Fatalf("第 3 次增量运行失败: %v", err)
	}
	if remote.requests != 2 {
		t.Fatalf("新增 1 部电影期望仅 2 次 API 请求（根目录 + 新增目录），实际 %d 次", remote.requests)
	}
	if stats3.DirsSkipped != 2 || stats3.Created != 1 || stats3.Filtered != 1 {
		t.Fatalf("第 3 次增量统计不符: %+v", stats3)
	}
	requireSTRM(t, a, "MovieC/MovieC.2026", true)

	// 验证实时日志接口记录了新增、过滤和目录对比事件
	logs, err := a.TaskLogs("media", 0)
	if err != nil {
		t.Fatalf("读取任务日志失败: %v", err)
	}
	var hasCreated, hasFiltered, hasDirScan, hasDirSkip bool
	for _, ev := range logs.Events {
		switch ev.Kind {
		case strm.EventCreated:
			hasCreated = true
		case strm.EventFiltered:
			hasFiltered = true
		case strm.EventDirScan:
			hasDirScan = true
		case strm.EventDirSkip:
			hasDirSkip = true
		}
	}
	if !hasCreated || !hasFiltered || !hasDirScan || !hasDirSkip {
		t.Fatalf("任务实时明细缺少关键事件: created=%v filtered=%v dir_scan=%v dir_skip=%v events=%+v",
			hasCreated, hasFiltered, hasDirScan, hasDirSkip, logs.Events)
	}

	// 第 4 次运行：本地误删了 MovieB 文件夹 -> 自动识别本地缺失并重扫 MovieB 恢复，而 MovieA 和 MovieC 仍跳过！
	if err := os.RemoveAll(filepath.Join(a.Config().Tasks[0].TargetDir, "MovieB")); err != nil {
		t.Fatal(err)
	}
	remote.mu.Lock()
	remote.requests = 0
	remote.mu.Unlock()

	stats4, err := a.RunTask(context.Background(), "media")
	if err != nil {
		t.Fatalf("第 4 次本地恢复运行失败: %v", err)
	}
	if remote.requests != 2 || stats4.Created != 1 || stats4.DirsSkipped != 2 {
		t.Fatalf("本地目录缺失重扫行为不符: requests=%d stats=%+v", remote.requests, stats4)
	}
	requireSTRM(t, a, "MovieB/MovieB.2026", true)

	// 第 5 次运行：远端删除了 MovieA -> 增量只请求 /media 1 次，跳过 MovieB/MovieC，同时精准同步删除本地 MovieA.strm！
	remote.set("/media",
		testDir("MovieB", "2026-12-21T10:00:00Z"),
		testDir("MovieC", "2026-12-27T01:00:00Z"),
	)
	remote.mu.Lock()
	remote.requests = 0
	remote.mu.Unlock()

	stats5, err := a.RunTask(context.Background(), "media")
	if err != nil {
		t.Fatalf("第 5 次远端删除同步失败: %v", err)
	}
	if remote.requests != 1 || stats5.Deleted != 1 || stats5.DirsSkipped != 2 {
		t.Fatalf("远端删除增量同步行为不符: requests=%d stats=%+v", remote.requests, stats5)
	}
	requireSTRM(t, a, "MovieA/MovieA.2026", false)
	requireSTRM(t, a, "MovieB/MovieB.2026", true)
	requireSTRM(t, a, "MovieC/MovieC.2026", true)

	// 第 6 次运行：强制全量重扫（forceFull=true）-> 忽略快照遍历全部目录（/media + MovieB + MovieC = 3 次）
	remote.mu.Lock()
	remote.requests = 0
	remote.mu.Unlock()

	stats6, err := a.RunTaskWithOptions(context.Background(), "media", true)
	if err != nil {
		t.Fatalf("第 6 次强制全量重扫失败: %v", err)
	}
	if remote.requests != 3 || stats6.DirsSkipped != 0 {
		t.Fatalf("强制全量重扫应遍历全部 3 个目录且跳过数为 0，实际 requests=%d stats=%+v", remote.requests, stats6)
	}
}
