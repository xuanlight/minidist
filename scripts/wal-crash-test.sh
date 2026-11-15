#!/usr/bin/env bash
# 崩溃一致性测试：确认"已经返回 204 的写"在 kill -9 之后仍然存在。
#
# 与上一版的关键区别：**按事件触发 kill，而不是按时间**。
# 写满 KILL_AFTER 条确认后立刻 kill -9，与机器快慢无关，结果可复现。
#
# 注意：kill -9 只杀进程，内核 page cache 还在，所以它验证的是
#       日志格式 / 恢复逻辑 / 内存与日志一致性，**验证不了 fsync 是否调用**。
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

PORT=${PORT:-18080}
ROUNDS=${ROUNDS:-10}
KEYS=${KEYS:-300}
KILL_AFTER=${KILL_AFTER:-100}

WORK=$(mktemp -d)
BIN="$WORK/httphello"
DATA="$WORK/data"
mkdir -p "$DATA"

PID=""
cleanup() {
	[ -n "$PID" ] && kill "$PID" 2>/dev/null
	pkill -f "$BIN" 2>/dev/null
	rm -rf "$WORK"
}
trap cleanup EXIT

echo "== 构建"
go build -o "$BIN" ./cmd/httphello || { echo "构建失败"; exit 1; }

port_free() {
	! ss -ltn 2>/dev/null | grep -q ":$PORT "
}

start_server() {
	"$BIN" -addr=":$PORT" -wal "$DATA/wal" -log-level error >/dev/null 2>&1 &
	echo $!
}

wait_ready() {
	for _ in $(seq 1 150); do
		curl -sf --max-time 1 "localhost:$PORT/healthz" >/dev/null 2>&1 && return 0
		sleep 0.02
	done
	return 1
}

fail_rounds=0
acked_total=0

for r in $(seq 1 "$ROUNDS"); do
	# 确保端口空出来，否则新进程绑不上，请求会打到旧进程
	for _ in $(seq 1 100); do port_free && break; sleep 0.05; done

	: > "$DATA/acked"

	PID=$(start_server)
	if ! wait_ready; then
		echo "  ✗ 第 $r 轮：服务未就绪（端口被占用？）"
		fail_rounds=$((fail_rounds + 1))
		PID=""
		continue
	fi

	# 写满 KILL_AFTER 条确认后，立刻 kill -9（事件触发，不看时钟）
	n=0
	for i in $(seq 1 "$KEYS"); do
		code=$(curl -s --max-time 2 -o /dev/null -w '%{http_code}' \
			-X PUT "localhost:$PORT/v1/kv/k$i" \
			-H 'Content-Type: application/json' \
			-d "{\"value\":\"v$i\"}" 2>/dev/null)
		if [ "$code" = "204" ]; then
			echo "k$i v$i" >> "$DATA/acked"
			n=$((n + 1))
		fi
		if [ "$n" -ge "$KILL_AFTER" ]; then
			kill -9 "$PID" 2>/dev/null
			break
		fi
	done
	wait "$PID" 2>/dev/null
	PID=""

	# 重启并核对
	PID=$(start_server)
	if ! wait_ready; then
		echo "  ✗ 第 $r 轮：重启失败"
		fail_rounds=$((fail_rounds + 1))
		PID=""
		continue
	fi

	missing=0
	while read -r k v; do
		got=""
		for attempt in 1 2 3; do
			got=$(curl -s --max-time 2 "localhost:$PORT/v1/kv/$k" 2>/dev/null)
			[ -n "$got" ] && break
			sleep 0.05
		done
		case "$got" in
		*"\"$v\""*) ;;
		*)
			echo "  ✗ 第 $r 轮：$k 丢失或值错（got=${got:-<空>}）"
			missing=$((missing + 1))
			;;
		esac
	done < "$DATA/acked"

	acked_total=$((acked_total + n))
	if [ "$missing" -gt 0 ]; then
		fail_rounds=$((fail_rounds + 1))
		echo "    stats: $(curl -s --max-time 2 "localhost:$PORT/stats" 2>/dev/null)"
	else
		echo "  ✓ 第 $r 轮：已确认 $n 条，全部存活"
	fi

	kill "$PID" 2>/dev/null
	wait "$PID" 2>/dev/null
	PID=""
done

echo "----------------------------------------"
echo "轮次 $ROUNDS ｜ 已确认写 $acked_total 条 ｜ 失败轮次 $fail_rounds"
if [ "$fail_rounds" -eq 0 ]; then
	echo "✅ 通过：所有已确认的写都能在 kill -9 后恢复"
else
	echo "❌ 有真实丢失，请检查日志格式或恢复逻辑"
	exit 1
fi
