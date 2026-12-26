// Package source 抽象多数据源扫描与读取能力，统一适配 OpenList、115 目录树与本地 NFS/SMB。
package source

import (
	"context"
	"io"
)

// MediaItem 表示从任意数据源扫描出的单个文件条目（视频或伴生文件）。
type MediaItem struct {
	// RelPath 相对于任务 source_dir 的正斜杠路径（例如 "电影/2024/A/A.mkv"），
	// 不含前导 "/"，已校验无 ".." 路径遍历。
	RelPath string

	// FullID 源侧完整标识（OpenList 为远端绝对路径，Tree115 为树内路径，LocalFS 为本地绝对路径），
	// 用于 only_new 基线记录与源侧直接定位。
	FullID string

	// Name 文件名（含扩展名）。
	Name string

	// Size 字节大小；数据源不提供文件大小时（如 115 目录树文本）为 -1。
	Size int64

	// Sign OpenList 直链签名（仅数据源 A 使用）。
	Sign string
}

// DirSnapEntry 记录单个目录的修改时间快照与上次扫描是否存在本地输出目录。
type DirSnapEntry struct {
	Modified    string `json:"modified"`
	HasLocalDir bool   `json:"has_local_dir"`
}

// WalkObserver 接收数据源遍历过程中的实时进度与剪枝事件（可选）。
type WalkObserver interface {
	OnDirEnter(dir string)
	OnDirChanged(relDir, reason string)
	OnDirSkipped(relDir, fullDir, modified string)
	OnDirError(dir string, err error)
	OnExcludedDir(relDir, pattern string)
}

// ObservableSource 是支持注入遍历进度观察器的数据源可选接口。
type ObservableSource interface {
	SetWalkObserver(obs WalkObserver)
}

// Source 定义统一的数据源行为，供 strm.Runner 并发执行并复用全部安全护栏。
type Source interface {
	// HealthCheck 在正式扫描前执行前置安全校验（如 API 鉴权、目录树存在非空、挂载哨兵文件）。
	// 返回 error 时任务直接中止，绝不触发 sync_delete。
	HealthCheck(ctx context.Context) error

	// Walk 遍历数据源并流式产出 MediaItem。
	// scanFailed 表示列目录等结构性错误数，非 0 时禁止执行 sync_delete。
	Walk(ctx context.Context, onItem func(MediaItem) error) (scanFailed int, err error)

	// StrmContent 为单个视频文件生成要写入 .strm 文件的文本内容。
	StrmContent(ctx context.Context, item MediaItem) (string, error)

	// OpenCompanion 打开伴生文件读取流及预期大小（未知时为 -1）。
	OpenCompanion(ctx context.Context, item MediaItem) (rc io.ReadCloser, expectedSize int64, err error)
}
