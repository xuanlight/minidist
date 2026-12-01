package kv

import (
	"fmt"
	"path/filepath"
	"testing"
)

// newBenchStore 造一个填好 n 条数据的 Store。
// syncEvery 只影响写入成本：压测灌数据时用 1000，测真实写延迟时用 1。
func newBenchStore(b *testing.B, syncEvery, n int) *Store {
	b.Helper()

	s, err := openWith(filepath.Join(b.TempDir(), "wal"), syncEvery)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := s.Put(fmt.Sprintf("k%06d", i), "v"); err != nil {
			b.Fatal(err)
		}
	}
	b.Cleanup(func() { _ = s.Close() })
	return s
}

func BenchmarkPut(b *testing.B) {
	for _, every := range []int{1, 1000} {
		b.Run(fmt.Sprintf("sync-%d", every), func(b *testing.B) {
			s := newBenchStore(b, every, 0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := s.Put("bench", "v"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkGetParallel(b *testing.B) {
	s := newBenchStore(b, 1000, 100_000)

	keys := make([]string, 100_000)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%06d", i)
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			// 质数步长遍历：分散访问，近似随机，且不引入 math/rand
			s.Get(keys[(i*7919)%len(keys)])
			i++
		}
	})
}

func BenchmarkScan(b *testing.B) {
	s := newBenchStore(b, 1000, 100_000)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.Scan("", 1000); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetNoLock(b *testing.B) {
	s := newBenchStore(b, 1000, 100_000)

	keys := make([]string, 100_000)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%06d", i)
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = s.m[keys[(i*7919)%len(keys)]] // 同包，直接读（仅诊断用）
			i++
		}
	})
}
