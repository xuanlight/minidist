package client

import (
	"context"
	"fmt"

	"minidist/internal/model"
	"minidist/internal/rpc"
)

// Put 写入一个键。
//
// 幂等：同值重复写结果一致，所以重试是安全的（见第 6 周 ADR-005）。
func (c *Client) Put(ctx context.Context, key, value string) error {
	resp, err := c.do(ctx, rpc.Request{Op: rpc.OpPut, Key: key, Value: value})
	if err != nil {
		return err
	}
	return statusErr(resp)
}

// Get 读取一个键。不存在返回 ErrNotFound。
func (c *Client) Get(ctx context.Context, key string) (string, error) {
	resp, err := c.do(ctx, rpc.Request{Op: rpc.OpGet, Key: key})
	if err != nil {
		return "", err
	}
	if err := statusErr(resp); err != nil {
		return "", err
	}
	if !resp.Found {
		return "", fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return resp.Value, nil
}

// Delete 删除一个键。不存在返回 ErrNotFound。
func (c *Client) Delete(ctx context.Context, key string) error {
	resp, err := c.do(ctx, rpc.Request{Op: rpc.OpDelete, Key: key})
	if err != nil {
		return err
	}
	return statusErr(resp)
}

// Scan 返回前缀匹配的条目，按 key 升序。
func (c *Client) Scan(ctx context.Context, prefix string, limit int) ([]model.Entry, error) {
	resp, err := c.do(ctx, rpc.Request{Op: rpc.OpScan, Prefix: prefix, Limit: limit})
	if err != nil {
		return nil, err
	}
	if err := statusErr(resp); err != nil {
		return nil, err
	}

	// 用 make 而不是 var：保证空结果是 [] 而不是 null（JSON 序列化）。
	out := make([]model.Entry, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		out = append(out, model.Entry{Key: e.Key, Value: e.Value})
	}
	return out, nil
}
