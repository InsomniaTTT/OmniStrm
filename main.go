// OmniStrm：全能影视发现、自动追更与多数据源 .strm 生成控制台。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"strm-gen/internal/api"
	"strm-gen/internal/app"
)

// Version 是应用版本号，发布时随 git tag 同步更新。
const Version = "5.10.0"

func main() {
	cfgPath := flag.String("config", "config.yaml", "配置文件路径")
	debug := flag.Bool("debug", false, "输出调试日志")
	showVersion := flag.Bool("version", false, "输出版本号并退出")
	flag.Parse()

	api.SetVersion(Version)

	if *showVersion {
		fmt.Println("OmniStrm", Version)
		return
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	if _, err := os.Stat(*cfgPath); errors.Is(err, os.ErrNotExist) {
		if mkErr := os.MkdirAll(filepath.Dir(*cfgPath), 0o755); mkErr != nil {
			log.Error("创建配置目录失败", "path", *cfgPath, "err", mkErr)
			os.Exit(1)
		}
		initialCfg := "server:\n  listen: \":8080\"\ntasks: []\n"
		if wErr := os.WriteFile(*cfgPath, []byte(initialCfg), 0o600); wErr != nil {
			log.Error("初始化默认配置文件失败", "path", *cfgPath, "err", wErr)
			os.Exit(1)
		}
		abs, _ := filepath.Abs(*cfgPath)
		log.Info("首次启动：已自动生成默认配置文件，打开 WebUI 即可向导式配置", "path", abs)
	}

	a, err := app.New(*cfgPath, log)
	if err != nil {
		log.Error("启动失败", "err", err)
		os.Exit(1)
	}
	defer a.Close()

	srv := &http.Server{
		Addr:              a.Config().Server.Listen,
		Handler:           api.New(a).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("WebUI 已启动", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case s := <-sig:
		log.Info("收到退出信号", "signal", s.String())
	case err := <-errCh:
		// 服务已无法对外提供，以非零码退出让 Docker/systemd 的 on-failure 策略感知并重启。
		// os.Exit 不执行 defer，需显式关闭调度器。
		log.Error("HTTP 服务异常退出", "err", err)
		a.Close()
		os.Exit(1)
	}

	// 优雅退出：停止接收新请求并等待在途请求结束（最多 5 秒），再由 defer 关闭调度器。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Warn("HTTP 服务优雅退出失败", "err", err)
	}
}
