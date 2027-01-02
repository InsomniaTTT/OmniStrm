package tvbox

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
	"strm-gen/internal/wishlist"
)

var reUnsafeFileChars = regexp.MustCompile(`[\\/:*?"<>|\r\n\t]+`)

// SearchPrivateSites 并发搜索用户自定义的私密在线采集源（完全独立于 reality TV，不查询豆瓣，支持番号/简繁/紧凑变体）。
func SearchPrivateSites(ctx context.Context, hc *http.Client, sites []config.TVBoxSite, keyword string) ([]VodItem, []string) {
	kw := strings.TrimSpace(keyword)
	if kw == "" || len(sites) == 0 {
		return nil, nil
	}
	if hc == nil {
		hc = wishlist.NewIPv4HTTPClient(12 * time.Second)
	}
	terms := wishlist.ExpandAdultQueries(kw)
	if len(terms) > 2 {
		terms = terms[:2]
	}

	var (
		mu       sync.Mutex
		all      []VodItem
		warnings []string
		seenVod  = map[string]bool{}
		wg       sync.WaitGroup
	)
	for _, s := range sites {
		if !s.Enabled || strings.TrimSpace(s.API) == "" {
			continue
		}
		for _, term := range terms {
			site := s
			t := term
			wg.Add(1)
			go func() {
				defer wg.Done()
				sCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				items, err := SearchSite(sCtx, hc, site, t)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("%s: %v", site.Name, err))
					return
				}
				for _, it := range items {
					if !matchesAnyKeyword(it.Title, terms, false) {
						continue
					}
					uid := it.SiteKey + ":" + it.VodID
					if seenVod[uid] {
						continue
					}
					seenVod[uid] = true
					all = append(all, it)
				}
			}()
		}
	}
	wg.Wait()

	sort.SliceStable(all, func(i, j int) bool {
		return all[i].VodTime > all[j].VodTime
	})
	return all, warnings
}

// ImportPrivateSites 支持用户输入单个苹果 CMS 采集接口（含 provide/vod）或完整 TVBox JSON 配置地址，
// 自动识别并校验后返回可用站点列表。
func ImportPrivateSites(ctx context.Context, hc *http.Client, rawURL string) ([]config.TVBoxSite, error) {
	u := strings.TrimSpace(rawURL)
	if !config.IsHTTPPrefix(u) {
		return nil, fmt.Errorf("请输入以 http:// 或 https:// 开头的接口地址")
	}
	if err := validatePublicStreamURL(u); err != nil {
		return nil, err
	}
	if hc == nil {
		hc = wishlist.NewIPv4HTTPClient(15 * time.Second)
	}
	// 如果本身就是单个标准苹果 CMS 采集接口，直接校验并返回
	if strings.Contains(strings.ToLower(u), "provide/vod") {
		parsed, err := url.Parse(u)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("接口地址格式不合法")
		}
		host := parsed.Hostname()
		key := sanitizeKey(strings.ReplaceAll(host, ".", "_"))
		if key == "" {
			key = "private_vod"
		}
		site := config.TVBoxSite{
			Key:     key,
			Name:    host,
			API:     u,
			Enabled: true,
		}
		if _, err := TestSite(ctx, hc, site); err != nil {
			return nil, err
		}
		return []config.TVBoxSite{site}, nil
	}
	return ImportFromTVBoxConfig(ctx, hc, u)
}

// InspectStreamResult 描述单条在线流预览诊断与去广告结果。
type InspectStreamResult struct {
	CleanM3U8   string `json:"-"`
	DirectMP4   bool   `json:"direct_mp4,omitempty"`
	AdsStripped int    `json:"ads_stripped"`
	Segments    int    `json:"segments"`
	Encrypted   bool   `json:"encrypted"`
	TSHost      string `json:"ts_host,omitempty"`
	Warning     string `json:"warning,omitempty"`
}

// ValidatePublicHTTPURL 校验目标 URL 仅允许公网 http/https，拦截回环、内网与链路本地地址（防 SSRF）。
func ValidatePublicHTTPURL(rawURL string) error {
	return validatePublicStreamURL(rawURL)
}

func validatePublicStreamURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("仅支持合法的 http/https 地址")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("禁止访问本机或局域网地址")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("禁止访问内网 IP 地址")
		}
	}
	return nil
}

// InspectStreamM3U8 拉取并清洗在线流 M3U8 清单（剔除穿插广告、补全绝对分片地址、提取诊断信息）。
func InspectStreamM3U8(ctx context.Context, hc *http.Client, rawURL string) (*InspectStreamResult, error) {
	if err := validatePublicStreamURL(rawURL); err != nil {
		return nil, err
	}
	low := strings.ToLower(strings.TrimSpace(rawURL))
	if strings.Contains(low, ".mp4") && !strings.Contains(low, ".m3u8") {
		u, _ := url.Parse(rawURL)
		host := ""
		if u != nil {
			host = u.Host
		}
		return &InspectStreamResult{DirectMP4: true, TSHost: host}, nil
	}
	if hc == nil {
		hc = wishlist.NewIPv4HTTPClient(15 * time.Second)
	}
	clean, ads, err := FetchCleanM3U8(ctx, hc, rawURL)
	if err != nil {
		return nil, err
	}
	res := &InspectStreamResult{
		CleanM3U8:   clean,
		AdsStripped: ads,
		Encrypted:   strings.Contains(clean, "#EXT-X-KEY:") && !strings.Contains(clean, "METHOD=NONE"),
	}
	for _, rawLine := range strings.Split(clean, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		res.Segments++
		if res.TSHost == "" {
			if tu, err := url.Parse(line); err == nil && tu.Host != "" {
				res.TSHost = tu.Host
			}
		}
	}
	if res.Segments == 0 {
		res.Warning = "M3U8 未解析到有效视频分片"
	}
	return res, nil
}

// SavePrivateStrm 按需将单条在线流保存为本地 .strm 文件到私密目录（不触发任何消息推送）。
func SavePrivateStrm(targetDir, title, streamURL string) (string, error) {
	dir := strings.TrimSpace(targetDir)
	if dir == "" {
		return "", fmt.Errorf("未配置私密 STRM 目录，请先在「系统设置 → 搜种 & 字幕」填写保存路径")
	}
	u := strings.TrimSpace(streamURL)
	if err := validatePublicStreamURL(u); err != nil {
		return "", err
	}
	cleanTitle := strings.TrimSpace(reUnsafeFileChars.ReplaceAllString(strings.TrimSpace(title), " "))
	cleanTitle = strings.Join(strings.Fields(cleanTitle), " ")
	if cleanTitle == "" {
		cleanTitle = "vod_" + time.Now().Format("20060102_150405")
	}
	if rs := []rune(cleanTitle); len(rs) > 110 {
		cleanTitle = strings.TrimSpace(string(rs[:110]))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("创建目录失败: %w", err)
	}
	outPath := filepath.Join(dir, cleanTitle+".strm")
	if err := os.WriteFile(outPath, []byte(u+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("写入 .strm 失败: %w", err)
	}
	return outPath, nil
}
