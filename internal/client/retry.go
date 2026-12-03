package client

import (
	"context"
	"math/rand/v2"
	"time"
)

// backoff 返回第 attempt 次重试前的等待时间：指数增长 + full jitter。
//
//	attempt=1 → [0, BaseDelay)
//	attempt=2 → [0, 2*BaseDelay)
//	...上限 MaxDelay
//
// d <= 0 的检查不能省：BaseDelay << n 过大时会溢出成负数，
// 而 rand.Int64N(负数) 会 panic。
func (c *Client) backoff(attempt int) time.Duration {
	d := c.opts.BaseDelay << (attempt - 1)
	if d > c.opts.MaxDelay || d <= 0 {
		d = c.opts.MaxDelay
	}
	return time.Duration(c.rnd(int64(d)))
}

// rnd 是随机源：测试可注入固定返回值，生产用 math/rand/v2。
func (c *Client) rnd(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if c.opts.Rand != nil {
		return c.opts.Rand(n)
	}
	return rand.Int64N(n)
}

// sleepCtx 等待 d，但 ctx 取消时立刻返回。
//
// 不能用 time.Sleep：那样用户设的 deadline 会被退避吃掉。
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
