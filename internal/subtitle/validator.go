// Package subtitle 实现面向 .strm 与本地媒体的远程 HTTP Range 特征码计算、
// 迅雷/Assrt 多源中文字幕检索、多维评分择优以及多编码自动转 UTF-8 校验落盘。
package subtitle

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	xunicode "golang.org/x/text/encoding/unicode"
)

// LangPrefer 定义多字幕候选时的语言优先级偏好。
const (
	PreferBilingual  = "bilingual"   // 简英双语 > 简体 > 繁英/繁体（默认）
	PreferSimplified = "simplified"  // 简体 > 简英双语 > 繁体
	PreferTraditional = "traditional" // 繁体/繁英 > 简英双语 > 简体
)

// ValidatedSubtitle 表示通过正文校验并统一转码为 UTF-8 的字幕内容。
type ValidatedSubtitle struct {
	Content      []byte // 标准 UTF-8 字节（无乱码）
	Format       string // "ass" | "ssa" | "srt"
	LangTag      string // "zh-CN" | "zh-TW"
	IsBilingual  bool   // 正文或标签确认为双语
	CueCount     int    // 有效时间轴/对白行数
	MaxTimestamp int64  // 最大字幕时间戳（毫秒），0 表示未解析出
	Encoding     string // 原始编码名称
}

var (
	reSRTTime = regexp.MustCompile(`(\d{1,2}):(\d{2}):(\d{2})[,.](\d{1,3})\s*-->\s*(\d{1,2}):(\d{2}):(\d{2})[,.](\d{1,3})`)
	reASSTime = regexp.MustCompile(`(?i)Dialogue:\s*\d+,(\d{1,2}):(\d{2}):(\d{2})\.(\d{1,3}),(\d{1,2}):(\d{2}):(\d{2})\.(\d{1,3}),`)
	reASSTags = regexp.MustCompile(`\{[^}]*\}`)
)

// DecodeAndValidate 识别原始字幕编码并无损转换为 UTF-8，同时校验格式合法性、中文字符占比、台词行数与时间跨度。
// 若 videoSize >= 300MB（正片长度），自动拦截台词过少（如 Forced 仅牌匾字幕、几行测试广告）或总时长过短（如同名 3 分钟 MV 歌词）的伪劣字幕。
func DecodeAndValidate(raw []byte, hintFormat string, videoSize int64) (*ValidatedSubtitle, error) {
	if len(raw) < 32 {
		return nil, fmt.Errorf("字幕文件过小 (%d 字节)", len(raw))
	}
	if (raw[0] == 'P' && raw[1] == 'K') || bytes.HasPrefix(raw, []byte("Rar!\x1a\x07")) {
		return nil, fmt.Errorf("未解压的压缩包数据")
	}

	text, encName, err := decodeToUTF8(raw)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(text, "\uFEFF"))
	if strings.HasPrefix(trimmed, "<!DOCTYPE") || strings.HasPrefix(trimmed, "<html") || strings.HasPrefix(trimmed, "{\"") {
		return nil, fmt.Errorf("响应内容为错误网页或 JSON 而非字幕")
	}

	format := detectSubtitleFormat(trimmed, hintFormat)
	if format == "" {
		return nil, fmt.Errorf("无法识别有效的 SRT/ASS/SSA 字幕结构")
	}

	cues, maxMs := parseCueStats(trimmed, format)
	minCues := 15
	if videoSize >= 300<<20 {
		minCues = 45 // 正片至少 45 行对白，过滤 Forced 仅牌匾字幕与广告假字幕
	}
	if cues < minCues {
		return nil, fmt.Errorf("有效台词仅 %d 行（低于阈值 %d 行，疑似残缺或 Forced 强制字幕）", cues, minCues)
	}
	if videoSize >= 350<<20 && maxMs > 0 && maxMs < 15*60*1000 {
		return nil, fmt.Errorf("字幕最大时间轴仅 %.1f 分钟，与正片体积不匹配（疑似同名短视频/MV）", float64(maxMs)/60000.0)
	}

	hanCount, latinWords := countLanguageChars(trimmed, format)
	if hanCount < 20 {
		return nil, fmt.Errorf("中文字数过少 (%d 字)，非有效中文字幕", hanCount)
	}

	isBilingual := latinWords >= cues/3 && latinWords >= 25
	langTag := "zh-CN"
	if strings.EqualFold(encName, "Big5") {
		langTag = "zh-TW"
	}

	return &ValidatedSubtitle{
		Content:      []byte(trimmed + "\n"),
		Format:       format,
		LangTag:      langTag,
		IsBilingual:  isBilingual,
		CueCount:     cues,
		MaxTimestamp: maxMs,
		Encoding:     encName,
	}, nil
}

func decodeToUTF8(data []byte) (string, string, error) {
	// 1. BOM 精确识别
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		body := data[3:]
		if utf8.Valid(body) {
			return string(body), "UTF-8-BOM", nil
		}
	}
	if bytes.HasPrefix(data, []byte{0xFF, 0xFE}) {
		dec := xunicode.UTF16(xunicode.LittleEndian, xunicode.UseBOM).NewDecoder()
		if out, err := dec.Bytes(data); err == nil && utf8.Valid(out) {
			return string(out), "UTF-16LE", nil
		}
	}
	if bytes.HasPrefix(data, []byte{0xFE, 0xFF}) {
		dec := xunicode.UTF16(xunicode.BigEndian, xunicode.UseBOM).NewDecoder()
		if out, err := dec.Bytes(data); err == nil && utf8.Valid(out) {
			return string(out), "UTF-16BE", nil
		}
	}

	// 2. 无 BOM UTF-16 启发式检测（含大量 NUL 字节）
	if bytes.IndexByte(data[:min(len(data), 512)], 0x00) >= 0 {
		if len(data)%2 == 0 {
			if out, err := xunicode.UTF16(xunicode.LittleEndian, xunicode.IgnoreBOM).NewDecoder().Bytes(data); err == nil && hasSubtitleKeywords(string(out)) {
				return string(out), "UTF-16LE", nil
			}
			if out, err := xunicode.UTF16(xunicode.BigEndian, xunicode.IgnoreBOM).NewDecoder().Bytes(data); err == nil && hasSubtitleKeywords(string(out)) {
				return string(out), "UTF-16BE", nil
			}
		}
	}

	// 3. 严格 UTF-8
	if utf8.Valid(data) {
		return string(data), "UTF-8", nil
	}

	// 4. GB18030 / GBK 与 Big5 自动回退并对比有效汉字数
	gbOut, gbErr := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
	b5Out, b5Err := traditionalchinese.Big5.NewDecoder().Bytes(data)

	switch {
	case gbErr == nil && b5Err != nil:
		return string(gbOut), "GB18030", nil
	case b5Err == nil && gbErr != nil:
		return string(b5Out), "Big5", nil
	case gbErr == nil && b5Err == nil:
		// Big5 无效序列较少时对比常见中文标点/汉字自然度，默认优先 GB18030
		if scoreCommonChinese(string(b5Out)) > scoreCommonChinese(string(gbOut))+30 {
			return string(b5Out), "Big5", nil
		}
		return string(gbOut), "GB18030", nil
	}
	return "", "", fmt.Errorf("无法识别字幕字符编码（非有效 UTF-8 / UTF-16 / GB18030 / Big5）")
}

func hasSubtitleKeywords(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "-->") || strings.Contains(low, "[script info]") || strings.Contains(low, "dialogue:")
}

var commonChars = "的了是在我有他这为之大来以个中上们到说国和地也子时道出而要于就下得可你年生自会那后能对着事其里所去行过家十用发天如然作方成者多日都三小军二无同么经法当起与好看学进种将还分此心前面又定见只主没公从"

func scoreCommonChinese(s string) int {
	score := 0
	for _, r := range s {
		if r == utf8.RuneError {
			score -= 5
			continue
		}
		if strings.ContainsRune(commonChars, r) {
			score++
		}
	}
	return score
}

func detectSubtitleFormat(text, hint string) string {
	low := strings.ToLower(text)
	if strings.Contains(low, "[script info]") || strings.Contains(low, "\ndialogue:") || strings.HasPrefix(low, "dialogue:") {
		if strings.EqualFold(strings.TrimPrefix(hint, "."), "ssa") {
			return "ssa"
		}
		return "ass"
	}
	if strings.Contains(low, "-->") {
		return "srt"
	}
	return ""
}

func parseCueStats(text, format string) (cues int, maxMs int64) {
	if format == "ass" || format == "ssa" {
		matches := reASSTime.FindAllStringSubmatch(text, -1)
		cues = len(matches)
		for _, m := range matches {
			endMs := hmsToMs(m[5], m[6], m[7], m[8], true)
			if endMs > maxMs {
				maxMs = endMs
			}
		}
		return cues, maxMs
	}
	matches := reSRTTime.FindAllStringSubmatch(text, -1)
	cues = len(matches)
	for _, m := range matches {
		endMs := hmsToMs(m[5], m[6], m[7], m[8], false)
		if endMs > maxMs {
			maxMs = endMs
		}
	}
	return cues, maxMs
}

func hmsToMs(hStr, mStr, sStr, fracStr string, centi bool) int64 {
	h, _ := strconv.ParseInt(hStr, 10, 64)
	m, _ := strconv.ParseInt(mStr, 10, 64)
	s, _ := strconv.ParseInt(sStr, 10, 64)
	f, _ := strconv.ParseInt(fracStr, 10, 64)
	if centi && len(fracStr) == 2 {
		f *= 10
	} else if len(fracStr) == 1 {
		f *= 100
	} else if len(fracStr) == 2 {
		f *= 10
	}
	return ((h*3600+m*60+s)*1000 + f)
}

func countLanguageChars(text, format string) (hanCount int, latinWords int) {
	body := text
	if format == "ass" || format == "ssa" {
		// 仅统计 [Events] 之后的对白正文，避免把 ASS 样式表里的英文字段计入英文台词
		if idx := strings.Index(strings.ToLower(body), "[events]"); idx >= 0 {
			body = body[idx:]
		}
		body = reASSTags.ReplaceAllString(body, " ")
	}
	inWord := false
	wordLen := 0
	for _, r := range body {
		if unicode.Is(unicode.Han, r) {
			hanCount++
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			if !inWord {
				inWord = true
				wordLen = 1
			} else {
				wordLen++
			}
		} else if inWord {
			if wordLen >= 3 {
				latinWords++
			}
			inWord = false
			wordLen = 0
		}
	}
	return hanCount, latinWords
}
