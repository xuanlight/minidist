package rpc

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"minidist/internal/kv"
	"minidist/internal/service"
)

// newTestServer 起一个真实 TCP 服务端，返回地址；测试结束自动关闭。
func newTestServer(t *testing.T) string {
	t.Helper()

	store, err := kv.Open(filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatalf("kv.Open: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := Listen("127.0.0.1:0", service.New(store), log)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()

	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
		_ = store.Close()
	})

	return srv.Addr()
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// call 发一个请求帧，读回一个响应帧。
func call(t *testing.T, conn net.Conn, id uint64, req Request) Response {
	t.Helper()

	payload, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if err := WriteFrame(conn, Frame{Kind: KindRequest, RequestID: id, Payload: payload}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}

	f, err := ReadFrame(conn)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if f.Kind != KindResponse {
		t.Fatalf("Kind = %d, want KindResponse", f.Kind)
	}
	if f.RequestID != id {
		t.Fatalf("RequestID = %d, want %d", f.RequestID, id)
	}

	var resp Response
	if err := json.Unmarshal(f.Payload, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

func TestServerPutGet(t *testing.T) {
	addr := newTestServer(t)
	conn := dial(t, addr)

	if resp := call(t, conn, 1, Request{Op: OpPut, Key: "name", Value: "alice"}); resp.Status != 200 {
		t.Fatalf("Put status = %d, want 200 (err=%q)", resp.Status, resp.Error)
	}

	resp := call(t, conn, 2, Request{Op: OpGet, Key: "name"})
	if resp.Status != 200 || !resp.Found || resp.Value != "alice" {
		t.Fatalf("Get = %+v, want 200/found/alice", resp)
	}

	if resp := call(t, conn, 3, Request{Op: OpDelete, Key: "name"}); resp.Status != 200 {
		t.Fatalf("Delete status = %d, want 200", resp.Status)
	}
	if resp := call(t, conn, 4, Request{Op: OpGet, Key: "name"}); resp.Status != 404 {
		t.Fatalf("Get after delete = %d, want 404", resp.Status)
	}
}

func TestServerGetNotFound(t *testing.T) {
	conn := dial(t, newTestServer(t))

	resp := call(t, conn, 1, Request{Op: OpGet, Key: "missing"})
	if resp.Status != 404 {
		t.Fatalf("status = %d, want 404", resp.Status)
	}
	if resp.Found {
		t.Fatal("Found 应为 false")
	}
}

func TestServerInvalidKey(t *testing.T) {
	conn := dial(t, newTestServer(t))

	resp := call(t, conn, 1, Request{Op: OpPut, Key: "", Value: "v"})
	if resp.Status != 400 {
		t.Fatalf("status = %d, want 400", resp.Status)
	}
}

func TestServerUnknownOp(t *testing.T) {
	conn := dial(t, newTestServer(t))

	resp := call(t, conn, 1, Request{Op: 99})
	if resp.Status != 400 {
		t.Fatalf("status = %d, want 400", resp.Status)
	}
}

func TestServerScan(t *testing.T) {
	conn := dial(t, newTestServer(t))

	// 注意 key 必须通过 service.validateKey（只允许字母数字和 - _ .），
	// 所以用 "user-1" 而不是 "user:1"。
	for _, kvp := range [][2]string{
		{"user-1", "alice"},
		{"user-2", "bob"},
		{"other", "x"},
	} {
		resp := call(t, conn, 1, Request{Op: OpPut, Key: kvp[0], Value: kvp[1]})
		if resp.Status != 200 {
			t.Fatalf("put %s: status %d (%s)", kvp[0], resp.Status, resp.Error)
		}
	}

	resp := call(t, conn, 2, Request{Op: OpScan, Prefix: "user-"})
	if resp.Status != 200 {
		t.Fatalf("scan status = %d, want 200 (%s)", resp.Status, resp.Error)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("entries = %d, want 2: %+v", len(resp.Entries), resp.Entries)
	}
	if resp.Entries[0].Key != "user-1" || resp.Entries[1].Key != "user-2" {
		t.Fatalf("顺序不对: %+v", resp.Entries)
	}

	// limit 截断发生在排序之后：取字典序最小的那条
	resp = call(t, conn, 3, Request{Op: OpScan, Prefix: "user-", Limit: 1})
	if len(resp.Entries) != 1 || resp.Entries[0].Key != "user-1" {
		t.Fatalf("limit 结果 = %+v", resp.Entries)
	}
}

// TestServerBadFrame 验证坏帧导致服务端断开，而不是崩溃或回错误帧。
func TestServerBadFrame(t *testing.T) {
	conn := dial(t, newTestServer(t))

	// 18 字节垃圾：magic 不对
	junk := []byte("0123456789abcdefgh")
	if _, err := conn.Write(junk); err != nil {
		t.Fatalf("write junk: %v", err)
	}

	// 服务端应关闭连接：后续读要么 EOF，要么读到被重置的错误
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [1]byte
	if _, err := conn.Read(buf[:]); err == nil {
		t.Fatal("坏帧后连接应被关闭")
	}
}

// TestServerClose 验证 Close 之后 Serve 返回 nil。
func TestServerClose(t *testing.T) {
	store, err := kv.Open(filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := Listen("127.0.0.1:0", service.New(store), log)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()

	conn := dial(t, srv.Addr())
	_ = conn

	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve 返回 %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close 之后 Serve 没有返回")
	}
}

// TestServerConcurrent 多条连接并发调用，验证无数据竞争与串行化正确。
func TestServerConcurrent(t *testing.T) {
	addr := newTestServer(t)

	const (
		conns = 8
		ops   = 25
	)

	var wg sync.WaitGroup
	for c := 0; c < conns; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				t.Errorf("dial: %v", err)
				return
			}
			defer conn.Close()

			for i := 0; i < ops; i++ {
				key := "k" + string(rune('a'+c))
				payload, _ := json.Marshal(Request{Op: OpPut, Key: key, Value: "v"})
				if err := WriteFrame(conn, Frame{Kind: KindRequest, RequestID: uint64(i), Payload: payload}); err != nil {
					t.Errorf("write: %v", err)
					return
				}
				if _, err := ReadFrame(conn); err != nil {
					t.Errorf("read: %v", err)
					return
				}
			}
		}(c)
	}
	wg.Wait()
}
