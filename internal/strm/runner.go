// Package strm 实现基于统一 Source 接口的并发扫描、.strm 生成、伴生文件本地化、过滤与同步删除逻辑。
package strm

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"strm-gen/internal/config"
	"strm-gen/internal/source"
)

// Stats 是一次任务运行的统计结果。
type Stats struct {
	DirsScanned     int `json:"dirs_scanned"`     // 实际请求列目录的目录数
	DirsSkipped     int `json:"dirs_skipped"`     // 目录对比未变化直接跳过的目录数
	Scanned         int `json:"scanned"`          // 扫描到的有效视频文件数
	Created         int `json:"created"`          // 新生成/覆盖的 strm 数
	Skipped         int `json:"skipped"`          // 已存在且未覆盖而跳过的 strm 数
	Filtered        int `json:"filtered"`         // 因体积过小或命中排除规则过滤的条目数
	Deleted         int `json:"deleted"`          // 同步删除的本地 strm 数
	Downloaded      int `json:"downloaded"`       // 下载/拷贝的伴生文件数
	SubDownloaded   int `json:"sub_downloaded"`   // 在线匹配并落盘的中文字幕数
	Failed          int `json:"failed"`           // 处理失败的文件/目录数
	BaselineSkipped int `json:"baseline_skipped"` // only_new 任务被基线过滤跳过的文件数
}

// RunResult 封装单次运行的统计、更新后的基线条目以及文件级失败源路径列表。
type RunResult struct {
	Stats         *Stats
	Baseline      []string
	FailedFullIDs []string
}

// Runner 执行 STRM 生成任务，面向 source.Source 接口编程。
type Runner struct{}

// New 创建 Runner。
func New() *Runner {
	return &Runner{}
}

type runnerWalkObserver struct {
	mu              *sync.Mutex
	stats           *Stats
	tracker         *ActivityTracker
	task            config.TaskConfig
	generated       map[string]bool
	preservedVideos *int
}

func (o *runnerWalkObserver) OnDirEnter(dir string) {
	o.tracker.SetCurrentDir(dir)
	o.mu.Lock()
	o.stats.DirsScanned++
	snap := *o.stats
	o.mu.Unlock()
	o.tracker.SetStats(snap)
}

func (o *runnerWalkObserver) OnDirChanged(relDir, reason string) {
	o.tracker.Emit(EventDirScan, relDir, reason)
}

func (o *runnerWalkObserver) OnDirSkipped(relDir, _ string, modified string) {
	preserved := 0
	var localStrms []string
	if o.task.SyncDelete {
		if localDir, err := relLocalPath(o.task, relDir); err == nil {
			_ = filepath.WalkDir(localDir, func(p string, d os.DirEntry, walkErr error) error {
				if walkErr == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".strm") {
					localStrms = append(localStrms, p)
					preserved++
				}
				return nil
			})
		}
	}
	o.mu.Lock()
	o.stats.DirsSkipped++
	for _, p := range localStrms {
		o.generated[p] = true
	}
	*o.preservedVideos += preserved
	snap := *o.stats
	o.mu.Unlock()
	o.tracker.SetStats(snap)
	o.tracker.Emit(EventDirSkip, relDir, "目录未变化 ("+modified+")")
}

func (o *runnerWalkObserver) OnDirError(dir string, err error) {
	o.tracker.Emit(EventError, dir, "列目录失败: "+err.Error())
}

func (o *runnerWalkObserver) OnExcludedDir(relDir, pattern string) {
	o.mu.Lock()
	o.stats.Filtered++
	snap := *o.stats
	o.mu.Unlock()
	o.tracker.SetStats(snap)
	o.tracker.Emit(EventFiltered, relDir+"/", fmt.Sprintf("跳过排除目录 (规则 %q)", pattern))
}

// Run 执行一次任务（兼容旧调用签名）。
func (r *Runner) Run(ctx context.Context, src source.Source, task config.TaskConfig, baseline []string, log *slog.Logger) (*Stats, []string, error) {
	res, err := r.RunWithTracker(ctx, src, task, baseline, nil, log)
	if res == nil {
		return nil, nil, err
	}
	return res.Stats, res.Baseline, err
}

// RunWithTracker 执行任务并通过 ActivityTracker 实时上报当前扫描目录、统计计数与文件更新明细。
func (r *Runner) RunWithTracker(ctx context.Context, src source.Source, task config.TaskConfig, baseline []string, tracker *ActivityTracker, log *slog.Logger) (*RunResult, error) {
	return r.RunWithOptions(ctx, src, task, baseline, nil, tracker, log)
}

// RunWithOptions 执行任务，支持在伴生文件落盘完成后自动为新入库缺字幕视频匹配在线中文字幕，并可选渐进补全存量旧资源。
func (r *Runner) RunWithOptions(
	ctx context.Context,
	src source.Source,
	task config.TaskConfig,
	baseline []string,
	subRT *SubtitleRuntime,
	tracker *ActivityTracker,
	log *slog.Logger,
) (*RunResult, error) {
	if err := src.HealthCheck(ctx); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(task.TargetDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建目标目录失败: %w", err)
	}

	stats := &Stats{}
	exts := map[string]bool{}
	for _, e := range task.Exts() {
		exts[e] = true
	}
	downloadExts := task.DownloadExts()
	minVideoBytes := task.MinVideoSizeBytes()

	var baselineSet map[string]bool
	if baseline != nil {
		baselineSet = make(map[string]bool, len(baseline))
		for _, e := range baseline {
			baselineSet[e] = true
		}
	}

	sem := make(chan struct{}, max(task.Concurrency, 1))
	dlSem := make(chan struct{}, max(task.Download.Concurrency, 1))
	var wg sync.WaitGroup
	var mu sync.Mutex
	generated := map[string]bool{}
	newSubCandidates := make([]pendingSubItem, 0)
	createdPaths := map[string]bool{}
	var scanFailed int
	var remoteVideos int
	var preservedVideos int
	entries := make([]string, 0)
	failedFullIDs := make([]string, 0)

	if obsSrc, ok := src.(source.ObservableSource); ok {
		obsSrc.SetWalkObserver(&runnerWalkObserver{
			mu:              &mu,
			stats:           stats,
			tracker:         tracker,
			task:            task,
			generated:       generated,
			preservedVideos: &preservedVideos,
		})
	}

	walkFailed, walkErr := src.Walk(ctx, func(item source.MediaItem) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ext := strings.ToLower(path.Ext(item.Name))
		isVideo := exts[ext]
		isCompanion := !isVideo && downloadExts[ext]
		if !isVideo && !isCompanion {
			return nil
		}

		// 1. 排除关键词/通配符过滤（同时作用于视频与伴生文件，防止下载广告图片/NFO）
		if pat, excluded := source.MatchExclude(item.RelPath, item.Name, task.ExcludePatterns); excluded {
			mu.Lock()
			stats.Filtered++
			snap := *stats
			mu.Unlock()
			tracker.SetStats(snap)
			tracker.Emit(EventFiltered, item.RelPath, fmt.Sprintf("命中排除规则 %q", pat))
			return nil
		}

		// 2. 伴生文件分支
		if isCompanion {
			entry := ""
			if task.OnlyNew || baselineSet != nil {
				entry = fmt.Sprintf("%s:%d", item.FullID, item.Size)
			}
			if task.OnlyNew {
				entries = append(entries, entry)
			}
			if baselineSet != nil && baselineSet[entry] {
				if local, err := relLocalPath(task, item.RelPath); err != nil || !fileExists(local) {
					mu.Lock()
					stats.BaselineSkipped++
					snap := *stats
					mu.Unlock()
					tracker.SetStats(snap)
					return nil
				}
			}
			wg.Add(1)
			select {
			case dlSem <- struct{}{}:
			case <-ctx.Done():
				wg.Done()
				return ctx.Err()
			}
			go func(it source.MediaItem) {
				defer wg.Done()
				defer func() { <-dlSem }()
				downloaded, err := r.downloadOne(ctx, src, task, it, log)
				mu.Lock()
				switch {
				case err != nil:
					stats.Failed++
					failedFullIDs = append(failedFullIDs, it.FullID)
					log.Warn("下载伴生文件失败", "path", it.FullID, "err", err)
				case downloaded:
					stats.Downloaded++
				}
				snap := *stats
				mu.Unlock()
				tracker.SetStats(snap)
				switch {
				case err != nil:
					tracker.Emit(EventError, it.RelPath, "下载伴生失败: "+err.Error())
				case downloaded:
					tracker.Emit(EventDownloaded, it.RelPath, source.FormatSizeMB(it.Size))
				}
			}(item)
			return nil
		}

		// 3. 视频最小体积过滤（过滤几 MB 的广告视频、Sample 样片与蓝光 BDMV 小碎片段）
		if minVideoBytes > 0 && item.Size >= 0 && item.Size < minVideoBytes {
			mu.Lock()
			stats.Filtered++
			snap := *stats
			mu.Unlock()
			tracker.SetStats(snap)
			tracker.Emit(EventFiltered, item.RelPath, fmt.Sprintf("小于 %d MB (实际 %s)", task.MinVideoSizeMB, source.FormatSizeMB(item.Size)))
			return nil
		}

		remoteVideos++
		entry := ""
		if task.OnlyNew || baselineSet != nil {
			entry = fmt.Sprintf("%s:%d", item.FullID, item.Size)
		}
		if task.OnlyNew {
			entries = append(entries, entry)
		}
		if baselineSet != nil && baselineSet[entry] {
			if local, err := localStrmPath(task, item.RelPath); err != nil || !fileExists(local) {
				mu.Lock()
				stats.BaselineSkipped++
				snap := *stats
				mu.Unlock()
				tracker.SetStats(snap)
				return nil
			}
		}

		mu.Lock()
		stats.Scanned++
		snap := *stats
		mu.Unlock()
		tracker.SetStats(snap)

		wg.Add(1)
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Done()
			return ctx.Err()
		}
		go func(it source.MediaItem) {
			defer wg.Done()
			defer func() { <-sem }()
			local, ok, err := r.processOne(ctx, src, task, it, log)
			mu.Lock()
			switch {
			case err != nil:
				stats.Failed++
				scanFailed++
				failedFullIDs = append(failedFullIDs, it.FullID)
				log.Warn("生成 strm 失败", "path", it.FullID, "err", err)
			case ok:
				stats.Created++
				generated[local] = true
				createdPaths[local] = true
				if task.AutoSubtitle.Enable {
					strmRel := relDisplayPath(task.TargetDir, local)
					newSubCandidates = append(newSubCandidates, pendingSubItem{
						localStrm: local,
						relStrm:   strmRel,
						videoName: source.CleanAdSegment(it.Name, true),
						knownSize: it.Size,
					})
				}
			default:
				stats.Skipped++
				generated[local] = true
			}
			curSnap := *stats
			mu.Unlock()
			tracker.SetStats(curSnap)
			switch {
			case err != nil:
				tracker.Emit(EventError, it.RelPath, "生成 STRM 失败: "+err.Error())
			case ok:
				tracker.Emit(EventCreated, relDisplayPath(task.TargetDir, local), source.FormatSizeMB(it.Size))
			}
		}(item)
		return nil
	})
	wg.Wait()

	if walkFailed > 0 {
		mu.Lock()
		stats.Failed += walkFailed
		scanFailed += walkFailed
		tracker.SetStats(*stats)
		mu.Unlock()
	}
	if walkErr != nil {
		return &RunResult{Stats: stats, FailedFullIDs: failedFullIDs}, walkErr
	}
	if err := ctx.Err(); err != nil {
		return &RunResult{Stats: stats, FailedFullIDs: failedFullIDs}, err
	}

	// 存在任何扫描/生成失败或远端视频数（含剪枝保留目录内已有 strm）低于保护阈值时跳过同步删除。
	if task.SyncDelete {
		var guardErr error
		if guard, ok := src.(interface{ CheckSyncDelete() error }); ok {
			guardErr = guard.CheckSyncDelete()
		}
		totalEffectiveVideos := remoteVideos + preservedVideos
		switch {
		case scanFailed > 0:
			log.Warn("本次运行存在失败项，已跳过同步删除以保护数据", "failed", scanFailed)
			tracker.Emit(EventInfo, "", fmt.Sprintf("存在 %d 个失败项，已自动阻断同步删除以保护本地媒体库", scanFailed))
		case totalEffectiveVideos < task.MinVideosGuard():
			log.Warn("本次扫描视频数低于保护阈值，已跳过同步删除以保护数据",
				"videos", totalEffectiveVideos, "min", task.MinVideosGuard())
			tracker.Emit(EventInfo, "", fmt.Sprintf("有效视频数 (%d) 低于保护阈值 (%d)，已自动阻断同步删除", totalEffectiveVideos, task.MinVideosGuard()))
		case guardErr != nil:
			log.Warn("未能确认数据源完整性，已跳过同步删除", "err", guardErr)
			tracker.Emit(EventInfo, "", "数据源完整性校验未通过，已跳过同步删除: "+guardErr.Error())
		default:
			deleted, delFailed, err := syncDelete(task.TargetDir, generated, tracker, log)
			stats.Deleted = deleted
			stats.Failed += delFailed
			if err != nil {
				stats.Failed++
				log.Warn("同步删除失败", "err", err)
				tracker.Emit(EventError, task.TargetDir, "同步删除失败: "+err.Error())
			}
			tracker.SetStats(*stats)
		}
	}

	// 在伴生文件全部落盘与同步删除完成后，执行在线中文字幕自动下载（新片优先，随后按配置渐进补全存量旧资源）
	if task.AutoSubtitle.Enable && subRT != nil {
		r.fetchSubtitlesForNewVideos(ctx, task, subRT, newSubCandidates, stats, tracker, log)
		if task.AutoSubtitle.Backfill && ctx.Err() == nil {
			_ = r.BackfillSubtitles(ctx, task, subRT, BackfillOptions{
				MaxAttempts: DefaultScheduledBackfillLimit,
				ExcludeNew:  createdPaths,
			}, stats, tracker, log)
		}
	}

	sort.Strings(entries)
	return &RunResult{
		Stats:         stats,
		Baseline:      entries,
		FailedFullIDs: failedFullIDs,
	}, nil
}

// processOne 处理单个视频文件。返回本地 strm 路径与是否新写入。
func (r *Runner) processOne(ctx context.Context, src source.Source, task config.TaskConfig, item source.MediaItem, log *slog.Logger) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	local, err := localStrmPath(task, item.RelPath)
	if err != nil {
		return "", false, err
	}

	if !task.Overwrite {
		if _, err := os.Stat(local); err == nil {
			return local, false, nil
		}
	}

	content, err := src.StrmContent(ctx, item)
	if err != nil {
		return local, false, err
	}

	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return local, false, err
	}
	if err := writeFileAtomic(local, []byte(content), 0o644); err != nil {
		return local, false, err
	}
	log.Debug("生成 strm", "local", local, "content", source.SanitizeURLForLog(content))
	return local, true, nil
}

// Snapshot 递归扫描任务源，返回全部受管文件（视频 + 伴生）的排序基线条目列表与视频总数。
func (r *Runner) Snapshot(ctx context.Context, src source.Source, task config.TaskConfig) ([]string, int, error) {
	if err := src.HealthCheck(ctx); err != nil {
		return nil, 0, err
	}
	videoExts := map[string]bool{}
	for _, e := range task.Exts() {
		videoExts[e] = true
	}
	exts := map[string]bool{}
	for e := range videoExts {
		exts[e] = true
	}
	for e := range task.DownloadExts() {
		exts[e] = true
	}
	minVideoBytes := task.MinVideoSizeBytes()

	videoCount := 0
	entries := make([]string, 0)
	scanFailed, err := src.Walk(ctx, func(item source.MediaItem) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ext := strings.ToLower(path.Ext(item.Name))
		if !exts[ext] {
			return nil
		}
		if _, excluded := source.MatchExclude(item.RelPath, item.Name, task.ExcludePatterns); excluded {
			return nil
		}
		if videoExts[ext] && minVideoBytes > 0 && item.Size >= 0 && item.Size < minVideoBytes {
			return nil
		}
		entries = append(entries, fmt.Sprintf("%s:%d", item.FullID, item.Size))
		if videoExts[ext] {
			videoCount++
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if scanFailed > 0 {
		return nil, 0, fmt.Errorf("快照扫描存在 %d 个失败目录，已中止建立基线", scanFailed)
	}
	sort.Strings(entries)
	return entries, videoCount, nil
}

// downloadOne 通过 Source.OpenCompanion 获取伴生文件流并原子落盘到目标目录对应位置。
func (r *Runner) downloadOne(ctx context.Context, src source.Source, task config.TaskConfig, item source.MediaItem, log *slog.Logger) (bool, error) {
	local, err := relLocalPath(task, item.RelPath)
	if err != nil {
		return false, err
	}

	if !task.Overwrite {
		if fi, err := os.Stat(local); err == nil {
			if (item.Size >= 0 && fi.Size() == item.Size) || (item.Size < 0 && fi.Size() > 0) {
				return false, nil
			}
		}
	}

	const maxCompanionSize = 512 << 20
	if item.Size > maxCompanionSize {
		return false, fmt.Errorf("伴生文件超过 512MB 大小上限 (%d 字节)", item.Size)
	}

	rc, expectedSize, err := src.OpenCompanion(ctx, item)
	if err != nil {
		return false, err
	}
	defer func() { _ = rc.Close() }()

	if expectedSize <= 0 && item.Size > 0 {
		expectedSize = item.Size
	}
	if expectedSize > maxCompanionSize {
		return false, fmt.Errorf("伴生文件超过 512MB 大小上限 (%d 字节)", expectedSize)
	}

	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(filepath.Dir(local), filepath.Base(local)+".*.tmp")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()

	n, err := io.Copy(f, io.LimitReader(rc, maxCompanionSize))
	if err == nil {
		switch {
		case expectedSize > 0 && n != expectedSize:
			err = fmt.Errorf("下载大小不符: 期望 %d 字节，实际 %d 字节", expectedSize, n)
		case expectedSize <= 0 && n == maxCompanionSize:
			err = fmt.Errorf("源未提供文件大小且下载达到 512MB 上限，文件可能被截断")
		}
	}
	if err == nil {
		err = f.Chmod(0o644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	if err := os.Rename(tmp, local); err != nil {
		return false, err
	}
	renamed = true
	log.Debug("下载伴生文件", "local", local)
	return true, nil
}

// relLocalPath 计算条目在目标目录下的本地路径，先校验原始相对路径无目录穿越，再应用本地目录别名映射与广告前缀清洗并复核目标边界。
func relLocalPath(task config.TaskConfig, relSlash string) (string, error) {
	rawRel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(relSlash, "/")))
	if rawRel == "" || rawRel == "." || source.IsPathTraversal(rawRel) || filepath.IsAbs(rawRel) {
		return "", fmt.Errorf("非法相对路径 %q", relSlash)
	}
	relSlash = source.ResolveDirAlias(task.SourceDir, relSlash)
	if task.CleanAdNamesEnabled() {
		relSlash = source.CleanAdRelPath(relSlash)
	}
	rel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(relSlash, "/")))
	if rel == "" || rel == "." || source.IsPathTraversal(rel) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("非法相对路径 %q", relSlash)
	}
	targetRoot := filepath.Clean(task.TargetDir)
	joined := filepath.Join(targetRoot, rel)
	checkRel, err := filepath.Rel(targetRoot, joined)
	if err != nil || checkRel == "." || source.IsPathTraversal(checkRel) {
		return "", fmt.Errorf("非法相对路径 %q", relSlash)
	}
	return joined, nil
}

// localStrmPath 计算视频条目对应的本地 .strm 路径。
func localStrmPath(task config.TaskConfig, relSlash string) (string, error) {
	local, err := relLocalPath(task, relSlash)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(local, filepath.Ext(local)) + ".strm", nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// writeFileAtomic 先写唯一临时文件再改名，避免并发竞态或进程中断留下截断文件。
func writeFileAtomic(target string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	renamed = true
	return nil
}

// syncDelete 删除 targetDir 下不在 generated 集合中的 .strm 文件并清理空目录。
func syncDelete(targetDir string, generated map[string]bool, tracker *ActivityTracker, log *slog.Logger) (deleted int, failed int, err error) {
	clean := filepath.Clean(targetDir)
	if clean == "" || clean == "." || filepath.Dir(clean) == clean {
		return 0, 0, fmt.Errorf("拒绝在根目录或当前目录执行同步删除: %q", targetDir)
	}
	err = filepath.WalkDir(targetDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || strings.ToLower(filepath.Ext(p)) != ".strm" {
			return nil
		}
		if !generated[p] {
			if rmErr := os.Remove(p); rmErr != nil {
				failed++
				log.Warn("删除失败", "path", p, "err", rmErr)
				tracker.Emit(EventError, p, "删除旧 STRM 失败: "+rmErr.Error())
				return nil
			}
			deleted++
			log.Info("删除多余 strm", "path", p)
			rel := p
			if r, rErr := filepath.Rel(clean, p); rErr == nil {
				rel = filepath.ToSlash(r)
			}
			tracker.Emit(EventDeleted, rel, "远端已删除或已被新过滤规则排除")
		}
		return nil
	})
	if err != nil {
		return deleted, failed, err
	}
	cleanEmptyDirs(targetDir, log)
	return deleted, failed, nil
}

// cleanEmptyDirs 自底向上删除空目录（保留根目录）。
func cleanEmptyDirs(root string, log *slog.Logger) {
	root = filepath.Clean(root)
	if root == "" || root == "." || filepath.Dir(root) == root {
		return
	}
	var dirs []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && p != root {
			dirs = append(dirs, p)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Remove(dirs[i]); err == nil {
			log.Debug("清理空目录", "dir", dirs[i])
		}
	}
}
