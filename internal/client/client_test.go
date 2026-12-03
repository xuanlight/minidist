package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"minidist/internal/rpc"
)

// fakeServer 是一个可控的 RPC 服务端：每收到一帧就调用 behave(call 序号)。
//
// behave 返回 (resp, closeConn)：
//   - closeConn=true  → 直接关连接，模拟服务端崩溃/网络断开
//   - 否则            → 回一帧 resp
type fakeServer struct {
	addr string

	mu    sync.Mutex
	calls int
}

func newFakeServer(t *testing.T, behave func(call int) (rpc.Response, bool)) *fakeServer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fs := &fakeServer{addr: ln.Addr().String()}

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					f, err := rpc.ReadFrame(c)
					if err != nil {
						return
					}

					fs.mu.Lock()
					fs.calls++
					n := fs.calls
					fs.mu.Unlock()

					resp, closeConn := behave(n)
					if closeConn {
						return
					}

					payload, err := json.Marshal(resp)
					if err != nil {
						return
					}
					if err := rpc.WriteFrame(c, rpc.Frame{
						Kind:      rpc.KindResponse,
						RequestID: f.RequestID,
						Payload:   payload,
					}); err != nil {
						return
					}
				}
			}(conn)
		}
	}()

	return fs
}

func (fs *fakeServer) callCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.calls
}

// zeroRand 让 jitter 恒为 0，测试跑得快且确定。
func zeroRand(int64) int64 { return 0 }

func TestNoRetryOn404(t *testing.T) {
	fs := newFakeServer(t, func(int) (rpc.Response, bool) {
		return rpc.Response{Status: 404, Error: "missing"}, false
	})

	c, err := New(Options{Endpoints: []string{fs.addr}, Rand: zeroRand})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	_, err = c.Get(context.Background(), "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if got := fs.callCount(); got != 1 {
		t.Fatalf("调用了 %d 次，404 不该重试", got)
	}
}

func TestRetryOnTransportError(t *testing.T) {
	// 前两次直接断连，第三次正常响应。
	fs := newFakeServer(t, func(call int) (rpc.Response, bool) {
		if call <= 2 {
			return rpc.Response{}, true
		}
		return rpc.Response{Status: 200, Found: true, Value: "v"}, false
	})

	c, err := New(Options{
		Endpoints:   []string{fs.addr},
		MaxAttempts: 3,
		Rand:        zeroRand,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	v, err := c.Get(context.Background(), "k")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if v != "v" {
		t.Fatalf("value = %q", v)
	}
	if got := fs.callCount(); got != 3 {
		t.Fatalf("调用了 %d 次，want 3", got)
	}
}

func TestRetryOn500ThenSuccess(t *testing.T) {
	fs := newFakeServer(t, func(call int) (rpc.Response, bool) {
		if call == 1 {
			return rpc.Response{Status: 500, Error: "disk full"}, false
		}
		return rpc.Response{Status: 200}, false
	})

	c, err := New(Options{Endpoints: []string{fs.addr}, Rand: zeroRand})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := c.Put(context.Background(), "k", "v"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got := fs.callCount(); got != 2 {
		t.Fatalf("调用了 %d 次，want 2", got)
	}
}

func TestExhaustedAttempts(t *testing.T) {
	fs := newFakeServer(t, func(int) (rpc.Response, bool) {
		return rpc.Response{}, true
	})

	c, err := New(Options{
		Endpoints:   []string{fs.addr},
		MaxAttempts: 3,
		Rand:        zeroRand,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	err = c.Put(context.Background(), "k", "v")
	if err == nil {
		t.Fatal("全失败时应返回错误")
	}
	if got := fs.callCount(); got != 3 {
		t.Fatalf("调用了 %d 次，want 3", got)
	}
}

// TestBackoffTiming 用"最大抖动"（Rand 返回 n-1）验证退避时长：
// attempt=1 等 ~base，attempt=2 等 ~2*base。
func TestBackoffTiming(t *testing.T) {
	const base = 40 * time.Millisecond

	fs := newFakeServer(t, func(int) (rpc.Response, bool) {
		return rpc.Response{}, true
	})

	c, err := New(Options{
		Endpoints:   []string{fs.addr},
		MaxAttempts: 3,
		BaseDelay:   base,
		MaxDelay:    time.Second,
		Rand:        func(n int64) int64 { return n - 1 }, // 取上限
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	start := time.Now()
	_ = c.Put(context.Background(), "k", "v")
	elapsed := time.Since(start)

	// 至少要等 base + 2*base = 3*base（不含拨号与三次调用的开销）。
	if elapsed < 3*base {
		t.Fatalf("耗时 %v，退避似乎没生效（期望 >= %v）", elapsed, 3*base)
	}
}

func TestContextCancelStopsRetry(t *testing.T) {
	fs := newFakeServer(t, func(int) (rpc.Response, bool) {
		return rpc.Response{}, true
	})

	c, err := New(Options{
		Endpoints:   []string{fs.addr},
		MaxAttempts: 5,
		BaseDelay:   time.Second,
		MaxDelay:    time.Second,
		Rand:        func(n int64) int64 { return n - 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()

	start := time.Now()
	err = c.Put(ctx, "k", "v")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("耗时 %v，ctx 取消没有打断退避", elapsed)
	}
}
