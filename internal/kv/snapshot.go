package kv

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"minidist/internal/model"
	"minidist/internal/wal"
)

// snapMagic 是快照文件的文件头标识 "MDSN"。
const snapMagic uint32 = 0x4D44534E

// snapVersion 是快照格式版本；格式变化时递增。
const snapVersion byte = 1

// snapHeaderSize = magic(4) + version(1) + walOffset(8)
const snapHeaderSize = 4 + 1 + 8

// SaveSnapshot 把当前内存状态全量写成快照文件（原子替换）。
//
// walOffset 取当前 WAL 长度：重启时从该位置之后继续重放即可。
// Compaction 场景不要直接调它，用 Compact——那里 offset 必须是 0。
func (s *Store) SaveSnapshot(path string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.saveSnapshotLocked(path, s.w.Size())
}

// saveSnapshotLocked 是 SaveSnapshot 的内部实现，调用方必须已持有 wmu。
//
// offset 的语义：快照之后需要重放的 WAL 起始字节。
func (s *Store) saveSnapshotLocked(path string, offset int64) error {
	s.mu.RLock()
	entries := make([]model.Entry, 0, len(s.m))
	for k, v := range s.m {
		entries = append(entries, model.Entry{Key: k, Value: v})
	}
	s.mu.RUnlock()

	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("kv: snapshot create: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()

	var head [snapHeaderSize]byte
	binary.BigEndian.PutUint32(head[0:4], snapMagic)
	head[4] = snapVersion
	binary.BigEndian.PutUint64(head[5:13], uint64(offset))
	if _, err := f.Write(head[:]); err != nil {
		return fmt.Errorf("kv: snapshot header: %w", err)
	}

	buf := make([]byte, 0, 4096)
	for _, e := range entries {
		buf = wal.EncodeRecord(wal.Record{Op: wal.OpPut, Key: e.Key, Value: e.Value}, buf[:0])
		if _, err := f.Write(buf); err != nil {
			return fmt.Errorf("kv: snapshot write %q: %w", e.Key, err)
		}
	}

	if err := f.Sync(); err != nil {
		return fmt.Errorf("kv: snapshot sync: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("kv: snapshot close: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("kv: snapshot rename: %w", err)
	}

	committed = true
	return nil
}

// LoadSnapshot 读快照，返回全部记录和 walOffset。
//
// 文件不存在时返回 (nil, 0, nil)——空库不是错误。
func LoadSnapshot(path string) ([]wal.Record, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("kv: snapshot open %q: %w", path, err)
	}
	defer f.Close()

	var head [snapHeaderSize]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return nil, 0, fmt.Errorf("kv: snapshot header %q: %w", path, err)
	}
	if m := binary.BigEndian.Uint32(head[0:4]); m != snapMagic {
		return nil, 0, fmt.Errorf("kv: snapshot %q: bad magic %#x", path, m)
	}
	if v := head[4]; v != snapVersion {
		return nil, 0, fmt.Errorf("kv: snapshot %q: unsupported version %d", path, v)
	}

	offset := int64(binary.BigEndian.Uint64(head[5:13]))

	br := bufio.NewReader(f)
	var recs []wal.Record
	for {
		rec, err := wal.DecodeRecord(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, 0, fmt.Errorf("kv: snapshot record %d: %w", len(recs), err)
		}
		recs = append(recs, rec)
	}
	return recs, offset, nil
}
