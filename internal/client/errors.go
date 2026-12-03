package client

import (
	"errors"
	"fmt"

	"minidist/internal/rpc"
)

// 业务错误哨兵：4xx 不重试，但要能被调用方识别。
//
// 与 service 层的哨兵同义，但这里是"客户端看到的语义"，
// 不依赖 service 包（CLI 不该 import service）。
var (
	ErrNotFound = errors.New("not found")
	ErrRejected = errors.New("request rejected")
)

// statusErr 把响应状态翻译成业务错误。
//
// 200 之外的状态都是"服务端明确答复"，属于不可重试的成功返回路径，
// 所以它只在 do() 返回之后再调用。
func statusErr(resp rpc.Response) error {
	switch {
	case resp.Status == 200:
		return nil
	case resp.Status == 404:
		return fmt.Errorf("%w: %s", ErrNotFound, resp.Error)
	case resp.Status == 400:
		return fmt.Errorf("%w: %s", ErrRejected, resp.Error)
	default:
		return fmt.Errorf("server status %d: %s", resp.Status, resp.Error)
	}
}
