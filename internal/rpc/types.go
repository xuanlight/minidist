package rpc

// Op 是请求的操作码。取值一旦发布就不能改，只能新增。
type Op byte

const (
	OpPut    Op = 1
	OpGet    Op = 2
	OpDelete Op = 3
	OpScan   Op = 4
)

// Entry 是 Scan 返回的一条记录。
//
// 故意不复用 kv.Entry：协议包不该依赖存储包，
// 否则两个包的版本要一起升。转换在 server 侧做（一行循环）。
type Entry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Request 是请求载荷（JSON）。
type Request struct {
	Op     Op     `json:"op"`
	Key    string `json:"key,omitempty"`
	Value  string `json:"value,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// Response 是响应载荷（JSON）。
//
// Status 用 HTTP 风格的状态码，便于第 6 周做错误分类：
// 400/404 不可重试，500 可重试。
type Response struct {
	Status  int     `json:"status"`
	Value   string  `json:"value,omitempty"`
	Found   bool    `json:"found,omitempty"`
	Entries []Entry `json:"entries,omitempty"`
	Error   string  `json:"error,omitempty"`
}
