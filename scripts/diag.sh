#!/usr/bin/env bash
# 诊断：服务能否稳定处理连续写入。用法：bash scripts/diag.sh
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

PORT=${PORT:-18081}
N=${N:-40}

WORK=$(mktemp -d)
BIN="$WORK/httphello"
DATA="$WORK/data"
mkdir -p "$DATA"

cleanup() {
	[ -n "${PID:-}" ] && kill "$PID" 2>/dev/null
	rm -rf "$WORK"
}
trap cleanup EXIT

echo "== 清理旧进程"
pkill -f 'httphello -wal /tmp/e2e' 2>/dev/null && echo "  已杀掉 e2e 残留进程"
if ss -ltn 2>/dev/null | grep -q ":$PORT "; then
	echo "  端口 $PORT 仍被占用："
	ss -ltnp 2>/dev/null | grep ":$PORT "
	exit 1
fi

echo "== 构建"
go build -o "$BIN" ./cmd/httphello || exit 1

echo "== 启动（日志写入 $WORK/err.log）"
"$BIN" -addr=":$PORT" -wal "$DATA/wal" 2>"$WORK/err.log" &
PID=$!

for _ in $(seq 1 100); do
	curl -sf --max-time 1 "localhost:$PORT/healthz" >/dev/null 2>&1 && break
	sleep 0.02
done

echo "== 连续 PUT $N 次，输出状态码"
ok=0
for i in $(seq 1 "$N"); do
	code=$(curl -s --max-time 2 -o /dev/null -w '%{http_code}' \
		-X PUT "localhost:$PORT/v1/kv/k$i" -d "{\"value\":\"v$i\"}" 2>/dev/null)
	printf '%s:%s ' "$i" "$code"
	[ "$code" = "204" ] && ok=$((ok + 1))
done
echo
echo "  成功 $ok / $N"

echo "== 进程状态"
if kill -0 "$PID" 2>/dev/null; then
	echo "  仍在运行 (pid $PID)"
else
	echo "  ✗ 进程已退出"
fi

echo "== 服务端日志（最后 20 行）"
tail -20 "$WORK/err.log" 2>/dev/null || echo "  （空）"

echo "== /stats"
curl -s --max-time 2 "localhost:$PORT/stats" && echo
