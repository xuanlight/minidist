package wal

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

const (
	magic      uint32 = 0x4D44574C // "MDWL"
	version    byte   = 1
	headerSize        = 4 + 1 + 4 + 4 + 1 // magic+version+klen+vlen+op
	crcSize           = 4

	MaxKeyLen   = 1 << 10 // 1 KB
	MaxValueLen = 1 << 20 // 1 MB
)

// ErrCorrupt：记录损坏（magic 错、长度越界、CRC 不匹配）。
// 调用方据此决定"截断到上一条"。
var ErrCorrupt = errors.New("wal: corrupt record")

type Op byte

const (
	OpPut    Op = 1
	OpDelete Op = 2
)

type Record struct {
	Op    Op
	Key   string
	Value string
}

// encodeRecord 把一条记录追加到 buf 并返回新切片（buf 可复用，避免每次分配）。
func encodeRecord(rec Record, buf []byte) []byte {
	n := headerSize + len(rec.Key) + len(rec.Value) + crcSize
	if cap(buf) < n {
		buf = make([]byte, n)
	}
	buf = buf[:n]

	// ① 定长头（14 字节）
	binary.BigEndian.PutUint32(buf[0:4], magic)
	buf[4] = version
	binary.BigEndian.PutUint32(buf[5:9], uint32(len(rec.Key)))
	binary.BigEndian.PutUint32(buf[9:13], uint32(len(rec.Value)))
	buf[13] = byte(rec.Op)

	// ② 变长体
	kOff := headerSize
	vOff := headerSize + len(rec.Key)
	copy(buf[kOff:vOff], rec.Key)
	copy(buf[vOff:], rec.Value)

	// ③ CRC 覆盖 [4, n-4)，写完 body 之后再算
	sum := crc32.ChecksumIEEE(buf[4 : n-crcSize])
	binary.BigEndian.PutUint32(buf[n-crcSize:n], sum)

	return buf
}

// decodeRecord 从 r 读一条记录。
// 必须区分三种"读不到"：
//   - io.EOF            文件正常结束（一个字节都没读到）
//   - io.ErrUnexpectedEOF 读到一半就断了
//   - ErrCorrupt        结构完整但内容不对（magic/长度/CRC）
func decodeRecord(r *bufio.Reader) (Record, error) {
	// ① magic：单独读，用来区分"文件结束"和"读到一半"
	var magicBuf [4]byte
	if _, err := io.ReadFull(r, magicBuf[:]); err != nil {
		return Record{}, err // 0 字节 → io.EOF；不足 4 → io.ErrUnexpectedEOF
	}
	if binary.BigEndian.Uint32(magicBuf[:]) != magic {
		return Record{}, fmt.Errorf("%w: bad magic", ErrCorrupt)
	}

	// ② 剩下的定长头：version(1) klen(4) vlen(4) op(1)
	var head [10]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return Record{}, err
	}
	if head[0] != version {
		return Record{}, fmt.Errorf("%w: version %d", ErrCorrupt, head[0])
	}
	klen := binary.BigEndian.Uint32(head[1:5])
	vlen := binary.BigEndian.Uint32(head[5:9])
	op := Op(head[9])

	// ③ 关键：长度检查必须在 make 之前
	if klen > MaxKeyLen || vlen > MaxValueLen {
		return Record{}, fmt.Errorf("%w: klen=%d vlen=%d", ErrCorrupt, klen, vlen)
	}

	// ④ body
	key := make([]byte, klen)
	if _, err := io.ReadFull(r, key); err != nil {
		return Record{}, err
	}
	value := make([]byte, vlen)
	if _, err := io.ReadFull(r, value); err != nil {
		return Record{}, err
	}

	// ⑤ crc
	var crcBuf [4]byte
	if _, err := io.ReadFull(r, crcBuf[:]); err != nil {
		return Record{}, err
	}
	sum := crc32.ChecksumIEEE(head[:])              // version..op
	sum = crc32.Update(sum, crc32.IEEETable, key)   // + key
	sum = crc32.Update(sum, crc32.IEEETable, value) // + value
	if sum != binary.BigEndian.Uint32(crcBuf[:]) {
		return Record{}, fmt.Errorf("%w: crc mismatch", ErrCorrupt)
	}

	return Record{Op: op, Key: string(key), Value: string(value)}, nil
}

// record.go 里加两个薄导出（或把 encodeRecord/decodeRecord 直接改名导出）
func EncodeRecord(rec Record, buf []byte) []byte   { return encodeRecord(rec, buf) }
func DecodeRecord(r *bufio.Reader) (Record, error) { return decodeRecord(r) }
