package subtitle

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Candidate 表示来自迅雷或 Assrt 的单个候选字幕元数据。
type Candidate struct {
	Provider    string   // "迅雷" | "Assrt"
	ID          string   // Assrt ID 或迅雷唯一标识
	Name        string   // 候选展示名称
	ExtraName   string   // 附加文件名信息
	Format      string   // "ass" | "ssa" | "srt" | "zip"
	DownloadURL string   // 直接下载链接（Assrt 搜索阶段可留空，下载前调 detail 获取）
	Languages   []string // 语言描述，如 ["简体&英语"]、["简体"]、["繁体"]
	DurationMs  int64    // 视频时长（毫秒，0 表示未知）
	CIDMatch       bool     // CID 特征码是否完全一致
	QueriedWithCID bool     // 本次检索是否携带了真实视频 60KB CID（迅雷按视频指纹排序）
	RankIndex      int      // 在上游返回列表中的原始顺位（0 基）
	UpstreamPts int      // 上游原始评分

	Score       int      // 综合择优得分
	ScoreReason string   // 得分组成摘要（展示在 WebUI 实时明细中）
}

type parsedMediaMeta struct {
	rawBase     string
	year        string
	season      int
	episode     int
	hasEpisode  bool
	tokens      map[string]bool
	releaseTag  string // "bluray" | "web" | ""
}

var (
	reSeasonEp  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])S(\d{1,2})\s*E(\d{1,3})(?:[^a-z0-9]|$)`)
	reEpOnly    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:EP?(\d{1,3})|第\s*(\d{1,3})\s*[集话期])(?:[^a-z0-9]|$)`)
	reYear      = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)\d{2})(?:[^0-9]|$)`)
	reSplitToks = regexp.MustCompile(`[^a-zA-Z0-9\p{Han}]+`)

	trustedGroups = []string{
		"zmk", "yyets", "人人", "弯弯", "破烂熊", "ragbear", "幻樱", "风软", "frm",
		"衣柜", "远鉴", "深影", "字幕侠", "subhd", "官译", "netflix", "dsnp", "amzn",
	}
	noiseTokens = map[string]bool{
		"1080p": true, "2160p": true, "720p": true, "4k": true, "uhd": true,
		"web": true, "dl": true, "webrip": true, "bluray": true, "blu": true, "ray": true,
		"remux": true, "h264": true, "h265": true, "x264": true, "x265": true, "hevc": true,
		"avc": true, "hdr": true, "hdr10": true, "dv": true, "ddp5": true, "ddp": true,
		"dts": true, "atmos": true, "aac": true, "truehd": true, "hq": true, "60fps": true,
		"mp4": true, "mkv": true, "srt": true, "ass": true, "ssa": true, "chs": true, "cht": true, "eng": true,
	}
)

func parseMediaFilename(videoName string) parsedMediaMeta {
	base := strings.TrimSuffix(path.Base(strings.ReplaceAll(videoName, "\\", "/")), path.Ext(videoName))
	meta := parsedMediaMeta{
		rawBase: base,
		tokens:  map[string]bool{},
	}
	if m := reSeasonEp.FindStringSubmatch(base); len(m) == 3 {
		meta.season, _ = strconv.Atoi(m[1])
		meta.episode, _ = strconv.Atoi(m[2])
		meta.hasEpisode = true
	} else if m := reEpOnly.FindStringSubmatch(base); len(m) == 3 {
		epStr := m[1]
		if epStr == "" {
			epStr = m[2]
		}
		meta.episode, _ = strconv.Atoi(epStr)
		meta.hasEpisode = meta.episode > 0
	}
	if allY := reYear.FindAllStringSubmatch(base, -1); len(allY) > 0 {
		meta.year = allY[0][1]
	}
	low := strings.ToLower(base)
	switch {
	case strings.Contains(low, "bluray") || strings.Contains(low, "blu-ray") || strings.Contains(low, "remux") || strings.Contains(low, "bdmv"):
		meta.releaseTag = "bluray"
	case strings.Contains(low, "web-dl") || strings.Contains(low, "webrip") || strings.Contains(low, "amzn") || strings.Contains(low, "nf.") || strings.Contains(low, "dsnp"):
		meta.releaseTag = "web"
	}

	for _, tok := range reSplitToks.Split(low, -1) {
		if len(tok) < 2 || noiseTokens[tok] || tok == meta.year {
			continue
		}
		if reSeasonEp.MatchString(tok) {
			continue
		}
		meta.tokens[tok] = true
	}
	return meta
}

// CleanSearchQuery 从复杂压制文件名中提取干净的影片搜索词（供 Assrt 与迅雷回退搜索使用）。
func CleanSearchQuery(videoName string) string {
	base := strings.TrimSuffix(path.Base(strings.ReplaceAll(videoName, "\\", "/")), path.Ext(videoName))
	// 去除方括号广告前缀，如 [4ksj.net]、【高清影视之家...】
	clean := regexp.MustCompile(`^(\[[^\]]*\]|【[^】]*】|\([^)]*\))+`).ReplaceAllString(base, "")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		clean = base
	}

	// 若包含季集号 SxxExx，截取到 SxxExx 为止（最精准的剧集搜索词）
	if loc := reSeasonEp.FindStringIndex(clean); loc != nil {
		q := strings.ReplaceAll(clean[:loc[1]], ".", " ")
		q = strings.Join(strings.Fields(q), " ")
		if len(q) >= 3 {
			return q
		}
	}
	// 若包含年份，截取到年份为止
	if loc := reYear.FindStringSubmatchIndex(clean); loc != nil && loc[2] > 2 {
		q := strings.ReplaceAll(clean[:loc[3]], ".", " ")
		q = strings.Join(strings.Fields(q), " ")
		if len(q) >= 3 {
			return q
		}
	}
	q := strings.ReplaceAll(clean, ".", " ")
	q = strings.Join(strings.Fields(q), " ")
	if len([]rune(q)) > 48 {
		r := []rune(q)
		q = string(r[:48])
	}
	return q
}

// RankCandidates 按多维规则对候选字幕进行硬性过滤与综合打分排序（返回按得分降序的有效候选列表）。
//
// 多字幕择优核心规则：
//  1. 硬性过滤：剔除纯外语（无中文标签且非未知）、错季错集（如 S01E02 绝不匹配 S01E01）、以及正片命中的短视频/MV（<15 分钟）。
//  2. 特征码与时长对齐：CID 精确命中 (+50) > 迅雷 CID 排序基准时长对齐 ±15s (+30，偏差 >90s 扣 25 分) + 原始指纹顺位权重。
//  3. 语言偏好（默认简英双语）：简英双语 (+40) > 简体 (+30) > 繁英/繁体 (+18)；可根据用户偏好切换。
//  4. 格式偏好：ASS/SSA 特效双语字幕 (+15) > SRT 纯文本 (+10)。
//  5. 片名/年份/片源版本/口碑字幕组加权：同年份 (+15，不同年份 -35)、同片源版本 WEB-DL/BluRay (+8)、知名字幕组 (+12)。
func RankCandidates(videoName string, videoSize int64, prefer string, candidates []Candidate) []Candidate {
	if len(candidates) == 0 {
		return nil
	}
	meta := parseMediaFilename(videoName)

	// 从携带真实视频 CID 查询的迅雷首位且时长合理的候选中提取基准时长
	var refDurationMs int64
	for _, c := range candidates {
		if c.Provider == "迅雷" && c.QueriedWithCID && c.RankIndex == 0 && c.DurationMs >= 15*60*1000 {
			refDurationMs = c.DurationMs
			break
		}
	}

	scored := make([]Candidate, 0, len(candidates))
	seenURL := map[string]bool{}

	for _, c := range candidates {
		if c.DownloadURL != "" {
			key := strings.ToLower(c.DownloadURL)
			if seenURL[key] {
				continue
			}
			seenURL[key] = true
		}

		fullTitle := strings.TrimSpace(c.Name + " " + c.ExtraName)
		lowTitle := strings.ToLower(fullTitle)

		// --- 硬性淘汰 1：正片排除短视频/MV ---
		if videoSize >= 350<<20 && c.DurationMs > 0 && c.DurationMs < 15*60*1000 {
			continue
		}

		// --- 硬性淘汰 2：语言必须含中文（若上游明确标注了纯外语则直接剔除） ---
		langScore, langLabel, ok := scoreLanguage(c.Languages, lowTitle, prefer)
		if !ok {
			continue
		}

		// --- 硬性淘汰 3：剧集季集号严格一致性 ---
		epScore := 0
		if meta.hasEpisode {
			candS, candE, candHasEp := extractEpisode(fullTitle)
			if candHasEp {
				if candE != meta.episode || (meta.season > 0 && candS > 0 && candS != meta.season) {
					continue // 集号或季号不符，直接淘汰！
				}
				epScore = 65
			} else {
				epScore = -15 // 剧集搜索但候选文件名未标注集号（可能是整季压缩包，Assrt 可解压挑选）
			}
		}

		pts := 0
		var reasons []string

		// 1) CID / 时长 / 顺位分
		if c.CIDMatch {
			pts += 55
			reasons = append(reasons, "CID特征码命中+55")
		} else if c.Provider == "迅雷" {
			rankBonus := max(0, 20-c.RankIndex*3)
			if rankBonus > 0 {
				pts += rankBonus
			}
			if refDurationMs > 0 && c.DurationMs > 0 {
				diffSec := abs64(c.DurationMs-refDurationMs) / 1000
				if diffSec <= 15 {
					pts += 28
					reasons = append(reasons, "时长精准对齐+28")
				} else if diffSec > 90 {
					pts -= 25
					reasons = append(reasons, "时长偏差-25")
				}
			}
		} else {
			rankBonus := max(0, 12-c.RankIndex*2)
			pts += rankBonus
		}

		if epScore != 0 {
			pts += epScore
			if epScore > 0 {
				reasons = append(reasons, fmt.Sprintf("集号匹配+%d", epScore))
			}
		}

		// 2) 语言分
		pts += langScore
		reasons = append(reasons, fmt.Sprintf("%s+%d", langLabel, langScore))

		// 3) 格式分
		switch strings.ToLower(c.Format) {
		case "ass", "ssa":
			pts += 15
			reasons = append(reasons, "ASS特效+15")
		case "srt":
			pts += 10
			reasons = append(reasons, "SRT+10")
		case "zip":
			pts += 8
		}

		// 4) 片名核心词、年份、片源与口碑字幕组匹配
		if meta.year != "" {
			if candYears := reYear.FindAllStringSubmatch(fullTitle, -1); len(candYears) > 0 {
				yearMatched := false
				for _, ym := range candYears {
					if ym[1] == meta.year {
						yearMatched = true
						break
					}
				}
				if yearMatched {
					pts += 15
					reasons = append(reasons, "同年+15")
				} else {
					pts -= 35
					reasons = append(reasons, "年份不符-35")
				}
			}
		}

		matchedToks := 0
		for tok := range meta.tokens {
			if strings.Contains(lowTitle, tok) {
				matchedToks++
			}
		}
		if matchedToks > 0 {
			tokBonus := min(matchedToks*6, 24)
			pts += tokBonus
		}

		if meta.releaseTag == "bluray" && (strings.Contains(lowTitle, "bluray") || strings.Contains(lowTitle, "blu-ray")) {
			pts += 8
		} else if meta.releaseTag == "web" && (strings.Contains(lowTitle, "web-dl") || strings.Contains(lowTitle, "webrip")) {
			pts += 8
		}

		for _, grp := range trustedGroups {
			if strings.Contains(lowTitle, grp) {
				pts += 12
				reasons = append(reasons, "优质字幕组+12")
				break
			}
		}

		if strings.Contains(lowTitle, "机翻") || strings.Contains(lowTitle, "ai翻译") {
			pts -= 25
			reasons = append(reasons, "疑似机翻-25")
		}
		if strings.Contains(lowTitle, "forced") {
			pts -= 45
		}

		c.Score = pts
		c.ScoreReason = strings.Join(reasons, " · ")
		scored = append(scored, c)
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		return scored[i].RankIndex < scored[j].RankIndex
	})
	return scored
}

func extractEpisode(s string) (season int, episode int, ok bool) {
	if m := reSeasonEp.FindStringSubmatch(s); len(m) == 3 {
		season, _ = strconv.Atoi(m[1])
		episode, _ = strconv.Atoi(m[2])
		return season, episode, true
	}
	if m := reEpOnly.FindStringSubmatch(s); len(m) == 3 {
		epStr := m[1]
		if epStr == "" {
			epStr = m[2]
		}
		episode, _ = strconv.Atoi(epStr)
		return 0, episode, episode > 0
	}
	return 0, 0, false
}

func scoreLanguage(langs []string, lowTitle, prefer string) (int, string, bool) {
	joined := strings.ToLower(strings.Join(langs, ","))
	combined := joined + " " + lowTitle

	hasSimp := strings.Contains(combined, "简") || strings.Contains(combined, "chs") ||
		strings.Contains(combined, "zh-cn") || strings.Contains(combined, "simplified") || strings.Contains(combined, "gb")
	hasTrad := strings.Contains(combined, "繁") || strings.Contains(combined, "cht") ||
		strings.Contains(combined, "zh-tw") || strings.Contains(combined, "zh-hk") ||
		strings.Contains(combined, "traditional") || strings.Contains(combined, "big5") || strings.Contains(combined, "hong kong")
	hasEng := strings.Contains(combined, "英") || strings.Contains(combined, "eng") || strings.Contains(combined, "双语")
	hasChiGeneric := strings.Contains(combined, "中文") || strings.Contains(combined, "中字") ||
		strings.Contains(combined, "chinese") || strings.Contains(combined, ".chi.") || strings.Contains(combined, "_chi")

	// 上游明确标注了语言列表，但完全不含简/繁/中 -> 纯外语直接剔除
	if joined != "" && !hasSimp && !hasTrad && !hasChiGeneric && !strings.Contains(joined, "双语") {
		return 0, "", false
	}

	isSimpBi := (hasSimp && hasEng) || (strings.Contains(combined, "中英") && !hasTrad) || (strings.Contains(combined, "双语") && !hasTrad)
	isTradBi := hasTrad && (hasEng || strings.Contains(combined, "双语"))

	switch prefer {
	case PreferSimplified:
		switch {
		case hasSimp && !hasEng:
			return 40, "简体", true
		case isSimpBi:
			return 34, "简英双语", true
		case hasChiGeneric:
			return 26, "中文", true
		case isTradBi || hasTrad:
			return 18, "繁体", true
		default:
			return 12, "待检语言", true
		}
	case PreferTraditional:
		switch {
		case isTradBi:
			return 40, "繁英双语", true
		case hasTrad:
			return 35, "繁体", true
		case isSimpBi:
			return 26, "简英双语", true
		case hasSimp || hasChiGeneric:
			return 22, "简体", true
		default:
			return 12, "待检语言", true
		}
	default: // PreferBilingual（默认：简英双语 > 简体 > 繁英 > 繁体）
		switch {
		case isSimpBi:
			return 40, "简英双语", true
		case hasSimp:
			return 30, "简体", true
		case hasChiGeneric && hasEng:
			return 35, "中英双语", true
		case hasChiGeneric:
			return 26, "中文", true
		case isTradBi:
			return 22, "繁英双语", true
		case hasTrad:
			return 18, "繁体", true
		default:
			return 12, "待检语言", true
		}
	}
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
