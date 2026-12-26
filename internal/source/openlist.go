package source

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"strm-gen/internal/alist"
	"strm-gen/internal/config"
)

type pendingDirInfo struct {
	rel      string
	modified string
}

type walkNode struct {
	dir      string
	depth    int
	diffRoot string
}

// OpenListSource 实现数据源 A（OpenList/Alist API），支持基于远端目录 modified 快照的目录对比增量剪枝。
type OpenListSource struct {
	client   *alist.Client
	hc       *http.Client
	task     config.TaskConfig
	log      *slog.Logger
	basePath string

	obs         WalkObserver
	prevDirs    map[string]DirSnapEntry
	forceFull   bool
	prunedDirs  map[string]DirSnapEntry
	pendingDirs map[string]pendingDirInfo
	failedRoots map[string]bool
	rootFailed  bool
}

// NewOpenListSource 构造 OpenList 数据源实例。
func NewOpenListSource(client *alist.Client, hc *http.Client, task config.TaskConfig, log *slog.Logger) *OpenListSource {
	return &OpenListSource{
		client: client,
		hc:     hc,
		task:   task,
		log:    log,
	}
}

// SetWalkObserver 注入实时遍历观察器。
func (s *OpenListSource) SetWalkObserver(obs WalkObserver) {
	s.obs = obs
}

// ConfigureDirDiff 配置本次扫描使用的历史目录快照及是否强制全量重扫。
func (s *OpenListSource) ConfigureDirDiff(prev map[string]DirSnapEntry, forceFull bool) {
	s.prevDirs = prev
	s.forceFull = forceFull
}

// BuildNextDirSnapshot 根据本次扫描结果与文件级失败路径列表构建下一版目录快照。
// 若顶层目录列表失败则返回 ok=false（调用方应保留原快照不覆盖）；
// 若某个增量目录子树内出现任何列目录失败或文件写入/下载失败，该目录不会写入新快照，确保下次增量自动重试。
func (s *OpenListSource) BuildNextDirSnapshot(failedFullIDs []string) (map[string]DirSnapEntry, bool) {
	if !s.task.DirDiff || s.rootFailed {
		return nil, false
	}
	next := make(map[string]DirSnapEntry, len(s.prunedDirs)+len(s.pendingDirs))
	for k, v := range s.prunedDirs {
		next[k] = v
	}
	for fullDir, info := range s.pendingDirs {
		if info.modified == "" || s.failedRoots[fullDir] {
			continue
		}
		prefix := strings.TrimRight(fullDir, "/") + "/"
		hasItemErr := false
		for _, fid := range failedFullIDs {
			if fid == fullDir || strings.HasPrefix(fid, prefix) {
				hasItemErr = true
				break
			}
		}
		if hasItemErr {
			continue
		}
		localDir := filepath.Join(s.task.TargetDir, filepath.FromSlash(info.rel))
		next[fullDir] = DirSnapEntry{
			Modified:    info.modified,
			HasLocalDir: isExistingDir(localDir),
		}
	}
	return next, true
}

func isExistingDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// HealthCheck 在需要拼接直链或下载伴生文件时校验 /api/me，并在 path_replace 时预检查 url_prefix。
func (s *OpenListSource) HealthCheck(ctx context.Context) error {
	if s.task.Mode == config.ModePathReplace {
		if err := CheckOpenListURLPrefix(s.client.BaseURL(), s.task.URLPrefix); err != nil {
			return err
		}
	}
	if s.task.Mode == config.ModeAlistURL || s.task.Mode == config.ModePathReplace || s.task.Download.Enable {
		bp, err := s.client.Me(ctx)
		if err != nil {
			return fmt.Errorf("获取用户信息失败: %w", err)
		}
		s.basePath = bp
	}
	return nil
}

// Walk 使用显式栈 DFS 遍历 OpenList 目录（refresh=true），启用 dir_diff 时自动剪枝未变化的目录子树。
func (s *OpenListSource) Walk(ctx context.Context, onItem func(MediaItem) error) (int, error) {
	scanFailed := 0
	s.prunedDirs = map[string]DirSnapEntry{}
	s.pendingDirs = map[string]pendingDirInfo{}
	s.failedRoots = map[string]bool{}
	s.rootFailed = false

	diffDepth := s.task.EffectiveDirDiffDepth()
	stack := []walkNode{{dir: s.task.SourceDir, depth: 0}}

	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return scanFailed, err
		}
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if s.obs != nil {
			s.obs.OnDirEnter(node.dir)
		}

		items, err := s.client.List(ctx, node.dir, true)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return scanFailed, ctxErr
			}
			s.log.Warn("列目录失败，跳过", "dir", node.dir, "err", err)
			scanFailed++
			if node.diffRoot != "" {
				s.failedRoots[node.diffRoot] = true
			} else {
				s.rootFailed = true
			}
			if s.obs != nil {
				s.obs.OnDirError(node.dir, err)
			}
			continue
		}

		// 先收集子目录（逆序压栈以保持正序遍历），文件立即流式回调。
		var subNodes []walkNode
		for _, it := range items {
			if err := ctx.Err(); err != nil {
				return scanFailed, err
			}
			if InvalidEntryName(it.Name) {
				s.log.Warn("跳过非法远端文件名", "dir", node.dir, "name", it.Name)
				continue
			}
			if SkipBaseFile(it.Name) {
				continue
			}
			full := JoinSlash(node.dir, it.Name)
			rel, err := relSlashPath(s.task.SourceDir, full)
			if err != nil {
				s.log.Warn("跳过越界远端路径", "path", full, "err", err)
				continue
			}

			if it.IsDir {
				if pat, excluded := MatchExclude(rel, it.Name, s.task.ExcludePatterns); excluded {
					if s.obs != nil {
						s.obs.OnExcludedDir(rel, pat)
					}
					continue
				}

				childDepth := node.depth + 1
				childDiffRoot := node.diffRoot

				if s.task.DirDiff && childDepth == diffDepth {
					childDiffRoot = full
					if !s.forceFull && s.prevDirs != nil && it.Modified != "" {
						if prev, ok := s.prevDirs[full]; ok && prev.Modified == it.Modified {
							localDir := filepath.Join(s.task.TargetDir, filepath.FromSlash(rel))
							localExists := isExistingDir(localDir)
							if !prev.HasLocalDir || localExists {
								s.prunedDirs[full] = DirSnapEntry{
									Modified:    it.Modified,
									HasLocalDir: localExists,
								}
								if s.obs != nil {
									s.obs.OnDirSkipped(rel, full, it.Modified)
								}
								continue
							}
						}
					}
					s.pendingDirs[full] = pendingDirInfo{rel: rel, modified: it.Modified}
					if s.obs != nil && !s.forceFull && s.prevDirs != nil {
						reason := "新增目录"
						if prev, ok := s.prevDirs[full]; ok {
							if prev.Modified != it.Modified {
								reason = "目录修改时间更新"
							} else {
								reason = "本地目录缺失重扫"
							}
						}
						s.obs.OnDirChanged(rel, reason)
					}
				}

				subNodes = append(subNodes, walkNode{
					dir:      full,
					depth:    childDepth,
					diffRoot: childDiffRoot,
				})
				continue
			}

			if err := onItem(MediaItem{
				RelPath: rel,
				FullID:  full,
				Name:    it.Name,
				Size:    it.Size,
				Sign:    it.Sign,
			}); err != nil {
				return scanFailed, err
			}
		}

		for i := len(subNodes) - 1; i >= 0; i-- {
			stack = append(stack, subNodes[i])
		}
	}
	return scanFailed, nil
}

// StrmContent 按任务配置的模式生成 .strm 文本内容。
func (s *OpenListSource) StrmContent(_ context.Context, item MediaItem) (string, error) {
	switch s.task.Mode {
	case config.ModeAlistPath:
		return item.FullID, nil
	case config.ModeAlistURL:
		u := s.downloadURL(item, true, true)
		// 配置了 public_url 时，把直链域名替换为公网地址（签名与路径绑定，换域名仍有效）。
		if s.task.PublicURL != "" {
			u = strings.Replace(u, s.client.BaseURL(), s.task.PublicURL, 1)
		}
		return u, nil
	case config.ModePathReplace:
		raw := s.downloadURL(item, s.task.WithSign, s.task.EncodeEnabled())
		if !strings.HasPrefix(raw, s.task.URLPrefix) {
			return "", fmt.Errorf("URL %q 不包含前缀 %q", SanitizeURLForLog(raw), s.task.URLPrefix)
		}
		return s.task.PrefixTo + strings.TrimPrefix(raw, s.task.URLPrefix), nil
	}
	return "", fmt.Errorf("未知 mode %q", s.task.Mode)
}

// OpenCompanion 发起带签名的 HTTP GET 请求打开伴生文件读取流。
func (s *OpenListSource) OpenCompanion(ctx context.Context, item MediaItem) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.downloadURL(item, true, true), nil)
	if err != nil {
		return nil, -1, SanitizeURLError(err)
	}
	// 网盘（如 115）的下载签名与 UA 绑定，取链与跳转后的下载必须带一致的 UA。
	if ua := s.client.UserAgent(); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, -1, SanitizeURLError(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, -1, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	expectedSize := item.Size
	if expectedSize <= 0 && resp.ContentLength > 0 {
		expectedSize = resp.ContentLength
	}
	return resp.Body, expectedSize, nil
}

func (s *OpenListSource) downloadURL(item MediaItem, withSign, encode bool) string {
	abs := strings.TrimRight(s.basePath, "/") + EnsureSlash(item.FullID)
	if encode {
		abs = EncodePathSegments(abs)
	}
	u := s.client.BaseURL() + "/d" + abs
	if withSign && item.Sign != "" {
		u += "?sign=" + url.QueryEscape(item.Sign)
	}
	return u
}

func relSlashPath(sourceDir, fullPath string) (string, error) {
	rel, err := filepath.Rel(filepath.FromSlash(path.Clean(sourceDir)), filepath.FromSlash(fullPath))
	if err != nil || IsPathTraversal(rel) || rel == "." {
		return "", fmt.Errorf("非法相对路径 %q", fullPath)
	}
	return filepath.ToSlash(rel), nil
}
