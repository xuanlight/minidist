// rpcsrv 是 RPC 版 KV 服务端：帧协议 + 每连接一个 goroutine。
//
//	go run ./cmd/rpcsrv -addr=:9100 -wal data/wal
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"minidist/internal/kv"
	"minidist/internal/rpc"
	"minidist/internal/service"
)

func main() {
	addr := flag.String("addr", ":9100", "rpc listen address")
	walPath := flag.String("wal", "data/wal", "wal file path")
	level := flag.String("log-level", "info", "log level: debug|info|warn|error")
	flag.Parse()

	var lv slog.Level
	if err := lv.UnmarshalText([]byte(*level)); err != nil {
		fmt.Fprintln(os.Stderr, "log-level:", err)
		os.Exit(2)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lv}))

	if err := os.MkdirAll(filepath.Dir(*walPath), 0o755); err != nil {
		logger.Error("create data dir", "err", err)
		os.Exit(1)
	}

	store, err := kv.Open(*walPath)
	if err != nil {
		logger.Error("open store", "err", err)
		os.Exit(1)
	}

	srv, err := rpc.Listen(*addr, service.New(store), logger)
	if err != nil {
		logger.Error("listen", "err", err)
		_ = store.Close()
		os.Exit(1)
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()

	logger.Info("rpc listening", "addr", srv.Addr(), "wal", *walPath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case <-ctx.Done():
		logger.Info("shutting down")
		if err := srv.Close(); err != nil {
			logger.Warn("rpc close", "err", err)
		}
		if err := store.Close(); err != nil {
			logger.Warn("store close", "err", err)
		}
	case err := <-serveErr:
		if err != nil {
			logger.Error("serve", "err", err)
			_ = store.Close()
			os.Exit(1)
		}
	}
}
