package rpc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"
)

// validHeader 造一个字段合法的帧头，供各错误用例修改。
func validHeader(kind Kind, requestID uint64, payloadLen uint32) []byte {
	head := make([]byte, headerSize)
	binary.BigEndian.PutUint32(head[0:4], magic)
	head[4] = version
	head[5] = byte(kind)
	binary.BigEndian.PutUint64(head[6:14], requestID)
	binary.BigEndian.PutUint32(head[14:18], payloadLen)
	return head
}

func TestFrameRoundTrip(t *testing.T) {
	cases := []struct {
		name  string
		frame Frame
	}{
		{"request", Frame{Kind: KindRequest, RequestID: 42, Payload: []byte(`{"op":1}`)}},
		{"response", Frame{Kind: KindResponse, RequestID: 7, Payload: []byte(`{"status":200}`)}},
		{"empty payload", Frame{Kind: KindRequest, RequestID: 1}},
		{"max request id", Frame{Kind: KindResponse, RequestID: ^uint64(0), Payload: []byte("x")}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WriteFrame(&buf, tc.frame); err != nil {
				t.Fatalf("WriteFrame: %v", err)
			}

			got, err := ReadFrame(&buf)
			if err != nil {
				t.Fatalf("ReadFrame: %v", err)
			}

			if got.Kind != tc.frame.Kind {
				t.Errorf("Kind = %d, want %d", got.Kind, tc.frame.Kind)
			}
			if got.RequestID != tc.frame.RequestID {
				t.Errorf("RequestID = %d, want %d", got.RequestID, tc.frame.RequestID)
			}
			if !bytes.Equal(got.Payload, tc.frame.Payload) {
				t.Errorf("Payload = %q, want %q", got.Payload, tc.frame.Payload)
			}
		})
	}
}

func TestFrameLargePayload(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 1<<20) // 1 MiB，接近但不超过 MaxPayload

	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Kind: KindRequest, RequestID: 1, Payload: payload}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}

	got, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if !bytes.Equal(got.Payload, payload) {
		t.Fatalf("payload 长度 = %d, want %d", len(got.Payload), len(payload))
	}
}

func TestReadFrameBadMagic(t *testing.T) {
	head := validHeader(KindRequest, 1, 0)
	binary.BigEndian.PutUint32(head[0:4], 0xDEADBEEF)

	_, err := ReadFrame(bytes.NewReader(head))
	if !errors.Is(err, ErrBadMagic) {
		t.Fatalf("err = %v, want ErrBadMagic", err)
	}
}

func TestReadFrameBadVersion(t *testing.T) {
	head := validHeader(KindRequest, 1, 0)
	head[4] = 99

	_, err := ReadFrame(bytes.NewReader(head))
	if !errors.Is(err, ErrVersion) {
		t.Fatalf("err = %v, want ErrVersion", err)
	}
}

func TestReadFrameBadKind(t *testing.T) {
	head := validHeader(Kind(9), 1, 0)

	_, err := ReadFrame(bytes.NewReader(head))
	if !errors.Is(err, ErrBadKind) {
		t.Fatalf("err = %v, want ErrBadKind", err)
	}
}

// TestReadFrameTooLarge 验证"先校验长度、再分配内存"：
// 如果实现先 make 了 4GB，这个用例要么 OOM，要么耗时远超上限。
func TestReadFrameTooLarge(t *testing.T) {
	head := validHeader(KindRequest, 1, MaxPayload+1)

	start := time.Now()
	_, err := ReadFrame(bytes.NewReader(head))
	elapsed := time.Since(start)

	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("耗时 %v，疑似先分配了超大缓冲区", elapsed)
	}
}

func TestReadFrameShortHeader(t *testing.T) {
	head := validHeader(KindRequest, 1, 0)

	// 只给 10 字节，头都不完整
	_, err := ReadFrame(bytes.NewReader(head[:10]))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestReadFrameEmptyInput(t *testing.T) {
	// 一个字节都没有：这是"对端正常关闭"，不是半截帧
	_, err := ReadFrame(bytes.NewReader(nil))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}
}

func TestReadFrameShortPayload(t *testing.T) {
	head := validHeader(KindRequest, 1, 100)
	data := append(head, []byte("only-ten!!")...) // 声明 100，实际只有 10

	_, err := ReadFrame(bytes.NewReader(data))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestWriteFrameTooLarge(t *testing.T) {
	payload := make([]byte, MaxPayload+1)

	var buf bytes.Buffer
	err := WriteFrame(&buf, Frame{Kind: KindRequest, RequestID: 1, Payload: payload})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("失败时不该写出任何字节，实际 %d", buf.Len())
	}
}
