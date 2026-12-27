package subtitle

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"strm-gen/internal/config"
)

const (
	assrtBaseAPI    = "https://api.assrt.net/v1"
	maxAssrtArchive = 24 << 20 // Assrt 字幕包上限 24MB
)

type assrtResp struct {
	Status int `json:"status"`
	Errmsg string `json:"errmsg"`
	Sub    struct {
		Subs []assrtSubItem `json:"subs"`
	} `json:"sub"`
}

type assrtSubItem struct {
	ID          int    `json:"id"`
	NativeName  string `json:"native_name"`
	VideoName   string `json:"videoname"`
	SubType     string `json:"subtype"`
	ReleaseSite string `json:"release_site"`
	URL         string `json:"url"`
	FileName    string `json:"filename"`
	VoteScore   int    `json:"vote_machine_translate"`
	FileList    []struct {
		URL  string `json:"url"`
		Name string `json:"f"`
	} `json:"filelist"`
	Lang struct {
		Desc string `json:"desc"`
		List struct {
			Chs bool `json:"langchs"`
			Cht bool `json:"langcht"`
			Eng bool `json:"langeng"`
			Dou bool `json:"langdou"`
		} `json:"langlist"`
	} `json:"lang"`
}

// AssrtClient 封装射手网（伪）Assrt API v1 字幕搜索、详情解析与 ZIP 内嵌字幕提取。
type AssrtClient struct {
	httpClient *http.Client
	baseURL    string
}

// NewAssrtClient 创建 Assrt 客户端。
func NewAssrtClient(hc *http.Client) *AssrtClient {
	return &AssrtClient{
		httpClient: hc,
		baseURL:    assrtBaseAPI,
	}
}

// Search 按清洗后的片名/剧集名检索 Assrt 字幕候选列表。
func (c *AssrtClient) Search(ctx context.Context, token, videoName string) ([]Candidate, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, nil
	}
	q := CleanSearchQuery(videoName)
	if len([]rune(q)) < 2 {
		q = strings.TrimSuffix(path.Base(videoName), path.Ext(videoName))
	}
	if len(q) < 3 {
		q = q + " "
	}

	u, err := url.Parse(strings.TrimRight(c.baseURL, "/") + "/sub/search")
	if err != nil {
		return nil, err
	}
	params := u.Query()
	params.Set("token", token)
	params.Set("q", q)
	params.Set("cnt", "15")
	params.Set("no_muxer", "1")
	u.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Assrt 搜索 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var parsed assrtResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 Assrt 搜索结果失败: %w", err)
	}
	if parsed.Status != 0 {
		return nil, fmt.Errorf("Assrt 接口错误 (%d): %s", parsed.Status, parsed.Errmsg)
	}

	out := make([]Candidate, 0, len(parsed.Sub.Subs))
	for idx, it := range parsed.Sub.Subs {
		if it.ID <= 0 {
			continue
		}
		name := strings.TrimSpace(it.NativeName)
		extra := strings.TrimSpace(it.VideoName)
		if name == "" {
			name = extra
			extra = ""
		}
		if it.ReleaseSite != "" {
			extra = strings.TrimSpace(extra + " " + it.ReleaseSite)
		}
		out = append(out, Candidate{
			Provider:  "Assrt",
			ID:        strconv.Itoa(it.ID),
			Name:      name,
			ExtraName: extra,
			Format:    normalizeAssrtFormat(it.SubType, it.FileName),
			Languages: extractAssrtLangs(it),
			RankIndex: idx,
		})
	}
	return out, nil
}

// Download 获取 Assrt 字幕详情并下载字幕正文；若下载产物为 ZIP 压缩包，自动在内存中挑选最匹配该集/格式的字幕文件解压返回。
func (c *AssrtClient) Download(ctx context.Context, token string, cand Candidate, videoName, prefer string) ([]byte, string, error) {
	u, err := url.Parse(strings.TrimRight(c.baseURL, "/") + "/sub/detail")
	if err != nil {
		return nil, "", err
	}
	params := u.Query()
	params.Set("token", strings.TrimSpace(token))
	params.Set("id", cand.ID)
	u.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("Assrt 详情 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, "", err
	}
	var parsed assrtResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, "", fmt.Errorf("解析 Assrt 详情失败: %w", err)
	}
	if parsed.Status != 0 || len(parsed.Sub.Subs) == 0 {
		return nil, "", fmt.Errorf("Assrt 详情为空 (status=%d)", parsed.Status)
	}
	detail := parsed.Sub.Subs[0]

	// 若 filelist 里已有直接匹配单集的单文件 URL，优先直接拉取单文件，省去下载整季大压缩包
	if directURL, directExt := pickDirectAssrtFile(detail, videoName, prefer); directURL != "" {
		if raw, dlErr := c.fetchFileBytes(ctx, directURL); dlErr == nil {
			if !bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
				return raw, directExt, nil
			}
		}
	}

	if strings.TrimSpace(detail.URL) == "" {
		return nil, "", fmt.Errorf("Assrt 未提供有效下载地址")
	}
	raw, err := c.fetchFileBytes(ctx, detail.URL)
	if err != nil {
		return nil, "", err
	}
	if bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		return extractBestSubFromZip(raw, videoName, prefer)
	}
	return raw, inferSubtitleExt(detail.URL, detail.FileName), nil
}

func (c *AssrtClient) fetchFileBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.DefaultUserAgent)
	req.Header.Set("Referer", "https://assrt.net/")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载 Assrt 文件 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAssrtArchive+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAssrtArchive {
		return nil, fmt.Errorf("Assrt 压缩包超过 24MB 上限")
	}
	return data, nil
}

func pickDirectAssrtFile(detail assrtSubItem, videoName, prefer string) (string, string) {
	if len(detail.FileList) == 0 {
		return "", ""
	}
	cands := make([]Candidate, 0, len(detail.FileList))
	for i, f := range detail.FileList {
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
		if ext != "ass" && ext != "ssa" && ext != "srt" || strings.TrimSpace(f.URL) == "" {
			continue
		}
		cands = append(cands, Candidate{
			Provider:    "Assrt",
			Name:        f.Name,
			Format:      ext,
			DownloadURL: f.URL,
			RankIndex:   i,
		})
	}
	ranked := RankCandidates(videoName, 0, prefer, cands)
	if len(ranked) == 0 {
		return "", ""
	}
	return ranked[0].DownloadURL, ranked[0].Format
}

func extractBestSubFromZip(zipBytes []byte, videoName, prefer string) ([]byte, string, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, "", fmt.Errorf("解压 Assrt ZIP 失败: %w", err)
	}
	fileByIdx := map[int]*zip.File{}
	cands := make([]Candidate, 0, len(zr.File))
	for i, f := range zr.File {
		if f.FileInfo().IsDir() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > maxSubtitleBytes {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
		if ext != "ass" && ext != "ssa" && ext != "srt" {
			continue
		}
		entryName := f.Name
		if !f.NonUTF8 {
			// 部分旧字幕组 ZIP 文件名用 GBK 编码
			if dec, _, decErr := decodeToUTF8([]byte(f.Name)); decErr == nil {
				entryName = dec
			}
		}
		fileByIdx[i] = f
		cands = append(cands, Candidate{
			Provider:  "Assrt",
			ID:        strconv.Itoa(i),
			Name:      path.Base(strings.ReplaceAll(entryName, "\\", "/")),
			ExtraName: entryName,
			Format:    ext,
			RankIndex: i,
		})
	}
	if len(cands) == 0 {
		return nil, "", fmt.Errorf("ZIP 包内未找到 .ass/.ssa/.srt 字幕文件")
	}
	ranked := RankCandidates(videoName, 0, prefer, cands)
	if len(ranked) == 0 {
		ranked = cands
	}
	for _, picked := range ranked {
		idx, _ := strconv.Atoi(picked.ID)
		zf := fileByIdx[idx]
		if zf == nil {
			continue
		}
		rc, openErr := zf.Open()
		if openErr != nil {
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, maxSubtitleBytes+1))
		_ = rc.Close()
		if readErr == nil && len(raw) <= maxSubtitleBytes {
			return raw, picked.Format, nil
		}
	}
	return nil, "", fmt.Errorf("ZIP 包内字幕读取失败")
}

func normalizeAssrtFormat(subType, fileName string) string {
	low := strings.ToLower(strings.TrimSpace(subType))
	switch {
	case strings.Contains(low, "ass"):
		return "ass"
	case strings.Contains(low, "ssa"):
		return "ssa"
	case strings.Contains(low, "srt"):
		return "srt"
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(fileName), "."))
	if ext == "ass" || ext == "ssa" || ext == "srt" {
		return ext
	}
	return "zip"
}

func extractAssrtLangs(it assrtSubItem) []string {
	l := it.Lang.List
	var out []string
	switch {
	case l.Chs && l.Eng:
		out = append(out, "简体&英语")
	case l.Cht && l.Eng:
		out = append(out, "繁体&英语")
	default:
		if l.Chs {
			out = append(out, "简体")
		}
		if l.Cht {
			out = append(out, "繁体")
		}
		if l.Eng {
			out = append(out, "英语")
		}
		if l.Dou {
			out = append(out, "双语")
		}
	}
	if len(out) == 0 && strings.TrimSpace(it.Lang.Desc) != "" {
		out = append(out, strings.TrimSpace(it.Lang.Desc))
	}
	return out
}
