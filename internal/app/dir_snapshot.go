package app

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"strm-gen/internal/config"
	"strm-gen/internal/source"
)

type dirSnapshotFile struct {
	Key  uint64                         `json:"key"`
	Dirs map[string]source.DirSnapEntry `json:"dirs"`
}

// dirSnapshotStore 管理 openlist 目录对比增量任务的持久化目录快照（位于 dir_snapshots/ 下）。
type dirSnapshotStore struct {
	dir string
	log *slog.Logger
	mu  sync.Mutex
}

func newDirSnapshotStore(dir string, log *slog.Logger) *dirSnapshotStore {
	return &dirSnapshotStore{dir: dir, log: log}
}

func (s *dirSnapshotStore) path(taskID string) (string, bool) {
	if taskID == "" || taskID == "." || taskID == ".." || strings.ContainsAny(taskID, "/\\") {
		return "", false
	}
	p := filepath.Join(s.dir, taskID+".json")
	if filepath.Dir(p) != filepath.Clean(s.dir) {
		return "", false
	}
	return p, true
}

func (s *dirSnapshotStore) Load(taskID string, key uint64) (map[string]source.DirSnapEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.path(taskID)
	if !ok {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	var f dirSnapshotFile
	if err := json.Unmarshal(raw, &f); err != nil {
		s.log.Warn("目录快照文件损坏，已自动忽略并将重新扫描", "path", p, "err", err)
		return nil, false
	}
	if f.Key != key || f.Dirs == nil {
		return nil, false
	}
	return f.Dirs, true
}

func (s *dirSnapshotStore) Save(taskID string, key uint64, dirs map[string]source.DirSnapEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.path(taskID)
	if !ok {
		return fmt.Errorf("任务 ID %q 无法映射为目录快照文件名", taskID)
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("创建目录快照目录 %s 失败: %w", s.dir, err)
	}
	if dirs == nil {
		dirs = map[string]source.DirSnapEntry{}
	}
	raw, err := json.Marshal(dirSnapshotFile{Key: key, Dirs: dirs})
	if err != nil {
		return fmt.Errorf("序列化目录快照失败: %w", err)
	}
	f, err := os.CreateTemp(s.dir, taskID+".*.tmp")
	if err != nil {
		return fmt.Errorf("创建目录快照临时文件失败: %w", err)
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return fmt.Errorf("写入目录快照 %s 失败: %w", p, err)
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return fmt.Errorf("设置目录快照权限 %s 失败: %w", p, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("关闭目录快照 %s 失败: %w", p, err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("保存目录快照 %s 失败: %w", p, err)
	}
	renamed = true
	return nil
}

func (s *dirSnapshotStore) Prune(keep map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		taskID := strings.TrimSuffix(e.Name(), ".json")
		if keep[taskID] {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil && !os.IsNotExist(err) {
			s.log.Warn("清理过期目录快照失败", "task", taskID, "err", err)
		}
	}
}

// dirSnapshotKey 计算目录对比增量快照的配置指纹。
// 当源目录、目标目录、输出直链映射、对比层级、视频后缀、体积过滤、排除词或伴生下载后缀变化时自动失效重扫；
// 修改名称、Cron、并发、限速、Token、覆盖/删除开关不会使目录快照失效。
func dirSnapshotKey(alistCfg config.AlistConfig, t config.TaskConfig) uint64 {
	videoExts := append([]string(nil), t.Exts()...)
	sort.Strings(videoExts)

	dlMap := t.DownloadExts()
	dlExts := make([]string, 0, len(dlMap))
	for e := range dlMap {
		dlExts = append(dlExts, e)
	}
	sort.Strings(dlExts)

	excludes := make([]string, 0, len(t.ExcludePatterns))
	for _, p := range t.ExcludePatterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			excludes = append(excludes, p)
		}
	}
	sort.Strings(excludes)

	mode := t.Mode
	if mode == "" {
		mode = config.ModeAlistURL
	}
	pubURL := ""
	if mode == config.ModeAlistURL {
		pubURL = strings.TrimRight(strings.TrimSpace(t.PublicURL), "/")
	}
	urlPrefix, prefixTo := "", ""
	encode := true
	withSign := false
	if mode == config.ModePathReplace {
		urlPrefix = strings.TrimSpace(t.URLPrefix)
		prefixTo = strings.TrimSpace(t.PrefixTo)
		encode = t.EncodeEnabled()
		withSign = t.WithSign
	}

	payload := struct {
		BaseURL   string
		SourceDir string
		TargetDir string
		Mode      string
		PubURL    string
		URLPrefix string
		PrefixTo  string
		Encode    bool
		WithSign  bool
		Depth     int
		VideoExts []string
		MinMB     int
		Excludes  []string
		DlExts    []string
	}{
		BaseURL:   config.NormalizeBaseURL(alistCfg.BaseURL),
		SourceDir: path.Clean(strings.TrimSpace(t.SourceDir)),
		TargetDir: filepath.Clean(strings.TrimSpace(t.TargetDir)),
		Mode:      mode,
		PubURL:    pubURL,
		URLPrefix: urlPrefix,
		PrefixTo:  prefixTo,
		Encode:    encode,
		WithSign:  withSign,
		Depth:     t.EffectiveDirDiffDepth(),
		VideoExts: videoExts,
		MinMB:     t.MinVideoSizeMB,
		Excludes:  excludes,
		DlExts:    dlExts,
	}
	data, _ := yaml.Marshal(payload)
	h := fnv.New64a()
	_, _ = h.Write(data)
	return h.Sum64()
}
