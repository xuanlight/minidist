package wal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeWAL 造一个含 n 条记录的文件，返回路径和它应有的字节数。
// 第 i 条的 key = "k<i>"，value = i 个 'v'，各条长度不同，能暴露偏移计算错误。
func makeWAL(t *testing.T, n int) (string, int64) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "wal.log")
	w, err := Open(path, Options{SyncEvery: 0})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var size int64
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("k%d", i)
		val := strings.Repeat("v", i)
		if err := w.Append(OpPut, key, val); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
		size += recordLen(Record{Op: OpPut, Key: key, Value: val})
	}

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return path, size
}

func TestRecoverMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nope.log")

	recs, valid, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v (空库不该报错)", err)
	}
	if len(recs) != 0 || valid != 0 {
		t.Fatalf("recs=%d valid=%d, want 0/0", len(recs), valid)
	}
}

func TestRecoverClean(t *testing.T) {
	path, size := makeWAL(t, 10)

	recs, valid, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(recs) != 10 {
		t.Fatalf("recs = %d, want 10", len(recs))
	}
	if valid != size {
		t.Fatalf("valid = %d, want %d", valid, size)
	}

	// 内容也要对：抽查首尾
	if recs[0].Key != "k0" || recs[9].Key != "k9" || recs[9].Value != strings.Repeat("v", 9) {
		t.Fatalf("recs[0]=%+v recs[9]=%+v", recs[0], recs[9])
	}
}

func TestRecoverTruncatedTail(t *testing.T) {
	path, size := makeWAL(t, 10)

	// 砍掉最后 5 字节：第 10 条的 CRC 不完整
	if err := os.Truncate(path, size-5); err != nil {
		t.Fatalf("Truncate fixture: %v", err)
	}

	recs, valid, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(recs) != 9 {
		t.Fatalf("recs = %d, want 9", len(recs))
	}
	if valid >= size {
		t.Fatalf("valid = %d, 应小于原大小 %d", valid, size)
	}

	// 截断后应回到干净状态
	if err := TruncateTo(path, valid); err != nil {
		t.Fatalf("TruncateTo: %v", err)
	}
	recs2, valid2, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover#2: %v", err)
	}
	if len(recs2) != 9 || valid2 != valid {
		t.Fatalf("二次恢复 = %d 条 / %d 字节, want 9 / %d", len(recs2), valid2, valid)
	}
}

func TestRecoverCorruptMiddle(t *testing.T) {
	path, size := makeWAL(t, 10)

	// 算出第 5 条（index=4）的起始偏移
	var off int64
	for i := 0; i < 4; i++ {
		off += recordLen(Record{Op: OpPut, Key: fmt.Sprintf("k%d", i), Value: strings.Repeat("v", i)})
	}

	// 改坏第 5 条 value 的第一个字节（value 从 headerSize 开始）
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if _, err := f.WriteAt([]byte{0xFF}, off+headerSize); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	recs, valid, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	// 前 4 条有效；第 5 条起全部丢弃（不跳过）
	if len(recs) != 4 {
		t.Fatalf("recs = %d, want 4", len(recs))
	}
	if valid != off {
		t.Fatalf("valid = %d, want %d", valid, off)
	}
	if valid >= size {
		t.Fatalf("valid = %d, 应小于原大小 %d", valid, size)
	}
}

func TestTruncateTo(t *testing.T) {
	path, size := makeWAL(t, 3)

	t.Run("shorten", func(t *testing.T) {
		if err := TruncateTo(path, size-10); err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(path)
		if fi.Size() != size-10 {
			t.Fatalf("size = %d, want %d", fi.Size(), size-10)
		}
	})

	t.Run("no-op when n == size", func(t *testing.T) {
		if err := TruncateTo(path, size-10); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("no-op when n > size", func(t *testing.T) {
		if err := TruncateTo(path, size+100); err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(path)
		if fi.Size() != size-10 {
			t.Fatalf("不该扩容，size = %d", fi.Size())
		}
	})

	t.Run("negative", func(t *testing.T) {
		if err := TruncateTo(path, -1); err == nil {
			t.Fatal("负数应报错")
		}
	})

	t.Run("missing file", func(t *testing.T) {
		if err := TruncateTo(filepath.Join(t.TempDir(), "nope"), 0); err != nil {
			t.Fatalf("文件不存在应静默成功: %v", err)
		}
	})
}
