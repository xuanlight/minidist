package main

import (
	"context"
	"strings"
	"time"

	"minidist/internal/client"
	"minidist/internal/model"
)

// KV 是 CLI 依赖的最小能力集合（定义在使用方）。
//
// *client.Client 的方法集与它完全一致，所以不需要显式适配——
// 换成别的实现（假客户端、HTTP 封装）时 CLI 也不用改。
type KV interface {
	Put(ctx context.Context, key, value string) error
	Get(ctx context.Context, key string) (string, error)
	Delete(ctx context.Context, key string) error
	Scan(ctx context.Context, prefix string, limit int) ([]model.Entry, error)
	Close() error
}

// newKV 把 --endpoints 的逗号分隔字符串变成客户端。
func newKV(endpoints string, timeout time.Duration) (KV, error) {
	c, err := client.New(client.Options{
		Endpoints:   strings.Split(endpoints, ","),
		DialTimeout: timeout,
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}
