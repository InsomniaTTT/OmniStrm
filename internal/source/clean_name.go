package source

import (
	"path"
	"regexp"
	"strings"
	"unicode"
)

var (
	// 匹配任意方括号/圆括号/全角括号块（不跨括号嵌套）
	reBracketBlock = regexp.MustCompile(`【[^】]{1,120}】|\[[^\[\]]{1,120}\]|\([^()]{1,120}\)|（[^（）]{1,120}）`)

	// 括号内包含明确网址或非英文单词顶级域名即判定为网站广告标签（排除 .me/.to/.tv 等常见英文词误判，除非带 www.）
	reAdDomain = regexp.MustCompile(`(?i)(?:https?://|www\.[a-z0-9-]+|[a-z0-9-]+\.(?:com|net|org|cn|cc|vip|xyz|top|info|biz|club|site|pro|mx|pw))`)

	// 行首裸露的网站域名广告前缀：仅匹配显式 www./http(s):// 开头，或 domain.com@ / domain.com - 形式，绝不误伤 Now.You.See.Me 等片名
	reLeadingBareDomain = regexp.MustCompile(`(?i)^(?:(?:https?://|www\.)[a-z0-9][a-z0-9.-]*\.[a-z]{2,6}(?:\s*[-_@·.]+\s*|\s+)|[a-z0-9-]+\.(?:com|net|org|cn|cc)(?:\s*@\s*|\s+-\s+))`)

	// 尾部裸露的常见资源站水印后缀，如 "-4ksj.net"、"-4K世界"、".BT世界网"
	reTrailingWatermark = regexp.MustCompile(`(?i)(?:[-_.\s]+(?:4ksj\.(?:net|com)|4k世界|bt世界网|btsj6\.com|dytt89?\.com|ygdy8\.com|6vhao\.tv|hdbthd\.com|qqhdtv\.com|bphdtv\.com|ddhdtv\.com))+$`)

	reMultiSpaces = regexp.MustCompile(`\s{2,}`)
	reMultiDots   = regexp.MustCompile(`\.{2,}`)

	// 中文/英文资源发布站广告关键词（全部小写比较）
	adBracketKeywords = []string{
		"发布", "首发", "高清剧集网", "高清影视之家", "影视之家",
		"4k世界", "4ksj", "电影天堂", "阳光电影", "电影港", "迅雷下载",
		"飘花", "磁力熊", "磁力猫", "bt之家", "bt世界网", "音范丝",
		"无水印", "更多高清", "更多剧集", "更多电视剧", "更多资源",
		"请访问", "官网", "公众号", "微信扫码", "免费下载", "最新地址",
		"资源站", "uindex", "torrenting", "yts.mx", "rarbg",
	}
)

// CleanAdSegment 清理单个目录名或文件名中的资源站广告前缀/括号水印，同时完整保留
// [第01集]、[国语配音+中文字幕]、(2024)、[Ben The Men] 等合法元数据标签。
// isFile 为 true 时自动保留原始文件扩展名（含 .zh-CN.srt 等多段字幕后缀）。
func CleanAdSegment(segment string, isFile bool) string {
	raw := strings.TrimSpace(segment)
	if raw == "" || raw == "." || raw == ".." {
		return segment
	}

	stem := raw
	ext := ""
	if isFile {
		stem, ext = splitMediaExt(raw)
	}

	cleaned := cleanAdStem(stem)
	if !isFile {
		cleaned = deobfuscateCloudFolder(cleaned)
	}
	if cleaned == "" {
		// 避免把纯广告文件名清空为 ".strm"，安全回退原名
		return segment
	}
	return cleaned + ext
}

// deobfuscateCloudFolder 自动还原夸克/网盘常见的防和谐拆字与加点混淆目录名：
// 例如 "口.合.口.合.口.合.口.合.口.合.特.别" -> "哈哈哈哈哈特别"、"花.儿.与.少.年" -> "花儿与少年"。
// 仅在检测到 >= 3 处“单汉字 + 分隔符 + 单汉字”模式时触发，绝不误伤英文片名或正常中文名。
func deobfuscateCloudFolder(name string) string {
	runes := []rune(strings.TrimSpace(name))
	if len(runes) < 5 {
		return name
	}
	isSep := func(r rune) bool {
		return r == '.' || r == '·' || r == '_' || r == '-' || r == ' '
	}
	// 统计“汉字 + 分隔符 + 汉字”出现次数
	hanSepCount := 0
	for i := 1; i < len(runes)-1; i++ {
		if isSep(runes[i]) && unicode.Is(unicode.Han, runes[i-1]) && unicode.Is(unicode.Han, runes[i+1]) {
			hanSepCount++
		}
	}
	if hanSepCount < 3 {
		return name
	}
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(runes); i++ {
		if i > 0 && i < len(runes)-1 && isSep(runes[i]) &&
			unicode.Is(unicode.Han, runes[i-1]) && unicode.Is(unicode.Han, runes[i+1]) {
			continue
		}
		b.WriteRune(runes[i])
	}
	out := b.String()
	// 还原夸克最常见的拆字“口合”->“哈”
	out = strings.ReplaceAll(out, "口合", "哈")
	return strings.TrimSpace(out)
}

// CleanAdRelPath 按路径段逐层清理相对路径（以 "/" 分隔）中的资源站广告前缀/后缀，
// 用于本地 .strm / 伴生文件落盘路径；绝不影响 .strm 内部指向 115/OpenList 的真实直链。
func CleanAdRelPath(relSlash string) string {
	trimmed := strings.TrimLeft(strings.ReplaceAll(relSlash, "\\", "/"), "/")
	if trimmed == "" {
		return relSlash
	}
	segs := strings.Split(trimmed, "/")
	out := make([]string, 0, len(segs))
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		isFile := i == len(segs)-1
		out = append(out, CleanAdSegment(seg, isFile))
	}
	if len(out) == 0 {
		return relSlash
	}
	return strings.Join(out, "/")
}

func cleanAdStem(stem string) string {
	orig := strings.TrimSpace(stem)
	cur := orig
	if cur == "" {
		return ""
	}

	strippedAny := false
	for iter := 0; iter < 6; iter++ {
		prev := cur

		// 1. 移除包含域名或发布站广告词的括号块（保留 [第01集] / [国语配音+中文字幕] 等）
		cur = reBracketBlock.ReplaceAllStringFunc(cur, func(block string) string {
			if isAdBracket(block) {
				strippedAny = true
				return " "
			}
			return block
		})

		// 2. 移除行首裸露域名广告前缀（如 "www.UIndex.org - "、"www.Torrenting.com - "）
		cur = strings.TrimSpace(cur)
		if next := reLeadingBareDomain.ReplaceAllString(cur, ""); next != cur {
			strippedAny = true
			cur = next
		}

		// 3. 移除尾部资源站水印（如 "-4ksj.net"、"-4K世界"、".BT世界网"）
		cur = strings.TrimSpace(cur)
		if next := reTrailingWatermark.ReplaceAllString(cur, ""); next != cur {
			strippedAny = true
			cur = next
		}

		if !strippedAny {
			return orig
		}

		// 4. 仅在确实移除过广告时，清理残留的前后孤立分隔符与多余空白
		cur = strings.TrimLeft(cur, " \t-_·.—~@")
		cur = strings.TrimRight(cur, " \t-_·.—~@")
		cur = reMultiSpaces.ReplaceAllString(cur, " ")
		cur = reMultiDots.ReplaceAllString(cur, ".")
		cur = strings.Trim(cur, " .")

		if cur == prev {
			break
		}
	}
	return cur
}

func isAdBracket(block string) bool {
	// 剥去外层括号
	r := []rune(block)
	if len(r) < 3 {
		return false
	}
	inner := strings.TrimSpace(string(r[1 : len(r)-1]))
	if inner == "" {
		return false
	}
	if reAdDomain.MatchString(inner) {
		return true
	}
	low := strings.ToLower(inner)
	for _, kw := range adBracketKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func splitMediaExt(name string) (stem, ext string) {
	e := path.Ext(name)
	if e == "" || len(e) > 10 {
		return name, ""
	}
	base := strings.TrimSuffix(name, e)
	// 若是字幕后缀（如 .zh-CN.srt / .zh-TW.ass / .chs.srt），保留语言标签一并作为后缀，防止误清
	lowE := strings.ToLower(e)
	if lowE == ".srt" || lowE == ".ass" || lowE == ".ssa" || lowE == ".sub" {
		if langExt := path.Ext(base); langExt != "" {
			lowL := strings.ToLower(langExt)
			switch lowL {
			case ".zh-cn", ".zh-tw", ".zh-hk", ".zh", ".chs", ".cht", ".chi", ".eng", ".default", ".forced":
				return strings.TrimSuffix(base, langExt), langExt + e
			}
		}
	}
	return base, e
}
