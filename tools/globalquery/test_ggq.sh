#!/usr/bin/env bash
# Tests for ggq's 503 wait against a stub server: run as
#   tools/globalquery/test_ggq.sh
# Exit status is the number of failed cases.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
ggq="$here/ggq"
tmp="$(mktemp -d)"
pids=()
trap 'kill "${pids[@]}" 2>/dev/null; rm -rf "$tmp"' EXIT
fails=0

# stub <n503>: serve 503 for the first n503 requests (-1: always), then 200
# '{"ok":true}', and set $port once it is listening. Not called in a $(...):
# the server's pid has to reach this shell's EXIT trap.
stub() {
  python3 -I - "$1" "$tmp/port.$1" >/dev/null 2>&1 <<'PY' &
import http.server, os, sys
left = int(sys.argv[1])
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        global left
        if left != 0:
            left -= 1
            code, body = 503, b'{"error":"loading"}'
        else:
            code, body = 200, b'{"ok":true}'
        self.send_response(code)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a):
        pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[2] + ".tmp", "w").write(str(s.server_address[1]))
os.rename(sys.argv[2] + ".tmp", sys.argv[2])
s.serve_forever()
PY
  pids+=($!)
  for _ in $(seq 50); do
    [ -s "$tmp/port.$1" ] && { port=$(cat "$tmp/port.$1"); return; }
    sleep 0.1
  done
  echo "stub did not start" >&2
  exit 99
}

check() { # check <name> <want-exit> <got-exit> [<want-stdout> <got-stdout>]
  if [ "$2" != "$3" ] || [ "${4:-}" != "${5:-}" ]; then
    echo "FAIL $1: exit $3 (want $2), stdout '${5:-}' (want '${4:-}')"
    fails=$((fails + 1))
  else
    echo "ok   $1"
  fi
}

# 503 twice, then 200: ggq waits it out and prints the body.
stub 2
out=$(GGQ_PORT=$port GGQ_WAIT=30 GGQ_WAIT_STEP=0.1 "$ggq" health 2>/dev/null); rc=$?
check "503 twice then 200" 0 "$rc" '{"ok":true}' "$out"

# 503 for longer than GGQ_WAIT: ggq gives up with exit 1.
stub -1
out=$(GGQ_PORT=$port GGQ_WAIT=1 GGQ_WAIT_STEP=0.1 "$ggq" health 2>/dev/null); rc=$?
check "503 past GGQ_WAIT" 1 "$rc" "" "$out"

# Nothing listening: exit 2 at once, not a wait.
port=$(python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
out=$(GGQ_PORT=$port GGQ_WAIT=30 GGQ_WAIT_STEP=0.1 "$ggq" health 2>/dev/null); rc=$?
check "connection refused" 2 "$rc" "" "$out"

exit "$fails"
