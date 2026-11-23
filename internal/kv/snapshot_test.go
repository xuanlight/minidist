package kv

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotRoundTrip(t *testing.T) {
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
	if err := s.SaveSnapshot(path + ".snap"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Len() != 100 {
		t.Fatalf("Len = %d, want 100", s2.Len())
	}
	if v, ok := s2.Get("k050"); !ok || v != "v" {
		t.Fatalf("k050 = %q,%v", v, ok)
	}
}

func TestSnapshotMissingFallsBackToWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// 不写快照，直接重开 → 只能靠 WAL
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if v, ok := s2.Get("a"); !ok || v != "1" {
		t.Fatalf("got %q,%v", v, ok)
	}
}

// TestSnapshotIsTheOnlySource 是"快照真的被加载"的判别性测试：
// 删掉 WAL 后仍能恢复，才说明快照起了作用。
func TestSnapshotIsTheOnlySource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := s.Put(fmt.Sprintf("k%d", i), "v"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveSnapshot(path + ".snap"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// 关键：删掉 WAL，只留快照
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	if s2.Len() != 10 {
		t.Fatalf("Len = %d, want 10（快照没被加载）", s2.Len())
	}
	if v, ok := s2.Get("k5"); !ok || v != "v" {
		t.Fatalf("k5 = %q,%v", v, ok)
	}
}

func TestSnapshotBadMagic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal")
	snap := path + ".snap"
	if err := os.WriteFile(snap, []byte("XXXXXXXXXXXXX"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(path); err == nil {
		t.Fatal("坏 magic 应该报错，而不是静默忽略快照")
	}
}
