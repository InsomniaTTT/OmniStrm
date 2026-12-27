package subtitle

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
)

var localSubExts = map[string]bool{
	".ass": true,
	".srt": true,
	".ssa": true,
	".sub": true,
}

// FetchRequest 描述单部视频（或单个 .strm 条目）的在线中文字幕匹配请求。
type FetchRequest struct {
	LocalStrmPath     string                 // 本地 .strm（或视频）绝对路径，字幕将写入同目录下同名前缀
	StreamTarget      string                 // .strm 指向的目标（http(s):// 直链或本地视频路径）
	VideoName         string                 // 原始视频文件名（如 Movie.2024.2160p.mkv）；留空时取 LocalStrmPath 文件名
	KnownSize         int64                  // 已知视频体积（字节）；未知传 0，HTTP Range 会自动解析真实体积
	MinVideoSizeBytes int64                  // 最小视频体积过滤阈值（字节）；发现实际体积小于此值则跳过搜字幕
	Prefer            string                 // 语言偏好：bilingual（默认）| simplified | traditional
	UserAgent         string                 // 访问 115/OpenList 直链所用 UA
	HTTPAuth          *config.HTTPAuthConfig // 可选 HTTP 鉴权
	AssrtToken        string                 // 可选 Assrt API Token（留空仅使用免配置迅雷源）
}

// FetchResult 返回成功匹配并落盘的字幕详情，供统计与 WebUI 实时明细展示。
type FetchResult struct {
	SavedPath   string // 落盘后的本地字幕完整路径
	Provider    string // "迅雷" | "Assrt"
	SourceName  string // 命中的上游字幕标题
	Format      string // "ass" | "ssa" | "srt"
	LangTag     string // "zh-CN" | "zh-TW"
	IsBilingual bool   // 是否双语字幕
	CueCount    int    // 有效台词行数
	Score       int    // 多维择优总分
	ScoreReason string // 得分理由摘要
	CIDComputed bool   // 是否成功计算了 60KB 特征码
}

// Summary 返回适合在 WebUI 实时事件流中展示的一行摘要。
func (r *FetchResult) Summary() string {
	if r == nil {
		return ""
	}
	lang := "简体中文"
	switch {
	case r.LangTag == "zh-TW" && r.IsBilingual:
		lang = "繁英双语"
	case r.LangTag == "zh-TW":
		lang = "繁体中文"
	case r.IsBilingual:
		lang = "简英双语"
	}
	cidNote := ""
	if r.CIDComputed {
		cidNote = "60KB特征码 · "
	}
	return fmt.Sprintf("%s · %s%s %s · %d行 · 评分 %d (%s)",
		r.Provider, cidNote, lang, strings.ToUpper(r.Format), r.CueCount, r.Score, r.ScoreReason)
}

// Fetcher 协调远程 60KB Range 限速抽样、多源字幕检索、评分排序、编码校验转 UTF-8 与原子落盘。
type Fetcher struct {
	mediaClient *http.Client
	thunder     *ThunderClient
	assrt       *AssrtClient

	rateMu     sync.Mutex
	waitDur    time.Duration
	lastRangeT time.Time
}

// NewFetcher 创建字幕抓取器。mediaClient 用于读取视频 60KB Range，apiClient 用于访问迅雷/Assrt 接口。
func NewFetcher(mediaClient, apiClient *http.Client, waitMs int) *Fetcher {
	if mediaClient == nil {
		mediaClient = &http.Client{Timeout: 30 * time.Second}
	}
	if apiClient == nil {
		apiClient = &http.Client{Timeout: 20 * time.Second}
	}
	if waitMs < 0 {
		waitMs = 0
	}
	return &Fetcher{
		mediaClient: mediaClient,
		thunder:     NewThunderClient(apiClient),
		assrt:       NewAssrtClient(apiClient),
		waitDur:     time.Duration(waitMs) * time.Millisecond,
	}
}

func (f *Fetcher) throttleRange(ctx context.Context) error {
	if f.waitDur <= 0 {
		return nil
	}
	f.rateMu.Lock()
	now := time.Now()
	var sleepDur time.Duration
	if !f.lastRangeT.IsZero() {
		if elapsed := now.Sub(f.lastRangeT); elapsed < f.waitDur {
			sleepDur = f.waitDur - elapsed
		}
	}
	f.lastRangeT = now.Add(sleepDur)
	f.rateMu.Unlock()

	if sleepDur <= 0 {
		return nil
	}
	timer := time.NewTimer(sleepDur)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// FetchBest 为单个视频匹配最佳中文字幕并原子落盘为 <videoBase>.<zh-CN|zh-TW>.<ass|srt>。
// 若所有候选均未命中或未通过正文质量校验，返回 (nil, nil) 表示“暂无可用中文字幕”（非系统故障）。
func (f *Fetcher) FetchBest(ctx context.Context, req FetchRequest) (*FetchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.LocalStrmPath) == "" {
		return nil, fmt.Errorf("本地目标路径为空")
	}

	videoName := strings.TrimSpace(req.VideoName)
	if videoName == "" {
		base := strings.TrimSuffix(filepath.Base(req.LocalStrmPath), filepath.Ext(req.LocalStrmPath))
		videoName = base + ".mkv"
	}
	prefer := strings.TrimSpace(req.Prefer)
	if prefer == "" {
		prefer = PreferBilingual
	}

	// 1. 计算 60KB 视频 CID 特征码与真实文件大小（失败时降级为纯文件名匹配，不中断流程）
	var cid string
	videoSize := req.KnownSize
	target := strings.TrimSpace(req.StreamTarget)
	if config.IsHTTPPrefix(target) {
		if err := f.throttleRange(ctx); err != nil {
			return nil, err
		}
		if c, total, cidErr := ComputeRemoteCID(ctx, f.mediaClient, target, req.UserAgent, req.HTTPAuth, req.KnownSize); cidErr == nil {
			cid = c
			if total > 0 {
				videoSize = total
			}
		}
	} else if target != "" && filepath.IsAbs(target) {
		if c, total, cidErr := ComputeFileCID(target); cidErr == nil {
			cid = c
			if total > 0 {
				videoSize = total
			}
		}
	}

	// 1.5 体积护栏：若实际视频体积低于任务的最小正片体积阈值，直接跳过不搜字幕（防止旧版遗留广告/样片误配）
	if req.MinVideoSizeBytes > 0 && videoSize > 0 && videoSize < req.MinVideoSizeBytes {
		return nil, nil
	}

	// 纯数字无意义文件名（如 00371.m2ts）禁止模糊文件名检索，必须存在 60KB CID 且仅允许 CID 精确命中
	numericOnly := isNumericOnlyStem(videoName)
	if numericOnly && cid == "" {
		return nil, nil
	}

	// 2. 检索迅雷特征码/文件名候选，按多维评分降序择优并逐个做正文解码与行数/时间轴校验
	var searchErrs []string
	thunderCands, tErr := f.thunder.Search(ctx, cid, videoName)
	if tErr != nil {
		searchErrs = append(searchErrs, "迅雷: "+tErr.Error())
	}
	rankedThunder := RankCandidates(videoName, videoSize, prefer, thunderCands)
	if numericOnly {
		rankedThunder = filterStrictCIDMatches(rankedThunder)
	}
	if res, err := f.tryCandidates(ctx, req, rankedThunder, videoName, videoSize, prefer, cid != "", 4); err != nil || res != nil {
		return res, err
	}

	// 3. 若迅雷未命中合格中文字幕且配置了 Assrt Token，自动启用 Assrt 二级兜底检索（含 ZIP 解压选集；纯数字名不查 Assrt）
	if !numericOnly && strings.TrimSpace(req.AssrtToken) != "" {
		assrtCands, aErr := f.assrt.Search(ctx, req.AssrtToken, videoName)
		if aErr != nil {
			searchErrs = append(searchErrs, "Assrt: "+aErr.Error())
		}
		rankedAssrt := RankCandidates(videoName, videoSize, prefer, assrtCands)
		if res, err := f.tryCandidates(ctx, req, rankedAssrt, videoName, videoSize, prefer, cid != "", 3); err != nil || res != nil {
			return res, err
		}
	}

	if len(searchErrs) > 0 && len(thunderCands) == 0 {
		return nil, fmt.Errorf("%s", strings.Join(searchErrs, "; "))
	}
	return nil, nil
}

func (f *Fetcher) tryCandidates(
	ctx context.Context,
	req FetchRequest,
	ranked []Candidate,
	videoName string,
	videoSize int64,
	prefer string,
	cidComputed bool,
	maxTries int,
) (*FetchResult, error) {
	limit := min(len(ranked), maxTries)
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cand := ranked[i]
		var raw []byte
		var hintFmt = cand.Format
		var dlErr error

		if cand.Provider == "Assrt" {
			raw, hintFmt, dlErr = f.assrt.Download(ctx, req.AssrtToken, cand, videoName, prefer)
		} else {
			raw, dlErr = f.thunder.Download(ctx, cand.DownloadURL)
		}
		if dlErr != nil {
			continue
		}

		validated, valErr := DecodeAndValidate(raw, hintFmt, videoSize)
		if valErr != nil {
			continue
		}

		langTag := resolveFinalLangTag(validated, cand)
		isBi := validated.IsBilingual || candidateMarkedBilingual(cand)
		baseNoExt := strings.TrimSuffix(req.LocalStrmPath, filepath.Ext(req.LocalStrmPath))
		savePath := fmt.Sprintf("%s.%s.%s", baseNoExt, langTag, validated.Format)

		if err := writeSubtitleAtomic(savePath, validated.Content); err != nil {
			return nil, fmt.Errorf("写入字幕文件失败: %w", err)
		}
		return &FetchResult{
			SavedPath:   savePath,
			Provider:    cand.Provider,
			SourceName:  cand.Name,
			Format:      validated.Format,
			LangTag:     langTag,
			IsBilingual: isBi,
			CueCount:    validated.CueCount,
			Score:       cand.Score,
			ScoreReason: cand.ScoreReason,
			CIDComputed: cidComputed,
		}, nil
	}
	return nil, nil
}

func resolveFinalLangTag(v *ValidatedSubtitle, cand Candidate) string {
	if v.LangTag == "zh-TW" {
		return "zh-TW"
	}
	combined := strings.ToLower(strings.Join(cand.Languages, ",") + " " + cand.Name + " " + cand.ExtraName)
	hasSimp := strings.Contains(combined, "简") || strings.Contains(combined, "chs") || strings.Contains(combined, "zh-cn")
	hasTrad := strings.Contains(combined, "繁") || strings.Contains(combined, "cht") || strings.Contains(combined, "zh-tw") || strings.Contains(combined, "big5")
	if hasTrad && !hasSimp {
		return "zh-TW"
	}
	return "zh-CN"
}

func candidateMarkedBilingual(cand Candidate) bool {
	combined := strings.ToLower(strings.Join(cand.Languages, ",") + " " + cand.Name + " " + cand.ExtraName)
	return strings.Contains(combined, "双语") || strings.Contains(combined, "中英") ||
		(strings.Contains(combined, "英") && (strings.Contains(combined, "简") || strings.Contains(combined, "繁")))
}

// HasLocalSubtitle 检查指定 .strm（或视频）同目录及 Subs/Subtitles 子目录下是否已存在匹配该视频文件名前缀的外挂字幕。
// 采用严格的边界前缀匹配（完全同名，或后跟 "." / "_非数字" / "-非数字"），确保多集电视剧目录中 Ep1 绝不会误把 Ep10 的字幕当成自己的字幕。
func HasLocalSubtitle(strmOrVideoPath string) bool {
	dir := filepath.Dir(strmOrVideoPath)
	base := strings.TrimSuffix(filepath.Base(strmOrVideoPath), filepath.Ext(strmOrVideoPath))
	if base == "" {
		return false
	}
	lowBase := strings.ToLower(base)

	checkDirs := []string{
		dir,
		filepath.Join(dir, "Subs"),
		filepath.Join(dir, "subs"),
		filepath.Join(dir, "Subtitles"),
		filepath.Join(dir, "subtitles"),
	}
	for _, d := range checkDirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if !localSubExts[ext] {
				continue
			}
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			if matchesVideoStem(strings.ToLower(stem), lowBase) {
				if fi, statErr := e.Info(); statErr == nil && fi.Size() >= 32 {
					return true
				}
			}
		}
	}
	return false
}

func matchesVideoStem(lowSubStem, lowVideoBase string) bool {
	if lowSubStem == lowVideoBase {
		return true
	}
	if !strings.HasPrefix(lowSubStem, lowVideoBase) {
		return false
	}
	rest := lowSubStem[len(lowVideoBase):]
	if strings.HasPrefix(rest, ".") {
		return true
	}
	if (strings.HasPrefix(rest, "_") || strings.HasPrefix(rest, "-")) && len(rest) >= 2 {
		next := rest[1]
		if next < '0' || next > '9' {
			return true
		}
	}
	return false
}

func isNumericOnlyStem(videoName string) bool {
	stem := strings.TrimSpace(strings.TrimSuffix(filepath.Base(videoName), filepath.Ext(videoName)))
	if stem == "" {
		return false
	}
	for i := 0; i < len(stem); i++ {
		if stem[i] < '0' || stem[i] > '9' {
			return false
		}
	}
	return true
}

func filterStrictCIDMatches(cands []Candidate) []Candidate {
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if c.CIDMatch {
			out = append(out, c)
		}
	}
	return out
}

func writeSubtitleAtomic(target string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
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
	if err := f.Chmod(0o644); err != nil {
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
