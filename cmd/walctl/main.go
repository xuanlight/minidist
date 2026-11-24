// walctl 是运维小工具：对 WAL 执行压缩，或查看当前状态。
//
//	go run ./cmd/walctl info    data/wal
//	go run ./cmd/walctl compact data/wal
package main

import (
	"fmt"
	"os"

	"minidist/internal/kv"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}

	cmd := os.Args[1]
	path := "data/wal"
	if len(os.Args) > 2 {
		path = os.Args[2]
	}

	switch cmd {
	case "compact":
		if err := compact(path); err != nil {
			fail(err)
		}
	case "info":
		if err := info(path); err != nil {
			fail(err)
		}
	default:
		usage()
	}
}

func compact(path string) error {
	fmt.Printf("before: %s\n", statLine(path))

	s, err := kv.Open(path)
	if err != nil {
		return err
	}
	defer s.Close()

	if err := s.Compact(); err != nil {
		return err
	}

	fmt.Printf("after:  %s keys=%d\n", statLine(path), s.Len())
	return nil
}

func info(path string) error {
	s, err := kv.Open(path)
	if err != nil {
		return err
	}
	defer s.Close()

	fmt.Printf("%s keys=%d\n", statLine(path), s.Len())
	entries, err := s.Scan("", 0)
	if err != nil {
		return err
	}
	for _, e := range entries {
		fmt.Printf("  %s = %s\n", e.Key, e.Value)
	}
	return nil
}

func statLine(walPath string) string {
	return fmt.Sprintf("wal=%s snap=%s", size(walPath), size(walPath+".snap"))
}

func size(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "-"
		}
		return "?"
	}
	return fmt.Sprintf("%dB", fi.Size())
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: walctl <compact|info> [wal-path]")
	os.Exit(2)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
