package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "minidist-cli:", err)
		os.Exit(exitCode(err))
	}
}

// errUsage 用来区分"用法错误"（退出码 2）和"运行期失败"（退出码 1）。
var errUsage = errors.New("usage")

func usagef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errUsage, fmt.Sprintf(format, args...))
}

func exitCode(err error) int {
	if errors.Is(err, errUsage) {
		return 2
	}
	return 1
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("minidist-cli", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // 错误由我们统一格式化

	endpoints := fs.String("endpoints", envOr("MINIDIST_ENDPOINTS", "127.0.0.1:9000"), "comma separated endpoints")
	timeout := fs.Duration("timeout", 2*time.Second, "per command timeout")
	asJSON := fs.Bool("json", false, "machine readable output")

	// 注意：flag 在第一个非 flag 参数处停止解析。
	// 所以全局参数必须写在子命令前面：cli -json get name
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}

	rest := fs.Args()
	if len(rest) == 0 {
		return usagef("missing subcommand: put|get|del|scan")
	}
	cmd, cmdArgs := rest[0], rest[1:]

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	kv, err := newKV(*endpoints, *timeout)
	if err != nil {
		return err
	}
	defer kv.Close()

	switch cmd {
	case "put":
		return runPut(ctx, cmdArgs, kv)
	case "get":
		return runGet(ctx, cmdArgs, kv, out, *asJSON)
	case "del":
		return runDel(ctx, cmdArgs, kv)
	case "scan":
		return runScan(ctx, cmdArgs, kv, out, *asJSON)
	default:
		return usagef("unknown subcommand %q", cmd)
	}
}

func runPut(ctx context.Context, args []string, kv KV) error {
	if len(args) != 2 {
		return usagef("put requires 2 args: key value")
	}
	return kv.Put(ctx, args[0], args[1])
}

func runGet(ctx context.Context, args []string, kv KV, out io.Writer, asJSON bool) error {
	if len(args) != 1 {
		return usagef("get requires 1 arg: key")
	}

	v, err := kv.Get(ctx, args[0])
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(out, jsonKV{Key: args[0], Value: v})
	}
	fmt.Fprintln(out, v)
	return nil
}

func runDel(ctx context.Context, args []string, kv KV) error {
	if len(args) != 1 {
		return usagef("del requires 1 arg: key")
	}
	return kv.Delete(ctx, args[0])
}

func runScan(ctx context.Context, args []string, kv KV, out io.Writer, asJSON bool) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	prefix := fs.String("prefix", "", "scan prefix")
	limit := fs.Int("limit", 100, "max entries")

	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}

	entries, err := kv.Scan(ctx, *prefix, *limit)
	if err != nil {
		return err
	}

	if asJSON {
		// 转成带小写 json tag 的类型；model.Entry 没有 tag。
		view := make([]jsonKV, 0, len(entries))
		for _, e := range entries {
			view = append(view, jsonKV{Key: e.Key, Value: e.Value})
		}
		return writeJSON(out, view) // 空结果也是 []，不是 null
	}

	for _, e := range entries {
		fmt.Fprintf(out, "%s\t%s\n", e.Key, e.Value)
	}
	return nil
}

type jsonKV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
