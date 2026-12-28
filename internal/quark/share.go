package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/config"
)

const (
	quarkDriveBase = "https://drive-pc.quark.cn/1/clouddrive"
	quarkReferer   = "https://pan.quark.cn/"
)

var (
	reQuarkShare = regexp.MustCompile(`(?i)pan\.quark\.cn/s/([a-zA-Z0-9]+)`)
	reQuarkPwd   = regexp.MustCompile(`(?i)(?:pwd|passcode|password)=([a-zA-Z0-9]{4,8})`)
)

// IsShareLink 判断链接是否为夸克网盘分享链接。
func IsShareLink(raw string) bool {
	return reQuarkShare.MatchString(strings.TrimSpace(raw))
}

// ParseShareLink 提取夸克分享链接中的 pwd_id 与可选提取码。
func ParseShareLink(raw, fallbackPwd string) (pwdID, passcode string, ok bool) {
	s := strings.TrimSpace(raw)
	m := reQuarkShare.FindStringSubmatch(s)
	if len(m) != 2 {
		return "", "", false
	}
	pwdID = m[1]
	passcode = strings.TrimSpace(fallbackPwd)
	if passcode == "" {
		if pm := reQuarkPwd.FindStringSubmatch(s); len(pm) == 2 {
			passcode = pm[1]
		}
	}
	return pwdID, passcode, true
}

// QuotaInfo 描述夸克网盘当前账号会员与空间容量。
type QuotaInfo struct {
	MemberType string `json:"member_type,omitempty"`
	TotalText  string `json:"total_text,omitempty"`
	FreeText   string `json:"free_text,omitempty"`
}

// SaveResult 描述一次夸克分享 0 秒秒存的结果。
type SaveResult struct {
	Title        string   `json:"title"`
	ItemCount    int      `json:"item_count"`
	SkippedCount int      `json:"skipped_count,omitempty"`
	RootNames    []string `json:"root_names,omitempty"`
	SavedNames   []string `json:"saved_names,omitempty"`
}

type shareEntry struct {
	FID           string `json:"fid"`
	FileName      string `json:"file_name"`
	Dir           bool   `json:"dir"`
	ShareFIDToken string `json:"share_fid_token"`
}

type driveEntry struct {
	FID      string `json:"fid"`
	FileName string `json:"file_name"`
	Dir      bool   `json:"dir"`
}

func (c *Client) listDriveDir(ctx context.Context, parentFID string) ([]driveEntry, error) {
	var all []driveEntry
	for page := 1; page <= 10; page++ {
		u := fmt.Sprintf("%s/file/sort?pr=ucpro&fr=pc&uc_param_str=&pdir_fid=%s&_page=%d&_size=100&_fetch_total=1&_fetch_sub_dirs=0&_sort=file_type:asc,updated_at:desc",
			quarkDriveBase, url.QueryEscape(parentFID), page)
		_, _, data, err := c.doJSON(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			List []driveEntry `json:"list"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return nil, err
		}
		all = append(all, parsed.List...)
		if len(parsed.List) < 100 {
			break
		}
	}
	return all, nil
}

func (c *Client) listShareDir(ctx context.Context, pwdID, stoken, pdirFID string) ([]shareEntry, error) {
	var all []shareEntry
	for page := 1; page <= 10; page++ {
		u := fmt.Sprintf("%s/share/sharepage/detail?pr=ucpro&fr=pc&uc_param_str=&pwd_id=%s&stoken=%s&pdir_fid=%s&force=0&_page=%d&_size=100&_fetch_banner=0&_fetch_share=1&_fetch_total=1&_sort=file_type:asc,updated_at:desc",
			quarkDriveBase, url.QueryEscape(pwdID), url.QueryEscape(stoken), url.QueryEscape(pdirFID), page)
		_, _, data, err := c.doJSON(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			List []shareEntry `json:"list"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return nil, err
		}
		all = append(all, parsed.List...)
		if len(parsed.List) < 100 {
			break
		}
	}
	return all, nil
}

func (c *Client) saveShareBatch(ctx context.Context, pwdID, stoken, sharePdirFID, toPdirFID string, entries []shareEntry) error {
	if len(entries) == 0 {
		return nil
	}
	fidList := make([]string, 0, len(entries))
	tokList := make([]string, 0, len(entries))
	for _, it := range entries {
		if it.FID == "" {
			continue
		}
		fidList = append(fidList, it.FID)
		tokList = append(tokList, it.ShareFIDToken)
	}
	if len(fidList) == 0 {
		return nil
	}
	saveURL := quarkDriveBase + "/share/sharepage/save?pr=ucpro&fr=pc&uc_param_str="
	_, _, saveData, err := c.doJSON(ctx, http.MethodPost, saveURL, map[string]any{
		"fid_list":       fidList,
		"fid_token_list": tokList,
		"to_pdir_fid":    toPdirFID,
		"pwd_id":         pwdID,
		"stoken":         stoken,
		"pdir_fid":       sharePdirFID,
		"scene":          "link",
	})
	if err != nil {
		return fmt.Errorf("夸克转存提交失败: %w", err)
	}
	var saveResp struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(saveData, &saveResp); err != nil {
		return err
	}
	if saveResp.TaskID == "" {
		return nil
	}
	for i := 0; i < 25; i++ {
		taskURL := fmt.Sprintf("%s/task?pr=ucpro&fr=pc&uc_param_str=&task_id=%s&retry_index=%d",
			quarkDriveBase, url.QueryEscape(saveResp.TaskID), i)
		_, _, tData, tErr := c.doJSON(ctx, http.MethodGet, taskURL, nil)
		if tErr != nil {
			return fmt.Errorf("查询夸克转存任务失败: %w", tErr)
		}
		var tResp struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(tData, &tResp)
		if tResp.Status == 2 {
			return nil
		}
		if tResp.Status == 3 {
			return fmt.Errorf("夸克转存失败（可能是空间不足或文件数超限）: %s", tResp.Message)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(600 * time.Millisecond):
		}
	}
	return nil
}

// SyncShareIncremental 对比夸克分享链接与目标网盘目录，仅 0 秒增量转存尚未存在的新增文件/新子目录
// （首次保存全量转存，后续追更自动跳过已有文件，绝不重复占用网盘空间）。
func (c *Client) SyncShareIncremental(ctx context.Context, rawURL, password, targetPath string) (*SaveResult, error) {
	pwdID, passcode, ok := ParseShareLink(rawURL, password)
	if !ok {
		return nil, fmt.Errorf("不是有效的夸克分享链接")
	}

	tokURL := quarkDriveBase + "/share/sharepage/token?pr=ucpro&fr=pc&uc_param_str="
	_, _, tokData, err := c.doJSON(ctx, http.MethodPost, tokURL, map[string]any{
		"pwd_id":   pwdID,
		"passcode": passcode,
	})
	if err != nil {
		return nil, fmt.Errorf("解析夸克分享口令失败: %w", err)
	}
	var tokResp struct {
		Stoken string `json:"stoken"`
		Title  string `json:"title"`
	}
	if err := json.Unmarshal(tokData, &tokResp); err != nil || tokResp.Stoken == "" {
		return nil, fmt.Errorf("夸克分享链接已失效或提取码错误")
	}

	toPdirFID, err := c.EnsureFolder(ctx, targetPath)
	if err != nil {
		return nil, err
	}

	res := &SaveResult{Title: strings.TrimSpace(tokResp.Title)}
	if err := c.syncShareDirRecursive(ctx, pwdID, tokResp.Stoken, "0", toPdirFID, 0, res); err != nil {
		return nil, err
	}
	if res.Title == "" && len(res.RootNames) > 0 {
		res.Title = res.RootNames[0]
	}
	return res, nil
}

func (c *Client) syncShareDirRecursive(ctx context.Context, pwdID, stoken, sharePdirFID, drivePdirFID string, depth int, res *SaveResult) error {
	if depth > 4 {
		return nil
	}
	shareItems, err := c.listShareDir(ctx, pwdID, stoken, sharePdirFID)
	if err != nil {
		return fmt.Errorf("读取夸克分享文件列表失败: %w", err)
	}
	if depth == 0 {
		if len(shareItems) == 0 {
			return fmt.Errorf("夸克分享目录为空或已被删除")
		}
		for _, it := range shareItems {
			if fn := strings.TrimSpace(it.FileName); fn != "" {
				res.RootNames = append(res.RootNames, fn)
			}
		}
	}

	driveItems, err := c.listDriveDir(ctx, drivePdirFID)
	if err != nil {
		return fmt.Errorf("读取夸克目标目录失败: %w", err)
	}
	existingDirs := map[string]string{}
	existingFiles := map[string]bool{}
	for _, d := range driveItems {
		k := strings.ToLower(strings.TrimSpace(d.FileName))
		if k == "" {
			continue
		}
		if d.Dir {
			existingDirs[k] = d.FID
		} else {
			existingFiles[k] = true
		}
	}

	var toSave []shareEntry
	var subDirsToRecurse [][2]string // [shareFID, driveFID]
	for _, it := range shareItems {
		nameKey := strings.ToLower(strings.TrimSpace(it.FileName))
		if nameKey == "" || it.FID == "" {
			continue
		}
		if it.Dir {
			if existFID, ok := existingDirs[nameKey]; ok {
				// 目标网盘已有同名目录：递归对比内部新增集数
				subDirsToRecurse = append(subDirsToRecurse, [2]string{it.FID, existFID})
			} else {
				// 目标网盘尚无该目录：整目录一次性 0 秒转存
				toSave = append(toSave, it)
			}
		} else {
			if existingFiles[nameKey] {
				res.SkippedCount++
			} else {
				toSave = append(toSave, it)
			}
		}
	}

	if len(toSave) > 0 {
		if err := c.saveShareBatch(ctx, pwdID, stoken, sharePdirFID, drivePdirFID, toSave); err != nil {
			return err
		}
		res.ItemCount += len(toSave)
		for _, it := range toSave {
			if len(res.SavedNames) < 12 {
				res.SavedNames = append(res.SavedNames, it.FileName)
			}
		}
	}

	for _, pair := range subDirsToRecurse {
		if err := c.syncShareDirRecursive(ctx, pwdID, stoken, pair[0], pair[1], depth+1, res); err != nil {
			return err
		}
	}
	return nil
}

// SaveShareLink 将夸克分享链接 0 秒增量秒存到目标目录（如 /quark/RealityTV）。
func (c *Client) SaveShareLink(ctx context.Context, rawURL, password, targetPath string) (*SaveResult, error) {
	return c.SyncShareIncremental(ctx, rawURL, password, targetPath)
}

// Client 是夸克网盘网页端 API 客户端（用于 0 秒秒存分享链到指定目录，支持 Set-Cookie 自动滑动续期）。
type Client struct {
	mu              sync.Mutex
	cookie          string
	ua              string
	hc              *http.Client
	onCookieUpdated func(string)
}

// SetOnCookieUpdated 注册服务端下发新 Set-Cookie（如刷新 __puus）时的持久化回调。
func (c *Client) SetOnCookieUpdated(fn func(string)) {
	c.mu.Lock()
	c.onCookieUpdated = fn
	c.mu.Unlock()
}

// MergeSetCookies 将响应头下发的新 Set-Cookie 合并进现有 Cookie 串（仅当值有实质变化时返回 changed=true）。
func MergeSetCookies(existing string, setCookies []*http.Cookie) (string, bool) {
	if len(setCookies) == 0 {
		return existing, false
	}
	kv := map[string]string{}
	for _, seg := range strings.Split(existing, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		k, v, ok := strings.Cut(seg, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k != "" {
			kv[k] = strings.TrimSpace(v)
		}
	}
	changed := false
	for _, c := range setCookies {
		if c == nil || strings.TrimSpace(c.Name) == "" || c.MaxAge < 0 {
			continue
		}
		val := strings.TrimSpace(c.Value)
		if val == "" {
			continue
		}
		if prev, ok := kv[c.Name]; !ok || prev != val {
			kv[c.Name] = val
			changed = true
		}
	}
	if !changed {
		return existing, false
	}
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+kv[k])
	}
	return strings.Join(parts, "; "), true
}

// New 创建夸克网盘秒存客户端。
func New(cookie, ua string) (*Client, error) {
	ck := strings.TrimSpace(cookie)
	if ck == "" {
		return nil, fmt.Errorf("未配置夸克网盘 Cookie")
	}
	if strings.TrimSpace(ua) == "" {
		ua = config.DefaultUserAgent
	}
	return &Client{
		cookie: ck,
		ua:     ua,
		hc:     &http.Client{Timeout: 20 * time.Second},
	}, nil
}

func (c *Client) doJSON(ctx context.Context, method, fullURL string, payload any) (int, string, json.RawMessage, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, "", nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return 0, "", nil, err
	}
	c.mu.Lock()
	ck := c.cookie
	c.mu.Unlock()
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Referer", quarkReferer)
	req.Header.Set("Origin", "https://pan.quark.cn")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	// 自动接管夸克响应头刷新的 __puus / __pus 等会话 Cookie 实现滑动续期
	if sc := resp.Cookies(); len(sc) > 0 {
		c.mu.Lock()
		merged, changed := MergeSetCookies(c.cookie, sc)
		cb := c.onCookieUpdated
		if changed {
			c.cookie = merged
		}
		c.mu.Unlock()
		if changed && cb != nil {
			cb(merged)
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, "", nil, err
	}
	var env struct {
		Status  int             `json:"status"`
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return resp.StatusCode, string(raw), nil, fmt.Errorf("夸克接口返回非 JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 400 || env.Code != 0 {
		msg := strings.TrimSpace(env.Message)
		if msg == "" {
			msg = fmt.Sprintf("code=%d status=%d", env.Code, resp.StatusCode)
		}
		return env.Code, msg, env.Data, fmt.Errorf("夸克接口失败: %s", msg)
	}
	return 0, env.Message, env.Data, nil
}

// GetQuota 检查夸克 Cookie 是否有效并返回容量与会员类型。
func (c *Client) GetQuota(ctx context.Context) (*QuotaInfo, error) {
	u := quarkDriveBase + "/member?pr=ucpro&fr=pc&uc_param_str=&fetch_subscribe=true&_ch=home"
	_, _, data, err := c.doJSON(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		MemberType    string `json:"member_type"`
		TotalCapacity int64  `json:"total_capacity"`
		UseCapacity   int64  `json:"use_capacity"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	free := parsed.TotalCapacity - parsed.UseCapacity
	if free < 0 {
		free = 0
	}
	return &QuotaInfo{
		MemberType: parsed.MemberType,
		TotalText:  formatBytes(parsed.TotalCapacity),
		FreeText:   formatBytes(free),
	}, nil
}

// EnsureFolder 确保夸克网盘内指定相对路径（如 "/quark/RealityTV" 或 "/RealityTV"）存在并返回目录 fid。
func (c *Client) EnsureFolder(ctx context.Context, mountPath string) (string, error) {
	clean := strings.Trim(strings.TrimSpace(mountPath), "/")
	// 去掉 Alist 挂载前缀 "/quark"
	if strings.EqualFold(clean, "quark") {
		return "0", nil
	}
	if strings.HasPrefix(strings.ToLower(clean), "quark/") {
		clean = strings.TrimLeft(clean[len("quark/"):], "/")
	}
	if clean == "" {
		return "0", nil
	}

	parentFID := "0"
	for _, seg := range strings.Split(clean, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		fid, err := c.findChildDir(ctx, parentFID, seg)
		if err != nil {
			return "", err
		}
		if fid == "" {
			fid, err = c.createDir(ctx, parentFID, seg)
			if err != nil {
				return "", err
			}
		}
		parentFID = fid
	}
	return parentFID, nil
}

func (c *Client) findChildDir(ctx context.Context, parentFID, name string) (string, error) {
	u := fmt.Sprintf("%s/file/sort?pr=ucpro&fr=pc&uc_param_str=&pdir_fid=%s&_page=1&_size=200&_fetch_total=1&_fetch_sub_dirs=0&_sort=file_type:asc,updated_at:desc",
		quarkDriveBase, url.QueryEscape(parentFID))
	_, _, data, err := c.doJSON(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	var parsed struct {
		List []struct {
			FID      string `json:"fid"`
			FileName string `json:"file_name"`
			Dir      bool   `json:"dir"`
		} `json:"list"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", err
	}
	for _, f := range parsed.List {
		if f.Dir && strings.EqualFold(strings.TrimSpace(f.FileName), name) {
			return f.FID, nil
		}
	}
	return "", nil
}

func (c *Client) createDir(ctx context.Context, parentFID, name string) (string, error) {
	u := quarkDriveBase + "/file?pr=ucpro&fr=pc&uc_param_str="
	_, _, data, err := c.doJSON(ctx, http.MethodPost, u, map[string]any{
		"pdir_fid":      parentFID,
		"file_name":     name,
		"dir_path":      "",
		"dir_init_lock": false,
	})
	if err != nil {
		return "", fmt.Errorf("创建夸克目录 %s 失败: %w", name, err)
	}
	var parsed struct {
		FID string `json:"fid"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || parsed.FID == "" {
		return "", fmt.Errorf("创建夸克目录 %s 未返回 fid", name)
	}
	return parsed.FID, nil
}

func formatBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	const (
		kb = 1024.0
		mb = kb * 1024
		gb = mb * 1024
		tb = gb * 1024
	)
	f := float64(n)
	switch {
	case f >= tb:
		return fmt.Sprintf("%.2f TB", f/tb)
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	default:
		return fmt.Sprintf("%.0f KB", f/kb)
	}
}
