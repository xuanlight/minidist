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
	size    int64
}

func Open(path string, opts Options) (*WAL, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, fmt.Errorf("wal: open %s: %w", path, err)
	}

	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("wal: stat %s: %w", path, err)
	}
	return &WAL{f: f, opts: opts, size: fi.Size()}, nil
}

func (w *WAL) Sync() error {
	if err := w.f.Sync(); err != nil {
		return fmt.Errorf("wal: sync: %w", err)
	}
	w.pending = 0 // ← 只有成功才清零
	return nil
}

func (w *WAL) Close() error {
	errSync := w.Sync()
	errClose := w.f.Close()
	return errors.Join(errSync, errClose)
}

func (w *WAL) Append(op Op, key, value string) error {
	if len(key) > MaxKeyLen || len(value) > MaxValueLen {
		return fmt.Errorf("wal: record too large: key=%d value=%d", len(key), len(value))
	}

	w.buf = encodeRecord(Record{Op: op, Key: key, Value: value}, w.buf[:0])

	n, err := w.f.Write(w.buf)
	if err != nil {
		return fmt.Errorf("wal: write: %w", err)
	}
	if n != len(w.buf) {
		return io.ErrShortWrite
	}
	w.size += int64(n)

	w.pending++
	if w.opts.SyncEvery > 0 && w.pending >= w.opts.SyncEvery {
		return w.Sync()
	}
	return nil
}

// Size 返回日志的当前字节数，也就是下一次 Append 的写入起点。
func (w *WAL) Size() int64 { return w.size }

// Truncate 把日志截断到 n 字节，并同步更新内部记账。
//
// 调用方必须保证没有并发的 Append（由上层持锁保证）。
// 截断只缩短、不补零：n 超出 [0, Size()] 直接报错。
func (w *WAL) Truncate(n int64) error {
	if n < 0 || n > w.size {
		return fmt.Errorf("wal: truncate to %d: out of range [0,%d]", n, w.size)
	}
	if err := w.f.Truncate(n); err != nil {
		return fmt.Errorf("wal: truncate to %d: %w", n, err)
	}
	// 元数据变更也要落盘；丢了这次截断只是多留旧数据（重放幂等，无害）
	if err := w.f.Sync(); err != nil {
		return fmt.Errorf("wal: truncate sync: %w", err)
	}
	w.size = n
	w.pending = 0
	return nil
}
