package kv

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// newTestStore 每个测试一个独立目录 + 独立 WAL 文件，测试间不共享状态。
func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStore(t *testing.T) {
	s := newTestStore(t)

	if _, ok := s.Get("a"); ok {
		t.Fatal("want miss")
	}

	if err := s.Put("a", "1"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if v, ok := s.Get("a"); !ok || v != "1" {
		t.Fatalf("got %q %v", v, ok)
	}

	existed, err := s.Delete("a")
	if err != nil || !existed {
		t.Fatalf("Delete = %v, %v; want true, nil", existed, err)
	}

	existed, err = s.Delete("a")
	if err != nil || existed {
		t.Fatalf("Delete#2 = %v, %v; want false, nil", existed, err)
	}
}

// TestPersistAcrossReopen 验证"先写日志再改内存"的地基：
// Close 之后重新 Open，数据必须还在。
func TestPersistAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")

	s1, err := Open(path)
	if err != nil {
		t.Fatalf("Open#1: %v", err)
	}
	if err := s1.Put("name", "alice"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("Open#2: %v", err)
	}
	defer s2.Close()

	v, ok := s2.Get("name")
	if !ok || v != "alice" {
		t.Fatalf("Get after reopen = %q, %v; want alice, true", v, ok)
	}
}

// TestDeletePersists 删除也要持久：重放后不能"复活"。
func TestDeletePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")

	s1, err := Open(path)
	if err != nil {
		t.Fatalf("Open#1: %v", err)
	}
	if err := s1.Put("k", "v"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := s1.Delete("k"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("Open#2: %v", err)
	}
	defer s2.Close()

	if v, ok := s2.Get("k"); ok {
		t.Fatalf("删除后重放又活了: %q", v)
	}
}

func TestConcurrentPut(t *testing.T) {
	s := newTestStore(t)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := s.Put(fmt.Sprintf("k%d", i), "v"); err != nil {
				t.Errorf("Put %d: %v", i, err) // 注意用 Errorf，不是 Fatalf
			}
		}(i)
	}
	wg.Wait()

	if got := s.Len(); got != 50 {
		t.Fatalf("Len = %d, want 50", got)
	}
}

func TestScan(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, k := range []string{"zebra", "apple", "mango", "user:1", "user:2", "banana"} {
		if err := s.Put(k, "v-"+k); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("full", func(t *testing.T) {
		got, err := s.Scan("", 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 6 {
			t.Fatalf("len = %d", len(got))
		}
		for i := 1; i < len(got); i++ {
			if got[i-1].Key > got[i].Key {
				t.Fatalf("乱序: %q > %q", got[i-1].Key, got[i].Key)
			}
		}
	})

	t.Run("prefix", func(t *testing.T) {
		got, _ := s.Scan("user:", 0)
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2", len(got))
		}
	})

	t.Run("no match", func(t *testing.T) {
		got, _ := s.Scan("nope:", 0)
		if got == nil || len(got) != 0 {
			t.Fatalf("got %#v, want 非 nil 空切片", got)
		}
	})

	t.Run("limit", func(t *testing.T) {
		got, _ := s.Scan("", 3)
		if len(got) != 3 {
			t.Fatalf("len = %d", len(got))
		}
		if got[0].Key != "apple" {
			t.Fatalf("最小 key = %q, want apple", got[0].Key)
		}
	})

	t.Run("negative limit", func(t *testing.T) {
		got, _ := s.Scan("", -1)
		if len(got) != 6 {
			t.Fatalf("len = %d", len(got))
		}
	})
}

func TestScanConcurrent(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for i := 0; i < 100; i++ {
		if err := s.Put(fmt.Sprintf("k%03d", i), "v"); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if j%2 == 0 {
					if _, err := s.Scan("", 10); err != nil {
						t.Error(err)
						return
					}
				} else {
					if err := s.Put(fmt.Sprintf("k%03d", j), "v"); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
