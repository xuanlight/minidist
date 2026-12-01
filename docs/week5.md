# Week 5：RPC 协议与客户端（v0.4-rpc）

> 环境：WSL2 + Ubuntu，16 线程（Intel Ultra 9 285H），Go 1.22+
> 周期：5 天 / 约 15 小时
> 交付：`v0.4-rpc`
> 相关：[ADR-0004](adr/0004-wire-protocol.md) · [Week 4 文档](week4.md)

## 1. 本周的一句话

> **把"函数调用"变成"字节流上的请求-响应"，并让丢失、超时、断线都变成可处理的状态而不是意外。**

## 2. 为什么要另外造一套协议

HTTP/JSON 已经能用了（第 2 周），为什么还要 RPC：

| 原因 | 说明 |
|---|---|
| 消息类型不止一种 | 同一条连接上要收发请求、响应，将来还有 Raft 的投票与日志复制 |
| 头部开销 | HTTP/1.1 每条请求重复发送方法行与头；节点间高频心跳时不可忽略 |
| 可控的超时语义 | 自己决定 deadline 怎么映射到 socket、失败后连接怎么处置 |
| 教学价值 | `requestID`、帧边界、半包这些问题，得自己踩一遍才懂 |

## 3. 帧格式

```text
+--------+---------+------+------------+--------+
| magic  | version | kind | requestID  | length |
| 4 B    |  1 B    | 1 B  |    8 B     |  4 B   |
+--------+---------+------+------------+--------+
| payload：length 字节（JSON）                     |
+--------------------------------------------------+
帧头 18 字节
```

| 字段 | 值 / 语义 |
|---|---|
| `magic` | `0x524B5631`（`"RKV1"`） |
| `version` | `1`；**字段布局变化才递增**，新增 Op 不递增 |
| `kind` | `1`=请求，`2`=响应 |
| `requestID` | 单调递增，响应原样带回 |
| `length` | payload 字节数，上限 4 MiB（`MaxPayload`） |

设计要点：

- **长度前缀**而不是分隔符：二进制载荷可能含任意字节；
- **先校验长度再分配**：坏帧声明 4 GiB 时不能真的 `make`；
- **magic 放在最前**：误连到 HTTP 端口时立刻报"这不是我的协议"；
- **version 放帧头**：如果放在 payload 里，就必须先知道怎么解析才能读到版本号（鸡生蛋）。

## 4. 服务端

```text
Listen(addr) → Serve()
                 ├─ Accept() → 每连接一个 goroutine
                 │                ├─ ReadFrame  ── 循环
                 │                ├─ dispatch   ── service
                 │                └─ WriteFrame(响应)
                 └─ Accept 出错：net.ErrClosed → 返回 nil
                                  其他        → 记日志 continue
```

三层职责：

| 层 | 只做 | 不做 |
|---|---|---|
| `handleConn` | 读帧、写帧、连接生命周期 | 不解析业务 |
| `dispatch` | JSON 解码、调 service、错误翻译成 Status | 不碰网络 |
| `service` | 校验、业务规则 | 不知道有网络 |

关闭顺序（`Close`）：关监听器 → 关所有连接 → `Wait`。
`closed` 标志与 `wg.Add` 在同一把锁内，保证 `Wait` 之后不会再出现新的 `Add`。

## 5. 客户端

当前形态：**单连接 + 互斥（串行调用）**。

```text
Call(ctx, req)
  ├─ conn == nil ? → net.DialTimeout（首次由 Dial 建好，丢弃后重建）
  ├─ ctx.Deadline() → conn.SetDeadline
  ├─ goroutine：ctx.Done() → SetDeadline(now)   ← 打断阻塞的 Read
  ├─ nextID++；WriteFrame
  ├─ ReadFrame → 校验 requestID → JSON 解码
  └─ 任何传输层错误 → dropConn（连接状态未知，下次重建）
```

三个关键设计：

1. **ctx 没有强制力**：要打断阻塞的 `Read` 只能用 `SetDeadline` 或 `Close`；
2. **监视 goroutine 必须在返回前退出**（`close(done); <-watchDone`），否则它会在清理 deadline 之后再改一次，导致下次调用立刻超时；
3. **业务失败不是 error**：404/400 在 `Response.Status` 里，`error` 只表示"没拿到响应"。

## 6. 错误语义

| 服务层哨兵 | Status | 客户端该重试吗 |
|---|---|---|
| `ErrInvalidKey` | 400 | 否 |
| `ErrTooLarge` | 400 | 否 |
| `ErrNotFound` | 404 | 否 |
| `ErrStorage` | 500 | 是（第 6 周做） |
| 未知错误 | 500 | 是 |
| JSON 解析失败 / 未知 Op | 400 | 否 |
| `OpScan`（暂未实现） | 501 | — |

两个上限要分清：

| 上限 | 值 | 属于谁 | 超限表现 |
|---|---|---|---|
| `MaxPayload` | 4 MiB | 协议层（防内存滥用） | 服务端断开连接 |
| `service.MaxValueLen` | 1 MiB | 业务层（产品约束） | Status 400，连接正常 |

## 7. 数据

### 测试

| 项 | 结果 |
|---|---|
| `internal/rpc` 覆盖率 | **85.9%** |
| 帧编解码测试 | 13 条（往返、四类坏帧、两类截断） |
| 服务端测试 | 8 条（dispatch、错误码、坏帧断开、优雅关闭、并发） |
| 客户端测试 | 6 条（复用、超时、Close、并发） |
| 健壮性测试 | 5 条（泄漏、大载荷、超限、重连） |

### 性能（loopback，单机）

| 指标 | 值 | 来源 |
|---|---|---|
| 单次调用延迟 | **~30 µs** | `TestNoGoroutineLeak`：1 万次 / 0.30 s |
| 单连接吞吐上限 | ~33,000 次/秒 | 1 / 30 µs |
| 900 KiB 值往返 | ~10 ms | `TestLargeValue` |
| 1 万次调用后 goroutine 数 | 回到基线 | `TestNoGoroutineLeak` |

### 与第 4 周的关系

RPC 层没有改变存储层的瓶颈：

```
读：客户端串行 33k/s  ≪ 服务端 17M/s   → 瓶颈在"一条连接上一次只有一个请求"
写：服务端 fsync 900/s ≪ 客户端 33k/s   → 瓶颈在磁盘
```

**写吞吐仍然是 ~900/s**，因为 RPC 只是换了传输方式，`kv.Put` 里的 fsync 一分都没少。

## 8. 踩坑记录

| 现象 | 原因 | 修法 |
|---|---|---|
| `-race`：`TestServerClose` 报竞争 | `wg.Add` 与 `wg.Wait` 并发 | 用 `closed` 标志在同一把锁内封住 `Add` |
| 超时后 `errors.Is(err, context.DeadlineExceeded)` 为 false | socket 定时器与 ctx 定时器是两条独立路径 | `errors.As(&net.Error)+Timeout()` + `ctx.Deadline()` 两个证据一起判断 |
| `panic` 栈在监视 goroutine | `dropConn` 置 `c.conn = nil`，goroutine 仍读该字段 | goroutine 只用局部捕获的 `conn` |
| 下一次调用立刻超时 | 监视 goroutine 在清理 deadline 之后才执行 | 返回前 `close(done); <-watchDone` |
| 帧头读出来全 0 | `var head [18]byte` 声明后忘了 `io.ReadFull` | 固定长度头必须读满 |

这三条并发相关的坑，**普通测试全绿，只有 `-race` 才暴露**——这是本周最值得记住的教训。

## 9. 遗留问题

- `OpScan` 返回 501：`service` 还没有 `Scan`，需要先把 `Entry` 抽到共享类型（第 6 周）；
- 客户端没有重试与多 endpoint：第 6 周；
- 没有请求级超时（服务端执行时间）：`context` 只覆盖客户端等待；
- 没有鉴权 / TLS：与 HTTP 侧一致，暂不做。

## 10. 下周（第 6 周：客户端韧性）

- CLI：`put / get / del / scan` 子命令；
- 重试：指数退避 + jitter，区分可重试与不可重试；
- 多 endpoint + 健康检查 + 简单负载均衡；
- 故障注入：server down、慢响应、连接 reset；
- ADR-0005：重试与幂等（至少一次 vs 至多一次）。
