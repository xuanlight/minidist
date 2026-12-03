// Package client 是 CLI 与节点间调用使用的高层客户端。
//
// 它在 rpc.Client 之上加三件事：
//   - 多 endpoint（Day 3 做摘除与恢复，现在只做轮询）
//   - 重试（指数退避 + jitter）
//   - 业务错误与传输错误的分类
//
// 它不认识 CLI，也不认识 service；只依赖 rpc 与 model。
package client

import (
	"context"
	"fmt"
	"sync"
	"time"

	"minidist/internal/rpc"
)

// Options 是客户端参数。零值不合法，用 New 时会补默认值。
type Options struct {
	Endpoints   []string
	MaxAttempts int                 // 含首次；<=0 视为 1
	BaseDelay   time.Duration       // 首次退避；<=0 用默认
	MaxDelay    time.Duration       // 退避上限；<=0 用默认
	DialTimeout time.Duration       // 建连超时；<=0 用默认
	Rand        func(n int64) int64 // 测试注入；nil 时用 rand.Int64N
}

const (
	defaultMaxAttempts = 3
	defaultBaseDelay   = 50 * time.Millisecond
	defaultMaxDelay    = 500 * time.Millisecond
	defaultDialTimeout = time.Second
)

func (o *Options) setDefaults() {
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = defaultMaxAttempts
	}
	if o.BaseDelay <= 0 {
		o.BaseDelay = defaultBaseDelay
	}
	if o.MaxDelay <= 0 {
		o.MaxDelay = defaultMaxDelay
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultDialTimeout
	}
}

// Client 并发安全：内部按 endpoint 持有独立连接。
//
// 注意它是"串行调用"语义——一个 endpoint 上同一时刻只有一个请求，
// 与 rpc.Client 的形态一致（第 5 周 ADR-0004 的决策）。
type Client struct {
	opts Options

	mu   sync.Mutex
	eps  []*endpoint
	next int
}

type endpoint struct {
	addr string

	mu sync.Mutex
	c  *rpc.Client
}

// New 创建客户端。至少需要一个 endpoint。
func New(opts Options) (*Client, error) {
	if len(opts.Endpoints) == 0 {
		return nil, fmt.Errorf("client: no endpoints")
	}
	opts.setDefaults()

	c := &Client{opts: opts}
	for _, addr := range opts.Endpoints {
		if addr == "" {
			continue
		}
		c.eps = append(c.eps, &endpoint{addr: addr})
	}
	if len(c.eps) == 0 {
		return nil, fmt.Errorf("client: no valid endpoints")
	}
	return c, nil
}

// pick 轮流选一个 endpoint（Day 3 会跳过冷却中的节点）。
func (c *Client) pick() *endpoint {
	c.mu.Lock()
	defer c.mu.Unlock()

	ep := c.eps[c.next%len(c.eps)]
	c.next++
	return ep
}

// client 懒建连：第一次调用某 endpoint 时才 dial。
func (ep *endpoint) client(dialTimeout time.Duration) (*rpc.Client, error) {
	ep.mu.Lock()
	defer ep.mu.Unlock()

	if ep.c != nil {
		return ep.c, nil
	}
	rc, err := rpc.Dial(ep.addr, dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", ep.addr, err)
	}
	ep.c = rc
	return rc, nil
}

// drop 丢弃连接：传输层出错后连接状态未知，不能再复用。
func (ep *endpoint) drop() {
	ep.mu.Lock()
	defer ep.mu.Unlock()

	if ep.c != nil {
		_ = ep.c.Close()
		ep.c = nil
	}
}

// callOnce 发一次请求，不做任何重试。
func (c *Client) callOnce(ctx context.Context, req rpc.Request) (rpc.Response, error) {
	ep := c.pick()

	rc, err := ep.client(c.opts.DialTimeout)
	if err != nil {
		return rpc.Response{}, err
	}

	resp, err := rc.Call(ctx, req)
	if err != nil {
		ep.drop() // 半截读写之后，这条连接不可信
		return rpc.Response{}, err
	}
	return resp, nil
}

// do 执行"一次逻辑调用"：可重试的失败会退避后重来。
func (c *Client) do(ctx context.Context, req rpc.Request) (rpc.Response, error) {
	var last error

	for attempt := 1; attempt <= c.opts.MaxAttempts; attempt++ {
		resp, err := c.callOnce(ctx, req)

		switch {
		case err != nil:
			// ctx 取消/超时不是故障，重试没有意义。
			if ctx.Err() != nil {
				return rpc.Response{}, err
			}
			last = err
		case resp.Status >= 500:
			last = fmt.Errorf("server status %d: %s", resp.Status, resp.Error)
		default:
			return resp, nil // 成功或 4xx：交给调用方解释
		}

		if attempt == c.opts.MaxAttempts {
			break
		}
		if err := sleepCtx(ctx, c.backoff(attempt)); err != nil {
			return rpc.Response{}, fmt.Errorf("%w (last: %v)", err, last)
		}
	}

	return rpc.Response{}, fmt.Errorf("after %d attempts: %w", c.opts.MaxAttempts, last)
}

// Close 关闭所有连接。
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, ep := range c.eps {
		ep.drop()
	}
	return nil
}
