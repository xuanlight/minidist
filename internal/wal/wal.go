package wal

import (
	"errors"
	"fmt"
	"io"
	"os"
)

type Options struct {
	SyncEvery int // 1=每条, N=每N条, 0=不自动
}

type WAL struct {
	f       *os.File
	buf     []byte
	opts    Options
	pending int
}

func Open(path string, opts Options) (*WAL, error) {
	// OpenFile(O_CREATE|O_WRONLY|O_APPEND, 0644)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, fmt.Errorf("wal: open %s, %w", path, err)
	}
	// 返回 &WAL{...}
	return &WAL{f: f, opts: opts}, nil
}

func (w *WAL) Sync() error {
	if err := w.f.Sync(); err != nil {
		return fmt.Errorf("wal: sync: %w", err)
	}
	w.pending = 0 // ← 只有成功才清零
	return nil
}

func (w *WAL) Close() error {
	// 先 Sync，再 Close
	errSync := w.Sync()
	errClose := w.f.Close()
	return errors.Join(errSync, errClose)
}

func (w *WAL) Append(op Op, key, value string) error {
	if len(key) > MaxKeyLen || len(value) > MaxValueLen {
		return fmt.Errorf("key or value length too large")
	}

	w.buf = encodeRecord(Record{Op: op, Key: key, Value: value}, w.buf[:0])

	// 写文件 + 短写检查
	n, err := w.f.Write(w.buf)
	if err != nil {
		return fmt.Errorf("wal: write %w", err)
	}
	if n != len(w.buf) {
		return io.ErrShortWrite
	}

	w.pending++
	if w.opts.SyncEvery > 0 && w.pending >= w.opts.SyncEvery {
		return w.Sync()
	}
	return nil
}
