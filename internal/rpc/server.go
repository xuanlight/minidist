package rpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"

	"minidist/internal/service"
)

// Server 是 RPC 服务端：每个连接一个 goroutine，循环"读帧 → dispatch → 写回"。
//
// 层次约定：
//   - handleConn 只管连接与帧，不解析业务；
//   - dispatch 只做 JSON 与业务调用，不碰网络；
//   - service 不知道有网络存在。
type Server struct {
	ln     net.Listener
	svc    *service.Service
	log    *slog.Logger
	wg     sync.WaitGroup
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

// Listen 在 addr 上监听，返回尚未开始接受连接的服务器。
// addr 传 "127.0.0.1:0" 可让内核分配随机端口，用 Addr() 读取。
func Listen(addr string, svc *service.Service, log *slog.Logger) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("rpc: listen %s: %w", addr, err)
	}
	return &Server{
		ln:    ln,
		svc:   svc,
		log:   log,
		conns: make(map[net.Conn]struct{}),
	}, nil
}

// Addr 返回实际监听地址。
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Serve 接受连接直到 Close 被调用；正常关闭返回 nil。
func (s *Server) Serve() error {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil // 主动关闭：正常退出
			}
			// 瞬时错误（如 fd 耗尽）不应终止服务
			s.log.Warn("accept", "err", err)
			continue
		}

		if !s.track(conn) {
			_ = conn.Close()
			continue // 已在关闭中：下一轮 Accept 会返回 net.ErrClosed
		}
		go func() {
			defer s.wg.Done()
			defer s.untrack(conn)
			s.handleConn(conn)
		}()
	}
}

// Close 关闭监听器与所有连接，并等待处理中的连接退出。
//
// 顺序不可反：先关监听器（让 Accept 返回），再关连接（让 ReadFrame 返回），最后等 goroutine。
// closed 标志在同一把锁内封住 track，保证 wg.Wait 之后不会再有 wg.Add。
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	err := s.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	s.wg.Wait()
	return err
}

// handleConn 处理单条连接：顺序读请求帧，逐条回响应。
func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()

	for {
		f, err := ReadFrame(conn)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return // 对端在帧边界上关闭：正常结束
			}
			// 坏帧 / 半截帧：对端不可信，直接断开，不回错误帧
			s.log.Warn("read frame", "peer", conn.RemoteAddr(), "err", err)
			return
		}

		resp := s.dispatch(f)
		if err := s.writeResponse(conn, f.RequestID, resp); err != nil {
			s.log.Warn("write response", "peer", conn.RemoteAddr(), "err", err)
			return
		}
	}
}

// dispatch 把一帧请求转成响应。纯逻辑，不碰网络。
func (s *Server) dispatch(f Frame) Response {
	var req Request
	if err := json.Unmarshal(f.Payload, &req); err != nil {
		return Response{Status: 400, Error: "bad request payload"}
	}

	switch req.Op {
	case OpPut:
		if err := s.svc.Put(req.Key, req.Value); err != nil {
			s.log.Warn("put", "key", req.Key, "err", err)
			return statusFromError(err)
		}
		return Response{Status: 200}

	case OpGet:
		v, err := s.svc.Get(req.Key)
		if err != nil {
			return statusFromError(err)
		}
		return Response{Status: 200, Value: v, Found: true}

	case OpDelete:
		if err := s.svc.Delete(req.Key); err != nil {
			return statusFromError(err)
		}
		return Response{Status: 200}

	case OpScan:
		entries, err := s.svc.Scan(req.Prefix, req.Limit)
		if err != nil {
			return statusFromError(err)
		}
		// 业务类型 → wire 类型：协议包不引用 model，转换只在这一个地方发生。
		out := make([]Entry, 0, len(entries))
		for _, e := range entries {
			out = append(out, Entry{Key: e.Key, Value: e.Value})
		}
		return Response{Status: 200, Entries: out}

	default:
		return Response{Status: 400, Error: "unknown op"}
	}
}

func (s *Server) writeResponse(conn net.Conn, id uint64, resp Response) error {
	payload, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("rpc: marshal response: %w", err)
	}
	return WriteFrame(conn, Frame{Kind: KindResponse, RequestID: id, Payload: payload})
}

// track 登记一个连接并计入 WaitGroup；进入关闭流程后返回 false。
func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c] = struct{}{}
	s.wg.Add(1)
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

// statusFromError 把业务错误翻译成状态码。
//
// 400/404 = 客户端问题，不可重试；500 = 服务端问题，可重试。
// 具体错误只写日志，不回给客户端（可能含路径等内部信息）。
func statusFromError(err error) Response {
	switch {
	case errors.Is(err, service.ErrNotFound):
		return Response{Status: 404, Error: "not found"}
	case errors.Is(err, service.ErrInvalidKey):
		return Response{Status: 400, Error: "invalid key"}
	case errors.Is(err, service.ErrTooLarge):
		return Response{Status: 400, Error: "value too large"}
	case errors.Is(err, service.ErrStorage):
		return Response{Status: 500, Error: "storage failure"}
	default:
		return Response{Status: 500, Error: "internal error"}
	}
}
