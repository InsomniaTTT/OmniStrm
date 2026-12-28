package strm

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"strm-gen/internal/config"
	"strm-gen/internal/source"
	"strm-gen/internal/subtitle"
)

// DefaultScheduledBackfillLimit 每次常规扫描顺带渐进补全存量旧资源的最大尝试条数，
// 避免首次开启时单次定时任务耗时过长；手动点击「补全字幕」不受此限制。
const DefaultScheduledBackfillLimit = 30

// SubtitleMissStore 记录近期在线检索未找到合格字幕的相对路径冷却状态，防止对无字幕冷门片重复请求 115 直链。
type SubtitleMissStore interface {
	ShouldSkip(relStrmPath string, retryDays int) bool
	RecordMiss(relStrmPath string)
	ClearHit(relStrmPath string)
}

// SubtitleRuntime 聚合单次任务执行在线字幕匹配所需的运行时客户端、限速配置与冷却缓存。
type SubtitleRuntime struct {
	MediaClient  *http.Client
	APIClient    *http.Client
	GlobalCfg    config.SubtitleGlobalConfig
	AlistBaseURL string
	UserAgent    string
	MissStore    SubtitleMissStore
}

type pendingSubItem struct {
	localStrm string
	relStrm   string
	videoName string
	knownSize int64
}

func (rt *SubtitleRuntime) buildFetcher() *subtitle.Fetcher {
	var globalCfg config.SubtitleGlobalConfig
	var mediaHC, apiHC *http.Client
	if rt != nil {
		globalCfg = rt.GlobalCfg
		mediaHC = rt.MediaClient
		apiHC = rt.APIClient
	}
	return subtitle.NewFetcher(mediaHC, apiHC, globalCfg.EffectiveWaitMs())
}

// rewriteInternalAlistURL 若任务配置了外网 public_url，在容器内部做 60KB Range 抽样时优先回写为内网 alist.base_url，避免公网回环失败。
func (rt *SubtitleRuntime) rewriteInternalAlistURL(task config.TaskConfig, streamTarget string) string {
	if rt == nil || task.EffectiveSourceType() != config.SourceOpenList {
		return streamTarget
	}
	pub := strings.TrimRight(strings.TrimSpace(task.PublicURL), "/")
	base := strings.TrimRight(strings.TrimSpace(rt.AlistBaseURL), "/")
	if pub != "" && base != "" && !strings.EqualFold(pub, base) && strings.HasPrefix(streamTarget, pub+"/d/") {
		return base + streamTarget[len(pub):]
	}
	return streamTarget
}

func (r *Runner) fetchSubtitlesForNewVideos(
	ctx context.Context,
	task config.TaskConfig,
	rt *SubtitleRuntime,
	items []pendingSubItem,
	stats *Stats,
	tracker *ActivityTracker,
	log *slog.Logger,
) {
	if len(items) == 0 || !task.AutoSubtitle.Enable || rt == nil {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].relStrm < items[j].relStrm
	})

	// 先过滤掉蓝光/DVD 原盘碎片目录以及伴生下载已落盘外挂字幕的条目（纯本地磁盘检查）
	need := make([]pendingSubItem, 0, len(items))
	for _, it := range items {
		if isDiscStreamPath(it.relStrm) {
			continue
		}
		if !subtitle.HasLocalSubtitle(it.localStrm) {
			need = append(need, it)
		}
	}
	if len(need) == 0 {
		return
	}

	tracker.Emit(EventInfo, "", fmt.Sprintf("检测到 %d 部新入库视频缺少伴生字幕，开始在线匹配中文字幕...", len(need)))
	fetcher := rt.buildFetcher()
	prefer := task.AutoSubtitle.EffectivePrefer()
	ua := rt.UserAgent
	if ua == "" {
		ua = config.DefaultUserAgent
	}

	for idx, it := range need {
		if err := ctx.Err(); err != nil {
			return
		}
		if subtitle.HasLocalSubtitle(it.localStrm) {
			continue
		}
		tracker.SetCurrentDir(fmt.Sprintf("字幕匹配 [%d/%d] %s", idx+1, len(need), it.relStrm))
		streamTarget := readStrmTarget(it.localStrm)
		probeTarget := rt.rewriteInternalAlistURL(task, streamTarget)

		res, err := fetcher.FetchBest(ctx, subtitle.FetchRequest{
			LocalStrmPath:     it.localStrm,
			StreamTarget:      probeTarget,
			VideoName:         it.videoName,
			KnownSize:         it.knownSize,
			MinVideoSizeBytes: task.MinVideoSizeBytes(),
			Prefer:            prefer,
			UserAgent:         ua,
			HTTPAuth:          task.HTTPAuth,
			AssrtToken:        rt.GlobalCfg.AssrtToken,
		})
		if err != nil {
			log.Warn("新片在线字幕检索异常", "strm", it.relStrm, "err", err)
			tracker.Emit(EventSubMiss, it.relStrm, "在线字幕源请求异常: "+err.Error())
			continue
		}
		if res == nil {
			if rt.MissStore != nil {
				rt.MissStore.RecordMiss(it.relStrm)
			}
			tracker.Emit(EventSubMiss, it.relStrm, "未找到通过质量校验的中文字幕")
			continue
		}

		if rt.MissStore != nil {
			rt.MissStore.ClearHit(it.relStrm)
		}
		stats.SubDownloaded++
		tracker.SetStats(*stats)
		subRel := relDisplayPath(task.TargetDir, res.SavedPath)
		tracker.Emit(EventSubFetched, subRel, res.Summary())
		log.Info("已匹配下载中文字幕", "sub", subRel, "provider", res.Provider, "score", res.Score)
	}
}

// BackfillOptions 控制存量本地 .strm 字幕补全行为。
type BackfillOptions struct {
	MaxAttempts int  // 本次最多发起在线匹配的缺失条数；0 表示不限（全量补全）
	ForceRetry  bool // 是否忽略未命中冷却缓存强制重试全部缺字幕条目
	ExcludeNew  map[string]bool
}

// BackfillSubtitles 扫描本地 TargetDir 下全部存量 .strm 文件（零网盘列目录请求），
// 找出缺少本地外挂字幕的旧资源并按限速策略逐一在线匹配补全中文字幕。
func (r *Runner) BackfillSubtitles(
	ctx context.Context,
	task config.TaskConfig,
	rt *SubtitleRuntime,
	opts BackfillOptions,
	stats *Stats,
	tracker *ActivityTracker,
	log *slog.Logger,
) error {
	if rt == nil {
		return fmt.Errorf("字幕运行时未初始化")
	}
	if stats == nil {
		stats = &Stats{}
	}
	targetRoot := filepath.Clean(task.TargetDir)
	if _, err := os.Stat(targetRoot); err != nil {
		if os.IsNotExist(err) {
			tracker.Emit(EventInfo, task.TargetDir, "本地 STRM 目录尚不存在，无需补全存量字幕")
			return nil
		}
		return err
	}

	var missing []pendingSubItem
	totalStrm := 0
	alreadyHaveSub := 0
	discSkipped := 0
	cooldownSkipped := 0
	retryDays := task.AutoSubtitle.EffectiveRetryDays()

	walkErr := filepath.WalkDir(targetRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".strm") {
			return nil
		}
		rel, rErr := filepath.Rel(targetRoot, p)
		if rErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if _, excluded := source.MatchExclude(relSlash, d.Name(), task.ExcludePatterns); excluded {
			return nil
		}
		if opts.ExcludeNew != nil && opts.ExcludeNew[p] {
			return nil
		}

		totalStrm++
		if isDiscStreamPath(relSlash) {
			discSkipped++
			return nil
		}
		if subtitle.HasLocalSubtitle(p) {
			alreadyHaveSub++
			return nil
		}
		if !opts.ForceRetry && rt.MissStore != nil && rt.MissStore.ShouldSkip(relSlash, retryDays) {
			cooldownSkipped++
			return nil
		}
		missing = append(missing, pendingSubItem{
			localStrm: p,
			relStrm:   relSlash,
		})
		return nil
	})
	if walkErr != nil {
		return walkErr
	}

	sort.Slice(missing, func(i, j int) bool {
		return missing[i].relStrm < missing[j].relStrm
	})

	// 若是独立字幕补全任务（stats.Scanned 尚未由目录扫描填充），把本地存量盘点结果同步到统计卡片
	standalone := stats.Scanned == 0 && stats.DirsScanned == 0
	if standalone {
		stats.Scanned = totalStrm
		stats.Skipped = alreadyHaveSub + discSkipped + cooldownSkipped
		tracker.SetStats(*stats)
	}

	discNote := ""
	if discSkipped > 0 {
		discNote = fmt.Sprintf("，跳过蓝光/DVD 原盘碎片 %d 个", discSkipped)
	}
	if len(missing) == 0 {
		if totalStrm > 0 {
			msg := fmt.Sprintf("本地共 %d 部 STRM：已有外挂字幕 %d 部%s", totalStrm, alreadyHaveSub, discNote)
			if cooldownSkipped > 0 {
				msg += fmt.Sprintf("，%d 部近期未找到字幕处于 %d 天冷却期（无需重复请求 115）", cooldownSkipped, retryDays)
			}
			tracker.Emit(EventInfo, "", msg)
		}
		return nil
	}

	toProcess := missing
	cappedNote := ""
	if opts.MaxAttempts > 0 && len(toProcess) > opts.MaxAttempts {
		toProcess = toProcess[:opts.MaxAttempts]
		cappedNote = fmt.Sprintf("（本次常规运行渐进补全前 %d 部，其余将在后续运行或点击「补全字幕」时继续）", opts.MaxAttempts)
	}
	tracker.Emit(EventInfo, "", fmt.Sprintf(
		"存量字幕盘点：共 %d 部 STRM，已有字幕 %d 部%s，冷却跳过 %d 部，待补全 %d 部%s",
		totalStrm, alreadyHaveSub, discNote, cooldownSkipped, len(missing), cappedNote,
	))

	fetcher := rt.buildFetcher()
	prefer := task.AutoSubtitle.EffectivePrefer()
	ua := rt.UserAgent
	if ua == "" {
		ua = config.DefaultUserAgent
	}

	for idx, it := range toProcess {
		if err := ctx.Err(); err != nil {
			return err
		}
		if subtitle.HasLocalSubtitle(it.localStrm) {
			continue
		}
		tracker.SetCurrentDir(fmt.Sprintf("补全字幕 [%d/%d] %s", idx+1, len(toProcess), it.relStrm))
		streamTarget := readStrmTarget(it.localStrm)
		if streamTarget == "" {
			continue
		}
		videoName := inferVideoNameFromStrm(it.localStrm, streamTarget)
		probeTarget := rt.rewriteInternalAlistURL(task, streamTarget)

		res, err := fetcher.FetchBest(ctx, subtitle.FetchRequest{
			LocalStrmPath:     it.localStrm,
			StreamTarget:      probeTarget,
			VideoName:         videoName,
			MinVideoSizeBytes: task.MinVideoSizeBytes(),
			Prefer:            prefer,
			UserAgent:         ua,
			HTTPAuth:          task.HTTPAuth,
			AssrtToken:        rt.GlobalCfg.AssrtToken,
		})
		if err != nil {
			log.Warn("存量资源字幕检索异常", "strm", it.relStrm, "err", err)
			tracker.Emit(EventSubMiss, it.relStrm, "字幕源请求异常: "+err.Error())
			continue
		}
		if res == nil {
			if rt.MissStore != nil {
				rt.MissStore.RecordMiss(it.relStrm)
			}
			tracker.Emit(EventSubMiss, it.relStrm, fmt.Sprintf("暂未找到合格中文字幕（已记入 %d 天冷却）", retryDays))
			continue
		}

		if rt.MissStore != nil {
			rt.MissStore.ClearHit(it.relStrm)
		}
		stats.SubDownloaded++
		tracker.SetStats(*stats)
		subRel := relDisplayPath(targetRoot, res.SavedPath)
		tracker.Emit(EventSubFetched, subRel, res.Summary())
		log.Info("存量资源补全中文字幕成功", "sub", subRel, "provider", res.Provider, "score", res.Score)
	}
	return nil
}

// isDiscStreamPath 判断相对路径是否属于蓝光 BDMV/STREAM 或 DVD VIDEO_TS 原盘零碎流目录。
// 原盘通常已内封 PGS/VOBSUB 字幕，且无缝分支会拆出几十个纯数字 m2ts 片段，跳过可避免浪费 115 请求与纯数字文件名误配。
func isDiscStreamPath(relSlash string) bool {
	low := "/" + strings.ToLower(strings.TrimLeft(relSlash, "/"))
	return strings.Contains(low, "/bdmv/stream/") || strings.Contains(low, "/video_ts/")
}

func readStrmTarget(localStrmPath string) string {
	raw, err := os.ReadFile(localStrmPath)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.TrimPrefix(string(raw), "\uFEFF"))
	if idx := strings.IndexAny(line, "\r\n"); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	return line
}

func inferVideoNameFromStrm(localStrmPath, streamTarget string) string {
	if config.IsHTTPPrefix(streamTarget) {
		if u, err := url.Parse(streamTarget); err == nil && u.Path != "" {
			if unescaped, uErr := url.PathUnescape(path.Base(u.Path)); uErr == nil && unescaped != "" && unescaped != "/" {
				if ext := strings.ToLower(path.Ext(unescaped)); ext != "" && ext != ".strm" {
					return source.CleanAdSegment(unescaped, true)
				}
			}
		}
	} else if streamTarget != "" {
		base := filepath.Base(streamTarget)
		if ext := strings.ToLower(filepath.Ext(base)); ext != "" && ext != ".strm" {
			return source.CleanAdSegment(base, true)
		}
	}
	stem := strings.TrimSuffix(filepath.Base(localStrmPath), filepath.Ext(localStrmPath))
	return source.CleanAdSegment(stem, false) + ".mkv"
}

func relDisplayPath(rootDir, fullPath string) string {
	if r, err := filepath.Rel(filepath.Clean(rootDir), fullPath); err == nil {
		return filepath.ToSlash(r)
	}
	return filepath.ToSlash(fullPath)
}
