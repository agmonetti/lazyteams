#!/usr/bin/env bash
set -euo pipefail

# Isolated real-Microsoft test harness for LazyTeams v0.2.0-dev controlled
# fallback (headless HTTP 401 -> interaction_required -> Ctrl+L real recovery).
#
# - Uses an independent 0700 sandbox under /tmp (never touches
#   ~/.config/lazyteams or ~/.config/lazyteams-dev).
# - Runs the real experimental binaries in .dev-bin/ (lazyteams + lazyteams-auth)
#   with chromedp and an empty Chromium profile (zero SSO cookies).
# - Seeds synthetic expired/invalid JWTs only inside the sandbox, with metadata
#   compatible with real Microsoft recovery (no origin/account/expires_at pinning).
# - Preserves the sandbox on exit so newly authenticated sessions and logs are
#   never silently deleted; offers explicit --reuse and --clean commands.
#
# Usage:
#   ./.dev-bin/test-fallback-real-isolated.sh                   # new sandbox -> launch real TUI
#   ./.dev-bin/test-fallback-real-isolated.sh --reuse <dir>     # relaunch real TUI reusing sandbox
#   ./.dev-bin/test-fallback-real-isolated.sh --clean <dir>     # safely delete a sandbox dir
#   ./.dev-bin/test-fallback-real-isolated.sh --check           # offline self-check (0 Microsoft calls)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
BIN_SRC_DIR="${LAZYTEAMS_BIN_DIR:-}"
if [ -z "$BIN_SRC_DIR" ]; then
    if [ -x "$REPO_ROOT/lazyteams" ] && [ -x "$REPO_ROOT/lazyteams-auth" ]; then
        BIN_SRC_DIR="$REPO_ROOT"
    else
        BIN_SRC_DIR="$REPO_ROOT/.dev-bin"
    fi
fi
TUI_BIN="$BIN_SRC_DIR/lazyteams"
AUTH_BIN="$BIN_SRC_DIR/lazyteams-auth"
SANDBOX_PREFIX="/tmp/lazyteams-fallback-real."

MODE="run"
TARGET_SANDBOX=""
SANDBOX=""
CONFIG_DIR=""
INTERRUPTED=0

usage() {
    cat <<'EOF'
Usage:
  ./.dev-bin/test-fallback-real-isolated.sh               Create isolated sandbox and start real TUI
  ./.dev-bin/test-fallback-real-isolated.sh --reuse DIR   Restart real TUI reusing an existing sandbox
  ./.dev-bin/test-fallback-real-isolated.sh --clean DIR   Safely remove an existing sandbox directory
  ./.dev-bin/test-fallback-real-isolated.sh --check       Run offline verification (no Microsoft traffic)
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --check)
            MODE="check"
            shift
            ;;
        --reuse)
            [ $# -ge 2 ] || { echo "Missing directory for --reuse" >&2; exit 2; }
            MODE="reuse"
            TARGET_SANDBOX="$2"
            shift 2
            ;;
        --clean)
            [ $# -ge 2 ] || { echo "Missing directory for --clean" >&2; exit 2; }
            MODE="clean"
            TARGET_SANDBOX="$2"
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Unknown argument: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

validate_sandbox_path() {
    local candidate="$1"
    python3 - "$candidate" "$HOME" "$SANDBOX_PREFIX" <<'PYEOF'
import os, sys

cand, home, prefix = sys.argv[1], sys.argv[2], sys.argv[3]
if not cand:
    sys.exit("Empty sandbox path")
if os.path.islink(cand):
    sys.exit(f"Refusing symlink sandbox path: {cand}")

real = os.path.realpath(cand)
protected = [
    os.path.realpath(os.path.join(home, ".config", "lazyteams")),
    os.path.realpath(os.path.join(home, ".config", "lazyteams-dev")),
    os.path.realpath(home),
    os.path.realpath("/tmp"),
]
for p in protected:
    if real == p or (p.endswith(("lazyteams", "lazyteams-dev")) and real.startswith(p + os.sep)):
        sys.exit(f"Refusing protected path: {real}")

if not real.startswith(prefix) or os.path.dirname(real) != "/tmp":
    sys.exit(f"Refusing path outside {prefix}*: {real}")

print(real)
PYEOF
}

list_sandbox_pids() {
    local cfg_dir="$1"
    [ -n "$cfg_dir" ] || return 0
    python3 - "$cfg_dir" <<'PYEOF'
import os, sys

cfg_dir = sys.argv[1]
uid = os.getuid()
env_needle = f"LAZYTEAMS_CONFIG_DIR={cfg_dir}".encode("utf-8")
sess_needle = (cfg_dir.rstrip("/") + "/sessions/").encode("utf-8")

# Exclude this python helper, its command-substitution subshell, the script,
# and caller ancestors so we never signal ourselves or the invoking shell.
ancestors = {os.getpid()}
cur = os.getpid()
for _ in range(32):
    try:
        with open(f"/proc/{cur}/stat", "rb") as f:
            parts = f.read().rsplit(b")", 1)[1].split()
            ppid = int(parts[1])
        if ppid <= 1 or ppid in ancestors:
            break
        ancestors.add(ppid)
        cur = ppid
    except Exception:
        break

found = []
for name in os.listdir("/proc"):
    if not name.isdigit():
        continue
    pid = int(name)
    if pid in ancestors:
        continue
    try:
        st = os.stat(f"/proc/{pid}")
        if st.st_uid != uid:
            continue
        matched = False
        with open(f"/proc/{pid}/cmdline", "rb") as f:
            cmdline = f.read()
        if sess_needle in cmdline:
            matched = True
        else:
            with open(f"/proc/{pid}/environ", "rb") as f:
                env = f.read()
            if env_needle in env.split(b"\x00"):
                matched = True
        if matched:
            found.append(pid)
    except Exception:
        continue

for pid in sorted(found):
    print(pid)
PYEOF
}

stop_sandbox_processes() {
    local cfg_dir="$1"
    [ -n "$cfg_dir" ] || return 0
    local pids
    pids="$(list_sandbox_pids "$cfg_dir")"
    [ -n "$pids" ] || return 0

    for pid in $pids; do
        kill -TERM "$pid" 2>/dev/null || true
    done
    for _ in $(seq 1 30); do
        pids="$(list_sandbox_pids "$cfg_dir")"
        [ -z "$pids" ] && return 0
        sleep 0.1
    done
    for pid in $pids; do
        kill -KILL "$pid" 2>/dev/null || true
    done
}

seed_synthetic_tokens() {
    local tokens_path="$1"
    python3 - "$tokens_path" <<'PYEOF'
import base64, datetime, json, os, sys

def make_expired_jwt(sig_tag):
    # Valid JWT syntax with expired exp and ZERO identity/tenant/scope claims
    # so Microsoft APIs reject it with HTTP 401 while MetadataCompatible allows
    # real institutional credentials to replace it cleanly after Ctrl+L.
    past = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=10)
    hdr = base64.urlsafe_b64encode(b'{"alg":"RS256","typ":"JWT"}').rstrip(b'=').decode()
    body = base64.urlsafe_b64encode(json.dumps({
        "name": "Sandbox Expired Session",
        "exp": int(past.timestamp()),
    }, separators=(",", ":")).encode()).rstrip(b'=').decode()
    return f"{hdr}.{body}.{sig_tag}"

def quote(val):
    return json.dumps(val)

# Omit origin, account, tenant, resource, application, permissions, and expires_at:
# - Real HTTP 401 from Microsoft triggers automatic headless renewal at startup.
# - After Ctrl+L, real credentials merge cleanly without MetadataCompatible conflicts
#   or stale past expires_at values surviving into generation > 1.
meta = json.dumps({"version": 1, "generation": 1}, separators=(",", ":"))
lines = [
    "# lazyteams sandbox tokens — synthetic expired fixture for isolated real-auth test",
    f"export MS_GRAPH_TOKEN={quote(make_expired_jwt('sandbox-expired-graph-sig'))}",
    f"export TEAMS_WEB_TOKEN={quote(make_expired_jwt('sandbox-expired-web-sig'))}",
    f"export TEAMS_NOTIF_TOKEN={quote(make_expired_jwt('sandbox-expired-notif-sig'))}",
    f"export EDU_TOKEN={quote(make_expired_jwt('sandbox-expired-edu-sig'))}",
    f"export TEAMS_COOKIE={quote('sandbox-expired-cookie')}",
    'export EDU_COOKIE=""',
    'export TEAMS_SPACES_TOKEN=""',
    'export TEAMS_FABRIC_TOKEN=""',
    f"export LAZYTEAMS_CREDENTIAL_METADATA={quote(meta)}",
    "",
]
path = sys.argv[1]
with open(path, "w") as f:
    f.write("\n".join(lines))
os.chmod(path, 0o600)
PYEOF
}

summarize_sandbox_state() {
    local cfg_dir="$1"
    python3 - "$cfg_dir" <<'PYEOF'
import json, os, sys

cfg_dir = sys.argv[1]
tokens_path = os.path.join(cfg_dir, "tokens.env")
sessions_dir = os.path.join(cfg_dir, "sessions")

generation = 0
synthetic_count = 0
present = {}
origins = {}
if os.path.isfile(tokens_path):
    vals = {}
    with open(tokens_path) as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            if line.startswith("export "):
                line = line[len("export "):]
            if "=" not in line:
                continue
            k, v = line.split("=", 1)
            k = k.strip()
            v = v.strip()
            try:
                v = json.loads(v)
            except Exception:
                v = v.strip('"')
            vals[k] = v
    meta_raw = vals.get("LAZYTEAMS_CREDENTIAL_METADATA", "")
    if meta_raw:
        try:
            meta = json.loads(meta_raw)
            generation = int(meta.get("generation", 0))
            for field in ("graph", "web", "notif", "edu"):
                if isinstance(meta.get(field), dict) and meta[field].get("origin"):
                    origins[field] = meta[field]["origin"]
        except Exception:
            pass
    for key in ("MS_GRAPH_TOKEN", "TEAMS_WEB_TOKEN", "TEAMS_NOTIF_TOKEN", "EDU_TOKEN", "TEAMS_COOKIE", "EDU_COOKIE", "TEAMS_SPACES_TOKEN"):
        val = vals.get(key, "")
        if not val:
            present[key] = "empty"
        elif "sandbox-expired-" in val:
            present[key] = "synthetic-expired"
            synthetic_count += 1
        else:
            present[key] = "real-present"

profiles = []
if os.path.isdir(sessions_dir):
    for entry in sorted(os.listdir(sessions_dir)):
        full = os.path.join(sessions_dir, entry)
        if os.path.isdir(full) and entry.startswith("chromedp-"):
            has_cookies = os.path.isfile(os.path.join(full, "Default", "Cookies"))
            profiles.append(f"{entry}(cookies={'yes' if has_cookies else 'no'})")

authenticated = generation > 1 or any(v == "real-present" for v in present.values())
print(f"  Credential generation: {generation} (authenticated={'yes' if authenticated else 'no'})")
print("  Token status (values redacted):")
for key, state in present.items():
    print(f"    - {key}: {state}")
if origins:
    print("  Credential origins: " + ", ".join(f"{k}={v}" for k, v in sorted(origins.items())))
print("  Chromium profiles: " + (", ".join(profiles) if profiles else "none (empty)"))
PYEOF
}

require_real_binaries() {
    if [ ! -x "$TUI_BIN" ]; then
        echo "Missing experimental TUI binary: $TUI_BIN" >&2
        exit 1
    fi
    if [ ! -x "$AUTH_BIN" ]; then
        echo "Missing experimental auth helper binary: $AUTH_BIN" >&2
        exit 1
    fi
}

prepare_isolated_env() {
    local cfg_dir="$1"
    unset LAZYTEAMS_FIXTURE_API_URL LAZYTEAMS_FIXTURE_FAIL_EDU LAZYTEAMS_FIXTURE_FAST
    unset MS_GRAPH_TOKEN TEAMS_WEB_TOKEN TEAMS_NOTIF_TOKEN EDU_TOKEN
    unset TEAMS_COOKIE EDU_COOKIE TEAMS_SPACES_TOKEN TEAMS_FABRIC_TOKEN
    export LAZYTEAMS_CONFIG_DIR="$cfg_dir"
    export LAZYTEAMS_AUTH_ENGINE="chromedp"
}

create_sandbox() {
    local dir
    dir="$(mktemp -d "${SANDBOX_PREFIX}XXXXXX")"
    chmod 700 "$dir"
    dir="$(validate_sandbox_path "$dir")"
    local cfg="$dir/config"
    mkdir -p "$cfg/sessions"
    chmod 700 "$cfg" "$cfg/sessions"
    seed_synthetic_tokens "$cfg/tokens.env"
    echo "$dir"
}

clean_sandbox_dir() {
    local target="$1"
    local valid
    valid="$(validate_sandbox_path "$target")"
    if [ ! -d "$valid" ]; then
        echo "Sandbox directory does not exist: $valid" >&2
        exit 1
    fi
    local cfg="$valid/config"
    local active
    active="$(list_sandbox_pids "$cfg")"
    if [ -n "$active" ]; then
        echo "Refusing to remove sandbox with running processes (PIDs: $(echo "$active" | tr '\n' ' '))" >&2
        exit 1
    fi
    rm -rf -- "$valid"
    echo "Removed sandbox: $valid"
}

if [ "$MODE" = "clean" ]; then
    clean_sandbox_dir "$TARGET_SANDBOX"
    exit 0
fi

require_real_binaries

if [ "$MODE" = "check" ]; then
    CHECK_SANDBOX="$(create_sandbox)"
    CHECK_CFG="$CHECK_SANDBOX/config"
    trap 'stop_sandbox_processes "$CHECK_CFG"; [ -d "$CHECK_SANDBOX" ] && rm -rf -- "$CHECK_SANDBOX"' EXIT

    # 1. Verify restrictive permissions and empty Chromium profile.
    [ "$(stat -c '%a' "$CHECK_SANDBOX")" = "700" ] || { echo "FAIL: sandbox mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG")" = "700" ] || { echo "FAIL: config mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG/sessions")" = "700" ] || { echo "FAIL: sessions mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG/tokens.env")" = "600" ] || { echo "FAIL: tokens.env mode != 600" >&2; exit 1; }
    [ -z "$(ls -A "$CHECK_CFG/sessions")" ] || { echo "FAIL: sessions dir is not empty" >&2; exit 1; }

    # 2. Verify protected paths are refused by validate_sandbox_path and --clean.
    for bad in "$HOME/.config/lazyteams" "$HOME/.config/lazyteams-dev" "$HOME" "/tmp"; do
        if validate_sandbox_path "$bad" >/dev/null 2>&1; then
            echo "FAIL: guard accepted protected path: $bad" >&2
            exit 1
        fi
    done

    # 3. Verify synthetic seed has valid structure, expired JWTs, zero identity/origin/expires_at lock-in.
    python3 - "$CHECK_CFG/tokens.env" <<'PYEOF'
import base64, json, sys, time

vals = {}
with open(sys.argv[1]) as f:
    for line in f:
        line = line.strip()
        if line.startswith("export "):
            k, v = line[len("export "):].split("=", 1)
            vals[k.strip()] = json.loads(v.strip())

meta = json.loads(vals["LAZYTEAMS_CREDENTIAL_METADATA"])
assert meta == {"version": 1, "generation": 1}, f"unexpected metadata: {meta}"

now = int(time.time())
for key in ("MS_GRAPH_TOKEN", "TEAMS_WEB_TOKEN", "TEAMS_NOTIF_TOKEN", "EDU_TOKEN"):
    parts = vals[key].split(".")
    assert len(parts) == 3, f"{key} is not JWT-shaped"
    pad = "=" * (-len(parts[1]) % 4)
    claims = json.loads(base64.urlsafe_b64decode(parts[1] + pad))
    assert claims["exp"] < now, f"{key} is not expired"
    for forbidden in ("oid", "tid", "upn", "aud", "appid", "scp"):
        assert forbidden not in claims, f"{key} must not pin {forbidden}"
PYEOF

    # 4. Verify real experimental auth helper sees isolated config dir, chromedp engine, and Chromium browser
    #    without launching any browser or contacting Microsoft.
    LIST_OUT="$(
        prepare_isolated_env "$CHECK_CFG"
        "$AUTH_BIN" --list-browsers
    )"
    echo "$LIST_OUT" | grep -Fq "Config dir:      $CHECK_CFG" || { echo "FAIL: auth helper ignored LAZYTEAMS_CONFIG_DIR" >&2; exit 1; }
    echo "$LIST_OUT" | grep -Fq "Active engine:   chromedp" || { echo "FAIL: auth helper engine is not chromedp" >&2; exit 1; }
    echo "$LIST_OUT" | grep -Fq "[ok]" || { echo "FAIL: no Chromium browser discovered for chromedp" >&2; exit 1; }
    [ -z "$(ls -A "$CHECK_CFG/sessions")" ] || { echo "FAIL: --list-browsers populated sessions dir" >&2; exit 1; }

    # 5. Verify summary never prints raw tokens or cookies and detects clean removal.
    SUMMARY="$(summarize_sandbox_state "$CHECK_CFG")"
    if echo "$SUMMARY" | grep -Eq "sandbox-expired-graph-sig|sandbox-expired-cookie|eyJ|Bearer "; then
        echo "FAIL: summary leaked token/JWT/cookie content" >&2
        exit 1
    fi

    # 6. Verify orphan detection/termination and --clean active-process + protected-path guards.
    LAZYTEAMS_CONFIG_DIR="$CHECK_CFG" sleep 30 &
    DUMMY_PID=$!
    sleep 0.1
    [ -n "$(list_sandbox_pids "$CHECK_CFG")" ] || { kill "$DUMMY_PID" 2>/dev/null || true; echo "FAIL: list_sandbox_pids missed sandbox process" >&2; exit 1; }
    if "$0" --clean "$CHECK_SANDBOX" >/dev/null 2>&1; then
        kill "$DUMMY_PID" 2>/dev/null || true
        echo "FAIL: --clean removed sandbox while process was active" >&2
        exit 1
    fi
    stop_sandbox_processes "$CHECK_CFG"
    wait "$DUMMY_PID" 2>/dev/null || true
    [ -z "$(list_sandbox_pids "$CHECK_CFG")" ] || { echo "FAIL: stop_sandbox_processes left sandbox process running" >&2; exit 1; }

    "$0" --clean "$CHECK_SANDBOX" >/dev/null
    [ ! -e "$CHECK_SANDBOX" ] || { echo "FAIL: --clean did not remove sandbox" >&2; exit 1; }
    if "$0" --clean "$HOME/.config/lazyteams-dev" >/dev/null 2>&1; then
        echo "FAIL: --clean accepted ~/.config/lazyteams-dev" >&2
        exit 1
    fi

    echo "OK: offline check passed (real binaries, 0700/0600 permissions, empty profile, chromedp ready, orphan stop, protected-dir guards, safe --clean, 0 Microsoft calls)."
    exit 0
fi

if [ "$MODE" = "reuse" ]; then
    SANDBOX="$(validate_sandbox_path "$TARGET_SANDBOX")"
    CONFIG_DIR="$SANDBOX/config"
    if [ ! -d "$CONFIG_DIR" ] || [ ! -f "$CONFIG_DIR/tokens.env" ]; then
        echo "Invalid or incomplete sandbox to reuse: $SANDBOX" >&2
        exit 1
    fi
    chmod 700 "$SANDBOX" "$CONFIG_DIR"
    [ -d "$CONFIG_DIR/sessions" ] && chmod 700 "$CONFIG_DIR/sessions"
    chmod 600 "$CONFIG_DIR/tokens.env"
else
    SANDBOX="$(create_sandbox)"
    CONFIG_DIR="$SANDBOX/config"
fi

on_signal() {
    INTERRUPTED=1
    stop_sandbox_processes "$CONFIG_DIR"
}

on_exit() {
    local rc=$?
    stop_sandbox_processes "$CONFIG_DIR"
    local remaining
    remaining="$(list_sandbox_pids "$CONFIG_DIR")"

    echo
    echo "================================================================"
    echo "LazyTeams isolated real-fallback session ended (exit=$rc, interrupted=$INTERRUPTED)"
    echo "Sandbox preserved at: $SANDBOX"
    summarize_sandbox_state "$CONFIG_DIR"
    if [ -f "$CONFIG_DIR/auth-helper.log" ]; then
        echo "  Auth helper diagnostic log: $CONFIG_DIR/auth-helper.log"
    fi
    if [ -n "$remaining" ]; then
        echo "  WARNING: sandbox processes still running: $(echo "$remaining" | tr '\n' ' ')" >&2
    else
        echo "  Orphan sandbox processes: 0"
    fi
    echo
    echo "To test restarting with this persisted sandbox session:"
    echo "  $0 --reuse \"$SANDBOX\""
    echo
    echo "To securely remove this sandbox when finished:"
    echo "  $0 --clean \"$SANDBOX\""
    echo "================================================================"
}

trap on_signal INT TERM HUP
trap on_exit EXIT

prepare_isolated_env "$CONFIG_DIR"

echo "================================================================"
echo "LazyTeams v0.2.0-dev — Isolated Real-Microsoft Fallback Test"
echo "================================================================"
echo "  Sandbox:        $SANDBOX (mode 0700)"
echo "  Config dir:     $CONFIG_DIR (isolated from ~/.config/lazyteams*)"
echo "  TUI binary:     $TUI_BIN"
echo "  Auth helper:    $AUTH_BIN"
echo "  Auth engine:    $LAZYTEAMS_AUTH_ENGINE"
if [ "$MODE" = "reuse" ]; then
    echo "  Mode:           REUSE existing sandbox session"
else
    echo "  Mode:           FRESH sandbox (synthetic expired tokens + empty Chromium profile)"
fi
echo
echo "Expected flow:"
if [ "$MODE" = "reuse" ]; then
    echo "  1. TUI starts reusing the persisted real credentials and sandbox profile."
    echo "  2. Teams, channels, identity, notifications, and assignments load with NO error banner."
    echo "  3. No visible Chrome window opens."
else
    echo "  1. Startup sends synthetic expired tokens -> Microsoft HTTP 401 triggers headless renewal."
    echo "  2. Empty Chromium profile has no SSO cookies -> helper emits interaction_required."
    echo "  3. NO visible Chrome opens automatically; no retry loops; no hung headless Chrome."
    echo "  4. Top banner shows: ⚠ Sign-in / MFA required — press [Ctrl+L]"
    echo "  5. Press Ctrl+L -> inspect status -> Enter on 'Sign in / Re-authenticate (visible browser)'."
    echo "  6. Complete real Microsoft login + MFA in the visible sandbox Chrome window."
    echo "  7. Web, Notif, EDU (HTTP validated), and Graph recover; banner disappears; real data loads."
fi
echo "  Press q to exit cleanly (sandbox is preserved for reuse/inspection until you run --clean)."
echo "================================================================"
echo

set +e
"$TUI_BIN" --debug
TUI_RC=$?
set -e
exit "$TUI_RC"
