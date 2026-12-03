package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// Client 是长寿命的 RPC 客户端：连接建立一次后复用，出错时丢弃重建。
//
// 当前形态是"单连接 + 互斥"（串行调用）：
// 同一时刻只有一个请求在飞，响应天然与请求配对。
// 并发多路复用（requestID → pending map）留到需要时再做。
type Client struct {
	mu          sync.Mutex
	conn        net.Conn
	addr        string
	nextID      uint64
	dialTimeout time.Duration
	closed      bool
}

type KV interface {
	Put(ctx context.Context, key, value string) error
	Get(ctx context.Context, key string) (string, error)
	Delete(ctx context.Context, key string) (bool, error)
	Len(ctx context.Context) (int, error)
	Scan(ctx context.Context, prefix string, limit int) ([]Entry, error)
}

// Dial 建立到 addr 的连接。dialTimeout 覆盖 TCP 握手阶段。
func Dial(addr string, dialTimeout time.Duration) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("rpc: dial %s: %w", addr, err)
	}
	return &Client{
		conn:        conn,
		addr:        addr,
		dialTimeout: dialTimeout,
	}, nil
}

// Call 发一个请求并等待响应。
//
// 返回的 error 只表示传输/协议层失败（连不上、超时、帧损坏）；
// 业务失败在 Response.Status 里（400/404/500），不是 error。
func (c *Client) Call(ctx context.Context, req Request) (Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return Response{}, errors.New("rpc: client closed")
	}

	// ① 连接被丢弃后重建（首次连接由 Dial 负责）
	if c.conn == nil {
		conn, err := net.DialTimeout("tcp", c.addr, c.dialTimeout)
		if err != nil {
			return Response{}, fmt.Errorf("rpc: redial %s: %w", c.addr, err)
		}
		c.conn = conn
	}

	// 用局部变量持有连接：dropConn 会把 c.conn 置 nil，
	// 后续代码（尤其是监视 goroutine）不能再读字段。
	conn := c.conn

	// ② ctx 的 deadline 映射到 socket；结束时要清掉，
	//    否则下一次调用会继承一个可能已过期的时间点。
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
		defer conn.SetDeadline(time.Time{})
	}

	// ③ ctx 取消监视：把 deadline 设成"现在"，让阻塞中的读写立刻失败。
	//    done 关闭后必须等 goroutine 退出，否则它可能在清理之后又改一次 deadline。
	done := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-watchDone
	}()

	// ④ 发请求
	c.nextID++
	id := c.nextID
	payload, err := json.Marshal(req)
	if err != nil {
		return Response{}, fmt.Errorf("rpc: marshal request: %w", err)
	}
	if err := WriteFrame(conn, Frame{Kind: KindRequest, RequestID: id, Payload: payload}); err != nil {
		c.dropConn() // 可能只写了一半，连接状态未知
		return Response{}, fmt.Errorf("rpc: write: %w", err)
	}

	// ⑤ 读响应
	f, err := ReadFrame(conn)
	if err != nil {
		c.dropConn()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Response{}, ctxErr
		}
		// socket 超时与 ctx 计时器是同一时刻的两条独立路径，谁先到不确定。
		// 已超时且 ctx 带 deadline，就把原因归为 deadline。
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			if _, ok := ctx.Deadline(); ok {
				return Response{}, context.DeadlineExceeded
			}
		}
		return Response{}, fmt.Errorf("rpc: read: %w", err)
	}

	// ⑥ 配对与解码
	if f.RequestID != id {
		c.dropConn()
		return Response{}, fmt.Errorf("rpc: response id %d != request id %d", f.RequestID, id)
	}

	var resp Response
	if err := json.Unmarshal(f.Payload, &resp); err != nil {
		c.dropConn()
		return Response{}, fmt.Errorf("rpc: decode response: %w", err)
	}
	return resp, nil
}

// Close 关闭连接；之后的 Call 立即返回错误。
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closed = true
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

// dropConn 丢弃当前连接：出错后连接状态未知，必须重建。
func (c *Client) dropConn() {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}
