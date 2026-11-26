package rpc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

type Kind byte

const (
	KindRequest  Kind = 1
	KindResponse Kind = 2
)

const (
	magic      uint32 = 0x524B5631        // "RKV1"
	version    byte   = 1                 // 协议版本
	headerSize        = 4 + 1 + 1 + 8 + 4 // 18
	MaxPayload        = 4 << 20           // 4 MiB
)

// Frame 是线上传输的一帧。Payload 对帧层是不透明字节。
type Frame struct {
	Kind      Kind
	RequestID uint64
	Payload   []byte
}

var (
	ErrBadMagic = errors.New("rpc: bad magic")
	ErrVersion  = errors.New("rpc: unsupported version")
	ErrTooLarge = errors.New("rpc: frame too large")
	ErrBadKind  = errors.New("rpc: unknown frame kind")
)

// WriteFrame 把一帧完整写到 w。
func WriteFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxPayload {
		return fmt.Errorf("%w: %d > %d", ErrTooLarge, len(f.Payload), MaxPayload)
	}

	var head [headerSize]byte
	binary.BigEndian.PutUint32(head[0:4], magic)
	head[4] = version
	head[5] = byte(f.Kind)
	binary.BigEndian.PutUint64(head[6:14], f.RequestID)
	binary.BigEndian.PutUint32(head[14:18], uint32(len(f.Payload)))

	if _, err := w.Write(head[:]); err != nil {
		return fmt.Errorf("rpc: write header: %w", err)
	}
	if len(f.Payload) > 0 {
		if _, err := w.Write(f.Payload); err != nil {
			return fmt.Errorf("rpc: write payload: %w", err)
		}
	}
	return nil
}

// ReadFrame 从 r 读一帧；Payload 按帧头声明的长度分配并读满。
//
// 返回的错误：
//   - io.EOF            → 对端在帧边界上正常关闭（调用方应视为连接结束）
//   - io.ErrUnexpectedEOF → 读到一半断了
//   - ErrBadMagic/ErrVersion/ErrBadKind/ErrTooLarge → 对端不可信，应断开连接
func ReadFrame(r io.Reader) (Frame, error) {
	var head [headerSize]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return Frame{}, fmt.Errorf("rpc: read header: %w", err)
	}

	if m := binary.BigEndian.Uint32(head[0:4]); m != magic {
		return Frame{}, fmt.Errorf("%w: got %#x", ErrBadMagic, m)
	}
	if v := head[4]; v != version {
		return Frame{}, fmt.Errorf("%w: got %d", ErrVersion, v)
	}

	k := Kind(head[5])
	if k != KindRequest && k != KindResponse {
		return Frame{}, fmt.Errorf("%w: got %#x", ErrBadKind, head[5])
	}

	// 先校验长度再分配：坏帧声明 4GB 时不能真的去 make
	n := binary.BigEndian.Uint32(head[14:18])
	if n > MaxPayload {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrTooLarge, n, MaxPayload)
	}

	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, fmt.Errorf("rpc: read payload: %w", err)
		}
	}

	return Frame{
		Kind:      k,
		RequestID: binary.BigEndian.Uint64(head[6:14]),
		Payload:   payload,
	}, nil
}
