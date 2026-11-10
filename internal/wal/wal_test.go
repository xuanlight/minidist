package wal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")

	w, err := Open(path, Options{SyncEvery: 1})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Size() != 0 {
		t.Fatalf("新文件大小 = %d, want 0", fi.Size())
	}
}

func TestAppendWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")

	w, err := Open(path, Options{SyncEvery: 0})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	recs := []Record{
		{Op: OpPut, Key: "a", Value: "1"},
		{Op: OpPut, Key: "bb", Value: ""},
		{Op: OpDelete, Key: "ccc", Value: ""},
	}

	want := 0
	for _, r := range recs {
		if err := w.Append(r.Op, r.Key, r.Value); err != nil {
			t.Fatalf("Append(%+v): %v", r, err)
		}
		want += headerSize + len(r.Key) + len(r.Value) + crcSize
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// ① 大小对不对
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got := int(fi.Size()); got != want {
		t.Fatalf("文件大小 = %d, want %d", got, want)
	}

	// ② 内容能不能按顺序读回来
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open(read): %v", err)
	}
	defer f.Close()

	r := bufio.NewReader(f)
	for i, want := range recs {
		got, err := decodeRecord(r)
		if err != nil {
			t.Fatalf("第 %d 条: %v", i, err)
		}
		if got != want {
			t.Fatalf("第 %d 条 = %+v, want %+v", i, got, want)
		}
	}

	// ③ 读完之后应该是干净的 io.EOF
	if _, err := decodeRecord(r); !errors.Is(err, io.EOF) {
		t.Fatalf("结尾 err = %v, want io.EOF", err)
	}
}

func TestAppendTooLarge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")
	w, _ := Open(path, Options{SyncEvery: 0})
	defer w.Close()

	big := strings.Repeat("x", MaxValueLen+1)
	if err := w.Append(OpPut, "k", big); err == nil {
		t.Fatal("超限 value 应该报错")
	}

	fi, _ := os.Stat(path)
	if fi.Size() != 0 {
		t.Fatalf("失败后文件不该有字节，实际 %d", fi.Size())
	}
}

func TestSyncPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")

	w, err := Open(path, Options{SyncEvery: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	for i := 0; i < 7; i++ {
		if err := w.Append(OpPut, "k", "v"); err != nil {
			t.Fatal(err)
		}
	}

	// 7 条、每 3 条刷一次：第 3、6 条时清零，剩 1
	if w.pending != 1 {
		t.Fatalf("pending = %d, want 1", w.pending)
	}
}

func BenchmarkAppend(b *testing.B) {
	for _, n := range []int{1, 100, 0} {
		b.Run(fmt.Sprintf("sync-%d", n), func(b *testing.B) {
			w, err := Open(filepath.Join(b.TempDir(), "wal.log"), Options{SyncEvery: n})
			if err != nil {
				b.Fatal(err)
			}
			defer w.Close()

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := w.Append(OpPut, "k", "v"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
