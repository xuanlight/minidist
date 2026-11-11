package wal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
)

// Recover 顺序读取整个 WAL，返回所有完整记录和有效字节数。
//
// 它不修改文件：尾部损坏时只报告 valid < 文件大小，
// 由调用方决定是否 TruncateTo(path, valid)。
//
// 三种结束方式：
//   - 正常读到文件尾          → 全部有效，valid == 文件大小
//   - 读到一半（头或体不完整）  → 进程被杀留下的半截记录，valid 停在最后一条完整记录
//   - CRC / magic / 长度不匹配 → 损坏，从该条起全部丢弃
//
// 只向前截断，绝不跳过坏记录继续往后读：WAL 的语义是"前缀有效"，
// 中间若有洞，后面记录的顺序与因果都不可信。
func Recover(path string) ([]Record, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil // 空库：没有文件就是没有记录
		}
		return nil, 0, fmt.Errorf("wal: recover open %q: %w", path, err)
	}
	defer f.Close()

	recs, valid, _ := scan(f) // 尾部损坏不影响已读出的记录
	return recs, valid, nil
}

// scan 一直读到第一条不完整或损坏的记录为止。
//
// 返回的 error 非 nil 表示"尾部不可用，valid 之前的记录有效"；
// 正常读到 EOF 时返回 nil（注意与 decodeRecord 的 io.EOF 区分：
// 这里的 EOF 是"干净结束"，不是错误）。
func scan(r io.Reader) ([]Record, int64, error) {
	br := bufio.NewReader(r)

	var (
		recs  []Record
		valid int64
	)
	for {
		rec, err := decodeRecord(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return recs, valid, nil
			}
			return recs, valid, err
		}
		recs = append(recs, rec)
		valid += recordLen(rec)
	}
}

// recordLen 是一条记录在文件里占的字节数。
//
// 注意：它与 encodeRecord 的布局强耦合。以后给格式加字段（比如 Raft 的
// term / index）时，这里必须同步修改，否则 valid 会算错，导致截断位置偏移。
func recordLen(rec Record) int64 {
	return int64(headerSize + len(rec.Key) + len(rec.Value) + crcSize)
}

// TruncateTo 把文件截断到 n 字节。幂等：文件不大于 n 时什么都不做。
func TruncateTo(path string, n int64) error {
	if n < 0 {
		return fmt.Errorf("wal: truncate %q to %d: negative size", path, n)
	}

	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // 文件不存在 = 没有需要截断的内容
		}
		return fmt.Errorf("wal: truncate stat %q: %w", path, err)
	}

	if fi.Size() <= n {
		return nil // 幂等：已经不大于 n
	}

	if err := os.Truncate(path, n); err != nil {
		return fmt.Errorf("wal: truncate %q to %d: %w", path, n, err)
	}
	return nil
}
