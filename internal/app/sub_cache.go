package app

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxSubMissRetentionDays = 90

// subMissStore 持久化记录各任务近期在线字幕未命中的相对路径与 Unix 秒级时间戳（位于 sub_cache/<task_id>.json）。
type subMissStore struct {
	dir string
	log *slog.Logger
	mu  sync.Mutex
}

func newSubMissStore(dir string, log *slog.Logger) *subMissStore {
	return &subMissStore{dir: dir, log: log}
}

func (s *subMissStore) ForTask(taskID string) *taskSubMissView {
	return &taskSubMissView{
		store:  s,
		taskID: taskID,
		data:   s.loadMap(taskID),
	}
}

func (s *subMissStore) path(taskID string) (string, bool) {
	if taskID == "" || taskID == "." || taskID == ".." || strings.ContainsAny(taskID, "/\\") {
		return "", false
	}
	p := filepath.Join(s.dir, taskID+".json")
	if filepath.Dir(p) != filepath.Clean(s.dir) {
		return "", false
	}
	return p, true
}

func (s *subMissStore) loadMap(taskID string) map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.path(taskID)
	if !ok {
		return map[string]int64{}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return map[string]int64{}
	}
	var m map[string]int64
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]int64{}
	}
	cutoff := time.Now().AddDate(0, 0, -maxSubMissRetentionDays).Unix()
	for k, ts := range m {
		if ts < cutoff {
			delete(m, k)
		}
	}
	return m
}

func (s *subMissStore) saveMap(taskID string, m map[string]int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.path(taskID)
	if !ok {
		return
	}
	if len(m) == 0 {
		_ = os.Remove(p)
		return
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	f, err := os.CreateTemp(s.dir, taskID+".*.tmp")
	if err != nil {
		return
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
		return
	}
	_ = f.Chmod(0o644)
	if err := f.Close(); err != nil {
		return
	}
	if err := os.Rename(tmp, p); err == nil {
		renamed = true
	}
}

func (s *subMissStore) Prune(keep map[string]bool) {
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
		_ = os.Remove(filepath.Join(s.dir, e.Name()))
	}
}

type taskSubMissView struct {
	store  *subMissStore
	taskID string
	mu     sync.Mutex
	data   map[string]int64
	dirty  bool
}

func (v *taskSubMissView) ShouldSkip(relStrmPath string, retryDays int) bool {
	if retryDays <= 0 {
		return false
	}
	v.mu.Lock()
	ts, ok := v.data[relStrmPath]
	v.mu.Unlock()
	if !ok {
		return false
	}
	return time.Since(time.Unix(ts, 0)) < time.Duration(retryDays)*24*time.Hour
}

func (v *taskSubMissView) RecordMiss(relStrmPath string) {
	v.mu.Lock()
	v.data[relStrmPath] = time.Now().Unix()
	v.dirty = true
	v.mu.Unlock()
}

func (v *taskSubMissView) ClearHit(relStrmPath string) {
	v.mu.Lock()
	if _, ok := v.data[relStrmPath]; ok {
		delete(v.data, relStrmPath)
		v.dirty = true
	}
	v.mu.Unlock()
}

func (v *taskSubMissView) Flush() {
	v.mu.Lock()
	if !v.dirty {
		v.mu.Unlock()
		return
	}
	cp := make(map[string]int64, len(v.data))
	for k, ts := range v.data {
		cp[k] = ts
	}
	v.dirty = false
	v.mu.Unlock()
	v.store.saveMap(v.taskID, cp)
}
