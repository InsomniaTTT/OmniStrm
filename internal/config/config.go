package config

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"strm-gen/internal/auth"
)

// Config 是应用的顶层配置。
type Config struct {
	Server     ServerConfig         `yaml:"server" json:"server"`
	Alist      AlistConfig          `yaml:"alist" json:"alist"`
	Subtitle   SubtitleGlobalConfig `yaml:"subtitle,omitempty" json:"subtitle,omitempty"`
	Emby       EmbyConfig           `yaml:"emby,omitempty" json:"emby,omitempty"`
	Wishlist   WishlistConfig       `yaml:"wishlist,omitempty" json:"wishlist,omitempty"`
	TVBox      TVBoxConfig          `yaml:"tvbox,omitempty" json:"tvbox,omitempty"`
	Notify     NotifyConfig         `yaml:"notify,omitempty" json:"notify,omitempty"`
	TVTracker  TVTrackerConfig      `yaml:"tv_tracker,omitempty" json:"tv_tracker,omitempty"`
	DeleteSync DeleteSyncConfig     `yaml:"delete_sync,omitempty" json:"delete_sync,omitempty"`
	Tasks      []TaskConfig         `yaml:"tasks" json:"tasks"`
}

// DeleteSyncConfig 描述 Emby/Jellyfin Webhook 触发的 115 同步删片配置（仅响应认证 Webhook，不做磁盘轮询）。
type DeleteSyncConfig struct {
	Enable          bool   `yaml:"enable,omitempty" json:"enable,omitempty"`                       // 是否启用 Webhook 同步删片
	Mode            string `yaml:"mode,omitempty" json:"mode,omitempty"`                           // confirm（默认：先入待删队列人工确认）| auto（自动移入 115 回收站）
	MaxBatch        int    `yaml:"max_batch,omitempty" json:"max_batch,omitempty"`                 // 60 秒窗口内单次自动删熔断上限，默认 5（超出自动降级为待删确认）
	RemoveEmptyDir  *bool  `yaml:"remove_empty_dir,omitempty" json:"remove_empty_dir,omitempty"`   // 删完影片后若 115 影片子目录已无视频则顺带清理空目录，默认 true
	WebhookToken    string `yaml:"webhook_token,omitempty" json:"webhook_token,omitempty"`         // Webhook 鉴权令牌（通过 ?token=... 或 X-Webhook-Token 校验）
	EmbyPathPrefix  string `yaml:"emby_path_prefix,omitempty" json:"emby_path_prefix,omitempty"`   // Emby 容器内媒体根路径前缀，默认 /media
	LocalPathPrefix string `yaml:"local_path_prefix,omitempty" json:"local_path_prefix,omitempty"` // OmniStrm 容器内本地 STRM 根路径前缀，默认 /data/strm
}

// EffectiveMode 返回生效的删片确认策略（默认 "confirm"）。
func (d DeleteSyncConfig) EffectiveMode() string {
	if strings.EqualFold(strings.TrimSpace(d.Mode), "auto") {
		return "auto"
	}
	return "confirm"
}

// EffectiveMaxBatch 返回 60 秒窗口自动删熔断上限；0 表示关闭熔断（支持整部美剧批量删），最大 500。
func (d DeleteSyncConfig) EffectiveMaxBatch() int {
	if d.MaxBatch <= 0 {
		return 0
	}
	if d.MaxBatch > 500 {
		return 500
	}
	return d.MaxBatch
}

// EffectiveRemoveEmptyDir 返回是否清理无剩余视频的 115 影片子目录（默认 true）。
func (d DeleteSyncConfig) EffectiveRemoveEmptyDir() bool {
	if d.RemoveEmptyDir == nil {
		return true
	}
	return *d.RemoveEmptyDir
}

// EffectiveEmbyPathPrefix 返回 Emby 容器内媒体根前缀（默认 "/media"）。
func (d DeleteSyncConfig) EffectiveEmbyPathPrefix() string {
	s := strings.TrimRight(strings.TrimSpace(d.EmbyPathPrefix), "/")
	if s == "" {
		return "/media"
	}
	return s
}

// EffectiveLocalPathPrefix 返回 OmniStrm 容器内 STRM 根前缀（默认 "/data/strm"）。
func (d DeleteSyncConfig) EffectiveLocalPathPrefix() string {
	s := strings.TrimRight(strings.TrimSpace(d.LocalPathPrefix), "/")
	if s == "" {
		return "/data/strm"
	}
	return s
}

// NotifyConfig 描述 Bark（管理员 iPhone 发现提醒）与 Server酱 / 微信群（入库完成播报）推送及每日 4K 新片早报配置。
type NotifyConfig struct {
	PublicURL      string        `yaml:"public_url,omitempty" json:"public_url,omitempty"`           // strm-gen 访问地址（用于通知点击直达）
	BarkURL        string        `yaml:"bark_url,omitempty" json:"bark_url,omitempty"`               // Bark 推送地址或 Device Key（支持换行/逗号填多个）
	ServerChanKeys string        `yaml:"serverchan_keys,omitempty" json:"serverchan_keys,omitempty"` // Server酱 SendKey（免实名免费，支持换行/逗号填多个发给多位微信好友）
	WeComWebhook   string        `yaml:"wecom_webhook,omitempty" json:"wecom_webhook,omitempty"`     // 企业微信群机器人 Webhook（可选）
	PushPlusToken  string        `yaml:"pushplus_token,omitempty" json:"pushplus_token,omitempty"`   // PushPlus 推送 Token（可选）
	PushPlusTopic  string        `yaml:"pushplus_topic,omitempty" json:"pushplus_topic,omitempty"`   // PushPlus 群组编码（可选）
	NotifyOnIngest *bool         `yaml:"notify_on_ingest,omitempty" json:"notify_on_ingest,omitempty"` // 手动/自动入库刷新 Emby 后是否自动推送 Server酱/微信，默认 true
	Daily4K        Daily4KConfig `yaml:"daily_4k,omitempty" json:"daily_4k,omitempty"`               // 每日 4K 新片早报定时配置
}

// EffectiveNotifyOnIngest 返回入库完成自动微信播报是否启用（默认 true）。
func (n NotifyConfig) EffectiveNotifyOnIngest() bool {
	if n.NotifyOnIngest == nil {
		return true
	}
	return *n.NotifyOnIngest
}

// Daily4KConfig 描述每天定时检查 4K 新片并推送的筛选策略。
type Daily4KConfig struct {
	Enable        *bool   `yaml:"enable,omitempty" json:"enable,omitempty"`                   // 是否启用每日早报，默认 true
	Time          string  `yaml:"time,omitempty" json:"time,omitempty"`                       // 每天几点推送（HH:MM），默认 "09:00"
	Days          int     `yaml:"days,omitempty" json:"days,omitempty"`                       // 上架时间范围（天），默认 30
	YearScope     string  `yaml:"year_scope,omitempty" json:"year_scope,omitempty"`           // 上映年份范围：recent2y（默认）| thisyear | all
	MinRating     float64 `yaml:"min_rating,omitempty" json:"min_rating,omitempty"`           // 最低豆瓣评分，默认 6.0
	HideLocal     *bool   `yaml:"hide_local,omitempty" json:"hide_local,omitempty"`           // 排除本地媒体库已有影片，默认 true
	SendWhenEmpty bool    `yaml:"send_when_empty,omitempty" json:"send_when_empty,omitempty"` // 当天无新增影片时是否也发送简报
}

// EffectiveEnable 返回每日 4K 早报是否启用（默认 true）。
func (d Daily4KConfig) EffectiveEnable() bool {
	if d.Enable == nil {
		return true
	}
	return *d.Enable
}

// EffectiveTime 返回规范化后的每日推送时间 "HH:MM"（默认 "09:00"）。
func (d Daily4KConfig) EffectiveTime() string {
	s := strings.TrimSpace(d.Time)
	if s == "" {
		return "09:00"
	}
	return s
}

// EffectiveDays 返回上架时间天数（默认 30）。
func (d Daily4KConfig) EffectiveDays() int {
	if d.Days <= 0 {
		return 30
	}
	if d.Days > 60 {
		return 60
	}
	return d.Days
}

// EffectiveYearScope 返回上映年份筛选范围（默认 "recent2y"，避免跨年初期筛选为空）。
func (d Daily4KConfig) EffectiveYearScope() string {
	switch strings.ToLower(strings.TrimSpace(d.YearScope)) {
	case "recent2y", "all", "thisyear":
		return strings.ToLower(strings.TrimSpace(d.YearScope))
	default:
		return "recent2y"
	}
}

// EffectiveMinRating 返回最低豆瓣评分门槛（默认 6.0；<0 视为 0）。
func (d Daily4KConfig) EffectiveMinRating() float64 {
	if d.MinRating == 0 {
		return 6.0
	}
	if d.MinRating < 0 {
		return 0
	}
	return d.MinRating
}

// EffectiveHideLocal 返回是否隐藏本地已有影片（默认 true）。
func (d Daily4KConfig) EffectiveHideLocal() bool {
	if d.HideLocal == nil {
		return true
	}
	return *d.HideLocal
}

// TVTrackerConfig 描述高清美剧（TV Series）定时追更配置（海盗湾 TPB + EZTV + PanSou）。
type TVTrackerConfig struct {
	Enable        *bool  `yaml:"enable,omitempty" json:"enable,omitempty"`                   // 是否启用定时追更，默认 true
	IntervalHours int    `yaml:"interval_hours,omitempty" json:"interval_hours,omitempty"`   // 巡检间隔小时数（1~24），默认 3
	DefaultMode   string `yaml:"default_mode,omitempty" json:"default_mode,omitempty"`       // 默认处理策略：notify（仅推送提醒，手动一键入库，默认）| auto（自动提交 115 离线/秒存）
	TargetTaskID  string `yaml:"target_task_id,omitempty" json:"target_task_id,omitempty"`   // 关联的剧集扫库任务 ID（留空自动匹配 TVSeries）
	TargetRoot115 string `yaml:"target_root_115,omitempty" json:"target_root_115,omitempty"` // 115 剧集根目录（默认 /115/TVSeries）
	LocalStrmRoot string `yaml:"local_strm_root,omitempty" json:"local_strm_root,omitempty"` // 本地 STRM 剧集目录（默认 /data/strm/TV_Series）
	PreferQuality string `yaml:"prefer_quality,omitempty" json:"prefer_quality,omitempty"`   // 画质偏好：2160p（4K优先，可回退1080p，默认）| 2160p_only（仅4K）| 1080p
	MinSeeders    int    `yaml:"min_seeders,omitempty" json:"min_seeders,omitempty"`         // 磁力最低做种数，默认 3
}

// EffectiveEnable 返回美剧定时追更是否启用（默认 true）。
func (t TVTrackerConfig) EffectiveEnable() bool {
	if t.Enable == nil {
		return true
	}
	return *t.Enable
}

// EffectiveIntervalHours 返回巡检间隔小时数（默认 3）。
func (t TVTrackerConfig) EffectiveIntervalHours() int {
	if t.IntervalHours <= 0 {
		return 3
	}
	if t.IntervalHours > 24 {
		return 24
	}
	return t.IntervalHours
}

// EffectiveDefaultMode 返回默认追更动作模式（默认 "notify"）。
func (t TVTrackerConfig) EffectiveDefaultMode() string {
	if strings.EqualFold(strings.TrimSpace(t.DefaultMode), "auto") {
		return "auto"
	}
	return "notify"
}

// EffectivePreferQuality 返回默认画质策略（默认 "2160p"）。
func (t TVTrackerConfig) EffectivePreferQuality() string {
	switch strings.ToLower(strings.TrimSpace(t.PreferQuality)) {
	case "2160p_only", "1080p", "2160p":
		return strings.ToLower(strings.TrimSpace(t.PreferQuality))
	default:
		return "2160p"
	}
}

// EffectiveMinSeeders 返回最低做种数（默认 3）。
func (t TVTrackerConfig) EffectiveMinSeeders() int {
	if t.MinSeeders <= 0 {
		return 3
	}
	return t.MinSeeders
}

// TVBoxConfig 描述内置于 strm-gen 的 TVBox 苹果 CMS 采集源、M3U8 去广告代理与 reality TV 追更配置。
type TVBoxConfig struct {
	TargetDir    string           `yaml:"target_dir,omitempty" json:"target_dir,omitempty"`         // 输出目录，默认 /data/strm/reality TV
	ProxyMode    string           `yaml:"proxy_mode,omitempty" json:"proxy_mode,omitempty"`         // "proxy"（默认：内置 M3U8 去广告代理）| "direct"（原始直链）
	ProxyBaseURL string           `yaml:"proxy_base_url,omitempty" json:"proxy_base_url,omitempty"` // 写入 .strm 的代理基址，如 http://192.168.1.10:15000
	ProxySecret  string           `yaml:"proxy_secret,omitempty" json:"proxy_secret,omitempty"`     // 可选 HMAC 签名密钥（留空自动派生）
	AutoSync     TVBoxAutoSyncCfg `yaml:"auto_sync,omitempty" json:"auto_sync,omitempty"`           // 定时自动同步最新综艺/热播剧（只增不删）
	Sites        []TVBoxSite      `yaml:"sites,omitempty" json:"sites,omitempty"`                   // 苹果 CMS JSON 采集源列表
}

// TVBoxAutoSyncCfg 描述定时自动同步最新热门综艺/剧集的策略（严格只增不删，永不自动删除旧资源）。
type TVBoxAutoSyncCfg struct {
	Enable      bool     `yaml:"enable,omitempty" json:"enable,omitempty"`             // 是否开启定时自动同步
	Categories  []string `yaml:"categories,omitempty" json:"categories,omitempty"`     // 分类关键词，如 ["综艺", "真人秀"]
	Limit       int      `yaml:"limit,omitempty" json:"limit,omitempty"`               // 每次最多同步最新 N 部，默认 30
	RecentHours int      `yaml:"recent_hours,omitempty" json:"recent_hours,omitempty"` // 最近多少小时内更新，默认 168（7天）
}

// TVBoxSite 表示单个苹果 CMS JSON 采集源（type=1，免网盘 Token）。
type TVBoxSite struct {
	Key     string `yaml:"key" json:"key"`
	Name    string `yaml:"name" json:"name"`
	API     string `yaml:"api" json:"api"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
}

// EmbyConfig 描述 Emby/Jellyfin 媒体服务器联动配置（用于许愿入库后自动触发媒体库刷新）。
type EmbyConfig struct {
	URL    string `yaml:"url,omitempty" json:"url,omitempty"`         // Emby 地址，如 http://192.168.1.10:18096
	APIKey string `yaml:"api_key,omitempty" json:"api_key,omitempty"` // Emby API Key
}

// WishlistConfig 描述许愿中心的多源搜索与 115/夸克 离线秒存扩展配置。
type WishlistConfig struct {
	PanSouURL     string      `yaml:"pansou_url,omitempty" json:"pansou_url,omitempty"`           // 本地 PanSou 服务地址，如 http://192.168.1.10:8888
	Cookie115     string      `yaml:"cookie_115,omitempty" json:"cookie_115,omitempty"`           // 可选独立 115 Cookie；留空时自动复用 Alist 115 Cloud 登录态
	QuarkCookie   string      `yaml:"quark_cookie,omitempty" json:"quark_cookie,omitempty"`       // 可选夸克网页 Cookie，用于许愿中心 0 秒秒存 pan.quark.cn 4K 分享链
	TorznabURL    string      `yaml:"torznab_url,omitempty" json:"torznab_url,omitempty"`         // 可选 Prowlarr/Jackett Torznab 聚合搜索 URL
	TorznabKey    string      `yaml:"torznab_key,omitempty" json:"torznab_key,omitempty"`         // 可选 Torznab API Key
	AdultVODSites []TVBoxSite `yaml:"adult_vod_sites,omitempty" json:"adult_vod_sites,omitempty"` // 用户自定义的私密在线源（标准苹果CMS/TVBox JSON 接口，完全独立于 reality TV）
	AdultVODDir   string      `yaml:"adult_vod_dir,omitempty" json:"adult_vod_dir,omitempty"`     // 按需保存私密 .strm 的本地目录（留空自动匹配私密任务目录）
}

// SubtitleGlobalConfig 描述全局在线字幕源（迅雷免配置特征码源 + 可选 Assrt 二级源）与防风控限速参数。
type SubtitleGlobalConfig struct {
	AssrtToken string `yaml:"assrt_token,omitempty" json:"assrt_token,omitempty"` // 可选 Assrt API Token；留空仅使用免配置迅雷源
	WaitMs     int    `yaml:"wait_ms,omitempty" json:"wait_ms,omitempty"`         // 远程视频 60KB Range 特征码抽样最小间隔（毫秒），默认 1500
}

// EffectiveWaitMs 返回远程 60KB Range 读取的生效限速间隔（默认 1500ms，最低 200ms 保护网盘直链）。
func (s SubtitleGlobalConfig) EffectiveWaitMs() int {
	if s.WaitMs <= 0 {
		return 1500
	}
	if s.WaitMs < 200 {
		return 200
	}
	return s.WaitMs
}

// ServerConfig 描述 HTTP 服务与 WebUI 登录认证配置。
type ServerConfig struct {
	Listen string     `yaml:"listen" json:"listen"`                 // HTTP 监听地址，默认 :8080
	Auth   AuthConfig `yaml:"auth,omitempty" json:"auth,omitempty"` // 登录认证设置
}

// AuthConfig 描述管理员登录与 API Key 鉴权配置。
// PasswordHash 带有 json:"-"，绝不通过 HTTP 配置接口暴露或被普通配置保存覆盖。
type AuthConfig struct {
	Enabled      *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`             // 是否开启登录认证；未配置且无密码时进入首次引导
	Username     string `yaml:"username,omitempty" json:"username,omitempty"`           // 管理员用户名，默认 admin
	PasswordHash string `yaml:"password_hash,omitempty" json:"-"`                       // PBKDF2-SHA256 密码哈希
	SessionHours int    `yaml:"session_hours,omitempty" json:"session_hours,omitempty"` // 记住登录的会话有效期（小时），默认 168
	APIKey       string `yaml:"api_key,omitempty" json:"api_key,omitempty"`             // 可选脚本调用 Bearer API Key
}

// EffectiveUsername 返回生效的管理员用户名（默认 admin）。
func (a AuthConfig) EffectiveUsername() string {
	if u := strings.TrimSpace(a.Username); u != "" {
		return u
	}
	return "admin"
}

// EffectiveSessionHours 返回有效的会话保持小时数（默认 168 小时 / 7 天）。
func (a AuthConfig) EffectiveSessionHours() int {
	if a.SessionHours <= 0 {
		return 168
	}
	if a.SessionHours > 8760 {
		return 8760
	}
	return a.SessionHours
}

// AlistConfig 描述 OpenList/Alist 服务器连接，仅支持令牌认证。
type AlistConfig struct {
	BaseURL   string `yaml:"base_url" json:"base_url"`     // 服务器地址，如 https://alist.example.com
	Token     string `yaml:"token" json:"token"`           // 永久令牌
	WaitTime  int    `yaml:"wait_time" json:"wait_time"`   // API 请求最小间隔，毫秒；0 表示不限速
	UserAgent string `yaml:"user_agent" json:"user_agent"` // HTTP User-Agent；115 等网盘会按 UA 校验下载签名，留空用默认
}

// HTTPAuthConfig 描述访问 HTTP(S) 目录树或 HTTP 伴生文件时的可选鉴权配置。
// 内网免鉴权场景下可全部留空。
type HTTPAuthConfig struct {
	Username string `yaml:"username,omitempty" json:"username,omitempty"` // Basic Auth 用户名（可选）
	Password string `yaml:"password,omitempty" json:"password,omitempty"` // Basic Auth 密码（可选）
	Header   string `yaml:"header,omitempty" json:"header,omitempty"`     // 自定义 Authorization 请求头，如 "Bearer xxx"（优先于 Basic Auth）
}

// IsEmpty 返回该鉴权配置是否为空。
func (a *HTTPAuthConfig) IsEmpty() bool {
	if a == nil {
		return true
	}
	return strings.TrimSpace(a.Username) == "" &&
		a.Password == "" &&
		strings.TrimSpace(a.Header) == ""
}

// Clone 返回鉴权配置的深拷贝。
func (a *HTTPAuthConfig) Clone() *HTTPAuthConfig {
	if a == nil {
		return nil
	}
	cp := *a
	return &cp
}

// DefaultUserAgent 默认 UA。Go 默认 UA (Go-http-client) 会被 115 网盘的
// 下载签名校验拒绝（403 invalid signature），因此默认使用浏览器 UA。
const DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

// 数据源类型。
const (
	SourceOpenList = "openlist" // 数据源 A：OpenList/Alist API
	SourceTree115  = "tree_115" // 数据源 B：115 导出目录树文本
	SourceLocalFS  = "local_fs" // 数据源 C：本地/NFS/SMB 挂载目录
)

// STRM 内容模式。
const (
	// 数据源 A（openlist）模式
	ModeAlistURL    = "alist_url"    // OpenList 下载直链 {base_url}/d/...?sign=...
	ModeAlistPath   = "alist_path"   // OpenList 内部路径
	ModePathReplace = "path_replace" // 路径/URL 前缀替换（三源通用）

	// 数据源 B（tree_115）与数据源 C（local_fs）通用模式
	ModeHTTPURL = "http_url" // HTTP(S) 访问链接（public_url + 相对路径）
	ModeRawPath = "raw_path" // 原始路径（目录树内路径或本地路径）
)

var validSourceTypes = map[string]bool{
	SourceOpenList: true,
	SourceTree115:  true,
	SourceLocalFS:  true,
}

var openListModes = map[string]bool{
	ModeAlistURL:    true,
	ModeAlistPath:   true,
	ModePathReplace: true,
}

var genericModes = map[string]bool{
	ModeHTTPURL:     true,
	ModeRawPath:     true,
	ModePathReplace: true,
}

// cronParser 与 app 层调度器一致（6 段带秒），用于保存配置前预校验 cron 表达式，
// 避免非法表达式保存成功但任务静默不被注册。
var cronParser = cron.NewParser(cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// TaskConfig 描述一个 STRM 生成任务。
type TaskConfig struct {
	ID         string `yaml:"id" json:"id"`
	Name       string `yaml:"name" json:"name"`
	Enabled    *bool  `yaml:"enabled" json:"enabled"`                             // 是否启用，默认 true；禁用时定时/手动均不运行
	SourceType string `yaml:"source_type,omitempty" json:"source_type,omitempty"` // 数据源类型：openlist（默认）/ tree_115 / local_fs
	Cron       string `yaml:"cron" json:"cron"`                                   // 6 段 cron（带秒），留空表示仅手动触发
	SourceDir  string `yaml:"source_dir" json:"source_dir"`                       // openlist 远端目录 / tree_115 树内根前缀 / local_fs 本地绝对路径
	TargetDir  string `yaml:"target_dir" json:"target_dir"`                       // 本地 strm 输出目录
	Mode       string `yaml:"mode" json:"mode"`

	// 共享输出映射字段
	PublicURL string `yaml:"public_url,omitempty" json:"public_url,omitempty"` // openlist(alist_url) 覆盖公网地址 / tree_115 & local_fs(http_url) 的 HTTP 访问前缀
	URLPrefix string `yaml:"url_prefix,omitempty" json:"url_prefix,omitempty"` // path_replace：被替换前缀（tree_115/local_fs 留空默认使用 source_dir）
	PrefixTo  string `yaml:"prefix_to,omitempty" json:"prefix_to,omitempty"`   // path_replace：替换为的目标前缀（支持本地路径或 http(s):// 链接）
	URLEncode *bool  `yaml:"url_encode,omitempty" json:"url_encode,omitempty"` // 路径是否按段 URL 编码
	WithSign  bool   `yaml:"with_sign,omitempty" json:"with_sign,omitempty"`   // openlist(path_replace)：URL 末尾是否附加签名（?sign=）

	// 数据源 B（tree_115）专属字段
	TreeFile string          `yaml:"tree_file,omitempty" json:"tree_file,omitempty"` // 目录树位置：本地路径/glob、http(s):// 直链或 openlist:/// 路径
	HTTPAuth *HTTPAuthConfig `yaml:"http_auth,omitempty" json:"http_auth,omitempty"` // 访问 HTTP(S) 目录树或伴生文件时的可选鉴权（免鉴权可留空）

	// 数据源 C（local_fs）专属字段
	SentinelFile string `yaml:"sentinel_file,omitempty" json:"sentinel_file,omitempty"` // 挂载点哨兵文件，缺失时中止任务并阻断 sync_delete
	SkipSymlinks *bool  `yaml:"skip_symlinks,omitempty" json:"skip_symlinks,omitempty"` // 是否跳过符号链接，默认 true

	// 目录对比增量（仅 openlist 数据源可用）
	DirDiff      bool `yaml:"dir_diff,omitempty" json:"dir_diff,omitempty"`             // 对比远端目录 modified 快照，跳过未变子目录
	DirDiffDepth int  `yaml:"dir_diff_depth,omitempty" json:"dir_diff_depth,omitempty"` // 展开对比目录层级，默认 1（一级子目录）

	// 通用执行与保护策略
	Overwrite          bool           `yaml:"overwrite" json:"overwrite"`
	Concurrency        int            `yaml:"concurrency" json:"concurrency"`
	VideoExts          []string       `yaml:"video_exts" json:"video_exts"`                                           // 留空使用默认视频后缀
	MinVideoSizeMB     int            `yaml:"min_video_size_mb,omitempty" json:"min_video_size_mb,omitempty"`         // 最小视频体积（MB），小于此值自动过滤；0 表示不过滤
	ExcludePatterns    []string       `yaml:"exclude_patterns,omitempty" json:"exclude_patterns,omitempty"`           // 排除关键词或通配符列表（匹配文件名、目录名或相对路径）
	CleanAdNames       *bool              `yaml:"clean_ad_names,omitempty" json:"clean_ad_names,omitempty"`               // 自动去除本地目录/文件名中的资源站广告前缀，默认 true（不影响 115 播放直链）
	SyncDelete         bool               `yaml:"sync_delete" json:"sync_delete"`                                         // 删除远端已不存在的本地 strm
	MinVideosForDelete int                `yaml:"min_videos_for_delete,omitempty" json:"min_videos_for_delete,omitempty"` // 触发 sync_delete 的最低扫描视频数，默认 1
	OnlyNew            bool               `yaml:"only_new" json:"only_new"`                                               // 仅处理基线后新增/变化的文件
	Download           DownloadConfig     `yaml:"download" json:"download"`                                               // 伴生文件下载/拷贝
	AutoSubtitle       AutoSubtitleConfig `yaml:"auto_subtitle,omitempty" json:"auto_subtitle,omitempty"`                 // 在线中文字幕自动下载与存量无字幕补全
}

// AutoSubtitleConfig 描述任务级在线中文字幕自动匹配与存量旧资源补全策略。
type AutoSubtitleConfig struct {
	Enable    bool   `yaml:"enable,omitempty" json:"enable,omitempty"`         // 新发现无伴生字幕的视频自动在线下载中文字幕
	Backfill  bool   `yaml:"backfill,omitempty" json:"backfill,omitempty"`     // 扫描后顺带渐进补全本地存量无外挂字幕的旧 .strm 资源
	Prefer    string `yaml:"prefer,omitempty" json:"prefer,omitempty"`         // 多字幕择优偏好：bilingual（默认，简英双语优先）| simplified | traditional
	RetryDays int    `yaml:"retry_days,omitempty" json:"retry_days,omitempty"` // 未找到合格中文字幕的冷却重试天数，默认 7 天
}

// EffectivePrefer 返回生效的多字幕语言偏好（默认 bilingual）。
func (a AutoSubtitleConfig) EffectivePrefer() string {
	switch strings.ToLower(strings.TrimSpace(a.Prefer)) {
	case "simplified":
		return "simplified"
	case "traditional":
		return "traditional"
	default:
		return "bilingual"
	}
}

// EffectiveRetryDays 返回未命中字幕资源的冷却重试天数（默认 7 天）。
func (a AutoSubtitleConfig) EffectiveRetryDays() int {
	if a.RetryDays <= 0 {
		return 7
	}
	if a.RetryDays > 90 {
		return 90
	}
	return a.RetryDays
}

// DownloadConfig 描述伴生文件（字幕/图片/NFO 等）下载。
type DownloadConfig struct {
	Enable      bool     `yaml:"enable" json:"enable"`
	Subtitle    bool     `yaml:"subtitle" json:"subtitle"`   // .ass .srt .ssa .sub
	Image       bool     `yaml:"image" json:"image"`         // .png .jpg .jpeg
	Nfo         bool     `yaml:"nfo" json:"nfo"`             // .nfo
	OtherExt    []string `yaml:"other_ext" json:"other_ext"` // 自定义后缀
	Concurrency int      `yaml:"concurrency" json:"concurrency"`
}

// DefaultVideoExts 是默认的视频文件后缀。
var DefaultVideoExts = []string{
	".mp4", ".mkv", ".flv", ".avi", ".wmv",
	".ts", ".rmvb", ".webm", ".mpg", ".m2ts", ".mov",
}

// 伴生文件默认后缀。
var (
	SubtitleExts = []string{".ass", ".srt", ".ssa", ".sub"}
	ImageExts    = []string{".png", ".jpg", ".jpeg"}
	NfoExts      = []string{".nfo"}
)

// IsEnabled 返回任务是否启用（默认启用）。
func (t *TaskConfig) IsEnabled() bool {
	return t.Enabled == nil || *t.Enabled
}

// EffectiveSourceType 返回任务生效的数据源类型（默认 openlist）。
func (t *TaskConfig) EffectiveSourceType() string {
	if s := strings.TrimSpace(t.SourceType); s != "" {
		return s
	}
	return SourceOpenList
}

// EncodeEnabled 返回 HTTP 链接模式下是否做逐段 URL 编码（默认开启）。
func (t *TaskConfig) EncodeEnabled() bool {
	return t.URLEncode == nil || *t.URLEncode
}

// PathReplaceEncodeEnabled 返回 path_replace 模式下是否做逐段 URL 编码。
// 显式指定 url_encode 时完全遵从用户配置；未指定时 openlist 默认开启，
// tree_115 / local_fs 仅在 prefix_to 为 http(s):// 链接时默认开启，本地路径默认不编码。
func (t *TaskConfig) PathReplaceEncodeEnabled() bool {
	if t.URLEncode != nil {
		return *t.URLEncode
	}
	if t.EffectiveSourceType() == SourceOpenList {
		return true
	}
	return IsHTTPPrefix(t.PrefixTo)
}

// SkipSymlinksEnabled 返回 local_fs 扫描是否跳过符号链接（默认开启）。
func (t *TaskConfig) SkipSymlinksEnabled() bool {
	return t.SkipSymlinks == nil || *t.SkipSymlinks
}

// CleanAdNamesEnabled 返回是否默认去除本地目录与文件名中的网站广告前缀（默认开启）。
func (t *TaskConfig) CleanAdNamesEnabled() bool {
	return t.CleanAdNames == nil || *t.CleanAdNames
}

// MinVideosGuard 返回执行 sync_delete 前要求的最小扫描视频数（最小为 1）。
func (t *TaskConfig) MinVideosGuard() int {
	if t.MinVideosForDelete <= 0 {
		return 1
	}
	return t.MinVideosForDelete
}

// EffectiveDirDiffDepth 返回目录对比增量的展开层级（默认 1，即对比一级子目录）。
func (t *TaskConfig) EffectiveDirDiffDepth() int {
	if t.DirDiffDepth <= 0 {
		return 1
	}
	return t.DirDiffDepth
}

// MinVideoSizeBytes 返回最小视频体积字节数阈值（<=0 表示不限制）。
func (t *TaskConfig) MinVideoSizeBytes() int64 {
	if t.MinVideoSizeMB <= 0 {
		return 0
	}
	return int64(t.MinVideoSizeMB) << 20
}

// Exts 返回任务生效的视频后缀列表（统一小写、补点号）。
func (t *TaskConfig) Exts() []string {
	exts := t.VideoExts
	if len(exts) == 0 {
		exts = DefaultVideoExts
	}
	return normalizeExts(exts)
}

// DownloadExts 返回需要下载的伴生文件后缀集合。
func (t *TaskConfig) DownloadExts() map[string]bool {
	out := map[string]bool{}
	if !t.Download.Enable {
		return out
	}
	add := func(exts []string) {
		for _, e := range normalizeExts(exts) {
			out[e] = true
		}
	}
	if t.Download.Subtitle {
		add(SubtitleExts)
	}
	if t.Download.Image {
		add(ImageExts)
	}
	if t.Download.Nfo {
		add(NfoExts)
	}
	add(t.Download.OtherExt)
	return out
}

func normalizeExts(exts []string) []string {
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		out = append(out, e)
	}
	return out
}

// IsHTTPPrefix 判断字符串是否以 http:// 或 https:// 开头（大小写不敏感）。
func IsHTTPPrefix(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

// IsHTTPTreeFile 判断 tree_file 是否为 HTTP(S) 链接。
func IsHTTPTreeFile(raw string) bool {
	return IsHTTPPrefix(raw)
}

// IsOpenListTreeFile 判断 tree_file 是否为 openlist:// 协议路径。
func IsOpenListTreeFile(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(low, "openlist://")
}

// ParseOpenListTreePath 解析 openlist:///dir/file_or_glob 形式的路径，返回规范化后的 OpenList 内部路径。
func ParseOpenListTreePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !IsOpenListTreeFile(trimmed) {
		return "", fmt.Errorf("必须以 openlist:// 开头")
	}
	rest := trimmed[len("openlist://"):]
	if !strings.HasPrefix(rest, "/") {
		return "", fmt.Errorf("openlist:// 后必须紧跟以 / 开头的 OpenList 内部路径（例如 openlist:///115/目录树/*_目录树.txt）")
	}
	clean := path.Clean(rest)
	if clean == "/" || clean == "." || strings.HasSuffix(rest, "/") {
		return "", fmt.Errorf("openlist:// 目录树路径必须指向具体文件或文件名通配符")
	}
	return clean, nil
}

// NormalizeBaseURL 清理首尾空白与末尾斜杠；非空且未带协议时默认补 https://。
func NormalizeBaseURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	return strings.TrimRight(u, "/")
}

// ValidateHTTPAuth 校验任务级可选 HTTP 鉴权配置。
func ValidateHTTPAuth(a *HTTPAuthConfig) error {
	if a.IsEmpty() {
		return nil
	}
	if strings.ContainsAny(a.Header, "\r\n") {
		return fmt.Errorf("http_auth.header 不能包含换行符")
	}
	if strings.TrimSpace(a.Header) == "" && strings.TrimSpace(a.Username) == "" && a.Password != "" {
		return fmt.Errorf("配置 http_auth.password 时必须同时填写 http_auth.username（或改用 http_auth.header）")
	}
	return nil
}

// ValidateHTTPURL 校验字符串是否为有效的 http(s) 地址。
func ValidateHTTPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("必须为有效的 http(s) 地址")
	}
	return nil
}

// ValidateHTTPPrefixURL 校验用作路径拼接前缀的 http(s) 地址（不允许携带查询参数或片段）。
func ValidateHTTPPrefixURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("必须为有效的 http(s) 地址")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(trimmed, "#") {
		return fmt.Errorf("前缀地址不能包含查询参数（?）或片段（#）")
	}
	return nil
}

// SameOriginURL 判断两个 HTTP(S) URL 是否同源（scheme 与 host:port 大小写不敏感一致）。
func SameOriginURL(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Scheme == "" || ua.Host == "" || ub.Scheme == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

func cleanGenericPathPrefix(raw string, isLocalFS bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if IsHTTPPrefix(s) {
		return strings.TrimRight(s, "/")
	}
	if isLocalFS {
		return filepath.Clean(s)
	}
	if strings.HasPrefix(s, "/") {
		return path.Clean(s)
	}
	return strings.TrimRight(s, "/")
}

func isRootDir(p string) bool {
	clean := filepath.Clean(p)
	return filepath.Dir(clean) == clean
}

// pathOverlap 判断两个目录是否相同或互为祖先（用于 sync_delete 的 target_dir 冲突检测）。
func pathOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	return isAncestorDir(a, b) || isAncestorDir(b, a)
}

func isAncestorDir(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Validate 校验配置，返回第一个错误。
func (c *Config) Validate() error {
	if _, err := net.ResolveTCPAddr("tcp", c.Server.Listen); err != nil {
		return fmt.Errorf("server.listen 非法: %w", err)
	}
	if c.Server.Auth.PasswordHash != "" && !auth.IsValidHash(c.Server.Auth.PasswordHash) {
		return fmt.Errorf("server.auth.password_hash 格式非法")
	}
	if c.Server.Auth.SessionHours < 0 || c.Server.Auth.SessionHours > 8760 {
		return fmt.Errorf("server.auth.session_hours 必须在 0~8760 之间")
	}

	if strings.TrimSpace(c.Alist.BaseURL) != "" {
		if err := ValidateHTTPURL(NormalizeBaseURL(c.Alist.BaseURL)); err != nil {
			return fmt.Errorf("alist.base_url 非法: %w", err)
		}
	}
	if c.Subtitle.WaitMs < 0 || c.Subtitle.WaitMs > 60000 {
		return fmt.Errorf("subtitle.wait_ms 必须在 0~60000 之间")
	}
	if strings.TrimSpace(c.Emby.URL) != "" {
		if err := ValidateHTTPURL(NormalizeBaseURL(c.Emby.URL)); err != nil {
			return fmt.Errorf("emby.url 非法: %w", err)
		}
	}
	if strings.TrimSpace(c.Wishlist.PanSouURL) != "" {
		if err := ValidateHTTPURL(NormalizeBaseURL(c.Wishlist.PanSouURL)); err != nil {
			return fmt.Errorf("wishlist.pansou_url 非法: %w", err)
		}
	}
	if strings.TrimSpace(c.Wishlist.TorznabURL) != "" {
		if err := ValidateHTTPURL(NormalizeBaseURL(c.Wishlist.TorznabURL)); err != nil {
			return fmt.Errorf("wishlist.torznab_url 非法: %w", err)
		}
	}
	if strings.TrimSpace(c.TVBox.ProxyBaseURL) != "" {
		if err := ValidateHTTPURL(NormalizeBaseURL(c.TVBox.ProxyBaseURL)); err != nil {
			return fmt.Errorf("tvbox.proxy_base_url 非法: %w", err)
		}
	}
	if pm := strings.ToLower(strings.TrimSpace(c.TVBox.ProxyMode)); pm != "" && pm != "proxy" && pm != "direct" {
		return fmt.Errorf("tvbox.proxy_mode 非法 %q（可选 proxy / direct）", c.TVBox.ProxyMode)
	}
	for i, s := range c.TVBox.Sites {
		if strings.TrimSpace(s.Key) == "" || strings.TrimSpace(s.API) == "" {
			return fmt.Errorf("tvbox.sites[%d]: key 与 api 不能为空", i)
		}
		if err := ValidateHTTPURL(strings.TrimSpace(s.API)); err != nil {
			return fmt.Errorf("tvbox.sites[%d].api 非法: %w", i, err)
		}
	}
	if strings.TrimSpace(c.Notify.PublicURL) != "" {
		if err := ValidateHTTPURL(NormalizeBaseURL(c.Notify.PublicURL)); err != nil {
			return fmt.Errorf("notify.public_url 非法: %w", err)
		}
	}
	if strings.TrimSpace(c.Notify.WeComWebhook) != "" {
		if err := ValidateHTTPURL(strings.TrimSpace(c.Notify.WeComWebhook)); err != nil {
			return fmt.Errorf("notify.wecom_webhook 非法: %w", err)
		}
	}
	if t := strings.TrimSpace(c.Notify.Daily4K.Time); t != "" {
		var hh, mm int
		if n, err := fmt.Sscanf(t, "%d:%d", &hh, &mm); err != nil || n != 2 || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
			return fmt.Errorf("notify.daily_4k.time 格式非法 %q（应为 HH:MM，如 09:00）", t)
		}
	}
	if c.TVTracker.IntervalHours < 0 || c.TVTracker.IntervalHours > 24 {
		return fmt.Errorf("tv_tracker.interval_hours 必须在 0~24 之间")
	}
	if dm := strings.ToLower(strings.TrimSpace(c.TVTracker.DefaultMode)); dm != "" && dm != "notify" && dm != "auto" {
		return fmt.Errorf("tv_tracker.default_mode 非法 %q（可选 notify / auto）", c.TVTracker.DefaultMode)
	}
	if pq := strings.ToLower(strings.TrimSpace(c.TVTracker.PreferQuality)); pq != "" && pq != "2160p" && pq != "2160p_only" && pq != "1080p" {
		return fmt.Errorf("tv_tracker.prefer_quality 非法 %q（可选 2160p / 2160p_only / 1080p）", c.TVTracker.PreferQuality)
	}
	if dm := strings.ToLower(strings.TrimSpace(c.DeleteSync.Mode)); dm != "" && dm != "confirm" && dm != "auto" {
		return fmt.Errorf("delete_sync.mode 非法 %q（可选 confirm / auto）", c.DeleteSync.Mode)
	}
	if c.DeleteSync.MaxBatch < 0 || c.DeleteSync.MaxBatch > 500 {
		return fmt.Errorf("delete_sync.max_batch 必须在 0~500 之间")
	}

	needAlist := false
	seen := map[string]bool{}

	for i, t := range c.Tasks {
		if strings.TrimSpace(t.ID) == "" {
			return fmt.Errorf("tasks[%d]: id 不能为空", i)
		}
		if t.ID != strings.TrimSpace(t.ID) || t.ID == "." || t.ID == ".." || strings.ContainsAny(t.ID, "/\\") {
			return fmt.Errorf("tasks[%d]: id %q 不能包含空白或路径分隔符", i, t.ID)
		}
		if seen[t.ID] {
			return fmt.Errorf("tasks[%d]: id %q 重复", i, t.ID)
		}
		seen[t.ID] = true

		if strings.TrimSpace(t.TargetDir) == "" {
			return fmt.Errorf("task %q: target_dir 不能为空", t.ID)
		}
		if !filepath.IsAbs(t.TargetDir) {
			return fmt.Errorf("task %q: target_dir %q 必须为绝对路径", t.ID, t.TargetDir)
		}
		if isRootDir(t.TargetDir) {
			return fmt.Errorf("task %q: target_dir 不能为文件系统根目录 %q", t.ID, t.TargetDir)
		}
		if t.MinVideosForDelete < 0 {
			return fmt.Errorf("task %q: min_videos_for_delete 不能为负数", t.ID)
		}
		if t.MinVideoSizeMB < 0 {
			return fmt.Errorf("task %q: min_video_size_mb 不能为负数", t.ID)
		}
		if t.DirDiffDepth < 0 || t.DirDiffDepth > 5 {
			return fmt.Errorf("task %q: dir_diff_depth 必须在 0~5 之间", t.ID)
		}
		if p := strings.ToLower(strings.TrimSpace(t.AutoSubtitle.Prefer)); p != "" && p != "bilingual" && p != "simplified" && p != "traditional" {
			return fmt.Errorf("task %q: auto_subtitle.prefer 非法 %q（可选 bilingual / simplified / traditional）", t.ID, t.AutoSubtitle.Prefer)
		}
		if t.AutoSubtitle.RetryDays < 0 || t.AutoSubtitle.RetryDays > 365 {
			return fmt.Errorf("task %q: auto_subtitle.retry_days 必须在 0~365 之间", t.ID)
		}
		if t.Cron != "" {
			if _, err := cronParser.Parse(t.Cron); err != nil {
				return fmt.Errorf("task %q: cron 表达式非法: %w", t.ID, err)
			}
		}

		srcType := t.EffectiveSourceType()
		if !validSourceTypes[srcType] {
			return fmt.Errorf("task %q: 非法 source_type %q", t.ID, t.SourceType)
		}

		switch srcType {
		case SourceOpenList:
			if err := validateOpenListTask(t); err != nil {
				return err
			}
			if t.IsEnabled() {
				needAlist = true
			}
		case SourceTree115:
			if err := validateTree115Task(t); err != nil {
				return err
			}
			if t.IsEnabled() && IsOpenListTreeFile(t.TreeFile) {
				needAlist = true
			}
		case SourceLocalFS:
			if err := validateLocalFSTask(t); err != nil {
				return err
			}
		}
	}

	if needAlist {
		if strings.TrimSpace(c.Alist.BaseURL) == "" {
			return fmt.Errorf("存在启用中的 OpenList 任务或 openlist:// 目录树任务，alist.base_url 不能为空")
		}
		if strings.TrimSpace(c.Alist.Token) == "" {
			return fmt.Errorf("存在启用中的 OpenList 任务或 openlist:// 目录树任务，alist.token 不能为空（仅支持令牌认证）")
		}
	}

	// 开启 sync_delete 的任务会删除 target_dir 下不属于自己的 strm，
	// 与任何其他启用中的任务目录重叠（无论对方是否开启 sync_delete）都会误删其产物，必须禁止。
	// 禁用的任务不参与校验：其不会运行，重新启用时需再次保存并触发本校验。
	for i := range c.Tasks {
		if !c.Tasks[i].SyncDelete || !c.Tasks[i].IsEnabled() {
			continue
		}
		for j := range c.Tasks {
			if i == j || !c.Tasks[j].IsEnabled() {
				continue
			}
			if pathOverlap(c.Tasks[i].TargetDir, c.Tasks[j].TargetDir) {
				return fmt.Errorf("task %q 开启了 sync_delete，与 task %q 的 target_dir 重叠（%s 与 %s），会误删其产物",
					c.Tasks[i].ID, c.Tasks[j].ID, c.Tasks[i].TargetDir, c.Tasks[j].TargetDir)
			}
		}
	}
	return nil
}

func validateOpenListTask(t TaskConfig) error {
	if strings.TrimSpace(t.SourceDir) == "" {
		return fmt.Errorf("task %q: source_dir 不能为空", t.ID)
	}
	if !strings.HasPrefix(t.SourceDir, "/") {
		return fmt.Errorf("task %q: source_dir %q 必须以 / 开头", t.ID, t.SourceDir)
	}
	if strings.TrimSpace(t.TreeFile) != "" || !t.HTTPAuth.IsEmpty() ||
		strings.TrimSpace(t.SentinelFile) != "" || t.SkipSymlinks != nil {
		return fmt.Errorf("task %q: openlist 数据源不能配置其他数据源专属字段", t.ID)
	}
	mode := t.Mode
	if mode == "" {
		mode = ModeAlistURL
	}
	if !openListModes[mode] {
		return fmt.Errorf("task %q: 非法 mode %q", t.ID, t.Mode)
	}
	if mode == ModePathReplace && strings.TrimSpace(t.URLPrefix) == "" {
		return fmt.Errorf("task %q: path_replace 模式必须配置 url_prefix", t.ID)
	}
	if t.WithSign && mode != ModePathReplace {
		return fmt.Errorf("task %q: with_sign 仅 path_replace 模式可用", t.ID)
	}
	if t.PublicURL != "" {
		if mode != ModeAlistURL {
			return fmt.Errorf("task %q: public_url 仅 alist_url 模式可用", t.ID)
		}
		if !IsHTTPPrefix(t.PublicURL) {
			return fmt.Errorf("task %q: public_url 必须以 http:// 或 https:// 开头", t.ID)
		}
		if err := ValidateHTTPURL(t.PublicURL); err != nil {
			return fmt.Errorf("task %q: public_url %w", t.ID, err)
		}
	}
	return nil
}

func validateTree115Task(t TaskConfig) error {
	treeFile := strings.TrimSpace(t.TreeFile)
	if treeFile == "" {
		return fmt.Errorf("task %q: tree_115 数据源必须配置 tree_file", t.ID)
	}
	switch {
	case IsHTTPTreeFile(treeFile):
		if err := ValidateHTTPURL(treeFile); err != nil {
			return fmt.Errorf("task %q: tree_file %w", t.ID, err)
		}
	case IsOpenListTreeFile(treeFile):
		if _, err := ParseOpenListTreePath(treeFile); err != nil {
			return fmt.Errorf("task %q: tree_file %w", t.ID, err)
		}
	}
	if err := ValidateHTTPAuth(t.HTTPAuth); err != nil {
		return fmt.Errorf("task %q: %w", t.ID, err)
	}
	if strings.TrimSpace(t.SourceDir) == "" {
		return fmt.Errorf("task %q: source_dir 不能为空", t.ID)
	}
	if !strings.HasPrefix(t.SourceDir, "/") {
		return fmt.Errorf("task %q: source_dir %q 必须以 / 开头", t.ID, t.SourceDir)
	}
	if t.WithSign || t.DirDiff || t.DirDiffDepth > 0 || strings.TrimSpace(t.SentinelFile) != "" || t.SkipSymlinks != nil {
		return fmt.Errorf("task %q: tree_115 数据源不能配置其他数据源专属字段", t.ID)
	}
	mode := t.Mode
	if mode == "" {
		mode = ModeHTTPURL
	}
	if !genericModes[mode] {
		return fmt.Errorf("task %q: tree_115 不支持 mode %q（可选 http_url / raw_path / path_replace）", t.ID, t.Mode)
	}
	if err := validateGenericOutputMode(t, mode, true); err != nil {
		return err
	}
	if IsHTTPTreeFile(treeFile) && t.Download.Enable && !t.HTTPAuth.IsEmpty() {
		var outHTTP string
		switch mode {
		case ModeHTTPURL:
			outHTTP = strings.TrimSpace(t.PublicURL)
		case ModePathReplace:
			if IsHTTPPrefix(t.PrefixTo) {
				outHTTP = strings.TrimSpace(t.PrefixTo)
			}
		}
		if outHTTP != "" && !SameOriginURL(treeFile, outHTTP) {
			return fmt.Errorf("task %q: 开启伴生下载且配置 http_auth 时，HTTP 目录树与 HTTP 输出前缀必须同源，防止凭据跨站泄漏（不同源请将目录树改为本地路径或 openlist://）", t.ID)
		}
	}
	return nil
}

func validateLocalFSTask(t TaskConfig) error {
	if strings.TrimSpace(t.SourceDir) == "" {
		return fmt.Errorf("task %q: source_dir 不能为空", t.ID)
	}
	if !filepath.IsAbs(t.SourceDir) {
		return fmt.Errorf("task %q: local_fs 数据源 source_dir %q 必须为本地绝对路径", t.ID, t.SourceDir)
	}
	if strings.TrimSpace(t.TreeFile) != "" || !t.HTTPAuth.IsEmpty() || t.WithSign || t.DirDiff || t.DirDiffDepth > 0 {
		return fmt.Errorf("task %q: local_fs 数据源不能配置其他数据源专属字段", t.ID)
	}
	if strings.TrimSpace(t.SentinelFile) != "" && !filepath.IsAbs(t.SentinelFile) {
		return fmt.Errorf("task %q: sentinel_file %q 必须为绝对路径", t.ID, t.SentinelFile)
	}
	mode := t.Mode
	if mode == "" {
		mode = ModeHTTPURL
	}
	if !genericModes[mode] {
		return fmt.Errorf("task %q: local_fs 不支持 mode %q（可选 http_url / raw_path / path_replace）", t.ID, t.Mode)
	}
	return validateGenericOutputMode(t, mode, false)
}

func validateGenericOutputMode(t TaskConfig, mode string, requireSlashURLPrefix bool) error {
	switch mode {
	case ModeHTTPURL:
		if strings.TrimSpace(t.PublicURL) == "" {
			return fmt.Errorf("task %q: http_url 模式必须配置 public_url", t.ID)
		}
		if err := ValidateHTTPPrefixURL(t.PublicURL); err != nil {
			return fmt.Errorf("task %q: public_url %w", t.ID, err)
		}
		if strings.TrimSpace(t.URLPrefix) != "" || strings.TrimSpace(t.PrefixTo) != "" {
			return fmt.Errorf("task %q: http_url 模式不能配置 url_prefix / prefix_to", t.ID)
		}
	case ModeRawPath:
		if strings.TrimSpace(t.PublicURL) != "" || strings.TrimSpace(t.URLPrefix) != "" || strings.TrimSpace(t.PrefixTo) != "" {
			return fmt.Errorf("task %q: raw_path 模式不能配置 public_url / url_prefix / prefix_to", t.ID)
		}
	case ModePathReplace:
		if strings.TrimSpace(t.PublicURL) != "" {
			return fmt.Errorf("task %q: path_replace 模式不能配置 public_url", t.ID)
		}
		if up := strings.TrimSpace(t.URLPrefix); up != "" {
			if requireSlashURLPrefix && !strings.HasPrefix(up, "/") {
				return fmt.Errorf("task %q: url_prefix %q 必须以 / 开头", t.ID, t.URLPrefix)
			}
			var normSrc, normUp string
			if requireSlashURLPrefix {
				normSrc = path.Clean(strings.TrimSpace(t.SourceDir))
				normUp = path.Clean(up)
			} else {
				normSrc = filepath.ToSlash(filepath.Clean(strings.TrimSpace(t.SourceDir)))
				normUp = filepath.ToSlash(filepath.Clean(up))
			}
			trimUp := strings.TrimRight(normUp, "/")
			matched := (trimUp == "" && strings.HasPrefix(normSrc, "/")) ||
				normSrc == trimUp ||
				strings.HasPrefix(normSrc, trimUp+"/")
			if !matched {
				return fmt.Errorf("task %q: url_prefix %q 必须为 source_dir %q 的前缀（或留空默认替换 source_dir）", t.ID, t.URLPrefix, t.SourceDir)
			}
		}
		if pt := strings.TrimSpace(t.PrefixTo); IsHTTPPrefix(pt) {
			if err := ValidateHTTPPrefixURL(pt); err != nil {
				return fmt.Errorf("task %q: prefix_to %w", t.ID, err)
			}
		}
	}
	return nil
}

// Normalize 填充默认值并规范化路径与 URL。
func (c *Config) Normalize() {
	if c.Server.Listen == "" {
		c.Server.Listen = ":8080"
	}
	c.Server.Auth.Username = strings.TrimSpace(c.Server.Auth.Username)
	c.Server.Auth.APIKey = strings.TrimSpace(c.Server.Auth.APIKey)

	c.Alist.BaseURL = NormalizeBaseURL(c.Alist.BaseURL)
	if c.Alist.UserAgent == "" {
		c.Alist.UserAgent = DefaultUserAgent
	}
	if c.Alist.WaitTime < 0 {
		c.Alist.WaitTime = 0
	}
	c.Subtitle.AssrtToken = strings.TrimSpace(c.Subtitle.AssrtToken)
	if c.Subtitle.WaitMs < 0 {
		c.Subtitle.WaitMs = 0
	}
	c.Emby.URL = strings.TrimRight(strings.TrimSpace(c.Emby.URL), "/")
	c.Emby.APIKey = strings.TrimSpace(c.Emby.APIKey)
	c.DeleteSync.Mode = strings.ToLower(strings.TrimSpace(c.DeleteSync.Mode))
	c.DeleteSync.WebhookToken = strings.TrimSpace(c.DeleteSync.WebhookToken)
	c.DeleteSync.EmbyPathPrefix = strings.TrimRight(strings.TrimSpace(c.DeleteSync.EmbyPathPrefix), "/")
	c.DeleteSync.LocalPathPrefix = strings.TrimRight(strings.TrimSpace(c.DeleteSync.LocalPathPrefix), "/")
	c.Wishlist.PanSouURL = strings.TrimRight(strings.TrimSpace(c.Wishlist.PanSouURL), "/")
	c.Wishlist.Cookie115 = strings.TrimSpace(c.Wishlist.Cookie115)
	c.Wishlist.TorznabURL = strings.TrimSpace(c.Wishlist.TorznabURL)
	c.Wishlist.TorznabKey = strings.TrimSpace(c.Wishlist.TorznabKey)
	c.TVBox.TargetDir = strings.TrimSpace(c.TVBox.TargetDir)
	if c.TVBox.TargetDir != "" {
		c.TVBox.TargetDir = filepath.Clean(c.TVBox.TargetDir)
	}
	c.TVBox.ProxyMode = strings.ToLower(strings.TrimSpace(c.TVBox.ProxyMode))
	c.TVBox.ProxyBaseURL = strings.TrimRight(strings.TrimSpace(c.TVBox.ProxyBaseURL), "/")
	c.TVBox.ProxySecret = strings.TrimSpace(c.TVBox.ProxySecret)
	for i := range c.TVBox.Sites {
		c.TVBox.Sites[i].Key = strings.TrimSpace(c.TVBox.Sites[i].Key)
		c.TVBox.Sites[i].Name = strings.TrimSpace(c.TVBox.Sites[i].Name)
		c.TVBox.Sites[i].API = strings.TrimSpace(c.TVBox.Sites[i].API)
	}

	for i := range c.Tasks {
		t := &c.Tasks[i]
		if t.Name == "" {
			t.Name = t.ID
		}
		t.SourceType = t.EffectiveSourceType()

		t.SourceDir = strings.TrimSpace(t.SourceDir)
		switch t.SourceType {
		case SourceLocalFS:
			if t.SourceDir != "" {
				t.SourceDir = filepath.Clean(t.SourceDir)
			}
		default:
			if strings.HasPrefix(t.SourceDir, "/") {
				t.SourceDir = path.Clean(t.SourceDir)
			}
		}

		t.TargetDir = strings.TrimSpace(t.TargetDir)
		if t.TargetDir != "" {
			t.TargetDir = filepath.Clean(t.TargetDir)
		}

		// 仅 openlist 数据源兼容旧版 mode: local_path -> path_replace。
		if t.SourceType == SourceOpenList && t.Mode == "local_path" {
			t.Mode = ModePathReplace
		}
		if t.Mode == "" {
			switch t.SourceType {
			case SourceOpenList:
				t.Mode = ModeAlistURL
			default:
				t.Mode = ModeHTTPURL
			}
		}

		t.PublicURL = strings.TrimRight(strings.TrimSpace(t.PublicURL), "/")
		if t.SourceType == SourceOpenList {
			t.URLPrefix = strings.TrimSpace(t.URLPrefix)
			t.PrefixTo = strings.TrimSpace(t.PrefixTo)
		} else {
			isLocal := t.SourceType == SourceLocalFS
			t.URLPrefix = cleanGenericPathPrefix(t.URLPrefix, isLocal)
			t.PrefixTo = cleanGenericPathPrefix(t.PrefixTo, isLocal)
		}
		t.TreeFile = strings.TrimSpace(t.TreeFile)
		if t.HTTPAuth != nil {
			t.HTTPAuth.Username = strings.TrimSpace(t.HTTPAuth.Username)
			t.HTTPAuth.Header = strings.TrimSpace(t.HTTPAuth.Header)
			if t.HTTPAuth.IsEmpty() {
				t.HTTPAuth = nil
			}
		}
		t.SentinelFile = strings.TrimSpace(t.SentinelFile)
		if t.SentinelFile != "" {
			t.SentinelFile = filepath.Clean(t.SentinelFile)
		}

		if t.Concurrency <= 0 {
			t.Concurrency = 50
		}
		if t.Download.Enable && t.Download.Concurrency <= 0 {
			t.Download.Concurrency = 5
		}
		t.AutoSubtitle.Prefer = strings.ToLower(strings.TrimSpace(t.AutoSubtitle.Prefer))
		if len(t.ExcludePatterns) > 0 {
			cleaned := make([]string, 0, len(t.ExcludePatterns))
			seenPat := map[string]bool{}
			for _, p := range t.ExcludePatterns {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				low := strings.ToLower(p)
				if !seenPat[low] {
					seenPat[low] = true
					cleaned = append(cleaned, p)
				}
			}
			if len(cleaned) == 0 {
				t.ExcludePatterns = nil
			} else {
				t.ExcludePatterns = cleaned
			}
		}
	}
}

// Task 按 ID 查找任务。
func (c *Config) Task(id string) *TaskConfig {
	for i := range c.Tasks {
		if c.Tasks[i].ID == id {
			return &c.Tasks[i]
		}
	}
	return nil
}

// Load 从文件加载配置并校验。
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // 拒绝未知字段，配置项拼写错误时直接报错而非静默忽略
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	// 配置文件含 API 令牌与密码哈希，确保仅属主可读写。
	_ = os.Chmod(path, 0o600)
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Save 将配置写回文件。
func Save(path string, cfg *Config) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	// 原子写（临时文件 + 改名），避免写盘中途崩溃留下截断配置；配置文件含令牌，仅属主可读写。
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
