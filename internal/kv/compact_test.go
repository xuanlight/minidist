package kv

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestCompact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if err := s.Put(fmt.Sprintf("k%03d", i), "v"); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.Compact(); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	// WAL 应被清空
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 0 {
		t.Fatalf("WAL 大小 = %d, want 0", fi.Size())
	}

	// 内存不受影响
	if s.Len() != 100 {
		t.Fatalf("Len = %d, want 100", s.Len())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// 只靠快照恢复
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Len() != 100 {
		t.Fatalf("重开后 Len = %d, want 100", s2.Len())
	}
}

func TestCompactThenWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if err := s.Put(fmt.Sprintf("old%03d", i), "v"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Compact(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := s.Put(fmt.Sprintf("new%03d", i), "v"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// 快照 100 条 + 新 WAL 10 条
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Len() != 110 {
		t.Fatalf("Len = %d, want 110", s2.Len())
	}
	if _, ok := s2.Get("old099"); !ok {
		t.Fatal("快照里的 old099 丢了")
	}
	if _, ok := s2.Get("new009"); !ok {
		t.Fatal("压缩后写入的 new009 丢了")
	}
}

// TestCompactConcurrentWithPut 验证压缩与写入互斥：
// 无论怎么交错，成功写入的 key 一条都不能丢。
func TestCompactConcurrentWithPut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const n = 200
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		success []string
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			k := fmt.Sprintf("k%03d", i)
			if err := s.Put(k, "v"); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			success = append(success, k)
			mu.Unlock()
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if err := s.Compact(); err != nil {
				t.Error(err)
				return
			}
		}
	}()

	wg.Wait()

	if len(success) != n {
		t.Fatalf("成功写入 %d 条，want %d", len(success), n)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// 重新打开（快照 + WAL），成功的 key 必须一条不少
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	if s2.Len() != n {
		t.Fatalf("重开后 Len = %d, want %d", s2.Len(), n)
	}
	for _, k := range success {
		if _, ok := s2.Get(k); !ok {
			t.Fatalf("key %q 丢了", k)
		}
	}
}
