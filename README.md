# minidist

用 Go 从零实现一个迷你分布式 KV 的学习项目。**当前进度：Week 5 / `v0.4-rpc`** —— 已完成 TCP echo、HTTP 服务、`handler → service → store` 分层、统一错误模型、配置化与优雅关停、WAL 持久化、快照与日志压缩，以及**自定义帧协议的 RPC 服务端与客户端**；下一步是客户端韧性（CLI、重试、多 endpoint）。

## 环境要求

| 项 | 要求 | 说明 |
|---|---|---|
| Go | **1.22+** | 用到 `net/http` 的 `"PUT /v1/kv/{key}"` 路由与 `r.PathValue` |
| 系统 | Linux / WSL2 | 需要 `nc`、`ss`、`ulimit`；macOS 可跑但调试命令不同 |
| 可选 | `hey`、`nc` | 压测、手工验证 TCP |
| 建议 | `ulimit -n 65535` | 1000 并发会打开上千个 fd |

安装依赖（Ubuntu / WSL2）：

```bash
sudo apt update && sudo apt install -y build-essential git curl jq netcat-openbsd
go install github.com/rakyll/hey@latest
```

## 目录结构

```
minidist/
├── cmd/
│   ├── hello/        # 语法热身：flag 解析、退出码、单元测试
│   ├── echo/         # TCP echo：blocking / goroutine 两种模型
│   ├── httphello/    # HTTP KV 服务（config → store → service → httpapi）
│   ├── rpcsrv/       # RPC KV 服务端（config → store → service → rpc）
│   └── walctl/       # 运维小工具：compact / info
├── internal/
│   ├── wal/          # 预写日志：记录编解码、追加、恢复、截断
│   ├── kv/           # 存储层：map + RWMutex + WAL + 快照/压缩，不知道 HTTP / JSON
│   ├── service/      # 业务层：校验、领域错误；接口定义在这里（使用方）
│   ├── httpapi/      # HTTP 传输层：路由、中间件、JSON、状态码映射
│   ├── rpc/          # RPC 传输层：帧编解码、服务端、客户端
│   └── config/       # 配置：flag + env + 校验
├── docs/
│   ├── week1.md … week5.md
│   └── adr/
│       ├── 0001-http-json-first.md
│       ├── 0002-wal-format-and-fsync.md
│       ├── 0003-storage-engine-tradeoffs.md
│       └── 0004-wire-protocol.md
├── scripts/
│   ├── pre-tag.sh        # 打 tag 前的检查
│   ├── wal-crash-test.sh # kill -9 崩溃一致性测试
│   └── diag.sh           # 启动/写入诊断
├── go.mod
└── README.md
```

依赖方向单向：

```
cmd → httpapi ┐
              ├→ service → kv → wal
cmd → rpc    ─┘
```

`kv` 不 import `service`，`service` 不 import `net/http` 或 `net`，`rpc` 不 import `kv`，`wal` 不认识谁在用它。

## 快速开始

```bash
git clone <repo> && cd minidist
go build ./...
```

### 1. hello：命令行热身

```bash
go run ./cmd/hello                 # hello, world
go run ./cmd/hello -name alice     # hello, alice
go run ./cmd/hello -name ""        # 报错，退出码 1
```

### 2. echo：TCP 回显服务

```bash
go run ./cmd/echo -mode=blocking
go run ./cmd/echo -mode=goroutine
```

验证（两个终端各跑 `nc localhost 9000`）：

- `-mode=blocking`：**第二个连接不响应**，要等第一个断开——「一次只能服务一个连接」的实证；
- `-mode=goroutine`：两个连接互不阻塞；
- 空闲超过 30 秒自动断开（读 deadline）。

### 3. httphello：HTTP KV 服务（带持久化）

```bash
go run ./cmd/httphello -addr=:8080 -wal data/wal
```

数据默认写到 `data/wal`，重启后自动恢复。

### 4. rpcsrv：RPC KV 服务

```bash
go run ./cmd/rpcsrv -addr=:9100 -wal data/wal
```

RPC 客户端目前通过 Go 代码使用（第 6 周会有 CLI）：

```go
c, err := rpc.Dial("127.0.0.1:9100", time.Second)
if err != nil {
	return err
}
defer c.Close()

ctx, cancel := context.WithTimeout(context.Background(), time.Second)
defer cancel()

if _, err := c.Call(ctx, rpc.Request{Op: rpc.OpPut, Key: "name", Value: "alice"}); err != nil {
	return err
}
resp, err := c.Call(ctx, rpc.Request{Op: rpc.OpGet, Key: "name"})
// resp.Status == 200, resp.Value == "alice"
```

### 5. walctl：运维工具

```bash
go run ./cmd/walctl info data/wal        # 看 WAL / 快照大小与全部 key
go run ./cmd/walctl compact data/wal     # 写快照并清空 WAL
```

## 配置

优先级：**flag > 环境变量 > 默认值**。

### HTTP 服务（`cmd/httphello`）

| 配置 | flag | 环境变量 | 默认 |
|---|---|---|---|
| 监听地址 | `-addr` | `MINIDIST_ADDR` | `:8080` |
| 日志级别 | `-log-level` | `MINIDIST_LOG_LEVEL` | `info` |
| 请求超时 | `-request-timeout` | — | `3s` |
| 关停上限 | `-shutdown-grace` | — | `5s` |
| WAL 文件 | `-wal` | `MINIDIST_WAL` | `data/wal` |

```bash
MINIDIST_ADDR=:9100 go run ./cmd/httphello                    # env
MINIDIST_ADDR=:9100 go run ./cmd/httphello -addr=:9200        # flag 覆盖 env
go run ./cmd/httphello -wal /tmp/kv.wal                       # 换 WAL 路径
go run ./cmd/httphello -log-level=error                       # 减少日志 I/O
```

配置非法时以退出码 `2` 结束，不会带着错误配置启动。

### RPC 服务（`cmd/rpcsrv`）

| 配置 | flag | 默认 |
|---|---|---|
| 监听地址 | `-addr` | `:9100` |
| WAL 文件 | `-wal` | `data/wal` |
| 日志级别 | `-log-level` | `info` |

## 持久性

**从 `v0.2-wal` 起，`204`（HTTP）与 `Status: 200`（RPC 写操作）的含义都是"数据已落盘"。**

| 时刻 | 数据在哪 | 进程被 `kill -9` | 机器掉电 |
|---|---|---|---|
| `Write` 返回后 | 内核页缓存 | 不丢 | **丢** |
| `fsync` 返回后 | 持久介质 | 不丢 | 不丢 |
| 返回成功 | 已经过 fsync | 不丢 | 不丢 |

- 默认 `SyncEvery=1`：每次写在返回成功**之前**调用 fsync；
- 代价是约 0.94 ms/次，单机单线程约 **1,060 写/秒**（对比：不 fsync 约 300 万次/秒）；
- WAL 是单文件追加；启动时 `Recover` 顺序重放，遇到半截记录或 CRC 失败**截断到最后一个完整记录**，不跳过坏记录。

### 快照与压缩（第 4 周）

日志不会无限增长：

```bash
go run ./cmd/walctl compact data/wal
```

顺序固定为 **写快照（tmp → fsync → rename）→ 再截断 WAL**。任何一步崩溃，重启都能从"旧快照 + 完整日志"或"新快照 + 空日志"恢复；快照里的 `walOffset` 表示"从这里开始重放"。

> **重要局限**：`kill -9` 只能验证"进程崩溃"，验证不了"掉电"——页缓存由内核管理，进程死了数据还在。
> 掉电正确性靠代码语义（`Append` 返回前必定 `Sync`）保证，详见 [ADR-0002](docs/adr/0002-wal-format-and-fsync.md)。

## HTTP 接口

所有响应都带 `X-Request-Id`（客户端传了就沿用，没传则生成）。

| 方法 | 路径 | 请求体 | 成功 | 失败 |
|---|---|---|---|---|
| `GET` | `/healthz` | — | `200` + `OK` | — |
| `GET` | `/readyz` | — | `200` + `ready` | 关停中 `503` `draining` |
| `PUT` | `/v1/kv/{key}` | `{"value":"..."}`，value ≤ 1 MB | `204` | `400` / `413` / `500` |
| `GET` | `/v1/kv/{key}` | — | `200` + `{"key","value"}` | `404` |
| `DELETE` | `/v1/kv/{key}` | — | `204` | `404` / `500` |
| `GET` | `/stats` | — | `200` + JSON | — |
| 其他 | `/v1/kv/{key}` | — | — | `405` + `Allow` 头 |

错误体统一：

```json
{"error":{"code":"not_found","message":"get \"nope\": key not found","request_id":"3f9a..."}}
```

| `code` | 状态码 | 含义 |
|---|---|---|
| `not_found` | 404 | key 不存在 |
| `invalid_key` | 400 | key 为空 / 超长 / 含非法字符 |
| `bad_json` | 400 | 请求体不是合法 JSON，或有未知字段 |
| `too_large` | 413 | body 超过读取上限，或 value 超过 1 MB |
| `draining` | 503 | 服务正在关停 |
| `storage` | 500 | WAL 写入/同步失败（可重试） |
| `internal` | 500 | panic 或未知错误（重试无用） |

示例：

```bash
curl -i -s localhost:8080/healthz
curl -i -s -X PUT localhost:8080/v1/kv/name \
     -H 'Content-Type: application/json' -d '{"value":"alice"}'     # 204
curl -i -s localhost:8080/v1/kv/name                                # 200 {"key":"name","value":"alice"}
curl -i -s -X DELETE localhost:8080/v1/kv/name                      # 204
curl -i -s localhost:8080/v1/kv/name                                # 404 not_found
curl -i -s -X PUT localhost:8080/v1/kv/name -d 'not-json'           # 400 bad_json
curl -i -s -X POST localhost:8080/v1/kv/name                        # 405
curl -i -s -H 'X-Request-ID: trace-001' localhost:8080/healthz      # 响应头透传
```

### 中间件链

```
requestID → logging → timeout → recover → mux
```

- **requestID**：读 `X-Request-ID`，没有就生成，写回响应头并放进 `context`；
- **logging**：JSON 日志，含 method / path / status / duration_ms / request_id；
- **timeout**：为每个请求派生带超时的 `context`（默认 3s）；
- **recover**：捕获 panic，记堆栈，返回 `500`。

顺序有讲究：logging 在 requestID 内层才拿得到 ID；recover 最贴 handler，panic 后 logging 仍能记到 500。

### 优雅关闭

`Ctrl-C`（`SIGINT`）或 `SIGTERM` 后：

1. `SetDraining()` —— `/readyz` 立即返回 503，让负载均衡把流量摘走；
2. 等待 2 秒（本地模拟摘流量窗口）；
3. `Shutdown(5s)` —— 停止 accept，等在途请求；
4. 超时则 `Close()` 强制断开；
5. `store.Close()` —— 最后一次 fsync 并关闭 WAL。

`/healthz` 全程返回 200：它只表示"进程活着"，不代表"可以接流量"。

## RPC 接口（第 5 周）

帧格式（18 字节头 + JSON 载荷，上限 4 MiB）：

```text
+--------+---------+------+------------+--------+
| magic  | version | kind | requestID  | length |
| "RKV1" |   1     | 1/2  |   uint64   | uint32 |
+--------+---------+------+------------+--------+
| payload（JSON）                                  |
+--------------------------------------------------+
```

| 操作 | `Op` | 字段 | 成功 Status | 失败 Status |
|---|---|---|---|---|
| Put | 1 | `key`, `value` | 200 | 400 / 500 |
| Get | 2 | `key` | 200（`found`, `value`） | 400 / 404 |
| Delete | 3 | `key` | 200 | 400 / 404 / 500 |
| Scan | 4 | `prefix`, `limit` | **501**（未实现） | — |

错误语义：**4xx/404 不是 Go `error`**，它们在 `Response.Status` 里；`error` 只表示传输/协议层失败（连不上、超时、帧损坏）。

设计细节见 [ADR-0004](docs/adr/0004-wire-protocol.md) 与 [docs/week5.md](docs/week5.md)。

## 测试

```bash
go test ./...            # 单元测试
go test -race ./...      # 数据竞争检测
go vet ./...             # 静态检查
gofmt -l .               # 应无输出
go test ./... -cover     # 覆盖率
```

| 包 | 覆盖率 |
|---|---|
| `internal/wal` | 90% |
| `internal/httpapi` | 93% |
| `internal/config` | 88% |
| `internal/service` | 88% |
| `internal/kv` | 85% |
| `internal/rpc` | 86% |
| `cmd/*` | 0%（只做装配，靠手工验收） |

RPC 包共 32 条测试：帧编解码 13、服务端 8、客户端 6、健壮性 5。

### 崩溃一致性测试

```bash
bash scripts/wal-crash-test.sh
```

每轮：起服务 → 写满 100 条并记录哪些返回了 204 → `kill -9` → 重启 → 核对**所有已确认的写**是否都还在。
默认跑 10 轮，全部通过才说明日志格式与恢复逻辑正确。

> 这个脚本验证不了掉电（见上文「重要局限」）。半截记录的处理由单元测试
> `TestRecoverTruncatedTail` 覆盖，两者互补。

## 压测

```bash
ulimit -n 65535
go build -o /tmp/hh ./cmd/httphello
/tmp/hh -addr=:8080 -wal /tmp/kv.wal 2>/tmp/server.log   # 日志重定向，否则终端 I/O 会拖垮吞吐

hey -z 10s -c 1000 http://127.0.0.1:8080/healthz
hey -z 10s -c 200 -m PUT -H 'Content-Type: application/json' \
     -d '{"value":"alice"}' http://127.0.0.1:8080/v1/kv/name
hey -z 10s -c 200 http://127.0.0.1:8080/v1/kv/name
```

HTTP 层参考结果（单机 WSL2，客户端与服务端同机，16 线程；**仅代表本机极限**）：

| 场景 | 并发 | QPS | p50 | p99 | 错误率 |
|---|---:|---:|---:|---:|---:|
| healthz | 1000 | 216,244 | 2.2 ms | 25.0 ms | 0% |
| GET /v1/kv/name | 200 | 152,414 | 0.7 ms | 6.4 ms | 0% |
| PUT /v1/kv/name | 200 | 857 | 230 ms | 283 ms | 0% |

**PUT 的吞吐由 fsync 决定**（`go test -bench=BenchmarkAppend -benchmem ./internal/wal`）：

| fsync 策略 | 每次写耗时 | 折算写/秒 | 掉电最多丢 |
|---|---:|---:|---:|
| `SyncEvery=1`（生产默认） | 940 µs | ≈ 1,060 | 0 条 |
| `SyncEvery=100` | 11.1 µs | ≈ 90,000 | 99 条 |
| 不 sync | 0.33 µs | ≈ 3,000,000 | 上次 Sync 后全部 |

存储层基准（10 万 key，`go test -bench=. ./internal/kv`）：

| 场景 | ns/op | 折算 QPS | allocs/op |
|---|---:|---:|---:|
| Put sync-1 | 1,104,276 | 906 | 0 |
| Put sync-1000 | 1,923 | 520,000 | 0 |
| GetParallel | 64 | 15,600,000 | 0 |
| Scan（10 万 key） | 20,437,868 | 49 | 4（3.2 MB/次） |

RPC 层（loopback，单连接串行）：

| 指标 | 值 |
|---|---|
| 单次调用延迟 | ~30 µs |
| 单连接吞吐上限 | ~33,000 次/秒 |
| 1 万次调用后 goroutine | 回到基线（无泄漏） |

结论摘要：

- **持久性是有价格的**：每条 fsync 把写吞吐从百万级压到千级；
- 批量策略的收益来自"摊薄 fsync 次数"（940 ÷ 100 + 0.33 ≈ 9.7 µs，实测 11.1 µs），不是"减少写入量"；
- PUT 的端到端 857 与存储层 906 只差 5%——**HTTP/JSON 不是瓶颈，fsync 才是**；
- 读的瓶颈在客户端：单连接一次只有一个请求在飞（33k/s），服务端能做的远高于此（15.6M/s）；
- 压测时务必把日志重定向，写终端会让 HTTP 吞吐掉一半（118k → 214k）。

## 已知限制

- **单机单写者**：WAL 不支持多进程并发写；没有复制、共识、故障转移；
- **快照需要手工触发**：没有后台定时压缩（`walctl compact` 或代码调用）；
- **掉电正确性未测试**：只能靠代码语义与审查保证，真正的掉电模拟在第 14 周；
- **无 group commit**：并发写吞吐受 fsync 限制，约 1k 写/秒；
- **RPC 客户端串行**：单连接一次一个请求，约 33k 次/秒上限；无重试、无多 endpoint；
- **`OpScan` 未实现**：RPC 返回 501；
- **无鉴权、无 TLS**：不要暴露到公网；
- **`/stats` 泄露内部信息**：仅限本机调试；
- **无背压**：goroutine 无上限，慢客户端或极端并发可能耗尽资源；
- **key 无 TTL / 命名空间**，value 上限 1 MB。

## 下一周（第 6 周：客户端韧性）

- CLI：`put / get / del / scan` 子命令，多 endpoint 配置；
- 重试：指数退避 + jitter，区分可重试与不可重试错误；
- 负载均衡：round-robin / random / least-outstanding，健康检查；
- 故障注入：server down、慢响应、连接 reset；
- ADR-0005：重试与幂等（至少一次 vs 至多一次）。

## 约定

- 代码必须 `gofmt` 过；提交使用 Conventional Commits（`feat:` / `fix:` / `test:` / `docs:` / `chore:`）。
- 打 tag 前跑 `bash scripts/pre-tag.sh`，全绿再 `git tag`。

## License

MIT © 2026 lejourenfeu
