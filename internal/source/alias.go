package source

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var (
	dirAliasMu    sync.RWMutex
	dirAliasPath  string
	dirAliases    = map[string]string{} // normalized "<source_dir>/<raw_top_folder>" -> clean local folder name
	reYearInTitle = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reSharePrefix = regexp.MustCompile(`^(?:【[^】]{1,24}】|\[[^\[\]]{1,24}\]|\([^()]{1,24}\)|(?:电视剧|电影|综艺|真人秀|动漫|纪录片|名称)\s*[:：]\s*)+`)
	reShareTail   = regexp.MustCompile(`(?i)(?:\s*[\[【（(][^\]】）)]*(?:4k|60fps|10bit|1080p|hdr|杜比|更至|更新|完结|全集|附前|内附|邓超|陈赫|鹿晗|综艺|真人秀|搞笑|大陆|国产)[^\]】）)]*[\]】）)]|\s*(?:更新至?|更至|附前\d+季|全\d+[集期]|4k\s*60fps|4k\s*10bit|1080p|高码率).*)+$`)
	reInvalidFS   = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
)

// InitDirAliasStore 初始化本地目录别名映射文件（用于把夸克防和谐乱码目录如 "口.合.口.合..."
// 本地映射为干净 Emby 剧名，绝不修改网盘云端原名以防和谐）。
func InitDirAliasStore(storePath string) {
	dirAliasMu.Lock()
	defer dirAliasMu.Unlock()
	dirAliasPath = storePath
	dirAliases = map[string]string{}
	data, err := os.ReadFile(storePath)
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(data, &m) == nil {
		for k, v := range m {
			nk := normAliasKey(k)
			nv := strings.TrimSpace(v)
			if nk != "" && nv != "" {
				dirAliases[nk] = nv
			}
		}
	}
}

func normAliasKey(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = strings.Trim(s, "/")
	return strings.ToLower(s)
}

// SetDirAlias 持久化一条「云端目录 -> 本地 Emby 干净目录名」映射。
func SetDirAlias(sourceDir, rawTopFolder, cleanLocalFolder string) {
	raw := strings.Trim(strings.ReplaceAll(rawTopFolder, "\\", "/"), "/")
	clean := sanitizeAliasFolder(cleanLocalFolder)
	if raw == "" || clean == "" {
		return
	}
	key := normAliasKey(strings.TrimRight(sourceDir, "/") + "/" + raw)
	if key == "" {
		return
	}

	dirAliasMu.Lock()
	dirAliases[key] = clean
	storePath := dirAliasPath
	snapshot := make(map[string]string, len(dirAliases))
	for k, v := range dirAliases {
		snapshot[k] = v
	}
	dirAliasMu.Unlock()

	if storePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(storePath), 0o755)
	if b, err := json.MarshalIndent(snapshot, "", "  "); err == nil {
		_ = os.WriteFile(storePath, b, 0o600)
	}
}

// ResolveDirAlias 若 relSlash 的顶级目录命中别名表，仅替换本地落盘路径的第一层目录名，
// 保持 .strm 内部指向云端的真实播放直链完全不变。
func ResolveDirAlias(sourceDir, relSlash string) string {
	trimmed := strings.TrimLeft(strings.ReplaceAll(relSlash, "\\", "/"), "/")
	if trimmed == "" {
		return relSlash
	}
	segs := strings.Split(trimmed, "/")
	if len(segs) < 2 {
		return relSlash
	}
	key := normAliasKey(strings.TrimRight(sourceDir, "/") + "/" + segs[0])

	dirAliasMu.RLock()
	alias, ok := dirAliases[key]
	dirAliasMu.RUnlock()
	if !ok || alias == "" {
		return relSlash
	}
	segs[0] = alias
	return strings.Join(segs, "/")
}

// ExtractCleanShowTitle 从 PanSou/TG 分享文案（如 "[综艺] 哈哈哈哈哈 特别篇(2026) [4K 10bit 60FPS]..."）
// 提取适合 Emby/TMDB 刮削的干净目录名（如 "哈哈哈哈哈特别篇 (2026)"）。
func ExtractCleanShowTitle(rawNote string) string {
	s := strings.TrimSpace(rawNote)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "\r\n｜|"); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	year := ""
	if ym := reYearInTitle.FindStringSubmatch(s); len(ym) == 2 {
		year = ym[1]
	}

	// 去掉开头分类前缀（如 "[综艺]"、"【综艺】"、"电视剧:"）
	s = reSharePrefix.ReplaceAllString(s, "")
	// 若带《片名》，优先取书名号内片名
	if start := strings.Index(s, "《"); start >= 0 {
		if end := strings.Index(s[start:], "》"); end > 0 {
			inner := strings.TrimSpace(s[start+len("《") : start+end])
			if inner != "" {
				s = inner
			}
		}
	}
	// 去掉尾部画质/演员/更新集数标签
	s = reShareTail.ReplaceAllString(s, "")
	// 去掉残留的年份括号与尾巴点号
	if year != "" {
		s = strings.ReplaceAll(s, "("+year+")", "")
		s = strings.ReplaceAll(s, "（"+year+"）", "")
		s = strings.ReplaceAll(s, "["+year+"]", "")
	}
	s = CleanAdSegment(s, false)
	s = strings.Trim(s, " ._-·—~[]【】()（）")
	s = reMultiSpaces.ReplaceAllString(s, " ")
	s = sanitizeAliasFolder(s)
	if s == "" || len([]rune(s)) > 60 {
		return ""
	}
	if year != "" && !strings.Contains(s, year) {
		return s + " (" + year + ")"
	}
	return s
}

func sanitizeAliasFolder(s string) string {
	s = strings.TrimSpace(reInvalidFS.ReplaceAllString(s, " "))
	s = reMultiSpaces.ReplaceAllString(s, " ")
	s = strings.Trim(s, " .")
	if s == "." || s == ".." {
		return ""
	}
	return s
}
