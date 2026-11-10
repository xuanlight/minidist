package wal

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

func enc(rec Record) []byte { return encodeRecord(rec, nil) }

func decodeOne(b []byte) (Record, error) {
	return decodeRecord(bufio.NewReader(bytes.NewReader(b)))
}

func TestRecordRoundTrip(t *testing.T) {
	cases := []Record{
		{Op: OpPut, Key: "name", Value: "alice"},
		{Op: OpPut, Key: "empty-value", Value: ""},
		{Op: OpDelete, Key: "gone", Value: ""},
		{Op: OpPut, Key: "max-value", Value: strings.Repeat("x", MaxValueLen)},
	}

	for _, want := range cases {
		t.Run(want.Key, func(t *testing.T) {
			got, err := decodeOne(enc(want))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestRecordCorrupt(t *testing.T) {
	base := enc(Record{Op: OpPut, Key: "k", Value: "v"})

	cases := []struct {
		name    string
		mutate  func(b []byte) []byte
		wantErr error
	}{
		{"bad magic", func(b []byte) []byte {
			b[0] ^= 0xFF
			return b
		}, ErrCorrupt},
		{"flip value byte", func(b []byte) []byte {
			b[headerSize] ^= 0x01
			return b
		}, ErrCorrupt},
		{"huge vlen", func(b []byte) []byte {
			binary.BigEndian.PutUint32(b[9:13], 0xFFFFFFFF)
			return b
		}, ErrCorrupt},
		{"truncated tail", func(b []byte) []byte {
			return b[:len(b)-3]
		}, io.ErrUnexpectedEOF},
		{"bad version", func(b []byte) []byte {
			b[4] = 99
			return b
		}, ErrCorrupt},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := append([]byte(nil), base...) // ← 每个用例一份副本
			_, err := decodeOne(tc.mutate(b))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestRecordEmptyInput(t *testing.T) {
	if _, err := decodeOne(nil); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}
}
