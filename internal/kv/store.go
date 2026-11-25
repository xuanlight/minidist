package kv

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"minidist/internal/wal"
)

// Store 是并发安全的内存 KV：所有写操作先落 WAL，成功后才改内存。
//
// 锁顺序：wmu → mu，禁止反向获取（否则死锁）。
type Store struct {
	mu       sync.RWMutex // 保护 m
	wmu      sync.Mutex   // 串行化写路径：wal.Append 不是并发安全的
	m        map[string]string
	w        *wal.WAL
	snapPath string // 快照文件路径，Compact 用
}

// Open 从快照与 WAL 恢复内存状态，并打开日志准备追加。
//
// 生产路径：每条写入都 fsync（SyncEvery=1）。
func Open(path string) (*Store, error) { return openWith(path, 1) }

// openWith 与 Open 行为相同，但可以指定 fsync 策略。
//
// 仅供测试使用：压测灌 10 万条数据时若每条都 fsync 需要约 94 秒，
// 测试里传 1000 可以把 fsync 摊销到千分之一。
func openWith(path string, syncEvery int) (*Store, error) {
	snapPath := path + ".snap"

	// ① 先读快照；文件不存在时返回空，不算错误
	snapRecs, _, err := LoadSnapshot(snapPath)
	if err != nil {
		return nil, fmt.Errorf("kv: load snapshot: %w", err)
	}

	// ② WAL 恢复，并截断损坏的尾部
	recs, valid, err := wal.Recover(path)
	if err != nil {
		return nil, fmt.Errorf("kv: recover: %w", err)
	}
	if err := wal.TruncateTo(path, valid); err != nil {
		return nil, fmt.Errorf("kv: truncate: %w", err)
	}

	// ③ 打开日志准备追加
	w, err := wal.Open(path, wal.Options{SyncEvery: syncEvery})
	if err != nil {
		return nil, fmt.Errorf("kv: open wal: %w", err)
	}

	// ④ 回放：快照在前，WAL 在后（两者重叠时靠幂等兜底）
	s := &Store{
		m:        make(map[string]string, len(snapRecs)+len(recs)),
		w:        w,
		snapPath: snapPath,
	}
	for _, rec := range snapRecs {
		s.apply(rec)
	}
	for _, rec := range recs {
		s.apply(rec)
	}
	return s, nil
}

// Compact 把内存状态写成快照，然后把 WAL 清空。
//
// 顺序不可交换：先落盘快照，再截断日志。
//
//	崩溃在快照前/中 → 旧快照 + 完整 WAL，重放即可恢复
//	崩溃在截断前   → 新快照 + 完整 WAL，重复重放（幂等）
//	崩溃在截断后   → 新快照 + 空 WAL，正好
//
// 快照里的 offset 必须是 0：截断后 WAL 从 0 开始重放。
// 两步必须在同一把 wmu 内完成，否则中间的 Put 会被截断抹掉。
func (s *Store) Compact() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()

	if err := s.saveSnapshotLocked(s.snapPath, 0); err != nil {
		return fmt.Errorf("kv: compact snapshot: %w", err)
	}
	if err := s.w.Truncate(0); err != nil {
		return fmt.Errorf("kv: compact truncate: %w", err)
	}
	return nil
}

// apply 只改内存，不写日志（恢复时用）。
func (s *Store) apply(rec wal.Record) {
	switch rec.Op {
	case wal.OpPut:
		s.m[rec.Key] = rec.Value
	case wal.OpDelete:
		delete(s.m, rec.Key)
	}
}

func (s *Store) Get(key string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.m[key]
	return v, ok
}

func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.m)
}

func (s *Store) Put(key, value string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()

	// 先写日志：失败就不碰内存
	if err := s.w.Append(wal.OpPut, key, value); err != nil {
		return fmt.Errorf("kv: put %q: %w", key, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = value
	return nil
}

func (s *Store) Delete(key string) (bool, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()

	s.mu.RLock()
	_, exists := s.m[key]
	s.mu.RUnlock()

	if !exists {
		return false, nil
	}

	if err := s.w.Append(wal.OpDelete, key, ""); err != nil {
		return true, fmt.Errorf("kv: delete %q: %w", key, err)
	}

	s.mu.Lock()
	delete(s.m, key)
	s.mu.Unlock()

	return true, nil
}

func (s *Store) Close() error { return s.w.Close() }

type Entry struct {
	Key   string
	Value string
}

// Scan 返回以 prefix 开头的条目，按 Key 升序，最多 limit 条。
// prefix 为空表示全量；limit <= 0 表示不限。
// 语义：返回调用那一刻的快照，之后的写入不出现在结果里。
func (s *Store) Scan(prefix string, limit int) ([]Entry, error) {
	s.mu.RLock()
	entries := make([]Entry, 0, len(s.m))
	for k, v := range s.m {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			entries = append(entries, Entry{Key: k, Value: v})
		}
	}
	s.mu.RUnlock()

	// 锁外排序：不能持锁做 O(n log n)
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Key < entries[j].Key
	})

	// 截断必须在排序之后：要的是字典序最小的 limit 条
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}

	return entries, nil
}
