package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"minidist/internal/model"
	"minidist/internal/rpc"
)

// KV 是 CLI 依赖的最小能力集合。
//
// 接口定义在使用方（和 service.Store 同一条原则）：
// Day 2 换成"多 endpoint + 重试"的实现时，CLI 代码不需要改动。
type KV interface {
	Put(ctx context.Context, key, value string) error
	Get(ctx context.Context, key string) (string, error)
	Delete(ctx context.Context, key string) error
	Scan(ctx context.Context, prefix string, limit int) ([]model.Entry, error)
	Close() error
}

// 哨兵错误：让 main 的 exitCode 能区分"业务上的不存在"和"连不上"。
// Day 2 之后它们会参与重试分类（404 不重试）。
var (
	errNotFound = errors.New("not found")
	errRejected = errors.New("request rejected")
)

// rpcKV 是 KV 的 Day 1 实现：单 endpoint，直接调 rpc.Client。
type rpcKV struct {
	addr    string
	timeout time.Duration

	mu sync.Mutex
	c  *rpc.Client
}

func newRPCKV(endpoints string, timeout time.Duration) *rpcKV {
	addr := strings.Split(endpoints, ",")[0] // Day 1 只用第一个
	return &rpcKV{addr: addr, timeout: timeout}
}

// client 懒连接：Dial 失败不阻塞启动，第一次调用时才真正连。
// 这样 newRPCKV 不需要返回 error，调用方也不用在 run 里写一堆错误处理。
func (k *rpcKV) client() (*rpc.Client, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.c != nil {
		return k.c, nil
	}
	c, err := rpc.Dial(k.addr, k.timeout)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", k.addr, err)
	}
	k.c = c
	return c, nil
}

func (k *rpcKV) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.c == nil {
		return nil
	}
	err := k.c.Close()
	k.c = nil
	return err
}

// call 把"一次 RPC"收敛成"一次可能失败的业务操作"。
// 传输失败返回 error；业务失败按 Status 翻成哨兵错误。
func (k *rpcKV) call(ctx context.Context, req rpc.Request) (rpc.Response, error) {
	c, err := k.client()
	if err != nil {
		return rpc.Response{}, err
	}
	resp, err := c.Call(ctx, req)
	if err != nil {
		return rpc.Response{}, err
	}

	switch resp.Status {
	case 200:
		return resp, nil
	case 404:
		return resp, fmt.Errorf("%w: %s", errNotFound, resp.Error)
	case 400:
		return resp, fmt.Errorf("%w: %s", errRejected, resp.Error)
	default:
		return resp, fmt.Errorf("server status %d: %s", resp.Status, resp.Error)
	}
}

func (k *rpcKV) Put(ctx context.Context, key, value string) error {
	_, err := k.call(ctx, rpc.Request{Op: rpc.OpPut, Key: key, Value: value})
	return err
}

func (k *rpcKV) Get(ctx context.Context, key string) (string, error) {
	resp, err := k.call(ctx, rpc.Request{Op: rpc.OpGet, Key: key})
	if err != nil {
		return "", err
	}
	if !resp.Found {
		return "", fmt.Errorf("%w: %s", errNotFound, key)
	}
	return resp.Value, nil
}

func (k *rpcKV) Delete(ctx context.Context, key string) error {
	_, err := k.call(ctx, rpc.Request{Op: rpc.OpDelete, Key: key})
	return err
}

func (k *rpcKV) Scan(ctx context.Context, prefix string, limit int) ([]model.Entry, error) {
	resp, err := k.call(ctx, rpc.Request{Op: rpc.OpScan, Prefix: prefix, Limit: limit})
	if err != nil {
		return nil, err
	}
	// 用 make 而不是 var out []：保证空结果序列化成 [] 而不是 null。
	out := make([]model.Entry, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		out = append(out, model.Entry{Key: e.Key, Value: e.Value})
	}
	return out, nil
}
