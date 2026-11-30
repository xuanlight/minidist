package rpc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"minidist/internal/kv"
	"minidist/internal/service"
)

// countingListener 统计 Accept 次数，用来验证"连接是否被复用"。
type countingListener struct {
	net.Listener
	n *int32
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		atomic.AddInt32(l.n, 1)
	}
	return c, err
}

// newCountingServer 起一个服务端，并返回 accept 计数器的指针。
func newCountingServer(t *testing.T) (addr string, accepts *int32) {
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

	var n int32
	srv.ln = &countingListener{Listener: srv.ln, n: &n}

	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()

	t.Cleanup(func() {
		_ = srv.Close()
		<-done
		_ = store.Close()
	})

	return srv.Addr(), &n
}

func newClient(t *testing.T, addr string) *Client {
	t.Helper()
	c, err := Dial(addr, time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func ctxT(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestClientPutGet(t *testing.T) {
	addr, _ := newCountingServer(t)
	c := newClient(t, addr)
	ctx := ctxT(t, 2*time.Second)

	resp, err := c.Call(ctx, Request{Op: OpPut, Key: "name", Value: "alice"})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if resp.Status != 200 {
		t.Fatalf("Put status = %d", resp.Status)
	}

	resp, err = c.Call(ctx, Request{Op: OpGet, Key: "name"})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if resp.Status != 200 || !resp.Found || resp.Value != "alice" {
		t.Fatalf("Get = %+v", resp)
	}
}

// TestClientNotFoundIsStatus：业务失败不算传输错误。
func TestClientNotFoundIsStatus(t *testing.T) {
	addr, _ := newCountingServer(t)
	c := newClient(t, addr)

	resp, err := c.Call(ctxT(t, 2*time.Second), Request{Op: OpGet, Key: "missing"})
	if err != nil {
		t.Fatalf("err = %v, want nil（404 不是传输错误）", err)
	}
	if resp.Status != 404 {
		t.Fatalf("status = %d, want 404", resp.Status)
	}
}

// TestClientTimeout：服务端收请求但不回包，ctx 到期必须返回 DeadlineExceeded。
func TestClientTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// 假服务端：只读不回
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(io.Discard, c)
			}(conn)
		}
	}()

	c := newClient(t, ln.Addr().String())

	start := time.Now()
	_, err = c.Call(ctxT(t, 50*time.Millisecond), Request{Op: OpGet, Key: "k"})
	if err == nil {
		t.Fatal("超时时应返回错误")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("耗时 %v，超时没有生效", d)
	}
}

// TestClientReuseSingleConn：1000 次调用只应建立一次连接。
func TestClientReuseSingleConn(t *testing.T) {
	addr, accepts := newCountingServer(t)
	c := newClient(t, addr)
	ctx := ctxT(t, 5*time.Second)

	if _, err := c.Call(ctx, Request{Op: OpPut, Key: "k", Value: "v"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		if _, err := c.Call(ctx, Request{Op: OpGet, Key: "k"}); err != nil {
			t.Fatalf("第 %d 次: %v", i, err)
		}
	}

	if got := atomic.LoadInt32(accepts); got != 1 {
		t.Fatalf("accept 次数 = %d, want 1（说明连接没有被复用）", got)
	}
}

func TestClientCloseThenCall(t *testing.T) {
	addr, _ := newCountingServer(t)
	c := newClient(t, addr)

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(ctxT(t, time.Second), Request{Op: OpGet, Key: "k"}); err == nil {
		t.Fatal("Close 之后 Call 应报错")
	}
}

// TestClientConcurrent：多 goroutine 共享一个 Client（内部串行化）。
func TestClientConcurrent(t *testing.T) {
	addr, accepts := newCountingServer(t)
	c := newClient(t, addr)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				key := "k" + string(rune('a'+g))
				if _, err := c.Call(ctx, Request{Op: OpPut, Key: key, Value: "v"}); err != nil {
					t.Errorf("g%d i%d: %v", g, i, err)
				}
				cancel()
			}
		}(g)
	}
	wg.Wait()

	if got := atomic.LoadInt32(accepts); got != 1 {
		t.Fatalf("accept 次数 = %d, want 1", got)
	}
}
