package strm

import (
	"sync"
	"time"
)

// EventKind 描述实时扫描与更新事件类型。
type EventKind string

const (
	EventInfo       EventKind = "info"       // 任务生命周期提示
	EventDirScan    EventKind = "dir_scan"   // 进入新增或变动的目录
	EventDirSkip    EventKind = "dir_skip"   // 目录对比未变跳过
	EventCreated    EventKind = "created"     // 新生成/更新 .strm
	EventDownloaded EventKind = "downloaded"  // 下载伴生文件
	EventSubFetched EventKind = "sub_fetched" // 在线匹配下载中文字幕成功
	EventSubMiss    EventKind = "sub_miss"    // 在线未找到合格中文字幕
	EventFiltered   EventKind = "filtered"    // 因体积过小或排除规则跳过
	EventDeleted    EventKind = "deleted"    // 同步删除失效 .strm
	EventError      EventKind = "error"      // 列目录、写文件或下载失败
)

const (
	maxTrackerEvents = 500
	maxRecentNotable = 6
)

// ActivityEvent 表示单条实时扫描或文件变更明细。
type ActivityEvent struct {
	Seq    int64     `json:"seq"`
	Time   time.Time `json:"time"`
	Kind   EventKind `json:"kind"`
	Path   string    `json:"path,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// TrackerSnapshot 是任务实时进度与最近更新摘要的无锁快照。
type TrackerSnapshot struct {
	CurrentDir   string          `json:"current_dir,omitempty"`
	Stats        Stats           `json:"stats"`
	RecentEvents []ActivityEvent `json:"recent_events,omitempty"`
}

// ActivityTracker 并发安全地跟踪单次任务运行的实时目录、统计指标与事件缓冲区。
type ActivityTracker struct {
	mu           sync.Mutex
	seq          int64
	currentDir   string
	stats        Stats
	events       []ActivityEvent
	recentEvents []ActivityEvent
}

// NewActivityTracker 创建实时活动追踪器。
func NewActivityTracker() *ActivityTracker {
	return &ActivityTracker{
		events:       make([]ActivityEvent, 0, 64),
		recentEvents: make([]ActivityEvent, 0, maxRecentNotable),
	}
}

// SetCurrentDir 更新当前正在扫描的目录路径。
func (t *ActivityTracker) SetCurrentDir(dir string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.currentDir = dir
	t.mu.Unlock()
}

// SetStats 更新实时统计快照。
func (t *ActivityTracker) SetStats(s Stats) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.stats = s
	t.mu.Unlock()
}

// Emit 追加一条实时事件；缓冲满时优先淘汰最早的 dir_skip 事件，确保新增/下载/过滤/报错不被冲掉。
func (t *ActivityTracker) Emit(kind EventKind, itemPath, detail string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	ev := ActivityEvent{
		Seq:    t.seq,
		Time:   time.Now(),
		Kind:   kind,
		Path:   itemPath,
		Detail: detail,
	}
	if len(t.events) >= maxTrackerEvents {
		evictIdx := -1
		for i := 1; i < len(t.events); i++ {
			if t.events[i].Kind == EventDirSkip || t.events[i].Kind == EventSubMiss {
				evictIdx = i
				break
			}
		}
		if evictIdx == -1 {
			evictIdx = 1
		}
		copy(t.events[evictIdx:], t.events[evictIdx+1:])
		t.events[len(t.events)-1] = ev
	} else {
		t.events = append(t.events, ev)
	}

	switch kind {
	case EventCreated, EventDownloaded, EventSubFetched, EventFiltered, EventDeleted, EventError, EventDirScan:
		if len(t.recentEvents) >= maxRecentNotable {
			copy(t.recentEvents[0:], t.recentEvents[1:])
			t.recentEvents[len(t.recentEvents)-1] = ev
		} else {
			t.recentEvents = append(t.recentEvents, ev)
		}
	}
}

// Snapshot 返回当前进度、统计与最近重要事件摘要的深拷贝。
func (t *ActivityTracker) Snapshot() TrackerSnapshot {
	if t == nil {
		return TrackerSnapshot{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	recent := make([]ActivityEvent, len(t.recentEvents))
	copy(recent, t.recentEvents)
	return TrackerSnapshot{
		CurrentDir:   t.currentDir,
		Stats:        t.stats,
		RecentEvents: recent,
	}
}

// EventsAfter 返回序号大于 afterSeq 的全部缓存事件及当前目录与统计快照。
func (t *ActivityTracker) EventsAfter(afterSeq int64) ([]ActivityEvent, string, Stats) {
	if t == nil {
		return nil, "", Stats{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]ActivityEvent, 0, len(t.events))
	for _, ev := range t.events {
		if ev.Seq > afterSeq {
			out = append(out, ev)
		}
	}
	return out, t.currentDir, t.stats
}
