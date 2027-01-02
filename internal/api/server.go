// Package api 提供配置管理、认证鉴权、源连通性测试与任务触发的 HTTP 接口，并内嵌 WebUI。
package api

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"strm-gen/internal/app"
	"strm-gen/internal/auth"
	"strm-gen/internal/config"
	"strm-gen/internal/emby"
	"strm-gen/internal/notify"
	"strm-gen/internal/quark"
	"strm-gen/internal/source"
	"strm-gen/internal/strm"
	"strm-gen/internal/tvbox"
	"strm-gen/internal/tvtracker"
	"strm-gen/internal/wishlist"
)

//go:embed web
var webFS embed.FS

// Server 是 HTTP 服务。
type Server struct {
	app         *app.App
	mux         *http.ServeMux
	handler     http.Handler
	sessions    *auth.SessionManager
	limiter     *auth.LoginLimiter
	loginSem    chan struct{}
	envAuth     envAuthConfig
	quarkStream *quark.StreamProxy

	authMu       sync.Mutex
	authRevision uint64
}

// New 创建 HTTP API 服务并初始化会话、限流与安全响应头中间件。
func New(a *app.App) *Server {
	s := &Server{
		app:         a,
		mux:         http.NewServeMux(),
		sessions:    auth.NewSessionManager(),
		limiter:     auth.NewLoginLimiter(),
		loginSem:    make(chan struct{}, 4),
		envAuth:     loadEnvAuth(),
		quarkStream: quark.NewStreamProxy(nil),
	}
	s.routes()
	s.handler = withSecurityHeaders(s.mux)
	return s
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

var version string

// SetVersion 设置 WebUI /api/version 返回的版本号，由 main 包注入。
func SetVersion(v string) { version = v }

func (s *Server) routes() {
	// 公开接口（版本、认证状态、初始化、登录、注销与前端静态页面）
	s.mux.HandleFunc("GET /api/version", s.getVersion)
	s.mux.HandleFunc("GET /api/auth/status", s.getAuthStatus)
	s.mux.HandleFunc("POST /api/auth/setup", s.postAuthSetup)
	s.mux.HandleFunc("POST /api/auth/login", s.postAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.postAuthLogout)
	// 内置 M3U8 去广告播放代理（由 HMAC 签名鉴权，供 Emby/Infuse/网页端直接拉流）
	s.mux.HandleFunc("GET /api/vod/m3u8", s.serveVodM3U8)
	s.mux.HandleFunc("OPTIONS /api/vod/m3u8", s.serveVodM3U8)
	s.mux.HandleFunc("GET /api/vod/play.m3u8", s.serveVodM3U8)
	s.mux.HandleFunc("OPTIONS /api/vod/play.m3u8", s.serveVodM3U8)
	// 内置夸克分片并发流加速代理（由派生令牌 + *.drive.quark.cn 白名单鉴权，纯内存透传不转码）
	s.mux.HandleFunc("GET /api/quark/stream", s.serveQuarkStream)
	s.mux.HandleFunc("HEAD /api/quark/stream", s.serveQuarkStream)
	s.mux.HandleFunc("OPTIONS /api/quark/stream", s.serveQuarkStream)
	s.mux.HandleFunc("GET /api/quark/{token}/d/{path...}", s.serveQuarkPathStream)
	s.mux.HandleFunc("HEAD /api/quark/{token}/d/{path...}", s.serveQuarkPathStream)
	s.mux.HandleFunc("OPTIONS /api/quark/{token}/d/{path...}", s.serveQuarkPathStream)
	// Emby / Jellyfin / OmniStrm.Webhook 删片回调接口（由独立 Webhook Token 鉴权，不做磁盘轮询）
	s.mux.HandleFunc("POST /api/emby/webhook", s.embyWebhook)

	// 受保护业务接口
	s.mux.HandleFunc("GET /api/config", s.requireAuth(s.getConfig))
	s.mux.HandleFunc("PUT /api/config", s.requireAuth(s.putConfig))
	s.mux.HandleFunc("GET /api/tasks", s.requireAuth(s.listTasks))
	s.mux.HandleFunc("POST /api/tasks/{id}/run", s.requireAuth(s.runTask))
	s.mux.HandleFunc("POST /api/tasks/{id}/subtitles", s.requireAuth(s.runTaskSubtitles))
	s.mux.HandleFunc("GET /api/tasks/{id}/logs", s.requireAuth(s.getTaskLogs))
	s.mux.HandleFunc("POST /api/alist/test", s.requireAuth(s.testAlist))
	s.mux.HandleFunc("POST /api/sources/test", s.requireAuth(s.testSource))
	s.mux.HandleFunc("POST /api/emby/test", s.requireAuth(s.testEmby))
	s.mux.HandleFunc("POST /api/wish/search", s.requireAuth(s.wishSearch))
	s.mux.HandleFunc("GET /api/wish/recent4k", s.requireAuth(s.wishRecent4K))
	s.mux.HandleFunc("GET /api/wish/poster", s.requireAuth(s.wishPosterProxy))
	s.mux.HandleFunc("GET /api/wish/targets", s.requireAuth(s.wishTargets))
	s.mux.HandleFunc("POST /api/wish/submit", s.requireAuth(s.wishSubmit))
	s.mux.HandleFunc("GET /api/wish/list", s.requireAuth(s.wishList))
	s.mux.HandleFunc("DELETE /api/wish/{id}", s.requireAuth(s.wishDelete))
	s.mux.HandleFunc("POST /api/wish/{id}/retry", s.requireAuth(s.wishRetry))
	s.mux.HandleFunc("PUT /api/wish/{id}/follow", s.requireAuth(s.wishSetFollow))
	s.mux.HandleFunc("POST /api/wish/follow-now", s.requireAuth(s.wishFollowNow))
	s.mux.HandleFunc("POST /api/adult-vod/test", s.requireAuth(s.adultVodTest))
	s.mux.HandleFunc("POST /api/adult-vod/import", s.requireAuth(s.adultVodImport))
	s.mux.HandleFunc("POST /api/adult-vod/preview", s.requireAuth(s.adultVodPreview))
	s.mux.HandleFunc("GET /api/adult-vod/m3u8", s.requireAuth(s.adultVodServeM3U8))
	s.mux.HandleFunc("POST /api/adult-vod/save-strm", s.requireAuth(s.adultVodSaveStrm))
	s.mux.HandleFunc("GET /api/quark/status", s.requireAuth(s.quarkStatus))
	s.mux.HandleFunc("GET /api/quark/stream/stats", s.requireAuth(s.quarkStreamStats))
	s.mux.HandleFunc("POST /api/quark/qr/start", s.requireAuth(s.quarkQRStart))
	s.mux.HandleFunc("POST /api/quark/qr/confirm", s.requireAuth(s.quarkQRConfirm))
	s.mux.HandleFunc("POST /api/quark/webqr/start", s.requireAuth(s.quarkWebQRStart))
	s.mux.HandleFunc("POST /api/quark/webqr/poll", s.requireAuth(s.quarkWebQRPoll))
	s.mux.HandleFunc("GET /api/tvbox/state", s.requireAuth(s.tvboxState))
	s.mux.HandleFunc("POST /api/tvbox/search", s.requireAuth(s.tvboxSearch))
	s.mux.HandleFunc("POST /api/tvbox/preview", s.requireAuth(s.tvboxPreview))
	s.mux.HandleFunc("POST /api/tvbox/add", s.requireAuth(s.tvboxAdd))
	s.mux.HandleFunc("POST /api/tvbox/sync", s.requireAuth(s.tvboxSync))
	s.mux.HandleFunc("PUT /api/tvbox/shows/{key}/follow", s.requireAuth(s.tvboxSetFollow))
	s.mux.HandleFunc("DELETE /api/tvbox/shows/{key}", s.requireAuth(s.tvboxRemove))
	s.mux.HandleFunc("POST /api/tvbox/import", s.requireAuth(s.tvboxImport))
	s.mux.HandleFunc("POST /api/tvbox/test", s.requireAuth(s.tvboxTestSite))
	s.mux.HandleFunc("POST /api/notify/test", s.requireAuth(s.notifyTest))
	s.mux.HandleFunc("POST /api/notify/test-ingest", s.requireAuth(s.notifyTestIngest))
	s.mux.HandleFunc("GET /api/notify/broadcast/diff", s.requireAuth(s.broadcastDiff))
	s.mux.HandleFunc("POST /api/notify/broadcast/push", s.requireAuth(s.broadcastPush))
	s.mux.HandleFunc("POST /api/notify/broadcast/reset", s.requireAuth(s.broadcastReset))
	s.mux.HandleFunc("GET /api/notify/daily4k/state", s.requireAuth(s.daily4KState))
	s.mux.HandleFunc("POST /api/notify/daily4k/run", s.requireAuth(s.daily4KRun))
	s.mux.HandleFunc("GET /api/tvtracker/state", s.requireAuth(s.tvTrackerState))
	s.mux.HandleFunc("GET /api/tvtracker/library", s.requireAuth(s.tvTrackerLibrary))
	s.mux.HandleFunc("POST /api/tvtracker/shows", s.requireAuth(s.tvTrackerAddShow))
	s.mux.HandleFunc("PUT /api/tvtracker/shows/{id}", s.requireAuth(s.tvTrackerUpdateShow))
	s.mux.HandleFunc("DELETE /api/tvtracker/shows/{id}", s.requireAuth(s.tvTrackerRemoveShow))
	s.mux.HandleFunc("POST /api/tvtracker/check", s.requireAuth(s.tvTrackerCheck))
	s.mux.HandleFunc("POST /api/tvtracker/shows/{id}/check", s.requireAuth(s.tvTrackerCheckShow))
	s.mux.HandleFunc("POST /api/tvtracker/shows/{id}/episodes/{ep}/submit", s.requireAuth(s.tvTrackerSubmitEp))
	s.mux.HandleFunc("POST /api/tvtracker/shows/{id}/episodes/{ep}/ignore", s.requireAuth(s.tvTrackerIgnoreEp))
	s.mux.HandleFunc("GET /api/delsync/state", s.requireAuth(s.deleteSyncState))
	s.mux.HandleFunc("POST /api/delsync/rebuild", s.requireAuth(s.deleteSyncRebuild))
	s.mux.HandleFunc("POST /api/delsync/gen-token", s.requireAuth(s.deleteSyncGenToken))
	s.mux.HandleFunc("POST /api/delsync/pending/clear", s.requireAuth(s.deleteSyncClear))
	s.mux.HandleFunc("POST /api/delsync/pending/{id}/confirm", s.requireAuth(s.deleteSyncConfirm))
	s.mux.HandleFunc("POST /api/delsync/pending/{id}/ignore", s.requireAuth(s.deleteSyncIgnore))
	s.mux.HandleFunc("POST /api/auth/password", s.requireAuth(s.postAuthPassword))
	s.mux.HandleFunc("PUT /api/auth/settings", s.requireAuth(s.putAuthSettings))

	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	fileSrv := http.FileServerFS(static)
	s.mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		fileSrv.ServeHTTP(w, r)
	}))
}

func (s *Server) Handler() http.Handler { return s.handler }

// --- handlers ---

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.Config())
}

func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var cfg config.Config
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	dec.DisallowUnknownFields() // 拒绝未知字段，配置项拼写错误时直接报错而非静默忽略
	if err := dec.Decode(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	if err := s.app.UpdateConfig(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// TaskView 是任务配置 + 运行状态 + 下次触发时间的组合视图。
type TaskView struct {
	config.TaskConfig
	Running      bool                 `json:"running"`
	FullScan     bool                 `json:"full_scan,omitempty"`
	SubBackfill  bool                 `json:"sub_backfill,omitempty"`
	CurrentDir   string               `json:"current_dir,omitempty"`
	LastStart    *time.Time           `json:"last_start,omitempty"`
	LastEnd      *time.Time           `json:"last_end,omitempty"`
	LastError    string               `json:"last_error,omitempty"`
	Stats        *strm.Stats          `json:"stats,omitempty"`
	RecentEvents []strm.ActivityEvent `json:"recent_events,omitempty"`
	NextRun      *time.Time           `json:"next_run,omitempty"`
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	statuses := s.app.Statuses()
	nextRuns := s.app.NextRuns()
	views := make([]TaskView, 0, len(cfg.Tasks))
	for _, t := range cfg.Tasks {
		v := TaskView{TaskConfig: t}
		if st, ok := statuses[t.ID]; ok {
			v.Running = st.Running
			v.FullScan = st.FullScan
			v.SubBackfill = st.SubBackfill
			v.CurrentDir = st.CurrentDir
			v.LastStart = st.LastStart
			v.LastEnd = st.LastEnd
			v.LastError = st.LastError
			if st.Stats != nil {
				v.Stats = st.Stats
			}
			if len(st.RecentEvents) > 0 {
				v.RecentEvents = st.RecentEvents
			}
		}
		if n, ok := nextRuns[t.ID]; ok {
			v.NextRun = &n
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) runTask(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	id := r.PathValue("id")
	qFull := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("full")))
	forceFull := qFull == "1" || qFull == "true"
	if err := s.app.StartTaskWithOptions(id, forceFull); err != nil {
		switch {
		case errors.Is(err, app.ErrTaskNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, app.ErrTaskDisabled), errors.Is(err, app.ErrTaskRunning):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	mode := "incremental"
	if forceFull {
		mode = "full"
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "scan_mode": mode})
}

func (s *Server) runTaskSubtitles(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	id := r.PathValue("id")
	qForce := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("force")))
	forceRetry := qForce == "1" || qForce == "true"
	if err := s.app.StartSubtitleBackfill(id, forceRetry); err != nil {
		switch {
		case errors.Is(err, app.ErrTaskNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, app.ErrTaskDisabled), errors.Is(err, app.ErrTaskRunning):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "started", "mode": "subtitle_backfill", "force": forceRetry})
}

func (s *Server) getTaskLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var afterSeq int64
	if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			afterSeq = parsed
		}
	}
	logs, err := s.app.TaskLogs(id, afterSeq)
	if err != nil {
		if errors.Is(err, app.ErrTaskNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

type testReq struct {
	BaseURL   string `json:"base_url"`
	Token     string `json:"token"`
	UserAgent string `json:"user_agent"`
}

func (s *Server) testAlist(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req testReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	baseURL := config.NormalizeBaseURL(req.BaseURL)
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "base_url 不能为空")
		return
	}
	if u, err := url.Parse(baseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeError(w, http.StatusBadRequest, "base_url 非法，必须为有效的 http(s) 地址")
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeError(w, http.StatusBadRequest, "token 不能为空")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := app.TestAlist(ctx, baseURL, token, strings.TrimSpace(req.UserAgent)); err != nil {
		writeError(w, http.StatusBadGateway, "连接失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type sourceTestPayload struct {
	app.SourceTestRequest
	UseSaved bool `json:"use_saved"`
}

func (s *Server) testSource(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var payload sourceTestPayload
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}

	req := payload.SourceTestRequest
	if payload.UseSaved {
		cfg := s.app.Config()
		normReqBase := config.NormalizeBaseURL(req.BaseURL)
		if req.BaseURL == "" || source.SameOriginURL(normReqBase, cfg.Alist.BaseURL) {
			if req.BaseURL == "" {
				req.BaseURL = cfg.Alist.BaseURL
			}
			if req.Token == "" {
				req.Token = cfg.Alist.Token
			}
			if req.UserAgent == "" {
				req.UserAgent = cfg.Alist.UserAgent
			}
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, err := app.TestSource(ctx, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) testEmby(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		URL    string `json:"url"`
		APIKey string `json:"api_key"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	info, err := emby.New(req.URL, req.APIKey).Test(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"message": fmt.Sprintf("Emby 连接成功：%s (v%s)", info.ServerName, info.Version),
		"info":    info,
	})
}

func (s *Server) wishSearch(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		Query    string `json:"query"`
		Category string `json:"category"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		writeError(w, http.StatusBadRequest, "请输入片名、剧名或 IMDB 编号")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	res := s.wishSearchWithPrivateVOD(ctx, req.Query, req.Category)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) wishRecent4K(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days := 30
	if rawDays := strings.TrimSpace(q.Get("days")); rawDays != "" {
		if v, err := strconv.Atoi(rawDays); err == nil && v >= 1 && v <= 60 {
			days = v
		}
	}
	ref := strings.ToLower(strings.TrimSpace(q.Get("refresh")))
	forceRefresh := ref == "1" || ref == "true"

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	res := s.app.Wishlist().Recent4K(ctx, days, forceRefresh)
	writeJSON(w, http.StatusOK, res)
}

var posterProxyClient = wishlist.NewIPv4HTTPClient(10 * time.Second)

// wishPosterProxy 代理白名单域名的海报图片（如 doubanio.com），解决移动端浏览器防盗链与 img9 节点返回 HTML 拦截页破图问题。
func (s *Server) wishPosterProxy(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("u"))
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		http.Error(w, "invalid poster url", http.StatusBadRequest)
		return
	}
	host := strings.ToLower(u.Hostname())
	isDouban := strings.HasSuffix(host, ".doubanio.com") || host == "doubanio.com"
	allowed := isDouban || strings.HasSuffix(host, ".telesco.pe")
	if !allowed {
		http.Error(w, "forbidden poster host", http.StatusForbidden)
		return
	}

	// 豆瓣 img9 节点会对服务端 Go TLS 指纹返回 text/html 拦截页，而 img2/img3 托管完全相同的海报文件且直出 image/jpeg。
	// 当请求为 doubanio.com 时，自动按高可用顺序尝试多个镜像节点直至拿到有效图片。
	candidates := []string{u.String()}
	if isDouban && strings.HasPrefix(host, "img") {
		altHosts := []string{"img2.doubanio.com", "img3.doubanio.com", "img1.doubanio.com"}
		seen := map[string]bool{}
		var ordered []string
		addHost := func(h string) {
			if seen[h] {
				return
			}
			seen[h] = true
			cp := *u
			cp.Host = h
			ordered = append(ordered, cp.String())
		}
		if host != "img9.doubanio.com" {
			addHost(host)
		}
		for _, ah := range altHosts {
			addHost(ah)
		}
		addHost(host)
		candidates = ordered
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	var lastStatus = http.StatusBadGateway
	for _, targetURL := range candidates {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if reqErr != nil {
			continue
		}
		req.Header.Set("User-Agent", config.DefaultUserAgent)
		req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
		if isDouban {
			req.Header.Set("Referer", "https://movie.douban.com/")
		}
		resp, doErr := posterProxyClient.Do(req)
		if doErr != nil {
			continue
		}
		ct := resp.Header.Get("Content-Type")
		if resp.StatusCode == http.StatusOK && strings.HasPrefix(strings.ToLower(ct), "image/") {
			defer func() { _ = resp.Body.Close() }()
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, io.LimitReader(resp.Body, 4<<20))
			return
		}
		lastStatus = resp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
	}
	if lastStatus == http.StatusOK {
		lastStatus = http.StatusBadGateway
	}
	http.Error(w, "poster unavailable", lastStatus)
}

func (s *Server) wishTargets(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	quota, qErr := s.app.Wishlist().Quota(ctx)
	quarkTV, _ := quark.GetAlistQuarkStatus(ctx, cfg.Alist.BaseURL, cfg.Alist.Token)
	out := map[string]any{
		"targets":           s.app.Wishlist().Targets(),
		"pansou_configured": strings.TrimSpace(cfg.Wishlist.PanSouURL) != "",
		"quark_tv":          quarkTV,
		"quark_cookie_set":  strings.TrimSpace(cfg.Wishlist.QuarkCookie) != "",
		"emby_configured":   strings.TrimSpace(cfg.Emby.URL) != "" && strings.TrimSpace(cfg.Emby.APIKey) != "",
	}
	if quota != nil {
		out["quota"] = quota
	}
	if qErr != nil {
		out["quota_error"] = qErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) wishSubmit(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req wishlist.SubmitRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	item, err := s.app.Wishlist().Submit(ctx, req)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, item)
}

func (s *Server) wishList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.Wishlist().List())
}

func (s *Server) wishDelete(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	id := r.PathValue("id")
	if !s.app.Wishlist().Delete(id) {
		writeError(w, http.StatusNotFound, "许愿记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) wishRetry(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	id := r.PathValue("id")
	if err := s.app.Wishlist().RetrySync(id); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "retrying"})
}

func (s *Server) wishSetFollow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		AutoFollow bool `json:"auto_follow"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体非法")
		return
	}
	item, ok := s.app.Wishlist().SetAutoFollow(r.PathValue("id"), req.AutoFollow)
	if !ok {
		writeError(w, http.StatusNotFound, "许愿记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) wishFollowNow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	sum, err := s.app.Wishlist().CheckQuarkFollowNow(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

// --- 夸克网盘 QuarkTV 302 扫码登录与状态接口 ---

func (s *Server) quarkStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	st, err := quark.GetAlistQuarkStatus(ctx, cfg.Alist.BaseURL, cfg.Alist.Token)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	out := map[string]any{
		"tv":         st,
		"cookie_set": strings.TrimSpace(cfg.Wishlist.QuarkCookie) != "",
	}
	if ck := strings.TrimSpace(cfg.Wishlist.QuarkCookie); ck != "" {
		if qc, err := quark.New(ck, cfg.Alist.UserAgent); err == nil {
			qc.SetOnCookieUpdated(func(newCK string) {
				_ = s.app.SaveQuarkCookie(newCK)
			})
			if q, qErr := qc.GetQuota(ctx); qErr == nil {
				out["quota"] = q
			} else {
				out["quota_error"] = qErr.Error()
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) quarkWebQRStart(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, err := quark.StartWebQR(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) quarkWebQRPoll(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Token) == "" {
		writeError(w, http.StatusBadRequest, "缺少扫码 token")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, err := quark.PollWebQR(ctx, req.Token)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if res.Status == "ok" && res.Cookie != "" {
		if err := s.app.SaveQuarkCookie(res.Cookie); err != nil {
			writeError(w, http.StatusInternalServerError, "保存夸克 Cookie 失败: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) quarkQRStart(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	cfg := s.app.Config()
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	st, err := quark.StartAlistQuarkQR(ctx, cfg.Alist.BaseURL, cfg.Alist.Token)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) quarkQRConfirm(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	cfg := s.app.Config()
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	st, err := quark.ConfirmAlistQuarkQR(ctx, cfg.Alist.BaseURL, cfg.Alist.Token)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) validQuarkStreamTokens() []string {
	var tokens []string
	if sec := s.app.TVBox().EffectiveSecret(); sec != "" {
		tokens = append(tokens, quark.DeriveStreamToken(sec))
	}
	if s.envAuth.setupToken != "" {
		tokens = append(tokens, quark.DeriveStreamToken(s.envAuth.setupToken))
	}
	return tokens
}

func (s *Server) serveQuarkStream(w http.ResponseWriter, r *http.Request) {
	s.quarkStream.ServeStream(w, r, s.validQuarkStreamTokens()...)
}

func (s *Server) serveQuarkPathStream(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	token := r.PathValue("token")
	rawPath := r.PathValue("path")
	s.quarkStream.ServeAlistPath(w, r, token, cfg.Alist.BaseURL, cfg.Alist.Token, rawPath, s.validQuarkStreamTokens()...)
}

func (s *Server) quarkStreamStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.quarkStream.Stats())
}

// --- 内置 TVBox M3U8 去广告代理与 reality TV 追剧接口 ---

func (s *Server) serveVodM3U8(w http.ResponseWriter, r *http.Request) {
	// 允许 Emby Web (Chrome/Edge/Safari hls.js) 跨端口/跨域名直接拉取 M3U8，实现客户端本地解码
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Range, Origin, Accept, Content-Type")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Type, X-Ads-Stripped")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	q := r.URL.Query()
	siteKey := strings.TrimSpace(q.Get("site"))
	vodID := strings.TrimSpace(q.Get("id"))
	epIdx, _ := strconv.Atoi(strings.TrimSpace(q.Get("ep")))
	sig := strings.TrimSpace(q.Get("sig"))
	if siteKey == "" || vodID == "" || epIdx <= 0 {
		http.Error(w, "invalid vod params", http.StatusBadRequest)
		return
	}
	if !tvbox.VerifyPlayParams(s.app.TVBox().EffectiveSecret(), siteKey, vodID, epIdx, sig) {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	m3u8Text, dropped, err := s.app.TVBox().ServeCleanM3U8(ctx, siteKey, vodID, epIdx)
	if err != nil {
		http.Error(w, "upstream m3u8 error: "+err.Error(), http.StatusBadGateway)
		return
	}
	body := []byte(m3u8Text)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Ads-Stripped", strconv.Itoa(dropped))
	// 使用 http.ServeContent 输出精确 Content-Length、Accept-Ranges 与 Range/206 支持，
	// 解决 Infuse 播放 HLS 302 报 "Server didn't report the size of the file" 问题。
	http.ServeContent(w, r, "play.m3u8", time.Time{}, bytes.NewReader(body))
}

func (s *Server) tvboxState(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	mgr := s.app.TVBox()
	cats := cfg.TVBox.AutoSync.Categories
	if len(cats) == 0 {
		cats = tvbox.DefaultAutoSyncCategories()
	}
	limit := cfg.TVBox.AutoSync.Limit
	if limit <= 0 {
		limit = 30
	}
	hours := cfg.TVBox.AutoSync.RecentHours
	if hours <= 0 {
		hours = 168
	}
	proxyMode := cfg.TVBox.ProxyMode
	if proxyMode == "" {
		proxyMode = "proxy"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"target_dir":     mgr.EffectiveTargetDir(),
		"proxy_mode":     proxyMode,
		"proxy_base_url": cfg.TVBox.ProxyBaseURL,
		"auto_sync": map[string]any{
			"enable":       cfg.TVBox.AutoSync.Enable,
			"categories":   cats,
			"limit":        limit,
			"recent_hours": hours,
		},
		"sites":   mgr.EffectiveSites(),
		"tracked": mgr.ListTracked(),
	})
}

func (s *Server) tvboxSearch(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		Query string `json:"query"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		writeError(w, http.StatusBadRequest, "请输入综艺或剧集名称")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	results, warnings := s.app.TVBox().Search(ctx, req.Query)
	writeJSON(w, http.StatusOK, map[string]any{
		"results":  results,
		"warnings": warnings,
	})
}

func (s *Server) tvboxPreview(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		SiteKey string `json:"site_key"`
		VodID   string `json:"vod_id"`
		Ep      int    `json:"ep"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || strings.TrimSpace(req.SiteKey) == "" || strings.TrimSpace(req.VodID) == "" {
		writeError(w, http.StatusBadRequest, "缺少 site_key 或 vod_id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	res, err := s.app.TVBox().PreviewEpisode(ctx, req.SiteKey, req.VodID, req.Ep)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) tvboxAdd(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		SiteKey    string `json:"site_key"`
		VodID      string `json:"vod_id"`
		AutoFollow *bool  `json:"auto_follow"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	follow := req.AutoFollow == nil || *req.AutoFollow
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	show, newEps, err := s.app.TVBox().AddByID(ctx, req.SiteKey, req.VodID, follow)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"show":         show,
		"new_episodes": newEps,
	})
}

func (s *Server) tvboxSync(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	includeAuto := true
	if r.URL.Query().Get("auto") == "0" {
		includeAuto = false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	sum, err := s.app.TVBox().SyncNow(ctx, includeAuto)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) tvboxSetFollow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		AutoFollow bool `json:"auto_follow"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体非法")
		return
	}
	key, _ := url.PathUnescape(r.PathValue("key"))
	show, ok := s.app.TVBox().SetFollow(key, req.AutoFollow)
	if !ok {
		writeError(w, http.StatusNotFound, "未找到该剧集")
		return
	}
	writeJSON(w, http.StatusOK, show)
}

func (s *Server) tvboxRemove(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	key, _ := url.PathUnescape(r.PathValue("key"))
	delFiles := r.URL.Query().Get("delete_files") != "0"
	if err := s.app.TVBox().RemoveShow(key, delFiles); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) tvboxImport(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeError(w, http.StatusBadRequest, "请提供有效的 TVBox JSON 配置地址")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	sites, err := s.app.TVBox().ImportSites(ctx, req.URL)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": sites, "count": len(sites)})
}

func (s *Server) tvboxTestSite(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var site config.TVBoxSite
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&site); err != nil {
		writeError(w, http.StatusBadRequest, "请求体非法")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	total, err := s.app.TVBox().TestSite(ctx, site)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "total": total, "message": fmt.Sprintf("连通正常，共 %d 部资源", total)})
}

// --- 消息推送与每日 4K 新片早报接口 ---

func (s *Server) notifyTest(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	cfg := s.app.Config().Notify
	var override config.NotifyConfig
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		if err := dec.Decode(&override); err == nil {
			if strings.TrimSpace(override.PublicURL) != "" {
				cfg.PublicURL = override.PublicURL
			}
			if strings.TrimSpace(override.BarkURL) != "" {
				cfg.BarkURL = override.BarkURL
			}
			if strings.TrimSpace(override.ServerChanKeys) != "" {
				cfg.ServerChanKeys = override.ServerChanKeys
			}
			if strings.TrimSpace(override.WeComWebhook) != "" {
				cfg.WeComWebhook = override.WeComWebhook
			}
			if strings.TrimSpace(override.PushPlusToken) != "" {
				cfg.PushPlusToken = override.PushPlusToken
				cfg.PushPlusTopic = override.PushPlusTopic
			}
		}
	}
	if !notify.HasAnyChannel(cfg) {
		writeError(w, http.StatusBadRequest, "请先填写 Bark 推送地址、Server酱 SendKey 或微信群 Webhook")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	results := notify.Send(ctx, nil, cfg, notify.Message{
		Title:    "✅ OmniStrm 推送通道测试成功",
		Body:     fmt.Sprintf("发送时间：%s\n每天 4K 新片早报与美剧追更提醒将通过此通道送达。", time.Now().Format("2006-01-02 15:04:05")),
		Markdown: fmt.Sprintf("**发送时间**：`%s`\n\n每天 4K 新片早报与美剧追更提醒将通过此通道送达。", time.Now().Format("2006-01-02 15:04:05")),
		URL:      cfg.PublicURL,
		Group:    "OmniStrm",
	})
	ok := notify.AnyOK(results)
	msg := "全部渠道测试发送成功"
	if errStr := notify.FormatErrors(results); errStr != "" {
		if ok {
			msg = "部分渠道成功，以下渠道失败：" + errStr
		} else {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "channels": results, "error": errStr})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok, "channels": results, "message": msg})
}

func (s *Server) notifyTestIngest(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var override config.NotifyConfig
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&override)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	results, sampleTitle, err := s.app.TestIngestBroadcast(ctx, override)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ok := notify.AnyOK(results)
	msg := fmt.Sprintf("已发送入库播报预览《%s》（不含后台地址）", sampleTitle)
	if errStr := notify.FormatErrors(results); errStr != "" {
		if ok {
			msg = fmt.Sprintf("部分渠道成功（《%s》），失败：%s", sampleTitle, errStr)
		} else {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "channels": results, "error": errStr})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok, "channels": results, "message": msg})
}

func (s *Server) broadcastDiff(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.Broadcast().ComputeDiff())
}

func (s *Server) broadcastPush(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		Keys []string `json:"keys"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	results, cnt, err := s.app.Broadcast().PushDiff(ctx, req.Keys)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	msg := fmt.Sprintf("已将 %d 项上新打包为 1 条微信消息推送成功！", cnt)
	if errStr := notify.FormatErrors(results); errStr != "" {
		msg = fmt.Sprintf("已推送 %d 项（部分渠道异常：%s）", cnt, errStr)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"count":    cnt,
		"channels": results,
		"message":  msg,
	})
}

func (s *Server) broadcastReset(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.app.Broadcast().ResetBaseline()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) daily4KState(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config().Notify
	writeJSON(w, http.StatusOK, map[string]any{
		"state":       s.app.Daily4K().State(),
		"next_run":    s.app.Daily4KNextRun(),
		"has_channel": notify.HasAnyChannel(cfg),
		"config":      cfg.Daily4K,
	})
}

func (s *Server) daily4KRun(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		Force  bool `json:"force"`
		DryRun bool `json:"dry_run"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
	defer cancel()
	res, err := s.app.Daily4K().Run(ctx, req.Force, req.DryRun)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- 高清美剧（TV Series）定时追更接口 ---

func (s *Server) tvTrackerState(w http.ResponseWriter, r *http.Request) {
	st := s.app.TVTracker().State()
	writeJSON(w, http.StatusOK, map[string]any{
		"config":          st.Config,
		"target_task_id":  st.TargetTaskID,
		"target_root_115": st.TargetRoot115,
		"local_strm_root": st.LocalStrmRoot,
		"shows":           st.Shows,
		"pending_count":   st.PendingCount,
		"last_check_at":   st.LastCheckAt,
		"next_run":        s.app.TVTrackerNextRun(),
	})
}

func (s *Server) tvTrackerLibrary(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"shows": s.app.TVTracker().ScanLibrary(),
	})
}

func (s *Server) tvTrackerAddShow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req tvtracker.AddShowRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	sh, err := s.app.TVTracker().AddShow(ctx, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) tvTrackerUpdateShow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkJSONContentType(r); err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	var req tvtracker.UpdateShowRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	sh, ok := s.app.TVTracker().UpdateShow(r.PathValue("id"), req)
	if !ok {
		writeError(w, http.StatusNotFound, "追更剧集不存在")
		return
	}
	writeJSON(w, http.StatusOK, sh)
}

func (s *Server) tvTrackerRemoveShow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if !s.app.TVTracker().RemoveShow(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, "追更剧集不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) tvTrackerCheck(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	sum, err := s.app.TVTracker().CheckAll(ctx, "")
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) tvTrackerCheckShow(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	sum, err := s.app.TVTracker().CheckAll(ctx, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) tvTrackerSubmitEp(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		CandidateIdx int `json:"candidate_idx"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	item, err := s.app.TVTracker().SubmitPendingEpisode(ctx, r.PathValue("id"), r.PathValue("ep"), req.CandidateIdx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, item)
}

func (s *Server) tvTrackerIgnoreEp(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if !s.app.TVTracker().IgnorePendingEpisode(r.PathValue("id"), r.PathValue("ep")) {
		writeError(w, http.StatusNotFound, "待确认剧集不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// --- Emby Webhook 删片同步 115 ---

func (s *Server) embyWebhook(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.URL.Query().Get("token"))
	if tok == "" {
		tok = strings.TrimSpace(r.Header.Get("X-Webhook-Token"))
	}
	if !s.app.DeleteSync().VerifyToken(tok) {
		writeError(w, http.StatusUnauthorized, "Webhook Token 无效或未配置")
		return
	}

	var rawJSON []byte
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		if err := r.ParseMultipartForm(2 << 20); err != nil {
			writeError(w, http.StatusBadRequest, "解析 multipart Webhook 表单失败: "+err.Error())
			return
		}
		rawJSON = []byte(strings.TrimSpace(r.FormValue("data")))
	} else if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusBadRequest, "解析表单失败: "+err.Error())
			return
		}
		rawJSON = []byte(strings.TrimSpace(r.FormValue("data")))
	} else {
		b, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, "读取请求体失败")
			return
		}
		rawJSON = b
	}

	var payload app.EmbyWebhookPayload
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "Webhook 载荷不是合法 JSON: "+err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	res := s.app.DeleteSync().HandleWebhook(ctx, payload)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) deleteSyncState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.DeleteSync().State())
}

func (s *Server) deleteSyncRebuild(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	cnt := s.app.DeleteSync().RefreshIndex()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"indexed_count": cnt,
		"state":         s.app.DeleteSync().State(),
	})
}

func (s *Server) deleteSyncGenToken(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": app.GenerateWebhookToken()})
}

func (s *Server) deleteSyncConfirm(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	rec, err := s.app.DeleteSync().ConfirmPending(ctx, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"record": rec,
		"state":  s.app.DeleteSync().State(),
	})
}

func (s *Server) deleteSyncIgnore(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := s.app.DeleteSync().IgnorePending(r.PathValue("id")); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"state":  s.app.DeleteSync().State(),
	})
}

func (s *Server) deleteSyncClear(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	n := s.app.DeleteSync().ClearPending()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"cleared": n,
		"state":   s.app.DeleteSync().State(),
	})
}

// --- helpers ---

func checkSameOrigin(r *http.Request) error {
	if sec := r.Header.Get("Sec-Fetch-Site"); sec != "" {
		if sec != "same-origin" && sec != "none" {
			return fmt.Errorf("拒绝跨站请求")
		}
		return nil
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return fmt.Errorf("拒绝跨站请求")
		}
	}
	return nil
}

func checkJSONContentType(r *http.Request) error {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/json" {
		return fmt.Errorf("Content-Type 必须为 application/json")
	}
	return nil
}

func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"version": version})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
