#!/usr/bin/env bash
set -euo pipefail

# Isolated real-Microsoft test harness for LazyTeams v0.2.0-dev manual
# headless recovery (`Ctrl+L -> Renew tokens silently (headless)`) after a
# real credential failure, without modifying production auto-renewal.
#
# How isolation from automatic renewal works (zero production code changes):
# - Copies/hardlinks the unmodified experimental `.dev-bin/lazyteams` into
#   `$SANDBOX/bin/lazyteams` so `ResolveAuthHelperPath` resolves the sibling
#   harness wrapper `$SANDBOX/bin/lazyteams-auth`.
# - In `--test` mode (`LAZYTEAMS_HARNESS_GATE=defer-auto`):
#     * Automatic HTTP 401 renewals (e.g. `--renew-batch graph`, `--renew-batch edu`,
#       `--renew-batch notif,edu`) are intercepted by the sandbox wrapper without
#       repairing tokens or launching Chrome, emitting schema-valid JSONL
#       (`provider_failed` / `acquisition_failed`) so the failure stays visible,
#       same-generation retry loops do not occur, and `Silent renewal: Available`
#       remains intact.
#     * Explicit `Ctrl+L -> Renew tokens silently (headless)` ALWAYS passes
#       `--events --renew-batch web,notif,edu,graph --headless` (without `--show`),
#       which the wrapper transparently hands off via `exec` to the unmodified
#       real `.dev-bin/lazyteams-auth` (chromedp + sandbox SSO profile).
#
# Never touches ~/.config/lazyteams or ~/.config/lazyteams-dev.
# Never prints tokens, cookies, JWTs, or Authorization headers.
#
# Usage:
#   ./.dev-bin/test-headless-recovery-real-isolated.sh                                 # Step 1: create sandbox & bootstrap real SSO via Ctrl+L visible login
#   ./.dev-bin/test-headless-recovery-real-isolated.sh --test DIR [--fault graph]      # Step 2: tamper signature (401) + isolate auto-renewal -> test Ctrl+L headless
#   ./.dev-bin/test-headless-recovery-real-isolated.sh --test DIR --natural            # Step 2 (alt): no tampering; test natural token expiry after >60 min
#   ./.dev-bin/test-headless-recovery-real-isolated.sh --clean DIR                     # Safely remove sandbox directory
#   ./.dev-bin/test-headless-recovery-real-isolated.sh --check                         # Offline self-check (0 Microsoft calls)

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
SANDBOX_PREFIX="/tmp/lazyteams-headless-recovery."

MODE="bootstrap"
TARGET_SANDBOX=""
FAULT_PROVIDERS="graph"
NATURAL_EXPIRY=0
SANDBOX=""
CONFIG_DIR=""
INTERRUPTED=0
BEFORE_SNAPSHOT=""
AUTH_LOG_OFFSET=0
INVOC_LOG_OFFSET=0

usage() {
    cat <<'EOF'
Usage:
  ./.dev-bin/test-headless-recovery-real-isolated.sh
      Step 1: Create fresh 0700 sandbox (empty profile, 0 copied tokens) and launch
      real TUI so you can authenticate explicitly via Ctrl+L (visible browser).

  ./.dev-bin/test-headless-recovery-real-isolated.sh --test DIR [--fault graph|edu|notif|graph,edu]
      Step 2: Using an authenticated sandbox, inject a controlled tampered-signature
      HTTP 401 failure (default: graph), isolate automatic renewal via the sandbox
      wrapper, and launch the real TUI to test Ctrl+L -> Renew tokens silently (headless).

  ./.dev-bin/test-headless-recovery-real-isolated.sh --test DIR --natural
      Step 2 (natural expiry variant): Do NOT alter tokens. Use after waiting for
      natural access-token expiration (>60 min) in the sandbox.

  ./.dev-bin/test-headless-recovery-real-isolated.sh --clean DIR
      Safely remove an existing sandbox directory (refuses active processes & protected dirs).

  ./.dev-bin/test-headless-recovery-real-isolated.sh --check
      Run offline self-check of isolation, fault injection, wrapper gate, and reporting (0 Microsoft calls).
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --check)
            MODE="check"
            shift
            ;;
        --test)
            [ $# -ge 2 ] || { echo "Missing directory for --test" >&2; exit 2; }
            MODE="test"
            TARGET_SANDBOX="$2"
            shift 2
            ;;
        --fault)
            [ $# -ge 2 ] || { echo "Missing provider list for --fault" >&2; exit 2; }
            FAULT_PROVIDERS="$2"
            shift 2
            ;;
        --natural)
            NATURAL_EXPIRY=1
            shift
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

install_sandbox_bin() {
    local sandbox_dir="$1"
    local bin_dir="$sandbox_dir/bin"
    mkdir -p "$bin_dir"
    chmod 700 "$bin_dir"

    rm -f "$bin_dir/lazyteams" "$bin_dir/lazyteams-auth"
    ln "$TUI_BIN" "$bin_dir/lazyteams" 2>/dev/null || cp "$TUI_BIN" "$bin_dir/lazyteams"
    chmod 755 "$bin_dir/lazyteams"

    cat > "$bin_dir/lazyteams-auth" <<'PYEOF'
#!/usr/bin/env python3
import datetime, json, os, sys

args = sys.argv[1:]
cfg = os.environ.get("LAZYTEAMS_CONFIG_DIR", "")
real_auth = os.environ.get("LAZYTEAMS_REAL_AUTH_BIN", "")
gate_mode = os.environ.get("LAZYTEAMS_HARNESS_GATE", "passthrough")
env_path = os.path.join(cfg, "tokens.env")
invoc_log = os.path.join(cfg, "harness-invocations.log")

def current_generation():
    try:
        with open(env_path) as f:
            for line in f:
                line = line.strip()
                if line.startswith("export "):
                    line = line[len("export "):]
                if line.startswith("LAZYTEAMS_CREDENTIAL_METADATA="):
                    raw = line.split("=", 1)[1].strip()
                    meta = json.loads(json.loads(raw))
                    return int(meta.get("generation", 0))
    except Exception:
        pass
    return 0

def log_invocation(kind, gen):
    if not cfg:
        return
    try:
        os.makedirs(cfg, mode=0o700, exist_ok=True)
        fd = os.open(invoc_log, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        with os.fdopen(fd, "a") as f:
            ts = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
            f.write(json.dumps({
                "ts": ts,
                "kind": kind,
                "generation": gen,
                "args": args,
            }, separators=(",", ":")) + "\n")
    except Exception:
        pass

def emit(event, provider, state, gen, error_code=""):
    print(json.dumps({
        "version": 1,
        "event": event,
        "batch_id": "harness-auto-defer",
        "provider": provider,
        "generation": gen,
        "state": state,
        "duration_ms": 1,
        "error_code": error_code,
    }, separators=(",", ":")), flush=True)

if not real_auth or not os.access(real_auth, os.X_OK):
    sys.stderr.write("harness error: LAZYTEAMS_REAL_AUTH_BIN missing or not executable\n")
    sys.exit(1)

batch_arg = ""
has_renew = False
for i, a in enumerate(args):
    if a == "--renew-batch" and i + 1 < len(args):
        batch_arg = args[i + 1]
    elif a == "--renew":
        has_renew = True

has_show = "--show" in args
has_headless = "--headless" in args
gen = current_generation()

if gate_mode != "defer-auto":
    log_invocation("BOOTSTRAP_EXEC", gen)
    os.execv(real_auth, [real_auth] + args)

# Non-renewal utility calls (e.g. --list-browsers, --version) always pass through.
if not batch_arg and not has_renew:
    log_invocation("UTILITY_EXEC", gen)
    os.execv(real_auth, [real_auth] + args)

# Explicit Ctrl+L -> Renew tokens silently (headless) ALWAYS requests the full
# 4-provider batch with --headless and without --show.
if batch_arg == "web,notif,edu,graph" and has_headless and not has_show:
    log_invocation("MANUAL_HEADLESS_EXEC", gen)
    os.execv(real_auth, [real_auth] + args)

# Explicit Ctrl+L -> Sign in / Re-authenticate (visible browser) passes --show.
if has_show:
    log_invocation("MANUAL_VISIBLE_EXEC", gen)
    os.execv(real_auth, [real_auth] + args)

# Automatic renewal (HTTP 401 or expiry timer) is deferred in this test scenario
# so the user can observe the real failure and test Ctrl+L headless recovery
# without modifying production auto-renewal code.
log_invocation("AUTO_DEFERRED", gen)
if "--events" in args:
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
    emit("started", "batch", "running", gen)
    for p in providers:
        emit("provider_failed", p, "expired_or_revoked", gen, "acquisition_failed")
    emit("completed", "batch", "partial_failure", gen, "acquisition_failed")
sys.exit(1)
PYEOF
    chmod 700 "$bin_dir/lazyteams-auth"
}

prepare_isolated_env() {
    local cfg_dir="$1"
    local gate_mode="$2"
    unset LAZYTEAMS_FIXTURE_API_URL LAZYTEAMS_FIXTURE_FAIL_EDU LAZYTEAMS_FIXTURE_FAST
    unset MS_GRAPH_TOKEN TEAMS_WEB_TOKEN TEAMS_NOTIF_TOKEN EDU_TOKEN
    unset TEAMS_COOKIE EDU_COOKIE TEAMS_SPACES_TOKEN TEAMS_FABRIC_TOKEN
    export LAZYTEAMS_CONFIG_DIR="$cfg_dir"
    export LAZYTEAMS_AUTH_ENGINE="chromedp"
    export LAZYTEAMS_REAL_AUTH_BIN="$AUTH_BIN"
    export LAZYTEAMS_HARNESS_GATE="$gate_mode"
}

create_bootstrap_sandbox() {
    local dir
    dir="$(mktemp -d "${SANDBOX_PREFIX}XXXXXX")"
    chmod 700 "$dir"
    dir="$(validate_sandbox_path "$dir")"
    local cfg="$dir/config"
    mkdir -p "$cfg/sessions"
    chmod 700 "$cfg" "$cfg/sessions"
    install_sandbox_bin "$dir"
    echo "$dir"
}

capture_snapshot() {
    local cfg_dir="$1"
    local out_path="$2"
    python3 - "$cfg_dir" "$out_path" <<'PYEOF'
import base64, datetime, hashlib, json, os, sys

cfg_dir, out_path = sys.argv[1], sys.argv[2]
tokens_path = os.path.join(cfg_dir, "tokens.env")
sessions_dir = os.path.join(cfg_dir, "sessions")

KEYS = [
    ("graph", "MS_GRAPH_TOKEN"),
    ("web", "TEAMS_WEB_TOKEN"),
    ("notif", "TEAMS_NOTIF_TOKEN"),
    ("edu", "EDU_TOKEN"),
    ("cookie", "TEAMS_COOKIE"),
    ("edu_cookie", "EDU_COOKIE"),
    ("spaces", "TEAMS_SPACES_TOKEN"),
]

def jwt_exp_info(tok):
    parts = tok.split(".")
    if len(parts) != 3:
        return None
    try:
        pad = "=" * (-len(parts[1]) % 4)
        claims = json.loads(base64.urlsafe_b64decode(parts[1] + pad))
        exp = claims.get("exp")
        if isinstance(exp, (int, float)):
            dt = datetime.datetime.fromtimestamp(int(exp), tz=datetime.timezone.utc)
            now = datetime.datetime.now(datetime.timezone.utc)
            return {
                "exp_utc": dt.strftime("%Y-%m-%dT%H:%M:%SZ"),
                "expired": dt <= now,
                "delta_min": int((dt - now).total_seconds() // 60),
            }
    except Exception:
        pass
    return None

vals = {}
meta = {}
if os.path.isfile(tokens_path):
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
            k, v = k.strip(), v.strip()
            try:
                v = json.loads(v)
            except Exception:
                v = v.strip('"')
            vals[k] = v
    raw_meta = vals.get("LAZYTEAMS_CREDENTIAL_METADATA", "")
    if raw_meta:
        try:
            meta = json.loads(raw_meta)
        except Exception:
            meta = {}

providers = {}
for prov, env_key in KEYS:
    val = vals.get(env_key, "")
    if not val:
        state = "empty"
    elif "sandbox-tampered-sig-" in val:
        state = "tampered-signature"
    else:
        state = "real-present"
    digest = hashlib.sha256(val.encode("utf-8")).hexdigest() if val else ""
    origin = ""
    if isinstance(meta.get(prov), dict):
        origin = meta[prov].get("origin", "")
    providers[prov] = {
        "env_key": env_key,
        "state": state,
        "digest": digest,
        "origin": origin,
        "jwt_exp": jwt_exp_info(val) if val else None,
    }

profiles = []
if os.path.isdir(sessions_dir):
    for entry in sorted(os.listdir(sessions_dir)):
        full = os.path.join(sessions_dir, entry)
        if os.path.isdir(full) and entry.startswith("chromedp-"):
            cookies_ok = any(
                os.path.isfile(p) and os.path.getsize(p) > 0
                for p in (
                    os.path.join(full, "Default", "Cookies"),
                    os.path.join(full, "Default", "Network", "Cookies"),
                )
            )
            meta_file = os.path.join(sessions_dir, entry + ".meta.json")
            meta_ok = False
            if os.path.isfile(meta_file):
                try:
                    m = json.load(open(meta_file))
                    cpath = m.get("canonical_path", "")
                    meta_ok = (
                        m.get("engine") == "chromedp"
                        and m.get("browser_kind") == entry[len("chromedp-"):]
                        and bool(cpath)
                        and os.path.isfile(cpath)
                    )
                except Exception:
                    meta_ok = False
            profiles.append({
                "name": entry,
                "cookies": cookies_ok,
                "meta_valid": meta_ok,
                "reusable": cookies_ok and meta_ok,
            })

snap = {
    "generation": int(meta.get("generation", 0)),
    "has_tokens_file": os.path.isfile(tokens_path),
    "has_graph_account": os.path.isfile(os.path.join(cfg_dir, "graph-account")),
    "providers": providers,
    "profiles": profiles,
}

fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as f:
    json.dump(snap, f, indent=2)
PYEOF
}

tamper_provider_tokens() {
    local cfg_dir="$1"
    local fault_list="$2"
    python3 - "$cfg_dir/tokens.env" "$fault_list" <<'PYEOF'
import json, os, sys, tempfile

tokens_path, fault_raw = sys.argv[1], sys.argv[2]
PROVIDER_TO_KEY = {
    "graph": "MS_GRAPH_TOKEN",
    "web": "TEAMS_WEB_TOKEN",
    "notif": "TEAMS_NOTIF_TOKEN",
    "edu": "EDU_TOKEN",
}

faults = [p.strip().lower() for p in fault_raw.split(",") if p.strip()]
if not faults:
    sys.exit("Empty --fault provider list")
for p in faults:
    if p not in PROVIDER_TO_KEY:
        sys.exit(f"Unsupported --fault provider {p!r} (allowed: graph, web, notif, edu)")

if not os.path.isfile(tokens_path):
    sys.exit(f"Missing tokens.env in sandbox: {tokens_path}")

with open(tokens_path) as f:
    raw_lines = f.readlines()

target_keys = {PROVIDER_TO_KEY[p]: p for p in faults}
tampered = []
out_lines = []

for line in raw_lines:
    stripped = line.strip()
    if not stripped or stripped.startswith("#"):
        out_lines.append(line)
        continue
    prefix = ""
    body = stripped
    if body.startswith("export "):
        prefix = "export "
        body = body[len("export "):]
    if "=" not in body:
        out_lines.append(line)
        continue
    k, v = body.split("=", 1)
    k = k.strip()
    if k not in target_keys:
        out_lines.append(line)
        continue
    try:
        val = json.loads(v.strip())
    except Exception:
        val = v.strip().strip('"')
    parts = val.split(".")
    if len(parts) != 3 or not parts[0] or not parts[1]:
        sys.exit(f"Cannot tamper {k}: expected valid 3-part JWT from bootstrap session")
    # Preserve header + payload + LAZYTEAMS_CREDENTIAL_METADATA so:
    #  1. Microsoft rejects the token with HTTP 401 (invalid signature, distinct from natural expiry).
    #  2. Real lazyteams-auth passes MetadataCompatible when persisting the renewed real token.
    #  3. Generation is NOT bumped here, so any post-Ctrl+L bump proves real persistence.
    new_val = f"{parts[0]}.{parts[1]}.sandbox-tampered-sig-{target_keys[k]}"
    out_lines.append(f"{prefix}{k}={json.dumps(new_val)}\n")
    tampered.append(target_keys[k])

missing = [p for p in faults if p not in tampered]
if missing:
    sys.exit(f"Fault provider(s) not found in tokens.env: {', '.join(missing)}")

dir_path = os.path.dirname(tokens_path)
fd, tmp_path = tempfile.mkstemp(prefix=".tokens.env-tamper-", dir=dir_path)
try:
    os.chmod(tmp_path, 0o600)
    with os.fdopen(fd, "w") as f:
        f.writelines(out_lines)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp_path, tokens_path)
    os.chmod(tokens_path, 0o600)
finally:
    if os.path.exists(tmp_path):
        os.unlink(tmp_path)
PYEOF
}

print_before_summary() {
    local snap_path="$1"
    local mode="$2"
    local fault_list="$3"
    local natural="$4"
    python3 - "$snap_path" "$mode" "$fault_list" "$natural" <<'PYEOF'
import json, sys

snap = json.load(open(sys.argv[1]))
mode, faults, natural = sys.argv[2], sys.argv[3], sys.argv[4] == "1"

reusable = [p for p in snap["profiles"] if p["reusable"]]
prof_desc = ", ".join(
    f"{p['name']}(cookies={'yes' if p['cookies'] else 'no'}, meta={'valid' if p['meta_valid'] else 'invalid'})"
    for p in snap["profiles"]
) or "none (empty)"

print(f"  Credential generation (before): {snap['generation']}")
print(f"  Reusable Chrome SSO profile:    {'YES' if reusable else 'NO'} [{prof_desc}]")
print(f"  graph-account hint file:        {'present' if snap['has_graph_account'] else 'absent'}")
if mode == "test":
    if natural:
        print("  Failure mode:                   NATURAL EXPIRATION (tokens NOT altered)")
    else:
        print(f"  Failure mode:                   CONTROLLED TAMPERED SIGNATURE (HTTP 401) on [{faults}]")
        print("                                  (Note: distinct from natural expiration; JWT exp & SSO cookies remain fresh)")
    print("  Token status before Ctrl+L (values redacted):")
    for prov in ("graph", "web", "notif", "edu", "cookie", "edu_cookie", "spaces"):
        info = snap["providers"][prov]
        exp_str = ""
        if info["jwt_exp"]:
            e = info["jwt_exp"]
            exp_str = f" exp={e['exp_utc']} ({'expired' if e['expired'] else str(e['delta_min'])+'m left'})"
        orig = f" origin={info['origin']}" if info["origin"] else ""
        print(f"    - {info['env_key']:<19} {info['state']}{orig}{exp_str}")
PYEOF
}

print_after_report() {
    local cfg_dir="$1"
    local before_path="$2"
    local after_path="$3"
    local auth_log_offset="$4"
    local invoc_log_offset="$5"
    local mode="$6"
    python3 - "$cfg_dir" "$before_path" "$after_path" "$auth_log_offset" "$invoc_log_offset" "$mode" <<'PYEOF'
import json, os, sys

cfg_dir, before_path, after_path, auth_off, invoc_off, mode = (
    sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4]), int(sys.argv[5]), sys.argv[6]
)
before = json.load(open(before_path)) if before_path and os.path.isfile(before_path) else None
after = json.load(open(after_path))

def read_slice(path, offset):
    if not os.path.isfile(path):
        return ""
    with open(path, "rb") as f:
        f.seek(offset)
        return f.read().decode("utf-8", errors="replace")

invoc_raw = read_slice(os.path.join(cfg_dir, "harness-invocations.log"), invoc_off)
invocations = []
for line in invoc_raw.splitlines():
    line = line.strip()
    if not line:
        continue
    try:
        invocations.append(json.loads(line))
    except Exception:
        pass

auth_log_raw = read_slice(os.path.join(cfg_dir, "auth-helper.log"), auth_off)

reusable = [p for p in after["profiles"] if p["reusable"]]
prof_desc = ", ".join(
    f"{p['name']}(cookies={'yes' if p['cookies'] else 'no'}, meta={'valid' if p['meta_valid'] else 'invalid'})"
    for p in after["profiles"]
) or "none (empty)"

if mode == "bootstrap":
    print(f"  Credential generation:   {after['generation']}")
    print(f"  Chrome SSO profile:      {'REUSABLE' if reusable else 'NOT READY'} [{prof_desc}]")
    print("  Token status (values redacted):")
    for prov in ("graph", "web", "notif", "edu", "cookie", "edu_cookie", "spaces"):
        info = after["providers"][prov]
        print(f"    - {info['env_key']:<19} {info['state']}")
    sys.exit(0)

auto_deferred = [x for x in invocations if x.get("kind") == "AUTO_DEFERRED"]
manual_headless = [x for x in invocations if x.get("kind") == "MANUAL_HEADLESS_EXEC"]
manual_visible = [x for x in invocations if x.get("kind") == "MANUAL_VISIBLE_EXEC"]

gen_before = before["generation"] if before else 0
gen_after = after["generation"]
gen_changed = gen_after > gen_before

headless_new_seen = "running headless (--headless=new)" in auth_log_raw
chromedp_seen = "Engine: chromedp" in auth_log_raw
edu_accepted = "Assignments API accepted EDU token." in auth_log_raw
graph_accepted = "graph_validation=accepted" in auth_log_raw
interaction_seen = (
    "interaction_required" in auth_log_raw
    or "Waiting for interactive login" in auth_log_raw
    or "Graph Explorer requires interactive completion" in auth_log_raw
)
visible_banner_seen = "Running with visible browser" in auth_log_raw or "First run — browser will open" in auth_log_raw

print("  === AFTER Ctrl+L VERIFICATION REPORT (values redacted) ===")
print(f"  1. Auto-renewal intercepted (isolated): {len(auto_deferred)} call(s)")
for item in auto_deferred:
    print(f"       - AUTO_DEFERRED gen={item.get('generation')} args={' '.join(item.get('args', []))}")
print(f"  2. Manual Ctrl+L headless invocations:  {len(manual_headless)} call(s)")
for item in manual_headless:
    args = item.get("args", [])
    has_hl = "--headless" in args
    has_sh = "--show" in args
    print(f"       - MANUAL_HEADLESS_EXEC gen={item.get('generation')} --headless={'yes' if has_hl else 'NO'} --show={'YES!' if has_sh else 'no'}")
if manual_visible:
    print(f"  !  Manual VISIBLE invocations (--show): {len(manual_visible)} call(s)")
print(f"  3. auth-helper.log evidence (this run only):")
print(f"       - Engine chromedp:                 {'yes' if chromedp_seen else 'no'}")
print(f"       - Headless (--headless=new):       {'yes' if headless_new_seen else 'no'}")
print(f"       - Visible browser opened:          {'YES' if visible_banner_seen else 'no'}")
print(f"       - EDU Assignments HTTP accepted:   {'yes' if edu_accepted else 'no'}")
print(f"       - Graph candidate validated:       {'yes' if graph_accepted else 'no'}")
print(f"       - Interaction/MFA required:        {'YES' if interaction_seen else 'no'}")
print(f"  4. Credential generation:               {gen_before} -> {gen_after} (changed={'yes' if gen_changed else 'NO'})")
print("  5. Provider credentials comparison (before -> after, zero secrets):")
for prov in ("graph", "web", "notif", "edu", "cookie", "edu_cookie", "spaces"):
    b = before["providers"][prov] if before else {"state": "unknown", "digest": ""}
    a = after["providers"][prov]
    replaced = bool(a["digest"]) and a["digest"] != b["digest"]
    exp_str = ""
    if a["jwt_exp"]:
        e = a["jwt_exp"]
        exp_str = f" exp={e['exp_utc']}"
    print(
        f"       - {a['env_key']:<19} {b['state']} -> {a['state']} "
        f"(replaced={'yes' if replaced else 'no'}{exp_str})"
    )
print(f"  6. Chrome SSO profile preserved:        {'YES' if reusable else 'NO'} [{prof_desc}]")
PYEOF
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
    CHECK_SANDBOX="$(create_bootstrap_sandbox)"
    CHECK_CFG="$CHECK_SANDBOX/config"
    trap 'stop_sandbox_processes "$CHECK_CFG"; [ -d "$CHECK_SANDBOX" ] && rm -rf -- "$CHECK_SANDBOX"' EXIT

    # 1. Verify restrictive permissions and empty Chromium profile.
    [ "$(stat -c '%a' "$CHECK_SANDBOX")" = "700" ] || { echo "FAIL: sandbox mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG")" = "700" ] || { echo "FAIL: config mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG/sessions")" = "700" ] || { echo "FAIL: sessions mode != 700" >&2; exit 1; }
    [ -z "$(ls -A "$CHECK_CFG/sessions")" ] || { echo "FAIL: sessions dir not empty" >&2; exit 1; }

    # 2. Verify protected paths are refused.
    for bad in "$HOME/.config/lazyteams" "$HOME/.config/lazyteams-dev" "$HOME" "/tmp"; do
        if validate_sandbox_path "$bad" >/dev/null 2>&1; then
            echo "FAIL: guard accepted protected path: $bad" >&2
            exit 1
        fi
    done

    # 3. Seed synthetic real-shaped tokens + fake reusable chromedp profile in sandbox.
    python3 - "$CHECK_CFG" "$AUTH_BIN" <<'PYEOF'
import base64, datetime, json, os, sys

cfg, fake_bin = sys.argv[1], sys.argv[2]
future = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(minutes=50)
def make_jwt(tag):
    hdr = base64.urlsafe_b64encode(b'{"alg":"RS256","typ":"JWT"}').rstrip(b'=').decode()
    body = base64.urlsafe_b64encode(json.dumps({
        "name": "Check User",
        "oid": "00000000-0000-0000-0000-000000000001",
        "tid": "00000000-0000-0000-0000-000000000002",
        "exp": int(future.timestamp()),
    }, separators=(",", ":")).encode()).rstrip(b'=').decode()
    return f"{hdr}.{body}.{tag}"

meta = json.dumps({
    "version": 1,
    "generation": 2,
    "graph": {"origin": "graph_explorer", "account": "00000000-0000-0000-0000-000000000001", "tenant": "00000000-0000-0000-0000-000000000002"},
    "web": {"origin": "browser"},
    "notif": {"origin": "browser"},
    "edu": {"origin": "browser"},
}, separators=(",", ":"))
tokens_path = os.path.join(cfg, "tokens.env")
with open(tokens_path, "w") as f:
    f.write(f"export MS_GRAPH_TOKEN={json.dumps(make_jwt('orig-graph-sig'))}\n")
    f.write(f"export TEAMS_WEB_TOKEN={json.dumps(make_jwt('orig-web-sig'))}\n")
    f.write(f"export TEAMS_NOTIF_TOKEN={json.dumps(make_jwt('orig-notif-sig'))}\n")
    f.write(f"export EDU_TOKEN={json.dumps(make_jwt('orig-edu-sig'))}\n")
    f.write('export TEAMS_COOKIE="orig-cookie-val"\n')
    f.write('export EDU_COOKIE=""\n')
    f.write('export TEAMS_SPACES_TOKEN=""\n')
    f.write('export TEAMS_FABRIC_TOKEN=""\n')
    f.write(f"export LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
os.chmod(tokens_path, 0o600)

prof = os.path.join(cfg, "sessions", "chromedp-chrome", "Default")
os.makedirs(prof, mode=0o700, exist_ok=True)
with open(os.path.join(prof, "Cookies"), "w") as f:
    f.write("sqlite-placeholder")
os.chmod(os.path.join(prof, "Cookies"), 0o600)
with open(os.path.join(cfg, "sessions", "chromedp-chrome.meta.json"), "w") as f:
    json.dump({"engine": "chromedp", "browser_kind": "chrome", "canonical_path": fake_bin}, f)
os.chmod(os.path.join(cfg, "sessions", "chromedp-chrome.meta.json"), 0o600)
PYEOF

    # 4. Verify tamper_provider_tokens corrupts ONLY signature & preserves metadata/generation/other tokens.
    tamper_provider_tokens "$CHECK_CFG" "graph"
    [ "$(stat -c '%a' "$CHECK_CFG/tokens.env")" = "600" ] || { echo "FAIL: tokens.env mode != 600 after tamper" >&2; exit 1; }
    python3 - "$CHECK_CFG/tokens.env" <<'PYEOF'
import json, sys

vals = {}
with open(sys.argv[1]) as f:
    for line in f:
        line = line.strip()
        if line.startswith("export "):
            k, v = line[len("export "):].split("=", 1)
            vals[k.strip()] = json.loads(v.strip())
assert vals["MS_GRAPH_TOKEN"].endswith(".sandbox-tampered-sig-graph"), "graph signature not tampered"
assert vals["EDU_TOKEN"].endswith(".orig-edu-sig"), "untouched edu token changed"
meta = json.loads(vals["LAZYTEAMS_CREDENTIAL_METADATA"])
assert meta["generation"] == 2, f"generation changed during tamper: {meta}"
assert meta["graph"]["origin"] == "graph_explorer", "graph metadata lost"
PYEOF

    # 5. Verify wrapper gate: blocks automatic renewals, passes through Ctrl+L manual headless via exec.
    FAKE_REAL_AUTH="$CHECK_SANDBOX/fake-real-auth"
    cat > "$FAKE_REAL_AUTH" <<'PYEOF'
#!/usr/bin/env python3
import json, os, sys
cfg = os.environ["LAZYTEAMS_CONFIG_DIR"]
with open(os.path.join(cfg, "real-auth-ran.txt"), "a") as f:
    f.write(" ".join(sys.argv[1:]) + "\n")
print(json.dumps({"version":1,"event":"started","batch_id":"ok","provider":"batch","generation":2,"state":"running","duration_ms":0,"error_code":""}, separators=(",", ":")), flush=True)
print(json.dumps({"version":1,"event":"completed","batch_id":"ok","provider":"batch","generation":3,"state":"completed","duration_ms":1,"error_code":""}, separators=(",", ":")), flush=True)
PYEOF
    chmod 700 "$FAKE_REAL_AUTH"

    set +e
    AUTO_OUT="$(LAZYTEAMS_CONFIG_DIR="$CHECK_CFG" LAZYTEAMS_REAL_AUTH_BIN="$FAKE_REAL_AUTH" LAZYTEAMS_HARNESS_GATE="defer-auto" \
        "$CHECK_SANDBOX/bin/lazyteams-auth" --events --renew-batch graph --headless --debug)"
    AUTO_RC=$?
    set -e
    [ "$AUTO_RC" -eq 1 ] || { echo "FAIL: automatic renewal was not deferred (rc=$AUTO_RC)" >&2; exit 1; }
    echo "$AUTO_OUT" | grep -Fq '"event":"provider_failed"' || { echo "FAIL: deferred auto renewal missing provider_failed" >&2; exit 1; }
    echo "$AUTO_OUT" | grep -Fq '"error_code":"acquisition_failed"' || { echo "FAIL: deferred auto renewal wrong error_code" >&2; exit 1; }
    [ ! -e "$CHECK_CFG/real-auth-ran.txt" ] || { echo "FAIL: deferred auto renewal invoked real auth helper!" >&2; exit 1; }

    MANUAL_OUT="$(LAZYTEAMS_CONFIG_DIR="$CHECK_CFG" LAZYTEAMS_REAL_AUTH_BIN="$FAKE_REAL_AUTH" LAZYTEAMS_HARNESS_GATE="defer-auto" \
        "$CHECK_SANDBOX/bin/lazyteams-auth" --events --renew-batch web,notif,edu,graph --headless --debug)"
    echo "$MANUAL_OUT" | grep -Fq '"state":"completed"' || { echo "FAIL: manual headless did not reach real auth helper" >&2; exit 1; }
    grep -Fq -- "--renew-batch web,notif,edu,graph --headless --debug" "$CHECK_CFG/real-auth-ran.txt" || { echo "FAIL: manual headless args lost" >&2; exit 1; }

    # 6. Verify real experimental lazyteams-auth --list-browsers sees isolated config + chromedp without touching Microsoft.
    LIST_OUT="$(
        prepare_isolated_env "$CHECK_CFG" "defer-auto"
        "$CHECK_SANDBOX/bin/lazyteams-auth" --list-browsers
    )"
    echo "$LIST_OUT" | grep -Fq "Config dir:      $CHECK_CFG" || { echo "FAIL: real auth helper ignored LAZYTEAMS_CONFIG_DIR" >&2; exit 1; }
    echo "$LIST_OUT" | grep -Fq "Active engine:   chromedp" || { echo "FAIL: active engine != chromedp" >&2; exit 1; }
    echo "$LIST_OUT" | grep -Fq "[ok]" || { echo "FAIL: no Chromium browser found" >&2; exit 1; }

    # 7. Verify BEFORE & AFTER reports never leak tokens, cookies, JWTs, or Authorization headers.
    capture_snapshot "$CHECK_CFG" "$CHECK_SANDBOX/before.json"
    capture_snapshot "$CHECK_CFG" "$CHECK_SANDBOX/after.json"
    REPORT_OUT="$(
        print_before_summary "$CHECK_SANDBOX/before.json" "test" "graph" "0"
        print_after_report "$CHECK_CFG" "$CHECK_SANDBOX/before.json" "$CHECK_SANDBOX/after.json" "0" "0" "test"
    )"
    if echo "$REPORT_OUT" | grep -Eq "orig-graph-sig|orig-edu-sig|orig-cookie-val|sandbox-tampered-sig|eyJ|Bearer |Authorization"; then
        echo "FAIL: report leaked secret/JWT/cookie/Authorization content!" >&2
        exit 1
    fi

    # 8. Verify orphan detection/stop and --clean guards.
    LAZYTEAMS_CONFIG_DIR="$CHECK_CFG" sleep 30 &
    DUMMY_PID=$!
    sleep 0.1
    [ -n "$(list_sandbox_pids "$CHECK_CFG")" ] || { kill "$DUMMY_PID" 2>/dev/null || true; echo "FAIL: missed sandbox pid" >&2; exit 1; }
    if "$0" --clean "$CHECK_SANDBOX" >/dev/null 2>&1; then
        kill "$DUMMY_PID" 2>/dev/null || true
        echo "FAIL: --clean deleted sandbox with active process" >&2
        exit 1
    fi
    stop_sandbox_processes "$CHECK_CFG"
    wait "$DUMMY_PID" 2>/dev/null || true
    [ -z "$(list_sandbox_pids "$CHECK_CFG")" ] || { echo "FAIL: orphan process survived stop" >&2; exit 1; }

    "$0" --clean "$CHECK_SANDBOX" >/dev/null
    [ ! -e "$CHECK_SANDBOX" ] || { echo "FAIL: --clean did not remove sandbox" >&2; exit 1; }
    if "$0" --clean "$HOME/.config/lazyteams-dev" >/dev/null 2>&1; then
        echo "FAIL: --clean accepted ~/.config/lazyteams-dev" >&2
        exit 1
    fi

    echo "OK: offline check passed (real binaries, 0700/0600 perms, signature tamper preserves metadata, auto-renewal deferred, Ctrl+L headless exec pass-through, chromedp ready, zero secret leaks, orphan cleanup, protected-dir guards, 0 Microsoft calls)."
    exit 0
fi

if [ "$MODE" = "test" ]; then
    SANDBOX="$(validate_sandbox_path "$TARGET_SANDBOX")"
    CONFIG_DIR="$SANDBOX/config"
    if [ ! -d "$CONFIG_DIR" ] || [ ! -f "$CONFIG_DIR/tokens.env" ]; then
        echo "Sandbox is missing config/tokens.env: $SANDBOX" >&2
        echo "Run Step 1 first to bootstrap an authenticated sandbox session:" >&2
        echo "  $0" >&2
        exit 1
    fi
    chmod 700 "$SANDBOX" "$CONFIG_DIR"
    [ -d "$CONFIG_DIR/sessions" ] && chmod 700 "$CONFIG_DIR/sessions"
    chmod 600 "$CONFIG_DIR/tokens.env"
    install_sandbox_bin "$SANDBOX"

    # Require a reusable authenticated chromedp profile inside this sandbox.
    CHECK_SNAP="$SANDBOX/check-pre.json"
    capture_snapshot "$CONFIG_DIR" "$CHECK_SNAP"
    python3 - "$CHECK_SNAP" <<'PYEOF'
import json, sys
snap = json.load(open(sys.argv[1]))
if not any(p["reusable"] for p in snap["profiles"]):
    sys.exit("Sandbox does not have a reusable authenticated chromedp profile (Cookies + valid .meta.json). Complete Step 1 visible login first.")
if snap["generation"] < 1:
    sys.exit("Sandbox tokens.env has generation 0. Complete Step 1 visible login first.")
PYEOF
    rm -f "$CHECK_SNAP"

    if [ "$NATURAL_EXPIRY" -eq 0 ]; then
        tamper_provider_tokens "$CONFIG_DIR" "$FAULT_PROVIDERS"
    fi

    BEFORE_SNAPSHOT="$SANDBOX/before-snapshot.json"
    capture_snapshot "$CONFIG_DIR" "$BEFORE_SNAPSHOT"
    AUTH_LOG_OFFSET=0
    [ -f "$CONFIG_DIR/auth-helper.log" ] && AUTH_LOG_OFFSET="$(stat -c '%s' "$CONFIG_DIR/auth-helper.log")"
    INVOC_LOG_OFFSET=0
    [ -f "$CONFIG_DIR/harness-invocations.log" ] && INVOC_LOG_OFFSET="$(stat -c '%s' "$CONFIG_DIR/harness-invocations.log")"
    GATE_MODE="defer-auto"
else
    SANDBOX="$(create_bootstrap_sandbox)"
    CONFIG_DIR="$SANDBOX/config"
    GATE_MODE="passthrough"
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
    local after_snap="$SANDBOX/after-snapshot.json"
    capture_snapshot "$CONFIG_DIR" "$after_snap"

    echo
    echo "================================================================"
    echo "LazyTeams isolated headless-recovery session ended (exit=$rc, interrupted=$INTERRUPTED)"
    echo "Sandbox preserved at: $SANDBOX"
    print_after_report "$CONFIG_DIR" "$BEFORE_SNAPSHOT" "$after_snap" "$AUTH_LOG_OFFSET" "$INVOC_LOG_OFFSET" "$MODE"
    if [ -f "$CONFIG_DIR/auth-helper.log" ]; then
        echo "  Auth helper diagnostic log: $CONFIG_DIR/auth-helper.log"
    fi
    if [ -f "$CONFIG_DIR/harness-invocations.log" ]; then
        echo "  Harness invocations log:    $CONFIG_DIR/harness-invocations.log"
    fi
    if [ -n "$remaining" ]; then
        echo "  WARNING: sandbox processes still running: $(echo "$remaining" | tr '\n' ' ')" >&2
    else
        echo "  Orphan sandbox processes:   0"
    fi
    echo
    if [ "$MODE" = "bootstrap" ]; then
        echo "Next step (Step 2 — inject controlled 401 failure & test Ctrl+L headless recovery):"
        echo "  $0 --test \"$SANDBOX\""
        echo "  (Optional: add --fault edu or --fault notif or --fault graph,edu)"
    else
        echo "To re-run Step 2 on this sandbox (re-injecting a controlled 401):"
        echo "  $0 --test \"$SANDBOX\" --fault \"$FAULT_PROVIDERS\""
        echo "To test real natural expiration (>60 min later, without tampering):"
        echo "  $0 --test \"$SANDBOX\" --natural"
    fi
    echo
    echo "To securely remove this sandbox when finished:"
    echo "  $0 --clean \"$SANDBOX\""
    echo "================================================================"
}

trap on_signal INT TERM HUP
trap on_exit EXIT

prepare_isolated_env "$CONFIG_DIR" "$GATE_MODE"

echo "================================================================"
echo "LazyTeams v0.2.0-dev — Isolated Manual Headless Recovery Test"
echo "================================================================"
echo "  Sandbox:        $SANDBOX (mode 0700)"
echo "  Config dir:     $CONFIG_DIR (isolated from ~/.config/lazyteams*)"
echo "  TUI binary:     $TUI_BIN (unmodified, invoked via $SANDBOX/bin/lazyteams)"
echo "  Auth helper:    $AUTH_BIN (unmodified, gated via $SANDBOX/bin/lazyteams-auth)"
echo "  Auth engine:    $LAZYTEAMS_AUTH_ENGINE"
echo "  Harness gate:   $GATE_MODE"
echo

if [ "$MODE" = "bootstrap" ]; then
    echo "STEP 1 — Bootstrap real Chromium SSO session inside the sandbox:"
    echo "  1. TUI opens with no credentials ('Not signed in — press [Ctrl+L] to sign in')."
    echo "  2. Press Ctrl+L -> Enter on 'Sign in / Re-authenticate (visible browser)'."
    echo "  3. Complete real Microsoft login + MFA in the visible sandbox Chrome window."
    echo "  4. Confirm Teams/DMs/Activity/Assignments load normally, then press q to exit."
    echo "  5. Then run Step 2 (--test) printed on exit."
else
    echo "STEP 2 — State BEFORE Ctrl+L:"
    print_before_summary "$BEFORE_SNAPSHOT" "test" "$FAULT_PROVIDERS" "$NATURAL_EXPIRY"
    echo
    echo "What to observe BEFORE pressing Ctrl+L:"
    echo "  1. TUI sends the faulted credential to real Microsoft -> HTTP 401."
    echo "  2. Automatic renewal is intercepted by the sandbox wrapper (NOT repaired)."
    echo "  3. Top bar shows: ⚠ Token renewal failed — press [Ctrl+L]"
    echo "  4. Faulted area fails to load (e.g. graph -> no Teams/DMs, Offline; edu -> Assignments error)."
    echo "  5. Press Ctrl+L and confirm:"
    echo "       - Engine:         chromedp (default)"
    echo "       - Silent renewal: Available  (green — SSO session is reusable)"
    echo "       - Credentials:    Partial (<faulted> unavailable)"
    echo
    echo "Action to perform:"
    echo "  6. In the Ctrl+L menu, press Down to select 'Renew tokens silently (headless)' and press Enter."
    echo
    echo "What to observe AFTER Ctrl+L:"
    echo "  7. NO visible Chrome window opens."
    echo "  8. Progress spinner runs, then error banner disappears."
    echo "  9. Faulted functionality recovers LIVE without restarting TUI or visible login."
    echo "     (If Microsoft requires MFA/login, TUI must report 'Sign-in / MFA required', NOT success.)"
    echo " 10. Press q to exit and review the automated AFTER verification report."
fi
echo "================================================================"
echo

set +e
"$SANDBOX/bin/lazyteams" --debug
TUI_RC=$?
set -e
exit "$TUI_RC"
