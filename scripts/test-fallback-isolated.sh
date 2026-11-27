#!/usr/bin/env bash
set -euo pipefail

# Disposable, completely isolated manual test harness for LazyTeams v0.2.0-dev
# controlled fallback (interaction_required -> Ctrl+L recovery).
#
# - Uses a brand-new mktemp sandbox under /tmp (never touches ~/.config/lazyteams
#   or ~/.config/lazyteams-dev).
# - Runs a local loopback mock API server (127.0.0.1:0) via LAZYTEAMS_FIXTURE_API_URL
#   so the real TUI binary never contacts Microsoft while still executing full
#   HTTP 401 triggers and real post-renewal EDU HTTP 200 validation.
# - Uses synthetic fixture tokens only (never copies real tokens or cookies).
#
# Usage:
#   ./.dev-bin/test-fallback-isolated.sh             # launch interactive TUI sandbox (clean recovery)
#   ./.dev-bin/test-fallback-isolated.sh --fail-edu  # simulate invalid EDU token after Ctrl+L (keeps EDU error)
#   ./.dev-bin/test-fallback-isolated.sh --keep      # keep /tmp sandbox after exit
#   ./.dev-bin/test-fallback-isolated.sh --check     # non-interactive contract check (clean + fail-edu)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
BIN_SRC_DIR="${LAZYTEAMS_BIN_DIR:-}"
if [ -z "$BIN_SRC_DIR" ]; then
    if [ -x "$REPO_ROOT/lazyteams" ]; then
        BIN_SRC_DIR="$REPO_ROOT"
    else
        BIN_SRC_DIR="$REPO_ROOT/.dev-bin"
    fi
fi
TUI_BIN="$BIN_SRC_DIR/lazyteams"
KEEP_SANDBOX=0
CHECK_ONLY=0
FAIL_EDU=0
for arg in "$@"; do
    case "$arg" in
        --keep) KEEP_SANDBOX=1 ;;
        --check) CHECK_ONLY=1 ;;
        --fail-edu) FAIL_EDU=1 ;;
        *)
            echo "Unknown option: $arg (supported: --keep, --check, --fail-edu)" >&2
            exit 2
            ;;
    esac
done

if [ ! -x "$TUI_BIN" ]; then
    echo "Missing binary: $TUI_BIN (build with 'make build' or set LAZYTEAMS_BIN_DIR)" >&2
    exit 1
fi

SANDBOX="$(mktemp -d /tmp/lazyteams-fallback-sandbox.XXXXXX)"
CONFIG_DIR="$SANDBOX/config"
BIN_DIR="$SANDBOX/bin"
MOCK_PID=""

cleanup() {
    if [ -n "$MOCK_PID" ]; then
        kill "$MOCK_PID" 2>/dev/null || true
        wait "$MOCK_PID" 2>/dev/null || true
    fi
    if [ "$KEEP_SANDBOX" -eq 1 ]; then
        echo "Sandbox preserved at: $SANDBOX"
        echo "Fake helper log:      $CONFIG_DIR/fake-helper.log"
        echo "Mock API log:         $CONFIG_DIR/mock-api.log"
    else
        rm -rf "$SANDBOX"
    fi
}
trap cleanup EXIT

case "$CONFIG_DIR" in
    "$HOME/.config/lazyteams"|"$HOME/.config/lazyteams-dev")
        echo "Refusing to use protected config dir: $CONFIG_DIR" >&2
        exit 1
        ;;
esac

mkdir -p "$CONFIG_DIR/sessions/chromedp-chrome" "$BIN_DIR"
chmod 700 "$CONFIG_DIR" "$CONFIG_DIR/sessions" "$CONFIG_DIR/sessions/chromedp-chrome"

# Copy/hardlink the TUI binary into the sandbox bin/ so
# ResolveAuthHelperPath resolves the fake sibling lazyteams-auth in $BIN_DIR.
ln "$TUI_BIN" "$BIN_DIR/lazyteams" 2>/dev/null || cp "$TUI_BIN" "$BIN_DIR/lazyteams"
chmod 755 "$BIN_DIR/lazyteams"

# Start a strictly loopback (127.0.0.1:0) mock API server that validates Bearer
# tokens on every request: expired fixture tokens return HTTP 401; recovered
# fixture tokens return HTTP 200 with minimal valid JSON payloads.
PORT_FILE="$SANDBOX/mock-api.port"
cat > "$SANDBOX/mock_api.py" <<'PYEOF'
#!/usr/bin/env python3
import datetime, json, os, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

port_file = sys.argv[1]
log_path = sys.argv[2]

def log(msg):
    with open(log_path, "a") as f:
        f.write(f"[{datetime.datetime.now().isoformat(timespec='seconds')}] {msg}\n")

class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def _send(self, code, payload):
        body = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _authorized(self, orig_host):
        auth = self.headers.get("Authorization", "")
        if not auth.startswith("Bearer "):
            return False
        tok = auth[len("Bearer "):].strip()
        if orig_host == "assignments.edu.cloud.microsoft":
            return tok == "fixture-fresh-edu"
        if orig_host == "graph.microsoft.com":
            return tok.endswith(".fixture-fresh-sig")
        if orig_host == "teams.microsoft.com":
            return tok in ("fixture-fresh-web", "fixture-fresh-notif")
        return False

    def _handle(self):
        orig_host = self.headers.get("X-Fixture-Original-Host", "")
        ok = self._authorized(orig_host)
        log(f"{self.command} host={orig_host} path={self.path} auth_ok={ok}")
        if not ok:
            self._send(401, {"error": {"code": "InvalidAuthenticationToken", "message": "Fixture token expired or invalid"}})
            return

        if orig_host == "assignments.edu.cloud.microsoft":
            self._send(200, {"value": []})
            return

        if orig_host == "graph.microsoft.com":
            if self.path == "/v1.0/me":
                self._send(200, {"id": "fixture-user-1", "displayName": "Fixture Recovered User"})
                return
            if self.path.startswith("/v1.0/me/joinedTeams"):
                self._send(200, {"value": [{"id": "fixture-team-1", "displayName": "Fixture Team"}]})
                return
            if self.path.startswith("/v1.0/teams/fixture-team-1/channels"):
                self._send(200, {"value": [{"id": "19:fixture-general@thread.tacv2", "displayName": "General"}]})
                return
            if self.path.startswith("/v1.0/me/chats"):
                self._send(200, {"value": []})
                return
            if "/presence" in self.path:
                self._send(200, {"id": "fixture-user-1", "availability": "Available", "activity": "Available"})
                return
            self._send(200, {"value": []})
            return

        if orig_host == "teams.microsoft.com":
            self._send(200, {"messages": []})
            return

        self._send(404, {"error": "unknown fixture host"})

    def do_GET(self):
        self._handle()

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0") or "0")
        if length > 0:
            self.rfile.read(length)
        self._handle()

    def do_PUT(self):
        length = int(self.headers.get("Content-Length", "0") or "0")
        if length > 0:
            self.rfile.read(length)
        self._handle()

server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w") as f:
    f.write(str(server.server_port))
server.serve_forever()
PYEOF
python3 "$SANDBOX/mock_api.py" "$PORT_FILE" "$CONFIG_DIR/mock-api.log" &
MOCK_PID=$!

for _ in $(seq 1 50); do
    [ -s "$PORT_FILE" ] && break
    sleep 0.05
done
if [ ! -s "$PORT_FILE" ]; then
    echo "Failed to start local loopback mock API server" >&2
    exit 1
fi
MOCK_PORT="$(cat "$PORT_FILE")"
export LAZYTEAMS_FIXTURE_API_URL="http://127.0.0.1:$MOCK_PORT"

# Seed synthetic expired fixture tokens (generation 1, expired 10 minutes ago)
# so the TUI immediately triggers automatic headless renewal at startup.
python3 - "$CONFIG_DIR/tokens.env" <<'PYEOF'
import base64, datetime, json, os, sys

def make_jwt(name, exp_ts, sig):
    hdr = base64.urlsafe_b64encode(b'{"alg":"RS256","typ":"JWT"}').rstrip(b'=').decode()
    body = base64.urlsafe_b64encode(json.dumps({
        "name": name,
        "upn": "fixture@example.invalid",
        "exp": int(exp_ts),
    }).encode()).rstrip(b'=').decode()
    return f"{hdr}.{body}.{sig}"

past = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=10)
past_iso = past.strftime("%Y-%m-%dT%H:%M:%SZ")
tok = make_jwt("Fixture Expired User", past.timestamp(), "fixture-expired-sig")
meta = json.dumps({
    "version": 1,
    "generation": 1,
    "graph": {"expires_at": past_iso, "origin": "fixture"},
    "web": {"expires_at": past_iso, "origin": "fixture"},
    "notif": {"expires_at": past_iso, "origin": "fixture"},
    "edu": {"expires_at": past_iso, "origin": "fixture"},
})
path = sys.argv[1]
with open(path, "w") as f:
    f.write(f"LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
    f.write(f"MS_GRAPH_TOKEN={tok}\n")
    f.write("TEAMS_WEB_TOKEN=fixture-expired-web\n")
    f.write("TEAMS_NOTIF_TOKEN=fixture-expired-notif\n")
    f.write("EDU_TOKEN=fixture-expired-edu\n")
    f.write("TEAMS_COOKIE=fixture-expired-cookie\n")
os.chmod(path, 0o600)
PYEOF

cat > "$BIN_DIR/lazyteams-auth" <<'PYEOF'
#!/usr/bin/env python3
import base64, datetime, json, os, sys, time

args = sys.argv[1:]
cfg = os.environ.get("LAZYTEAMS_CONFIG_DIR", "")
env_path = os.path.join(cfg, "tokens.env")
log_path = os.path.join(cfg, "fake-helper.log")

def current_generation():
    try:
        with open(env_path) as f:
            for line in f:
                if line.startswith("LAZYTEAMS_CREDENTIAL_METADATA="):
                    raw = line.split("=", 1)[1].strip()
                    meta = json.loads(json.loads(raw))
                    return int(meta.get("generation", 1))
    except Exception:
        pass
    return 1

with open(log_path, "a") as lf:
    lf.write(f"[{datetime.datetime.now().isoformat(timespec='seconds')}] gen={current_generation()} args={args}\n")

batch_arg = ""
for i, a in enumerate(args):
    if a == "--renew-batch" and i + 1 < len(args):
        batch_arg = args[i + 1]

providers = []
for item in [p.strip() for p in batch_arg.split(",") if p.strip()]:
    if item == "web_notif":
        for p in ("web", "notif"):
            if p not in providers:
                providers.append(p)
    elif item not in providers:
        providers.append(item)
if not providers:
    providers = ["graph"]

def emit(event, provider, state, gen, error_code=""):
    print(json.dumps({
        "version": 1,
        "event": event,
        "batch_id": "fixture-batch",
        "provider": provider,
        "generation": gen,
        "state": state,
        "duration_ms": 10,
        "error_code": error_code,
    }, separators=(",", ":")), flush=True)

def make_jwt(name, exp_ts, sig):
    hdr = base64.urlsafe_b64encode(b'{"alg":"RS256","typ":"JWT"}').rstrip(b'=').decode()
    body = base64.urlsafe_b64encode(json.dumps({
        "name": name,
        "upn": "fixture@example.invalid",
        "exp": int(exp_ts),
    }).encode()).rstrip(b'=').decode()
    return f"{hdr}.{body}.{sig}"

if "--show" in args:
    # Simulates user-initiated Ctrl+L visible browser login recovering session.
    if os.environ.get("LAZYTEAMS_FIXTURE_FAST") != "1":
        time.sleep(1.0)
    future = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=2)
    future_iso = future.strftime("%Y-%m-%dT%H:%M:%SZ")
    fresh_tok = make_jwt("Fixture Recovered User", future.timestamp(), "fixture-fresh-sig")
    edu_tok = "fixture-rejected-edu" if os.environ.get("LAZYTEAMS_FIXTURE_FAIL_EDU") == "1" else "fixture-fresh-edu"
    gen = current_generation() + 1
    meta = json.dumps({
        "version": 1,
        "generation": gen,
        "graph": {"expires_at": future_iso, "origin": "fixture"},
        "web": {"expires_at": future_iso, "origin": "fixture"},
        "notif": {"expires_at": future_iso, "origin": "fixture"},
        "edu": {"expires_at": future_iso, "origin": "fixture"},
    })
    with open(env_path, "w") as f:
        f.write(f"LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
        f.write(f"MS_GRAPH_TOKEN={fresh_tok}\n")
        f.write("TEAMS_WEB_TOKEN=fixture-fresh-web\n")
        f.write("TEAMS_NOTIF_TOKEN=fixture-fresh-notif\n")
        f.write(f"EDU_TOKEN={edu_tok}\n")
        f.write("TEAMS_COOKIE=fixture-fresh-cookie\n")
    os.chmod(env_path, 0o600)

    emit("started", "batch", "running", gen)
    for p in providers:
        emit("credential_ready", p, "ready", gen)
    emit("completed", "batch", "completed", gen)
    sys.exit(0)

# Headless path (automatic renewal or Ctrl+L silent renewal):
# Never opens a browser; emits interaction_required cleanly.
if os.environ.get("LAZYTEAMS_FIXTURE_FAST") != "1":
    time.sleep(0.6)
gen = current_generation()
emit("started", "batch", "running", gen)
for p in providers:
    emit("interaction_required", p, "interaction_required", gen, "interaction_required")
emit("completed", "batch", "partial_failure", gen, "interaction_required")
sys.exit(1)
PYEOF
chmod 700 "$BIN_DIR/lazyteams-auth"

export LAZYTEAMS_CONFIG_DIR="$CONFIG_DIR"
export LAZYTEAMS_FIXTURE_FAIL_EDU="$FAIL_EDU"

if [ "$CHECK_ONLY" -eq 1 ]; then
    export LAZYTEAMS_FIXTURE_FAST=1
    python3 - "$LAZYTEAMS_FIXTURE_API_URL" "$CONFIG_DIR/tokens.env" "$BIN_DIR/lazyteams-auth" <<'PYEOF'
import json, os, subprocess, sys, urllib.error, urllib.request

api_url, env_path, helper = sys.argv[1], sys.argv[2], sys.argv[3]

def read_tokens():
    vals = {}
    with open(env_path) as f:
        for line in f:
            if "=" in line:
                k, v = line.strip().split("=", 1)
                vals[k] = v
    return vals

def call_api(orig_host, path, token):
    req = urllib.request.Request(api_url + path, headers={
        "X-Fixture-Original-Host": orig_host,
        "Authorization": f"Bearer {token}",
    })
    try:
        with urllib.request.urlopen(req, timeout=3) as resp:
            return resp.status
    except urllib.error.HTTPError as e:
        return e.code

# 1. Expired gen-1 tokens must be rejected with HTTP 401 by loopback mock API.
t1 = read_tokens()
assert call_api("graph.microsoft.com", "/v1.0/me", t1["MS_GRAPH_TOKEN"]) == 401
assert call_api("assignments.edu.cloud.microsoft", "/api/v1.0/edu/me/work", t1["EDU_TOKEN"]) == 401

# 2. Headless renewal emits interaction_required and exits 1.
p = subprocess.run([helper, "--events", "--renew-batch", "web,notif,edu,graph", "--headless"], capture_output=True, text=True)
assert p.returncode == 1 and '"event":"interaction_required"' in p.stdout, p.stdout

# 3. Ctrl+L visible recovery (--show) writes gen 2 tokens accepted with HTTP 200 across all 4 providers.
p2 = subprocess.run([helper, "--events", "--renew-batch", "web,notif,edu,graph", "--show"], capture_output=True, text=True)
assert p2.returncode == 0 and '"state":"completed"' in p2.stdout, p2.stdout
t2 = read_tokens()
assert call_api("graph.microsoft.com", "/v1.0/me", t2["MS_GRAPH_TOKEN"]) == 200
assert call_api("graph.microsoft.com", "/v1.0/me/joinedTeams", t2["MS_GRAPH_TOKEN"]) == 200
assert call_api("teams.microsoft.com", "/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages", t2["TEAMS_NOTIF_TOKEN"]) == 200
assert call_api("assignments.edu.cloud.microsoft", "/api/v1.0/edu/me/work", t2["EDU_TOKEN"]) == 200

# 4. With LAZYTEAMS_FIXTURE_FAIL_EDU=1, Assignments API rejects EDU with HTTP 401 while Graph succeeds.
env_fail = os.environ.copy()
env_fail["LAZYTEAMS_FIXTURE_FAIL_EDU"] = "1"
p3 = subprocess.run([helper, "--events", "--renew-batch", "web,notif,edu,graph", "--show"], capture_output=True, text=True, env=env_fail)
assert p3.returncode == 0
t3 = read_tokens()
assert call_api("graph.microsoft.com", "/v1.0/me", t3["MS_GRAPH_TOKEN"]) == 200
assert call_api("assignments.edu.cloud.microsoft", "/api/v1.0/edu/me/work", t3["EDU_TOKEN"]) == 401
print("OK: isolated loopback fixture verified (gen1 401 -> interaction_required -> gen2 HTTP 200 all providers + fail-edu 401).")
PYEOF
    exit 0
fi

echo "Isolated offline fallback sandbox: $SANDBOX"
echo "  Loopback mock API: $LAZYTEAMS_FIXTURE_API_URL (0 requests to Microsoft)"
if [ "$FAIL_EDU" -eq 1 ]; then
    echo "  Mode: --fail-edu (EDU token will be rejected with HTTP 401 after Ctrl+L)"
fi
echo "  1. Startup automatic renewal runs headless -> emits interaction_required (no browser)."
echo "  2. Top banner shows: ⚠ Sign-in / MFA required — press [Ctrl+L]"
echo "  3. Press Ctrl+L -> Enter on 'Sign in / Re-authenticate (visible browser)' to simulate recovery."
echo "  4. Expected after recovery: Fixture Recovered User ● (Available), Fixture Team loaded, ZERO error banner."
echo "  5. Press q to exit (sandbox and mock server stop automatically unless --keep was passed)."
echo
exec "$BIN_DIR/lazyteams" --debug
