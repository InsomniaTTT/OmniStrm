package tvbox

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"strm-gen/internal/config"
)

var (
	reURIAttr = regexp.MustCompile(`URI="([^"]+)"`)
	reExtInf  = regexp.MustCompile(`#EXTINF:\s*([0-9.]+)`)
)

// SignPlayParams 为内置 M3U8 代理 URL 生成 HMAC-SHA256 防滥用签名（使 Emby/Infuse 无需 WebUI Cookie 即可直接拉流）。
func SignPlayParams(secret, siteKey, vodID string, epIdx int) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(fmt.Sprintf("%s|%s|%d", siteKey, vodID, epIdx)))
	return hex.EncodeToString(mac.Sum(nil))[:20]
}

// VerifyPlayParams 校验 M3U8 代理请求的 HMAC 签名。
func VerifyPlayParams(secret, siteKey, vodID string, epIdx int, sig string) bool {
	if secret == "" || sig == "" {
		return false
	}
	want := SignPlayParams(secret, siteKey, vodID, epIdx)
	return hmac.Equal([]byte(want), []byte(strings.ToLower(strings.TrimSpace(sig))))
}

// FetchCleanM3U8 拉取上游 .m3u8（自动跟随主播放列表 #EXT-X-STREAM-INF 到达真实切片列表），
// 将所有相对 TS/KEY 地址补全为绝对 CDN 直链（视频流量不经过 R4S），并自动剔除中插菠菜/赌场广告分段。
func FetchCleanM3U8(ctx context.Context, hc *http.Client, rawM3U8URL string) (cleaned string, removedSegs int, err error) {
	curURL := strings.TrimSpace(rawM3U8URL)
	for depth := 0; depth < 3; depth++ {
		body, finalURL, fErr := httpGetText(ctx, hc, curURL)
		if fErr != nil {
			return "", 0, fErr
		}
		if !strings.Contains(body, "#EXTM3U") {
			return "", 0, fmt.Errorf("上游响应非合法 M3U8 列表")
		}
		// 若是 Master Playlist（含 #EXT-X-STREAM-INF），自动跟随画质最高的子 M3U8
		if subURL := pickBestVariantStream(body, finalURL); subURL != "" {
			curURL = subURL
			continue
		}
		cleanText, dropped := StripM3U8Ads(body, finalURL)
		return cleanText, dropped, nil
	}
	return "", 0, fmt.Errorf("M3U8 嵌套层数过多")
}

func httpGetText(ctx context.Context, hc *http.Client, targetURL string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("上游 M3U8 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", "", err
	}
	finalURL := targetURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return string(raw), finalURL, nil
}

func pickBestVariantStream(playlist, baseURL string) string {
	lines := strings.Split(strings.ReplaceAll(playlist, "\r\n", "\n"), "\n")
	bestURL := ""
	bestBW := -1
	expectURI := false
	curBW := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			expectURI = true
			curBW = parseBandwidth(line)
			continue
		}
		if expectURI && !strings.HasPrefix(line, "#") {
			expectURI = false
			resolved := resolveRefURL(baseURL, line)
			if resolved != "" && (bestURL == "" || curBW > bestBW) {
				bestURL = resolved
				bestBW = curBW
			}
		}
	}
	return bestURL
}

func parseBandwidth(line string) int {
	idx := strings.Index(line, "BANDWIDTH=")
	if idx < 0 {
		return 0
	}
	rest := line[idx+len("BANDWIDTH="):]
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		rest = rest[:comma]
	}
	n, _ := strconv.Atoi(strings.TrimSpace(rest))
	return n
}

type m3u8Seg struct {
	duration  float64
	absURL    string
	dirPrefix string
	lines     []string
}

type m3u8Block struct {
	preDirectives []string // 块级前置标签（如 #EXT-X-KEY）
	segments      []m3u8Seg
	totalDur      float64
	hasKeyNone    bool
}

// StripM3U8Ads 识别并剔除采集站 M3U8 中穿插在 #EXT-X-DISCONTINUITY 之间的异源广告切片，
// 同时把所有保留下来的正片 TS 与加密密钥 URI 转换为绝对路径。
func StripM3U8Ads(playlist, baseURL string) (string, int) {
	lines := strings.Split(strings.ReplaceAll(playlist, "\r\n", "\n"), "\n")

	var header []string
	var blocks []m3u8Block
	curBlock := m3u8Block{}
	var pendingSegLines []string
	var curDur float64
	inBody := false

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if line == "#EXT-X-ENDLIST" {
			continue
		}
		if line == "#EXT-X-DISCONTINUITY" {
			inBody = true
			if len(curBlock.segments) > 0 || len(curBlock.preDirectives) > 0 {
				blocks = append(blocks, curBlock)
				curBlock = m3u8Block{}
			}
			pendingSegLines = nil
			curDur = 0
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			inBody = true
			if m := reExtInf.FindStringSubmatch(line); len(m) == 2 {
				curDur, _ = strconv.ParseFloat(m[1], 64)
			}
			pendingSegLines = append(pendingSegLines, line)
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-KEY:") || strings.HasPrefix(line, "#EXT-X-MAP:") {
			rewritten := rewriteTagURI(line, baseURL)
			if !inBody {
				header = append(header, rewritten)
			} else {
				if strings.Contains(strings.ToUpper(rewritten), "METHOD=NONE") {
					curBlock.hasKeyNone = true
				}
				if len(curBlock.segments) == 0 && len(pendingSegLines) == 0 {
					curBlock.preDirectives = append(curBlock.preDirectives, rewritten)
				} else {
					pendingSegLines = append(pendingSegLines, rewritten)
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			if !inBody {
				header = append(header, line)
			} else {
				pendingSegLines = append(pendingSegLines, line)
			}
			continue
		}

		// 非注释行：视频 TS 切片地址
		inBody = true
		absURL := resolveRefURL(baseURL, line)
		segLines := append(pendingSegLines, absURL)
		curBlock.segments = append(curBlock.segments, m3u8Seg{
			duration:  curDur,
			absURL:    absURL,
			dirPrefix: segmentDirKey(absURL),
			lines:     segLines,
		})
		curBlock.totalDur += curDur
		pendingSegLines = nil
		curDur = 0
	}
	if len(curBlock.segments) > 0 {
		blocks = append(blocks, curBlock)
	}

	if len(blocks) == 0 {
		return playlist, 0
	}

	// 统计累计时长最长的主正片目录前缀（如 bf.modujx17.com/20261102/jLgdHCNf）
	dirDur := map[string]float64{}
	var totalAllDur float64
	for _, b := range blocks {
		for _, s := range b.segments {
			dirDur[s.dirPrefix] += maxFloat(s.duration, 1)
			totalAllDur += maxFloat(s.duration, 1)
		}
	}
	mainPrefix := ""
	var mainDur float64
	for k, d := range dirDur {
		if d > mainDur {
			mainDur = d
			mainPrefix = k
		}
	}

	var out strings.Builder
	for _, h := range header {
		out.WriteString(h)
		out.WriteByte('\n')
	}

	removedSegs := 0
	keptBlocks := 0
	for i, b := range blocks {
		isAd := false
		if len(blocks) > 1 && len(b.segments) > 0 {
			bPrefix := blockDominantPrefix(b)
			// 特征 1：异源目录前缀且为短插播片段（实测魔都/红牛/量子等中插菠菜广告 100% 命中此特征）
			if mainPrefix != "" && bPrefix != mainPrefix && (b.totalDur <= 90 || b.totalDur < totalAllDur*0.12) {
				isAd = true
			}
			// 特征 2：夹在正片中间、带有 METHOD=NONE 且极短的插播块（<= 45s 且 <= 12 片）
			if !isAd && i > 0 && i < len(blocks)-1 && b.hasKeyNone && b.totalDur <= 45 && len(b.segments) <= 12 {
				isAd = true
			}
		}
		if isAd {
			removedSegs += len(b.segments)
			continue
		}
		if keptBlocks > 0 {
			// 若连续保留的块之间原本被广告隔断且前缀相同，无需输出多余 DISCONTINUITY 避免播放器卡顿
			for _, d := range b.preDirectives {
				out.WriteString(d)
				out.WriteByte('\n')
			}
		} else {
			for _, d := range b.preDirectives {
				out.WriteString(d)
				out.WriteByte('\n')
			}
		}
		for _, s := range b.segments {
			for _, l := range s.lines {
				out.WriteString(l)
				out.WriteByte('\n')
			}
		}
		keptBlocks++
	}

	out.WriteString("#EXT-X-ENDLIST\n")
	return out.String(), removedSegs
}

func blockDominantPrefix(b m3u8Block) string {
	counts := map[string]int{}
	best := ""
	bestN := 0
	for _, s := range b.segments {
		counts[s.dirPrefix]++
		if counts[s.dirPrefix] > bestN {
			bestN = counts[s.dirPrefix]
			best = s.dirPrefix
		}
	}
	return best
}

// segmentDirKey 提取 TS 切片的“主机 + 前两级路径目录”（用于精准区分主正片目录与异源广告切片目录）。
func segmentDirKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 2 {
		parts = parts[:2]
	}
	return strings.ToLower(u.Host) + "/" + strings.Join(parts, "/")
}

func rewriteTagURI(line, baseURL string) string {
	return reURIAttr.ReplaceAllStringFunc(line, func(m string) string {
		sub := reURIAttr.FindStringSubmatch(m)
		if len(sub) != 2 {
			return m
		}
		return `URI="` + resolveRefURL(baseURL, sub[1]) + `"`
	})
}

func resolveRefURL(baseURL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	bu, err := url.Parse(baseURL)
	if err != nil {
		return ref
	}
	ru, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return bu.ResolveReference(ru).String()
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
