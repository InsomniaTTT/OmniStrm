// Package cloud115 封装 115 网盘离线下载（磁力/电驴）、离线任务进度轮询以及 115 分享链接一键秒存接口。
package cloud115

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"strm-gen/internal/alist"
	"strm-gen/internal/config"
)

const (
	offlineSpaceURL   = "https://115.com/?ct=offline&ac=space"
	offlineAddURL     = "https://115.com/web/lixian/?ct=lixian&ac=add_task_url"
	offlineListURL    = "https://115.com/web/lixian/?ct=lixian&ac=task_lists"
	shareSnapURL      = "https://webapi.115.com/share/snap"
	shareReceiveURL   = "https://webapi.115.com/share/receive"
)

var (
	reUID       = regexp.MustCompile(`(?i)(?:^|;\s*)UID=([0-9]+)`)
	reShareCode = regexp.MustCompile(`(?i)https?://(?:[a-z0-9.-]+\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/([a-z0-9]+)`)
	reBTIH      = regexp.MustCompile(`(?i)xt=urn:btih:([a-z0-9]{32,40})`)
)

// QuotaInfo 描述 115 离线下载空间与签名凭据。
type QuotaInfo struct {
	UID      string `json:"uid"`
	SizeText string `json:"size"`
	FreeSize int64  `json:"free_size"`
	Sign     string `json:"-"`
	Time     int64  `json:"-"`
}

// OfflineSubmitResult 是提交磁力/电驴离线后的返回结果。
type OfflineSubmitResult struct {
	InfoHash      string `json:"info_hash"`
	Name          string `json:"name"`
	AlreadyExists bool   `json:"already_exists,omitempty"`
}

// OfflineTask 表示 115 离线任务列表中的单条任务。
type OfflineTask struct {
	InfoHash    string  `json:"info_hash"`
	Name        string  `json:"name"`
	Size        int64   `json:"size"`
	PercentDone float64 `json:"percentDone"`
	Status      int     `json:"status"` // 2=完成, 0/1=下载中, -1=失败
	FileID      string  `json:"file_id"`
	WPPathID    string  `json:"wp_path_id"`
	AddTime     int64   `json:"add_time"`
}

// ShareSaveResult 是 115 分享链接一键秒存后的结果。
type ShareSaveResult struct {
	ShareCode string `json:"share_code"`
	Title     string `json:"title"`
	ItemCount int    `json:"item_count"`
}

// Client 封装 115 官方离线与分享转存 HTTP 客户端。
type Client struct {
	cookie    string
	uid       string
	userAgent string
	hc        *http.Client

	// 供单元测试覆写 endpoint
	spaceURL   string
	addURL     string
	listURL    string
	snapURL    string
	receiveURL string
}

// New 根据 115 Cookie 创建客户端。
func New(cookie, userAgent string) (*Client, error) {
	ck := strings.TrimSpace(cookie)
	if ck == "" {
		return nil, fmt.Errorf("115 Cookie 不能为空")
	}
	uid := ExtractUID(ck)
	if uid == "" {
		return nil, fmt.Errorf("115 Cookie 缺少有效的 UID 字段")
	}
	ua := strings.TrimSpace(userAgent)
	if ua == "" {
		ua = config.DefaultUserAgent
	}
	return &Client{
		cookie:     ck,
		uid:        uid,
		userAgent:  ua,
		hc:         &http.Client{Timeout: 20 * time.Second},
		spaceURL:   offlineSpaceURL,
		addURL:     offlineAddURL,
		listURL:    offlineListURL,
		snapURL:    shareSnapURL,
		receiveURL: shareReceiveURL,
	}, nil
}

// ExtractUID 从 115 Cookie（如 UID=309946619_I1_...）中提取纯数字用户 ID。
func ExtractUID(cookie string) string {
	m := reUID.FindStringSubmatch(cookie)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

// ExtractInfoHash 从 magnet 磁力链接中提取 BTIH 哈希（统一小写）。
func ExtractInfoHash(link string) string {
	m := reBTIH.FindStringSubmatch(link)
	if len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

// ParseShareURL 解析 115 / 115cdn / anxia 分享链接，返回 share_code 与 4 位提取码。
func ParseShareURL(rawURL, fallbackPassword string) (shareCode, receiveCode string, ok bool) {
	trimmed := strings.TrimSpace(rawURL)
	m := reShareCode.FindStringSubmatch(trimmed)
	if len(m) != 2 {
		return "", "", false
	}
	shareCode = m[1]
	if u, err := url.Parse(trimmed); err == nil {
		if p := strings.TrimSpace(u.Query().Get("password")); p != "" {
			receiveCode = p
		} else if p := strings.TrimSpace(u.Query().Get("receive_code")); p != "" {
			receiveCode = p
		}
	}
	if receiveCode == "" {
		receiveCode = strings.TrimSpace(fallbackPassword)
	}
	return shareCode, receiveCode, true
}

// IsShareLink 判断链接是否为 115 分享链接。
func IsShareLink(rawURL string) bool {
	_, _, ok := ParseShareURL(rawURL, "")
	return ok
}

// ResolveFolderCID 借助 OpenList/Alist 的 /api/fs/list 逐段解析 115 目录（如 /115/Movie）的真实 115 cid。
func ResolveFolderCID(ctx context.Context, ol *alist.Client, mountRoot, targetAlistPath string) (string, error) {
	if ol == nil {
		return "", fmt.Errorf("未配置 OpenList/Alist 客户端")
	}
	cleanTarget := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(targetAlistPath), "/"))
	cleanMount := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(mountRoot), "/"))
	if cleanMount == "/" {
		cleanMount = "/115"
	}
	if cleanTarget == cleanMount || cleanTarget == "/" {
		return "0", nil
	}
	if !strings.HasPrefix(cleanTarget, cleanMount+"/") {
		return "", fmt.Errorf("目录 %q 不在 115 挂载路径 %q 下", cleanTarget, cleanMount)
	}
	rel := strings.TrimPrefix(cleanTarget, cleanMount+"/")
	segs := strings.Split(rel, "/")
	curDir := cleanMount
	var cid string
	for _, seg := range segs {
		if seg == "" {
			continue
		}
		items, err := ol.List(ctx, curDir, false)
		if err != nil {
			return "", fmt.Errorf("查询 OpenList 目录 %s 失败: %w", curDir, err)
		}
		found := false
		for _, it := range items {
			if it.IsDir && it.Name == seg {
				cid = strings.TrimSpace(it.ID)
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("在 %s 下未找到目录 %q", curDir, seg)
		}
		curDir = curDir + "/" + seg
	}
	if cid == "" {
		return "0", nil
	}
	return cid, nil
}

// GetQuotaAndSign 查询 115 离线剩余容量并获取提交离线任务所需的实时签名 sign/time。
func (c *Client) GetQuotaAndSign(ctx context.Context) (*QuotaInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.spaceURL, nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		State bool   `json:"state"`
		Data  int64  `json:"data"`
		Size  string `json:"size"`
		Sign  string `json:"sign"`
		Time  int64  `json:"time"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 115 离线空间响应失败: %w", err)
	}
	if !parsed.State || parsed.Sign == "" {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = "115 Cookie 可能已失效，请检查 Alist 中的 115 登录态"
		}
		return nil, fmt.Errorf("获取 115 离线签名失败: %s", msg)
	}
	return &QuotaInfo{
		UID:      c.uid,
		SizeText: parsed.Size,
		FreeSize: parsed.Data,
		Sign:     parsed.Sign,
		Time:     parsed.Time,
	}, nil
}

// AddOfflineURL 提交一条磁力（magnet:）或电驴（ed2k:）链接到 115 离线下载指定目录（wp_path_id）。
func (c *Client) AddOfflineURL(ctx context.Context, rawLink, targetCID string) (*OfflineSubmitResult, error) {
	link := strings.TrimSpace(rawLink)
	if link == "" {
		return nil, fmt.Errorf("离线链接不能为空")
	}
	q, err := c.GetQuotaAndSign(ctx)
	if err != nil {
		return nil, err
	}

	form := url.Values{}
	form.Set("url", link)
	form.Set("uid", c.uid)
	form.Set("sign", q.Sign)
	form.Set("time", strconv.FormatInt(q.Time, 10))
	if cid := strings.TrimSpace(targetCID); cid != "" && cid != "0" {
		form.Set("wp_path_id", cid)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.addURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		State    bool   `json:"state"`
		Errno    int    `json:"errno"`
		ErrCode  int    `json:"errcode"`
		ErrorMsg string `json:"error_msg"`
		InfoHash string `json:"info_hash"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 115 离线提交响应失败: %w", err)
	}

	hash := strings.ToLower(strings.TrimSpace(parsed.InfoHash))
	if hash == "" {
		hash = ExtractInfoHash(link)
	}
	if parsed.State {
		return &OfflineSubmitResult{
			InfoHash: hash,
			Name:     parsed.Name,
		}, nil
	}
	// errno 10008 = 任务已存在，视为可追踪的已有离线任务
	if parsed.Errno == 10008 || parsed.ErrCode == 10008 || strings.Contains(parsed.ErrorMsg, "已存在") {
		return &OfflineSubmitResult{
			InfoHash:      hash,
			Name:          parsed.Name,
			AlreadyExists: true,
		}, nil
	}
	msg := strings.TrimSpace(parsed.ErrorMsg)
	if msg == "" {
		msg = fmt.Sprintf("errno=%d", parsed.Errno)
	}
	return nil, fmt.Errorf("115 离线提交失败: %s", msg)
}

// ListOfflineTasks 获取 115 第一页离线任务列表，用于实时追踪进度与判断是否已秒离完成。
func (c *Client) ListOfflineTasks(ctx context.Context) ([]OfflineTask, error) {
	q, err := c.GetQuotaAndSign(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("uid", c.uid)
	form.Set("sign", q.Sign)
	form.Set("time", strconv.FormatInt(q.Time, 10))
	form.Set("page", "1")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.listURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		State bool              `json:"state"`
		Tasks []json.RawMessage `json:"tasks"`
		Error string            `json:"error_msg"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 115 离线列表失败: %w", err)
	}
	if !parsed.State {
		return nil, fmt.Errorf("读取 115 离线列表失败: %s", parsed.Error)
	}

	out := make([]OfflineTask, 0, len(parsed.Tasks))
	for _, raw := range parsed.Tasks {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		out = append(out, OfflineTask{
			InfoHash:    strings.ToLower(anyToString(m["info_hash"])),
			Name:        anyToString(m["name"]),
			Size:        anyToInt64(m["size"]),
			PercentDone: anyToFloat64(m["percentDone"]),
			Status:      int(anyToInt64(m["status"])),
			FileID:      anyToString(m["file_id"]),
			WPPathID:    anyToString(m["wp_path_id"]),
			AddTime:     anyToInt64(m["add_time"]),
		})
	}
	return out, nil
}

// ReceiveShareLink 将 115 分享链接（115.com/s/... 或 115cdn.com/s/... 或 anxia.com/s/...）直接 0 秒转存到目标目录 cid。
func (c *Client) ReceiveShareLink(ctx context.Context, rawURL, password, targetCID string) (*ShareSaveResult, error) {
	shareCode, receiveCode, ok := ParseShareURL(rawURL, password)
	if !ok {
		return nil, fmt.Errorf("无法识别 115 分享链接格式")
	}

	u, err := url.Parse(c.snapURL)
	if err != nil {
		return nil, err
	}
	params := u.Query()
	params.Set("share_code", shareCode)
	params.Set("receive_code", receiveCode)
	params.Set("offset", "0")
	params.Set("limit", "100")
	params.Set("cid", "")
	u.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var snap struct {
		State bool   `json:"state"`
		Error string `json:"error"`
		Errno int    `json:"errno"`
		Data  struct {
			ShareInfo struct {
				ShareTitle string `json:"share_title"`
			} `json:"shareinfo"`
			List []map[string]any `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &snap); err != nil {
		return nil, fmt.Errorf("解析 115 分享快照失败: %w", err)
	}
	if !snap.State {
		msg := strings.TrimSpace(snap.Error)
		if msg == "" {
			msg = fmt.Sprintf("分享链接可能已失效或提取码错误 (errno=%d)", snap.Errno)
		}
		return nil, fmt.Errorf("读取 115 分享内容失败: %s", msg)
	}

	ids := make([]string, 0, len(snap.Data.List))
	for _, it := range snap.Data.List {
		// 115 share/snap 中：文件使用 fid，文件夹使用 cid（fid 为空）
		id := anyToString(it["fid"])
		if id == "" || id == "0" {
			id = anyToString(it["cid"])
		}
		if id != "" && id != "0" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("该 115 分享链接下没有可转存的文件或目录")
	}

	destCID := strings.TrimSpace(targetCID)
	if destCID == "" {
		destCID = "0"
	}
	form := url.Values{}
	form.Set("share_code", shareCode)
	form.Set("receive_code", receiveCode)
	form.Set("file_id", strings.Join(ids, ","))
	form.Set("cid", destCID)

	rcvReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.receiveURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	c.setHeaders(rcvReq)
	rcvReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	rcvResp, err := c.hc.Do(rcvReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rcvResp.Body.Close() }()

	rcvBody, err := io.ReadAll(io.LimitReader(rcvResp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var rcv struct {
		State bool   `json:"state"`
		Error string `json:"error"`
		Errno int    `json:"errno"`
	}
	if err := json.Unmarshal(rcvBody, &rcv); err != nil {
		return nil, fmt.Errorf("解析 115 转存响应失败: %w", err)
	}
	if !rcv.State {
		msg := strings.TrimSpace(rcv.Error)
		if msg == "" {
			msg = fmt.Sprintf("errno=%d", rcv.Errno)
		}
		return nil, fmt.Errorf("115 分享秒存失败: %s", msg)
	}
	return &ShareSaveResult{
		ShareCode: shareCode,
		Title:     strings.TrimSpace(snap.Data.ShareInfo.ShareTitle),
		ItemCount: len(ids),
	}, nil
}

func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Referer", "https://115.com/")
}

func anyToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		return x.String()
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func anyToInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func anyToFloat64(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	default:
		return 0
	}
}
