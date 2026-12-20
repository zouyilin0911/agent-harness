#!/usr/bin/env bash
# harnessd M2 冒烟：WS 握手 + 会话闭环 + 空闲退出 + 单实例锁。
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN=/tmp/harnessd-smoke
DATA=/tmp/harnessd-smoke-data
PORT=19391
LOG=/tmp/harnessd-smoke.log

cd "$ROOT"
go build -o "$BIN" ./cmd/harnessd || exit 1
rm -rf "$DATA" && mkdir -p "$DATA"

"$BIN" -fake -data-dir "$DATA" -addr "127.0.0.1:$PORT" -idle-timeout 30s >"$LOG" 2>&1 &
PID=$!
trap 'kill "$PID" 2>/dev/null; rm -rf "$DATA"' EXIT

for i in $(seq 1 40); do
  if python3 - "$PORT" <<'PY' 2>/dev/null
import socket, sys
s = socket.socket()
try:
    s.settimeout(0.2); s.connect(("127.0.0.1", int(sys.argv[1]))); print("ready")
finally:
    s.close()
PY
  then break; fi
  sleep 0.1
done

echo "=== WS 会话闭环冒烟 ==="
python3 - "$PORT" <<'PY'
import socket, os, base64, json, struct, sys, time

port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), timeout=5)
key = base64.b64encode(os.urandom(16)).decode()
req = (
    f"GET /ws HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\n"
    "Upgrade: websocket\r\nConnection: Upgrade\r\n"
    f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
)
s.sendall(req.encode())
resp = s.recv(4096)
assert b"101 Switching Protocols" in resp, resp
print("upgrade: OK")

def send_text(obj):
    payload = (json.dumps(obj) + "\n").encode()
    mask = os.urandom(4)
    n = len(payload)
    header = bytearray([0x81])
    if n < 126:
        header.append(0x80 | n)
    elif n < 65536:
        header.append(0x80 | 126); header += struct.pack(">H", n)
    else:
        header.append(0x80 | 127); header += struct.pack(">Q", n)
    header += mask
    masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
    s.sendall(bytes(header) + masked)

def recv_exact(n):
    buf = b""
    while len(buf) < n:
        chunk = s.recv(n - len(buf))
        if not chunk: raise EOFError
        buf += chunk
    return buf

def recv_text():
    s.settimeout(8)
    b1, b2 = recv_exact(2)
    n = b2 & 0x7f
    if n == 126: n = struct.unpack(">H", recv_exact(2))[0]
    elif n == 127: n = struct.unpack(">Q", recv_exact(8))[0]
    if b2 & 0x80:
        mask = recv_exact(4)
        data = bytes(b ^ mask[i % 4] for i, b in enumerate(recv_exact(n)))
    else:
        data = recv_exact(n)
    return data.decode()

def recv_frame():
    while True:
        text = recv_text()
        for line in text.split("\n"):
            if line.strip():
                return json.loads(line)

send_text({"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_version":1}})
r = recv_frame()
assert r.get("result", {}).get("protocol_version") == 1, r
print("initialize server:", r["result"]["server_info"])
caps = {k:v for k,v in r["result"]["capabilities"].items() if v}
print("enabled caps:", caps)
assert caps.get("threads") and caps.get("turns"), caps

send_text({"jsonrpc":"2.0","id":2,"method":"thread.create","params":{"workspace_id":"ws_main"}})
r = recv_frame()
tid = r["result"]["id"]
print("thread.create:", tid)

send_text({"jsonrpc":"2.0","id":3,"method":"event.subscribe","params":{"thread_id":tid,"after_cursor":0}})
r = recv_frame()
assert "result" in r, r
print("event.subscribe:", r["result"])

send_text({"jsonrpc":"2.0","id":4,"method":"turn.start","params":{"thread_id":tid,"input":"hello","client_message_id":"cm_smoke_1"}})
r = recv_frame()
assert "result" in r and r["result"].get("accepted"), r
print("turn.start:", r["result"])

methods = []
deadline = time.time() + 10
while time.time() < deadline:
    f = recv_frame()
    if "method" in f:
        methods.append(f["method"])
        if f["method"] == "turn.completed":
            print("turn.completed:", f.get("params", {}).get("finish_reason"))
            break
print("notifications:", methods)
assert "item/started" in methods and "item/completed" in methods, methods
assert "turn.completed" in methods, methods
# 真实内核 + 默认 fake 脚本是 list→write→finish 工具链，无 assistant 文本，
# 因此 item/delta 可选；有文本时才应出现（见 extractAssistantDelta 单测）。
if "item/delta" in methods:
    print("item/delta: present (model emitted text)")

s.close()
print("M2 SMOKE OK")
PY
SMOKE=$?

kill "$PID" 2>/dev/null
wait "$PID" 2>/dev/null

# ---- H3: 远程审批往返（独立 daemon + -fake-approve）----
echo "=== H3 远程审批冒烟 ==="
WORK=/tmp/harnessd-smoke-work
rm -rf "$DATA" "$WORK" && mkdir -p "$DATA" "$WORK"
APORT=19393
"$BIN" -fake-approve -data-dir "$DATA" -dir "$WORK" -addr "127.0.0.1:$APORT" -idle-timeout 30s >/tmp/harnessd-approve.log 2>&1 &
APID=$!
for i in $(seq 1 40); do
  python3 - "$APORT" <<'PY' 2>/dev/null && break
import socket, sys
s=socket.socket()
try:
    s.settimeout(0.2); s.connect(("127.0.0.1", int(sys.argv[1])))
finally: s.close()
PY
  sleep 0.1
done

python3 - "$APORT" <<'PY'
import socket, os, base64, json, struct, sys, time
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), timeout=5)
key = base64.b64encode(os.urandom(16)).decode()
s.sendall((f"GET /ws HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
assert b"101 Switching Protocols" in s.recv(4096)

def send(obj):
    p=(json.dumps(obj)+"\n").encode(); m=os.urandom(4); n=len(p)
    h=bytearray([0x81])
    if n<126: h.append(0x80|n)
    elif n<65536: h.append(0x80|126); h+=struct.pack(">H",n)
    else: h.append(0x80|127); h+=struct.pack(">Q",n)
    h+=m; s.sendall(bytes(h)+bytes(b^m[i%4] for i,b in enumerate(p)))

def exact(n):
    b=b""
    while len(b)<n:
        c=s.recv(n-len(b))
        if not c: raise EOFError
        b+=c
    return b

def frame():
    s.settimeout(10)
    while True:
        b1,b2=exact(2); n=b2&0x7f
        if n==126: n=struct.unpack(">H",exact(2))[0]
        elif n==127: n=struct.unpack(">Q",exact(8))[0]
        if b2&0x80:
            m=exact(4); data=bytes(b^m[i%4] for i,b in enumerate(exact(n)))
        else: data=exact(n)
        for line in data.decode().split("\n"):
            if line.strip(): return json.loads(line)

send({"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_version":1}})
frame()
send({"jsonrpc":"2.0","id":2,"method":"thread.create","params":{}})
tid=frame()["result"]["id"]
send({"jsonrpc":"2.0","id":3,"method":"event.subscribe","params":{"thread_id":tid,"after_cursor":0}})
frame()
send({"jsonrpc":"2.0","id":4,"method":"turn.start","params":{"thread_id":tid,"input":"delete it","client_message_id":"cm_h3"}})
frame()  # turn.start accepted

# 等 server.request/approval
ticket=None
deadline=time.time()+10
while time.time()<deadline:
    f=frame()
    if f.get("method")=="server.request/approval":
        ticket=f["params"]["ticket"]
        print("approval request:", f["params"]["request"]["summary"])
        break
assert ticket, "no server.request/approval received"

# 回 approval.resolve（allow）
send({"jsonrpc":"2.0","id":ticket,"method":"approval.resolve","params":{"ticket":ticket,"decision":"allow","grant":"once"}})

# 等 approval.decision + turn.completed
methods=[]
deadline=time.time()+10
while time.time()<deadline:
    f=frame()
    m=f.get("method")
    if m: methods.append(m)
    if m=="turn.completed": break
print("notifications:", methods)
assert "approval.decision" in methods, methods
assert "turn.completed" in methods, methods
s.close()
print("H3 APPROVAL OK")
PY
H3=$?
kill "$APID" 2>/dev/null
wait "$APID" 2>/dev/null

# ---- M4: 数据页 usage.summary / monitor.snapshot 接真实 calls.jsonl ----
echo "=== M4 数据页冒烟 ==="
rm -rf "$DATA" && mkdir -p "$DATA/logs"
cat >"$DATA/logs/calls.jsonl" <<'JSONL'
{"time":"2026-12-19T10:00:00Z","run_id":"r1","kind":"llm.request","model":"deepseek-v4.1-pro"}
{"time":"2026-12-19T10:00:01Z","run_id":"r1","kind":"llm.response","usage":{"prompt_tokens":1000,"completion_tokens":200,"total_tokens":1200,"cached_tokens":400}}
{"time":"2026-12-19T10:00:02Z","run_id":"r1","kind":"tool.call","tool":"list_dir","step":1}
{"time":"2026-12-19T10:00:03Z","run_id":"r1","kind":"tool.result","tool":"list_dir","step":1}
{"time":"2026-12-19T10:00:04Z","run_id":"r1","kind":"approval.decision","tool":"delete","category":"file","allow":true,"decided_by":"user","grant":"once"}
{"time":"2026-12-19T10:00:05Z","run_id":"r1","kind":"run.error","reason":"boom"}
JSONL
DPORT=19394
"$BIN" -fake -data-dir "$DATA" -addr "127.0.0.1:$DPORT" -idle-timeout 30s >/tmp/harnessd-m4.log 2>&1 &
DPID=$!
for i in $(seq 1 40); do
  python3 - "$DPORT" <<'PY' 2>/dev/null && break
import socket, sys
s=socket.socket()
try:
    s.settimeout(0.2); s.connect(("127.0.0.1", int(sys.argv[1])))
finally: s.close()
PY
  sleep 0.1
done

python3 - "$DPORT" <<'PY'
import socket, os, base64, json, struct, sys
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), timeout=5)
key = base64.b64encode(os.urandom(16)).decode()
s.sendall((f"GET /ws HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
assert b"101 Switching Protocols" in s.recv(4096)

def send(obj):
    p=(json.dumps(obj)+"\n").encode(); m=os.urandom(4); n=len(p)
    h=bytearray([0x81])
    if n<126: h.append(0x80|n)
    elif n<65536: h.append(0x80|126); h+=struct.pack(">H",n)
    else: h.append(0x80|127); h+=struct.pack(">Q",n)
    h+=m; s.sendall(bytes(h)+bytes(b^m[i%4] for i,b in enumerate(p)))

def exact(n):
    b=b""
    while len(b)<n:
        c=s.recv(n-len(b))
        if not c: raise EOFError
        b+=c
    return b

def frame():
    s.settimeout(10)
    while True:
        b1,b2=exact(2); n=b2&0x7f
        if n==126: n=struct.unpack(">H",exact(2))[0]
        elif n==127: n=struct.unpack(">Q",exact(8))[0]
        if b2&0x80:
            m=exact(4); data=bytes(b^m[i%4] for i,b in enumerate(exact(n)))
        else: data=exact(n)
        for line in data.decode().split("\n"):
            if line.strip(): return json.loads(line)

send({"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_version":1}})
r=frame()
caps={k:v for k,v in r["result"]["capabilities"].items() if v}
assert caps.get("usage") and caps.get("monitor"), caps
print("enabled caps:", caps)

send({"jsonrpc":"2.0","id":2,"method":"usage.summary","params":{"range":"all"}})
u=frame()["result"]
assert u["total"]["total_tokens"]==1200, u
assert u["total"]["cached_tokens"]==400, u
assert u["calls"]==1, u
assert len(u["by_model"])==1 and u["by_model"][0]["model"]=="deepseek-v4.1-pro", u
print("usage.summary:", u["total"], "by_model:", u["by_model"])

send({"jsonrpc":"2.0","id":3,"method":"monitor.snapshot"})
m=frame()["result"]
assert isinstance(m["system"], dict), m
assert m["system"]["backend"], m
assert len(m["tools"])==1 and m["tools"][0]["name"]=="list_dir", m
assert m["background_running"]==0, m
print("monitor.snapshot: system=", m["system"], "tools=", m["tools"])

send({"jsonrpc":"2.0","id":4,"method":"audit.list","params":{"limit":100}})
a=frame()["result"]
assert len(a)==3, a
assert a[0]["kind"]=="run.error" and a[0]["id"], a
assert all(e.get("id") for e in a), a
print("audit.list:", [(e["kind"], e["id"][:8]) for e in a])

s.close()
print("M4 DATA PAGES OK")
PY
M4=$?
kill "$DPID" 2>/dev/null
wait "$DPID" 2>/dev/null

# 空闲退出 + 单实例锁验证
rm -rf "$DATA" && mkdir -p "$DATA"
"$BIN" -data-dir "$DATA" -addr "127.0.0.1:$PORT" -idle-timeout 1s >"$LOG" 2>&1 &
PID2=$!
sleep 2
if kill -0 "$PID2" 2>/dev/null; then
  echo "IDLE EXIT FAIL: still alive"; kill "$PID2" 2>/dev/null; exit 1
else
  echo "IDLE EXIT OK"
fi

rm -rf "$DATA" && mkdir -p "$DATA"
"$BIN" -data-dir "$DATA" -addr "127.0.0.1:$PORT" -idle-timeout 0 >"$LOG" 2>&1 &
PID3=$!
sleep 0.3
"$BIN" -data-dir "$DATA" -addr "127.0.0.1:19392" -idle-timeout 0 >/tmp/harnessd-smoke2.log 2>&1
LOCK_CODE=$?
if [ "$LOCK_CODE" -ne 0 ]; then
  echo "SINGLE INSTANCE OK (exit $LOCK_CODE)"
else
  echo "SINGLE INSTANCE FAIL"
fi
kill "$PID3" 2>/dev/null
wait "$PID3" 2>/dev/null

if [ "$SMOKE" -ne 0 ] || [ "$H3" -ne 0 ] || [ "$M4" -ne 0 ]; then
  echo "SMOKE=$SMOKE H3=$H3 M4=$M4"
  exit 1
fi
echo "ALL SMOKE PASSED"
exit 0
