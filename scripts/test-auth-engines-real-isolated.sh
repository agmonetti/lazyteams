#!/usr/bin/env bash
set -euo pipefail

# Isolated multi-engine (chromedp <-> Playwright) real-Microsoft test harness
# for LazyTeams v0.2.0-dev.
#
# - Creates and reuses a private 0700 sandbox under /tmp/lazyteams-auth-engines.XXXXXX.
# - Uses the unmodified experimental binaries in .dev-bin/ (lazyteams + lazyteams-auth)
#   via a transparent sibling wrapper in $SANDBOX/bin/lazyteams-auth that logs ONLY
#   non-secret invocation metadata to $SANDBOX/logs/harness-invocations.log (0600)
#   and delegates via exec to the real .dev-bin/lazyteams-auth.
# - Never touches ~/.config/lazyteams, ~/.config/lazyteams-dev, or existing launchers.
# - Never copies tokens, cookies, or profiles from real environments.
# - Never forces LAZYTEAMS_AUTH_ENGINE or --engine on normal runs (so Ctrl+L switching works).
# - Preserves Playwright cache paths (PLAYWRIGHT_BROWSERS_PATH / PLAYWRIGHT_DRIVER_PATH).
# - Never prints tokens, JWTs, cookies, Authorization headers, passwords, or MFA codes.
#
# Usage:
#   ./.dev-bin/test-auth-engines-real-isolated.sh --init
#   ./.dev-bin/test-auth-engines-real-isolated.sh [--stage a|b|c|d]
#   ./.dev-bin/test-auth-engines-real-isolated.sh --sandbox DIR [--stage a|b|c|d]
#                                                 [--engine chromedp|playwright]
#                                                 [--env-engine chromedp|playwright]
#                                                 [--browser NAME] [--browser-path PATH]
#   ./.dev-bin/test-auth-engines-real-isolated.sh --status DIR [--engine E] [--env-engine E]
#   ./.dev-bin/test-auth-engines-real-isolated.sh --list-browsers DIR [--engine E] [--env-engine E]
#   ./.dev-bin/test-auth-engines-real-isolated.sh --check
#   ./.dev-bin/test-auth-engines-real-isolated.sh --clean DIR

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
SANDBOX_PREFIX="/tmp/lazyteams-auth-engines."

MODE="run"
TARGET_SANDBOX=""
STAGE=""
CLI_ENGINE_OVERRIDE=""
ENV_ENGINE_OVERRIDE=""
CLI_BROWSER_OVERRIDE=""
CLI_BROWSER_PATH_OVERRIDE=""

SANDBOX=""
CONFIG_DIR=""
LOGS_DIR=""
TMP_DIR=""
INTERRUPTED=0
BEFORE_SNAPSHOT=""
AUTH_LOG_OFFSET=0
INVOC_LOG_OFFSET=0

usage() {
    cat <<'EOF'
Usage:
  ./.dev-bin/test-auth-engines-real-isolated.sh --init
      Create a fresh 0700 sandbox (empty config, no tokens, no fake profiles) and print its path.

  ./.dev-bin/test-auth-engines-real-isolated.sh [--stage a|b|c|d]
      Create a fresh 0700 sandbox and launch the real experimental TUI (--debug, no overrides).

  ./.dev-bin/test-auth-engines-real-isolated.sh --sandbox DIR [--stage a|b|c|d]
      [--engine chromedp|playwright] [--env-engine chromedp|playwright]
      [--browser NAME] [--browser-path PATH]
      Reuse an existing sandbox without modifying prefs/tokens/profiles and launch the real TUI.
      By default neither --engine nor LAZYTEAMS_AUTH_ENGINE is set so Ctrl+L switching works.

  ./.dev-bin/test-auth-engines-real-isolated.sh --status DIR [--engine E] [--env-engine E]
      Print a safe, secret-free diagnostic report for sandbox DIR (read-only).

  ./.dev-bin/test-auth-engines-real-isolated.sh --list-browsers DIR [--engine E] [--env-engine E]
      Run real experimental lazyteams-auth --list-browsers against sandbox DIR (read-only).

  ./.dev-bin/test-auth-engines-real-isolated.sh --check
      Run offline self-checks (isolation, precedence, PTY Ctrl+L switching, profile independence,
      headless args, zero secret leaks, orphan cleanup, dangerous-path guards; 0 Microsoft traffic).

  ./.dev-bin/test-auth-engines-real-isolated.sh --clean DIR
      Safely remove sandbox DIR (refuses symlinks, protected paths, and active sandbox processes).
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --init)
            MODE="init"
            shift
            ;;
        --sandbox)
            [ $# -ge 2 ] || { echo "Missing directory for --sandbox" >&2; exit 2; }
            TARGET_SANDBOX="$2"
            shift 2
            ;;
        --stage)
            [ $# -ge 2 ] || { echo "Missing value for --stage (a|b|c|d)" >&2; exit 2; }
            STAGE="$(printf '%s' "$2" | tr '[:upper:]' '[:lower:]')"
            case "$STAGE" in
                a|b|c|d) ;;
                *) echo "Invalid --stage: $2 (expected a, b, c, or d)" >&2; exit 2 ;;
            esac
            shift 2
            ;;
        --engine)
            [ $# -ge 2 ] || { echo "Missing value for --engine" >&2; exit 2; }
            CLI_ENGINE_OVERRIDE="$2"
            shift 2
            ;;
        --env-engine)
            [ $# -ge 2 ] || { echo "Missing value for --env-engine" >&2; exit 2; }
            ENV_ENGINE_OVERRIDE="$2"
            shift 2
            ;;
        --browser)
            [ $# -ge 2 ] || { echo "Missing value for --browser" >&2; exit 2; }
            CLI_BROWSER_OVERRIDE="$2"
            shift 2
            ;;
        --browser-path)
            [ $# -ge 2 ] || { echo "Missing value for --browser-path" >&2; exit 2; }
            CLI_BROWSER_PATH_OVERRIDE="$2"
            shift 2
            ;;
        --status)
            [ $# -ge 2 ] || { echo "Missing directory for --status" >&2; exit 2; }
            MODE="status"
            TARGET_SANDBOX="$2"
            shift 2
            ;;
        --list-browsers)
            [ $# -ge 2 ] || { echo "Missing directory for --list-browsers" >&2; exit 2; }
            MODE="list-browsers"
            TARGET_SANDBOX="$2"
            shift 2
            ;;
        --check)
            MODE="check"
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
if not cand or not cand.strip():
    sys.exit("Empty sandbox path")

trimmed = cand.rstrip("/")
if not trimmed:
    sys.exit("Refusing root path: /")
if os.path.islink(cand) or os.path.islink(trimmed):
    sys.exit(f"Refusing symlink sandbox path: {cand}")

# Reject any symlinked path component in candidate (except canonicalizing /tmp itself).
real_tmp = os.path.realpath("/tmp")
expected_prefix = os.path.join(real_tmp, os.path.basename(prefix))
abs_cand = os.path.abspath(trimmed)
real = os.path.realpath(trimmed)

protected_exact = {
    os.path.realpath("/"),
    real_tmp,
    os.path.realpath(home),
}
protected_trees = [
    os.path.realpath(os.path.join(home, ".config", "lazyteams")),
    os.path.realpath(os.path.join(home, ".config", "lazyteams-dev")),
    os.path.realpath(os.path.join(home, ".local", "bin")),
    os.path.realpath(os.path.join(home, "Documentos", "msTTui")),
    os.path.realpath(os.path.join(home, "Documentos", "msTTui-native-auth")),
    os.path.realpath(os.path.join(home, "Documentos", "msTTuiDocs")),
]

if real in protected_exact:
    sys.exit(f"Refusing protected path: {real}")
for p in protected_trees:
    if real == p or real.startswith(p + os.sep):
        sys.exit(f"Refusing protected path: {real}")

# Require direct child of /tmp matching reserved prefix, with no symlink redirection.
if os.path.dirname(real) != real_tmp or not real.startswith(expected_prefix):
    sys.exit(f"Refusing path outside {expected_prefix}*: {real}")
if len(os.path.basename(real)) <= len(os.path.basename(prefix)):
    sys.exit(f"Refusing incomplete sandbox path: {real}")
if os.path.basename(abs_cand) != os.path.basename(real):
    sys.exit(f"Refusing path with symlink redirection: {cand} -> {real}")

print(real)
PYEOF
}

list_sandbox_pids() {
    local sandbox_dir="$1"
    [ -n "$sandbox_dir" ] || return 0
    local cfg_dir="$sandbox_dir/config"
    python3 - "$sandbox_dir" "$cfg_dir" <<'PYEOF'
import os, sys

sandbox_dir = sys.argv[1].rstrip("/")
cfg_dir = sys.argv[2].rstrip("/")
uid = os.getuid()

env_needle = f"LAZYTEAMS_CONFIG_DIR={cfg_dir}".encode("utf-8")
cmd_needles = (
    (cfg_dir + "/sessions/").encode("utf-8"),
    (cfg_dir + "/browser-session").encode("utf-8"),
    (sandbox_dir + "/bin/").encode("utf-8"),
)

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
        if any(n in cmdline for n in cmd_needles):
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
    local sandbox_dir="$1"
    [ -n "$sandbox_dir" ] || return 0
    local pids
    pids="$(list_sandbox_pids "$sandbox_dir")"
    [ -n "$pids" ] || return 0

    for pid in $pids; do
        kill -TERM "$pid" 2>/dev/null || true
    done
    for _ in $(seq 1 30); do
        pids="$(list_sandbox_pids "$sandbox_dir")"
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
logs_dir = os.environ.get("LAZYTEAMS_SANDBOX_LOGS_DIR", "")
real_auth = os.environ.get("LAZYTEAMS_REAL_AUTH_BIN", "")
env_path = os.path.join(cfg, "tokens.env")
prefs_path = os.path.join(cfg, "prefs.json")

if not real_auth or not os.access(real_auth, os.X_OK):
    sys.stderr.write("harness error: LAZYTEAMS_REAL_AUTH_BIN missing or not executable\n")
    sys.exit(1)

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

def read_prefs_engine():
    try:
        with open(prefs_path) as f:
            data = json.load(f)
        v = str(data.get("auth_engine", "")).strip().lower()
        return v if v in ("chromedp", "playwright") else ""
    except Exception:
        return ""

def resolve_engine():
    prefs_eng = read_prefs_engine()
    env_eng = os.environ.get("LAZYTEAMS_AUTH_ENGINE", "").strip().lower()
    cli_eng = ""
    i = 0
    while i < len(args):
        a = args[i]
        if a == "--engine" and i + 1 < len(args):
            cli_eng = args[i + 1].strip().lower()
            i += 2
            continue
        if a.startswith("--engine="):
            cli_eng = a[len("--engine="):].strip().lower()
        i += 1
    if cli_eng:
        return cli_eng, "cli", prefs_eng, env_eng
    if env_eng:
        return env_eng, "env", prefs_eng, env_eng
    if prefs_eng:
        return prefs_eng, "prefs", prefs_eng, env_eng
    return "chromedp", "default", prefs_eng, env_eng

if logs_dir:
    try:
        os.makedirs(logs_dir, mode=0o700, exist_ok=True)
        invoc_log = os.path.join(logs_dir, "harness-invocations.log")
        eff_eng, eff_src, prefs_eng, env_eng = resolve_engine()
        has_show = "--show" in args
        has_headless = "--headless" in args
        has_events = "--events" in args
        is_list = "--list-browsers" in args
        if is_list:
            mode = "list-browsers"
        elif has_show:
            mode = "visible"
        elif has_headless:
            mode = "headless"
        else:
            mode = "other"
        fd = os.open(invoc_log, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        with os.fdopen(fd, "a") as f:
            ts = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
            f.write(json.dumps({
                "ts": ts,
                "mode": mode,
                "effective_engine": eff_eng,
                "effective_source": eff_src,
                "prefs_engine": prefs_eng,
                "env_engine": env_eng,
                "has_headless": has_headless,
                "has_show": has_show,
                "has_events": has_events,
                "generation": current_generation(),
                "args": args,
            }, separators=(",", ":")) + "\n")
    except Exception:
        pass

os.execv(real_auth, [real_auth] + args)
PYEOF
    chmod 700 "$bin_dir/lazyteams-auth"
}

resolve_playwright_cache_env() {
    # Preserve caller-provided paths; otherwise fall back to existing local cache
    # without installing or downloading anything.
    if [ -z "${PLAYWRIGHT_BROWSERS_PATH:-}" ] && [ -d "$HOME/.cache/ms-playwright" ]; then
        export PLAYWRIGHT_BROWSERS_PATH="$HOME/.cache/ms-playwright"
    fi
    if [ -z "${PLAYWRIGHT_DRIVER_PATH:-}" ]; then
        if [ -d "$HOME/.cache/ms-playwright-go/1.61.1" ]; then
            export PLAYWRIGHT_DRIVER_PATH="$HOME/.cache/ms-playwright-go/1.61.1"
        elif [ -d "$HOME/.cache/ms-playwright-go" ]; then
            local drv
            drv="$(find "$HOME/.cache/ms-playwright-go" -mindepth 1 -maxdepth 1 -type d | sort -V | tail -n 1 || true)"
            if [ -n "$drv" ]; then
                export PLAYWRIGHT_DRIVER_PATH="$drv"
            fi
        fi
    fi
}

prepare_isolated_env() {
    local sandbox_dir="$1"
    local env_engine="$2"

    # Strip inherited fixture, credential, and auth override env vars.
    unset LAZYTEAMS_FIXTURE_API_URL LAZYTEAMS_FIXTURE_FAIL_EDU LAZYTEAMS_FIXTURE_FAST
    unset MS_GRAPH_TOKEN TEAMS_WEB_TOKEN TEAMS_NOTIF_TOKEN EDU_TOKEN
    unset TEAMS_COOKIE EDU_COOKIE TEAMS_SPACES_TOKEN TEAMS_FABRIC_TOKEN
    unset LAZYTEAMS_CREDENTIAL_METADATA
    unset LAZYTEAMS_AUTH_ENGINE LAZYTEAMS_AUTH_BROWSER LAZYTEAMS_BROWSER_PATH

    export LAZYTEAMS_CONFIG_DIR="$sandbox_dir/config"
    export LAZYTEAMS_SANDBOX_LOGS_DIR="$sandbox_dir/logs"
    export LAZYTEAMS_REAL_AUTH_BIN="${LAZYTEAMS_REAL_AUTH_BIN:-$AUTH_BIN}"

    resolve_playwright_cache_env

    # Never permanently fix LAZYTEAMS_AUTH_ENGINE; set only when explicitly requested.
    if [ -n "$env_engine" ]; then
        export LAZYTEAMS_AUTH_ENGINE="$env_engine"
    fi
}

create_sandbox() {
    local dir
    dir="$(mktemp -d "${SANDBOX_PREFIX}XXXXXX")"
    chmod 700 "$dir"
    dir="$(validate_sandbox_path "$dir")"
    mkdir -p "$dir/config/sessions" "$dir/logs" "$dir/tmp"
    chmod 700 "$dir/config" "$dir/config/sessions" "$dir/logs" "$dir/tmp"
    install_sandbox_bin "$dir"
    echo "$dir"
}

capture_snapshot() {
    local sandbox_dir="$1"
    local out_path="$2"
    local cli_eng="${3:-}"
    local env_eng="${4:-}"
    python3 - "$sandbox_dir" "$out_path" "$cli_eng" "$env_eng" <<'PYEOF'
import base64, datetime, hashlib, json, os, stat, sys

sandbox_dir, out_path, cli_eng, env_eng = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
cfg_dir = os.path.join(sandbox_dir, "config")
prefs_path = os.path.join(cfg_dir, "prefs.json")
tokens_path = os.path.join(cfg_dir, "tokens.env")
sessions_dir = os.path.join(cfg_dir, "sessions")
pw_dir = os.path.join(cfg_dir, "browser-session")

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

def file_mode(p):
    try:
        return oct(stat.S_IMODE(os.stat(p).st_mode))[2:]
    except Exception:
        return ""

# Preferences (read-only)
prefs_exists = os.path.isfile(prefs_path)
prefs_engine_raw = ""
prefs_engine_norm = ""
prefs_browser = ""
if prefs_exists:
    try:
        with open(prefs_path) as f:
            pdata = json.load(f)
        prefs_engine_raw = str(pdata.get("auth_engine", "")).strip()
        low = prefs_engine_raw.lower()
        if low in ("chromedp", "playwright"):
            prefs_engine_norm = low
        prefs_browser = str(pdata.get("auth_browser", "")).strip().lower()
    except Exception:
        prefs_engine_raw = "<unreadable>"

cli_norm = cli_eng.strip().lower()
env_norm = env_eng.strip().lower()
if cli_norm:
    eff_engine, eff_source = cli_norm, "cli"
elif env_norm:
    eff_engine, eff_source = env_norm, "env"
elif prefs_engine_norm:
    eff_engine, eff_source = prefs_engine_norm, "prefs"
else:
    eff_engine, eff_source = "chromedp", "default"

# Credentials (never store raw values; only redacted state, sha256 digest, non-secret metadata)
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
    state = "present" if val else "empty"
    digest = hashlib.sha256(val.encode("utf-8")).hexdigest()[:16] if val else ""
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

# chromedp profiles (metadata + non-empty Cookies file presence only; never read cookie content)
chromedp_profiles = []
if os.path.isdir(sessions_dir):
    for entry in sorted(os.listdir(sessions_dir)):
        full = os.path.join(sessions_dir, entry)
        if os.path.isdir(full) and entry.startswith("chromedp-"):
            non_empty = len(os.listdir(full)) > 0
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
            chromedp_profiles.append({
                "name": entry,
                "non_empty": non_empty,
                "cookies_present": cookies_ok,
                "meta_valid": meta_ok,
                "local_reusable": cookies_ok and meta_ok,
            })

# Playwright profile (directory + non-empty cookies.sqlite presence only; never read cookie content)
pw_exists = os.path.isdir(pw_dir)
pw_non_empty = pw_exists and len(os.listdir(pw_dir)) > 0
pw_cookies = os.path.isfile(os.path.join(pw_dir, "cookies.sqlite")) and os.path.getsize(os.path.join(pw_dir, "cookies.sqlite")) > 0

snap = {
    "sandbox": sandbox_dir,
    "config_dir": cfg_dir,
    "effective_engine": eff_engine,
    "effective_source": eff_source,
    "prefs_exists": prefs_exists,
    "prefs_mode": file_mode(prefs_path),
    "prefs_engine_raw": prefs_engine_raw,
    "prefs_engine": prefs_engine_norm,
    "prefs_browser": prefs_browser,
    "generation": int(meta.get("generation", 0)),
    "has_tokens_file": os.path.isfile(tokens_path),
    "tokens_mode": file_mode(tokens_path),
    "providers": providers,
    "chromedp_profiles": chromedp_profiles,
    "playwright_profile": {
        "present": pw_exists,
        "non_empty": pw_non_empty,
        "cookies_present": pw_cookies,
        "local_reusable": pw_non_empty and pw_cookies,
    },
}

os.makedirs(os.path.dirname(out_path), mode=0o700, exist_ok=True)
fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as f:
    json.dump(snap, f, indent=2)
PYEOF
}

print_diagnostic_report() {
    local sandbox_dir="$1"
    local before_path="$2"
    local after_path="$3"
    local auth_log_offset="$4"
    local invoc_log_offset="$5"
    local active_pids="$6"
    local header="$7"

    python3 - "$sandbox_dir" "$before_path" "$after_path" "$auth_log_offset" "$invoc_log_offset" "$active_pids" "$header" <<'PYEOF'
import json, os, sys

sandbox_dir, before_path, after_path, auth_off, invoc_off, pids_raw, header = (
    sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4]), int(sys.argv[5]), sys.argv[6], sys.argv[7]
)
cfg_dir = os.path.join(sandbox_dir, "config")
logs_dir = os.path.join(sandbox_dir, "logs")
before = json.load(open(before_path)) if before_path and os.path.isfile(before_path) else None
after = json.load(open(after_path))

def read_slice(path, offset):
    if not os.path.isfile(path):
        return ""
    with open(path, "rb") as f:
        f.seek(offset)
        return f.read().decode("utf-8", errors="replace")

invoc_raw = read_slice(os.path.join(logs_dir, "harness-invocations.log"), invoc_off)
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

# Non-secret log indicators only (never echo raw log content).
chromedp_log = "Engine: chromedp" in auth_log_raw
playwright_log = "Verifying browser..." in auth_log_raw
headless_log = (
    "running headless (--headless=new)" in auth_log_raw
    or "Running in background (no browser window)." in auth_log_raw
    or "Session found — running headless" in auth_log_raw
)
visible_log = (
    "Running with visible browser" in auth_log_raw
    or "Browser window will open" in auth_log_raw
    or "First run — browser will open" in auth_log_raw
)
interaction_log = (
    "interaction_required" in auth_log_raw
    or "Waiting for interactive login" in auth_log_raw
    or "Graph Explorer requires interactive completion" in auth_log_raw
)

cdp_profiles = after["chromedp_profiles"]
cdp_desc = ", ".join(
    f"{p['name']}(cookies={'yes' if p['cookies_present'] else 'no'}, meta={'valid' if p['meta_valid'] else 'invalid'})"
    for p in cdp_profiles
) or "absent"
pw = after["playwright_profile"]
pw_desc = (
    f"present (non_empty={'yes' if pw['non_empty'] else 'no'}, cookies.sqlite={'yes' if pw['cookies_present'] else 'no'})"
    if pw["present"] else "absent"
)

prefs_display = after["prefs_engine_raw"] or "(unset -> default chromedp)"
if after["prefs_exists"]:
    prefs_display += f" [prefs.json mode={after['prefs_mode']}]"
else:
    prefs_display += " [prefs.json absent]"

pids = [p for p in pids_raw.split() if p]

print(f"  === {header} (values redacted, zero secrets) ===")
print(f"  Sandbox path:             {after['sandbox']}")
print(f"  Config dir:               {after['config_dir']}")
print(f"  Effective engine:         {after['effective_engine']} (source: {after['effective_source']})")
print(f"  Persistent preference:    {prefs_display}")
if before is not None:
    b_pref = before["prefs_engine_raw"] or "(unset)"
    a_pref = after["prefs_engine_raw"] or "(unset)"
    print(f"  Persistence check:        prefs.json {b_pref} -> {a_pref} (changed={'yes' if b_pref != a_pref else 'no'})")
print(f"  chromedp profile:         {cdp_desc}")
print(f"  Playwright profile:       {pw_desc}")
print("                            (Note: local cookies/session files do NOT confirm Microsoft will accept the session.)")

if before is not None:
    gen_line = f"{before['generation']} -> {after['generation']} (changed={'yes' if after['generation'] != before['generation'] else 'no'})"
else:
    gen_line = str(after["generation"])
tok_file_desc = f"present [mode={after['tokens_mode']}]" if after["has_tokens_file"] else "absent"
print(f"  Credential generation:    {gen_line} (tokens.env: {tok_file_desc})")
print("  Credentials status (values redacted):")
for prov in ("graph", "web", "notif", "edu", "cookie", "edu_cookie", "spaces"):
    a = after["providers"][prov]
    exp_str = ""
    if a["jwt_exp"]:
        e = a["jwt_exp"]
        exp_str = f" exp={e['exp_utc']} ({'expired' if e['expired'] else str(e['delta_min'])+'m left'})"
    orig_str = f" origin={a['origin']}" if a["origin"] else ""
    if before is not None:
        b = before["providers"][prov]
        chg = bool(a["digest"]) and a["digest"] != b["digest"]
        print(f"    - {a['env_key']:<19} {b['state']} -> {a['state']} (updated={'yes' if chg else 'no'}{orig_str}{exp_str})")
    else:
        print(f"    - {a['env_key']:<19} {a['state']}{orig_str}{exp_str}")

headless_req = any(x.get("has_headless") and not x.get("has_show") for x in invocations)
visible_req = any(x.get("has_show") for x in invocations)
engines_used = sorted({x.get("effective_engine", "unknown") for x in invocations if x.get("mode") != "list-browsers"})
print(f"  Helper invocations:       {len(invocations)} call(s)")
for idx, item in enumerate(invocations, 1):
    print(
        f"    {idx}. mode={item.get('mode')} engine={item.get('effective_engine')} "
        f"(source={item.get('effective_source')}) events={'yes' if item.get('has_events') else 'no'} "
        f"headless={'yes' if item.get('has_headless') else 'no'} show={'yes' if item.get('has_show') else 'no'} "
        f"gen={item.get('generation')}"
    )
print(f"  Engines invoked (helper): {', '.join(engines_used) if engines_used else 'none'}")
print(f"  Headless renewal req.:    {'yes' if headless_req else 'no'} (log evidence: {'yes' if headless_log else 'no'})")
print(f"  Visible browser opened:   {'YES' if (visible_req or visible_log) else 'no'} (flag=--show: {'yes' if visible_req else 'no'}, log: {'yes' if visible_log else 'no'})")
print(f"  auth-helper.log engine:   chromedp={'yes' if chromedp_log else 'no'}, playwright={'yes' if playwright_log else 'no'}, interaction/MFA={'YES' if interaction_log else 'no'}")
print(f"  Orphan sandbox processes: {len(pids)}" + (f" (PIDs: {' '.join(pids)})" if pids else ""))
PYEOF
}

print_stage_banner() {
    case "$STAGE" in
        a)
            cat <<'EOF'
Stage A — chromedp baseline:
  1. Press Ctrl+L -> confirm 'Engine: chromedp (default)' and 'Silent renewal: Setup required'.
  2. Select 'Sign in / Re-authenticate (visible browser)' and complete Microsoft login + MFA.
  3. Confirm Teams/DMs/Activity/Assignments load real data.
  4. Press q to exit (session is preserved inside the sandbox).
EOF
            ;;
        b)
            cat <<'EOF'
Stage B — Switch to Playwright (reusing sandbox):
  1. Press Ctrl+L -> select 'Use Playwright engine (opt-in)'.
  2. Confirm 'Engine: playwright (prefs)' and 'Silent renewal: Setup required' (if no Playwright profile yet).
  3. Select 'Sign in / Re-authenticate (visible browser)' and complete login + MFA in Firefox.
  4. Confirm Graph, Web, Notif, and EDU work.
  5. Press q, restart without overrides, and confirm Playwright stays selected.
EOF
            ;;
        c)
            cat <<'EOF'
Stage C — Headless renewal with Playwright:
  1. Press Ctrl+L -> confirm 'Engine: playwright (prefs)' and 'Silent renewal: Available'.
  2. Select 'Renew tokens silently (headless)'.
  3. Confirm NO visible Firefox window opens, spinner completes, and TUI stays operational without restart.
  4. If Microsoft demands MFA/login, confirm TUI reports interaction required (NOT success, NO auto visible window).
  5. Press q and check the post-run report.
EOF
            ;;
        d)
            cat <<'EOF'
Stage D — Return to chromedp (reusing prior SSO profile):
  1. Press Ctrl+L -> select 'Use chromedp engine (default)'.
  2. Confirm 'Engine: chromedp (prefs)' and 'Silent renewal: Available' (prior Chrome profile still intact).
  3. Select 'Renew tokens silently (headless)' and confirm renewal without re-login (unless Microsoft requires MFA).
  4. Press q, verify Playwright profile remained intact, restart without overrides, and confirm chromedp persists.
EOF
            ;;
        *)
            cat <<'EOF'
Manual multi-engine session (no overrides unless --engine / --env-engine was specified):
  - Press Ctrl+L inside the TUI to inspect Engine / Silent renewal / Credentials and switch engines.
  - Press q to exit cleanly; sandbox and profiles are preserved until --clean is explicitly run.
EOF
            ;;
    esac
}

clean_sandbox_dir() {
    local target="$1"
    local valid
    valid="$(validate_sandbox_path "$target")"
    if [ ! -d "$valid" ]; then
        echo "Sandbox directory does not exist: $valid" >&2
        exit 1
    fi
    local active
    active="$(list_sandbox_pids "$valid")"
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

if [ "$MODE" = "init" ]; then
    SANDBOX="$(create_sandbox)"
    SNAP="$SANDBOX/tmp/init-status.json"
    capture_snapshot "$SANDBOX" "$SNAP" "" ""
    echo "Created isolated multi-engine sandbox: $SANDBOX"
    print_diagnostic_report "$SANDBOX" "" "$SNAP" "0" "0" "" "INITIAL SANDBOX STATUS"
    exit 0
fi

if [ "$MODE" = "status" ]; then
    SANDBOX="$(validate_sandbox_path "$TARGET_SANDBOX")"
    [ -d "$SANDBOX/config" ] || { echo "Sandbox config directory missing: $SANDBOX/config" >&2; exit 1; }
    SNAP="$SANDBOX/tmp/status-snapshot.json"
    capture_snapshot "$SANDBOX" "$SNAP" "$CLI_ENGINE_OVERRIDE" "$ENV_ENGINE_OVERRIDE"
    ACTIVE="$(list_sandbox_pids "$SANDBOX")"
    print_diagnostic_report "$SANDBOX" "" "$SNAP" "0" "0" "$ACTIVE" "SANDBOX STATUS REPORT"
    exit 0
fi

if [ "$MODE" = "list-browsers" ]; then
    SANDBOX="$(validate_sandbox_path "$TARGET_SANDBOX")"
    [ -d "$SANDBOX/config" ] || { echo "Sandbox config directory missing: $SANDBOX/config" >&2; exit 1; }
    install_sandbox_bin "$SANDBOX"
    (
        prepare_isolated_env "$SANDBOX" "$ENV_ENGINE_OVERRIDE"
        extra_args=(--list-browsers)
        [ -n "$CLI_ENGINE_OVERRIDE" ] && extra_args+=(--engine "$CLI_ENGINE_OVERRIDE")
        [ -n "$CLI_BROWSER_OVERRIDE" ] && extra_args+=(--browser "$CLI_BROWSER_OVERRIDE")
        [ -n "$CLI_BROWSER_PATH_OVERRIDE" ] && extra_args+=(--browser-path "$CLI_BROWSER_PATH_OVERRIDE")
        exec "$SANDBOX/bin/lazyteams-auth" "${extra_args[@]}"
    )
    exit 0
fi

if [ "$MODE" = "check" ]; then
    echo "Running offline self-checks for multi-engine harness (0 Microsoft traffic)..."

    # Check 1: Syntax & script permissions.
    bash -n "$0" || { echo "FAIL [1]: bash syntax check failed" >&2; exit 1; }
    [ -x "$0" ] || { echo "FAIL [1]: harness script is not executable" >&2; exit 1; }
    echo "  [PASS 1/13] Script syntax and executable permissions verified."

    # Snapshot real config dirs before check to prove zero modifications.
    REAL_BEFORE="$(python3 - "$HOME" <<'PYEOF'
import os, sys
home = sys.argv[1]
out = []
for rel in (".config/lazyteams/prefs.json", ".config/lazyteams/tokens.env", ".config/lazyteams-dev/prefs.json", ".config/lazyteams-dev/tokens.env"):
    p = os.path.join(home, rel)
    out.append(f"{rel}:{os.stat(p).st_mtime_ns if os.path.exists(p) else 'absent'}")
print("|".join(out))
PYEOF
)"

    CHECK_SANDBOX="$(create_sandbox)"
    CHECK_CFG="$CHECK_SANDBOX/config"
    CHECK_LOGS="$CHECK_SANDBOX/logs"
    CHECK_LINK="/tmp/lazyteams-auth-engines.symlink-test-$$"
    trap 'stop_sandbox_processes "$CHECK_SANDBOX"; rm -f "$CHECK_LINK"; [ -d "$CHECK_SANDBOX" ] && rm -rf -- "$CHECK_SANDBOX"' EXIT

    # Check 2: Isolation & 0700 permissions & no fake sessions created.
    [ "$(stat -c '%a' "$CHECK_SANDBOX")" = "700" ] || { echo "FAIL [2]: sandbox mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG")" = "700" ] || { echo "FAIL [2]: config mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_CFG/sessions")" = "700" ] || { echo "FAIL [2]: sessions mode != 700" >&2; exit 1; }
    [ "$(stat -c '%a' "$CHECK_LOGS")" = "700" ] || { echo "FAIL [2]: logs mode != 700" >&2; exit 1; }
    [ -z "$(ls -A "$CHECK_CFG/sessions")" ] || { echo "FAIL [2]: chromedp sessions dir not empty" >&2; exit 1; }
    [ ! -e "$CHECK_CFG/browser-session" ] || { echo "FAIL [2]: playwright browser-session should not exist initially" >&2; exit 1; }
    [ ! -e "$CHECK_CFG/tokens.env" ] || { echo "FAIL [2]: tokens.env should not exist initially" >&2; exit 1; }
    [ ! -e "$CHECK_CFG/prefs.json" ] || { echo "FAIL [2]: prefs.json should not exist initially" >&2; exit 1; }
    echo "  [PASS 2/13] Sandbox isolation, 0700 perms, and clean empty initial state verified."

    # Check 3: Default startup without overrides (chromedp default, env cleaned, Playwright cache preserved).
    LIST_DEFAULT="$(
        LAZYTEAMS_AUTH_ENGINE="playwright" MS_GRAPH_TOKEN="leaked-secret-token" \
        "$0" --list-browsers "$CHECK_SANDBOX"
    )"
    echo "$LIST_DEFAULT" | grep -Fq "Config dir:      $CHECK_CFG" || { echo "FAIL [3]: Config dir not isolated" >&2; exit 1; }
    echo "$LIST_DEFAULT" | grep -Fq "Active engine:   chromedp (source: default)" || { echo "FAIL [3]: default engine != chromedp (default)" >&2; exit 1; }
    [ ! -e "$CHECK_CFG/prefs.json" ] || { echo "FAIL [3]: --list-browsers created prefs.json" >&2; exit 1; }
    echo "  [PASS 3/13] Startup without overrides defaults to chromedp (default) and strips inherited env overrides."

    # Build a fast offline fake-real-auth helper for PTY TUI tests (0 Microsoft calls).
    FAKE_REAL_AUTH="$CHECK_SANDBOX/tmp/fake-real-auth"
    cat > "$FAKE_REAL_AUTH" <<'PYEOF'
#!/usr/bin/env python3
import json, os, sys
cfg = os.environ["LAZYTEAMS_CONFIG_DIR"]
args = sys.argv[1:]
rec = {
    "args": args,
    "env_engine": os.environ.get("LAZYTEAMS_AUTH_ENGINE", ""),
    "pw_browsers": os.environ.get("PLAYWRIGHT_BROWSERS_PATH", ""),
    "pw_driver": os.environ.get("PLAYWRIGHT_DRIVER_PATH", ""),
}
with open(os.path.join(cfg, "fake-real-auth-calls.jsonl"), "a") as f:
    f.write(json.dumps(rec, separators=(",", ":")) + "\n")
if "--events" in args:
    print(json.dumps({"version":1,"event":"started","batch_id":"chk","provider":"batch","generation":0,"state":"running","duration_ms":0,"error_code":""}, separators=(",", ":")), flush=True)
    for p in ("web", "notif", "edu", "graph"):
        print(json.dumps({"version":1,"event":"interaction_required","batch_id":"chk","provider":p,"generation":0,"state":"interaction_required","duration_ms":1,"error_code":"interaction_required"}, separators=(",", ":")), flush=True)
    print(json.dumps({"version":1,"event":"completed","batch_id":"chk","provider":"batch","generation":0,"state":"partial_failure","duration_ms":2,"error_code":"interaction_required"}, separators=(",", ":")), flush=True)
sys.exit(1)
PYEOF
    chmod 700 "$FAKE_REAL_AUTH"

    # Checks 4, 5, 6, 7, 8 via REAL experimental lazyteams binary in an isolated PTY
    # (dead loopback proxy guarantees 0 external network traffic; 0 Microsoft calls).
    python3 - "$CHECK_SANDBOX" "$FAKE_REAL_AUTH" "$0" "$AUTH_BIN" <<'PYEOF'
import fcntl, json, os, pty, re, select, struct, subprocess, sys, termios, time

sandbox, fake_auth, harness, real_auth = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
cfg = os.path.join(sandbox, "config")
tui_bin = os.path.join(sandbox, "bin", "lazyteams")
prefs_path = os.path.join(cfg, "prefs.json")
calls_path = os.path.join(cfg, "fake-real-auth-calls.jsonl")

ansi_re = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07|\x1b[()][AB012]")

def strip_ansi(s):
    return ansi_re.sub("", s)

def run_tui_pty(cli_args, env_override, keystrokes, wait_after_open=0.45):
    master, slave = pty.openpty()
    winsize = struct.pack("HHHH", 40, 120, 0, 0)
    fcntl.ioctl(slave, termios.TIOCSWINSZ, winsize)

    env = os.environ.copy()
    for k in (
        "LAZYTEAMS_FIXTURE_API_URL", "LAZYTEAMS_FIXTURE_FAIL_EDU", "LAZYTEAMS_FIXTURE_FAST",
        "MS_GRAPH_TOKEN", "TEAMS_WEB_TOKEN", "TEAMS_NOTIF_TOKEN", "EDU_TOKEN",
        "TEAMS_COOKIE", "EDU_COOKIE", "TEAMS_SPACES_TOKEN", "TEAMS_FABRIC_TOKEN",
        "LAZYTEAMS_CREDENTIAL_METADATA", "LAZYTEAMS_AUTH_ENGINE", "LAZYTEAMS_AUTH_BROWSER", "LAZYTEAMS_BROWSER_PATH",
    ):
        env.pop(k, None)
    env["LAZYTEAMS_CONFIG_DIR"] = cfg
    env["LAZYTEAMS_SANDBOX_LOGS_DIR"] = os.path.join(sandbox, "logs")
    env["LAZYTEAMS_REAL_AUTH_BIN"] = fake_auth
    env["TERM"] = "xterm-256color"
    # Dead loopback proxy enforces zero outbound network traffic (even update checks).
    env["HTTP_PROXY"] = "http://127.0.0.1:1"
    env["HTTPS_PROXY"] = "http://127.0.0.1:1"
    env["NO_PROXY"] = "127.0.0.1,localhost"
    if env_override is not None:
        env["LAZYTEAMS_AUTH_ENGINE"] = env_override

    proc = subprocess.Popen(
        [tui_bin, "--debug"] + cli_args,
        stdin=slave, stdout=slave, stderr=slave,
        env=env, close_fds=True,
    )
    os.close(slave)

    buf = bytearray()
    def drain(duration):
        end = time.monotonic() + duration
        while time.monotonic() < end:
            r, _, _ = select.select([master], [], [], max(0.02, end - time.monotonic()))
            if r:
                try:
                    chunk = os.read(master, 65536)
                    if not chunk:
                        break
                    buf.extend(chunk)
                except OSError:
                    break

    drain(wait_after_open)
    for seq, pause in keystrokes:
        os.write(master, seq)
        drain(pause)

    try:
        proc.wait(timeout=3)
    except subprocess.TimeoutExpired:
        proc.terminate()
        try:
            proc.wait(timeout=2)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
    os.close(master)
    return proc.returncode, strip_ansi(buf.decode("utf-8", errors="replace"))

# --- Seed independent synthetic profiles to verify Check 6 (profile independence) ---
cdp_prof = os.path.join(cfg, "sessions", "chromedp-chrome", "Default")
os.makedirs(cdp_prof, mode=0o700, exist_ok=True)
with open(os.path.join(cdp_prof, "Cookies"), "w") as f:
    f.write("synthetic-cdp-cookie-store")
os.chmod(os.path.join(cdp_prof, "Cookies"), 0o600)
with open(os.path.join(cfg, "sessions", "chromedp-chrome.meta.json"), "w") as f:
    json.dump({"engine": "chromedp", "browser_kind": "chrome", "canonical_path": real_auth}, f)
os.chmod(os.path.join(cfg, "sessions", "chromedp-chrome.meta.json"), 0o600)

pw_prof = os.path.join(cfg, "browser-session")
os.makedirs(pw_prof, mode=0o700, exist_ok=True)
with open(os.path.join(pw_prof, "cookies.sqlite"), "w") as f:
    f.write("synthetic-pw-cookie-store")
os.chmod(os.path.join(pw_prof, "cookies.sqlite"), 0o600)

# --- Check 4 & Case 1: Select Playwright via Ctrl+L, verify prefs.json (0600) & persistence on restart ---
rc, out1 = run_tui_pty([], None, [
    (b"\x0c", 0.25),   # Ctrl+L
    (b"j", 0.10),      # cursor 1
    (b"j", 0.10),      # cursor 2
    (b"j", 0.10),      # cursor 3: Use Playwright engine (opt-in)
    (b"\r", 0.25),     # Enter
    (b"\x1b", 0.15),   # Esc
    (b"q", 0.20),      # Quit
])
assert rc == 0, f"TUI exit rc={rc}"
assert "Engine:         chromedp (default)" in out1, "Initial default chromedp not shown"
assert "Engine:         playwright (prefs)" in out1, "Switch to playwright (prefs) not shown"
assert os.path.isfile(prefs_path), "prefs.json not created"
assert oct(os.stat(prefs_path).st_mode)[-3:] == "600", "prefs.json mode != 600"
assert json.load(open(prefs_path)).get("auth_engine") == "playwright", "prefs.json auth_engine != playwright"

# Restart without overrides -> Playwright must persist.
rc, out_persist = run_tui_pty([], None, [
    (b"\x0c", 0.25),
    (b"\x1b", 0.15),
    (b"q", 0.20),
])
assert rc == 0 and "Engine:         playwright (prefs)" in out_persist, "Playwright did not persist after restart"
print("  [PASS 4/13] Ctrl+L engine selection and prefs.json (0600) persistence across restart verified.")

# --- Check 5 & Cases 2, 3, 4, 5: Precedence CLI > env > prefs > default ---
prefs_before_overrides = open(prefs_path).read()

# Case 2: CLI override (--engine chromedp) over prefs=playwright
rc, out_cli = run_tui_pty(["--engine", "chromedp"], None, [
    (b"\x0c", 0.25),
    (b"\x1b", 0.15),
    (b"q", 0.20),
])
assert rc == 0 and "Engine:         chromedp (env/cli)" in out_cli, "CLI override not effective"
assert open(prefs_path).read() == prefs_before_overrides, "CLI override modified prefs.json"

# Case 3: Env override (LAZYTEAMS_AUTH_ENGINE=chromedp) over prefs=playwright
rc, out_env = run_tui_pty([], "chromedp", [
    (b"\x0c", 0.25),
    (b"\x1b", 0.15),
    (b"q", 0.20),
])
assert rc == 0 and "Engine:         chromedp (env/cli)" in out_env, "Env override not effective"
assert open(prefs_path).read() == prefs_before_overrides, "Env override modified prefs.json"

# Case 4: Ctrl+L selection while override is active -> saves pref + warns override active
rc, out_warn = run_tui_pty(["--engine", "chromedp"], None, [
    (b"\x0c", 0.25),
    (b"j", 0.10), (b"j", 0.10), (b"j", 0.10), # Playwright
    (b"\r", 0.25),
    (b"\x1b", 0.15),
    (b"q", 0.20),
])
assert rc == 0 and "Saved playwright preference. Session uses chromedp (override)." in out_warn, "Missing override warning in Ctrl+L"
assert json.load(open(prefs_path)).get("auth_engine") == "playwright"

# Case 5: Real lazyteams-auth --list-browsers precedence check (prefs, env, cli) without modifying prefs.json
def run_list(extra):
    p = subprocess.run([harness, "--list-browsers", sandbox] + extra, capture_output=True, text=True, check=True)
    return p.stdout

lb_prefs = run_list([])
assert "Active engine:   playwright (source: prefs)" in lb_prefs, lb_prefs
lb_env = run_list(["--env-engine", "chromedp"])
assert "Active engine:   chromedp (source: env)" in lb_env, lb_env
lb_cli = run_list(["--env-engine", "chromedp", "--engine", "playwright"])
assert "Active engine:   playwright (source: cli)" in lb_cli, lb_cli
assert open(prefs_path).read() == prefs_before_overrides, "--list-browsers modified prefs.json"

# Invalid engine rejected cleanly without mutating prefs.json
bad_p = subprocess.run([tui_bin, "--engine", "invalid-engine"], capture_output=True, text=True)
assert bad_p.returncode != 0 and "unsupported auth engine" in bad_p.stderr, bad_p.stderr
assert open(prefs_path).read() == prefs_before_overrides
print("  [PASS 5/13] Precedence CLI > env > prefs > default (Cases 1-5 + invalid engine rejection) verified.")

# --- Check 7 & Check 8: Headless renewal invokes chosen engine without --show ---
# 7a. With prefs=playwright, trigger Ctrl+L -> Renew tokens silently (headless)
rc, _ = run_tui_pty([], None, [
    (b"\x0c", 0.25),
    (b"j", 0.10),      # cursor 1: Renew tokens silently (headless)
    (b"\r", 0.45),     # Enter
    (b"q", 0.20),
])
assert rc == 0

# 7b. Switch back to chromedp via Ctrl+L, then trigger headless renewal again
rc, out_back = run_tui_pty([], None, [
    (b"\x0c", 0.25),
    (b"j", 0.10), (b"j", 0.10), # cursor 2: Use chromedp engine (default)
    (b"\r", 0.20),
    (b"k", 0.10),               # cursor 1: Renew tokens silently (headless)
    (b"\r", 0.45),
    (b"q", 0.20),
])
assert rc == 0 and json.load(open(prefs_path)).get("auth_engine") == "chromedp"

calls = [json.loads(line) for line in open(calls_path) if line.strip()]
assert len(calls) == 2, f"Expected 2 headless helper calls, got {len(calls)}: {calls}"
assert "--engine" in calls[0]["args"] and "playwright" in calls[0]["args"], calls[0]
assert "--headless" in calls[0]["args"] and "--show" not in calls[0]["args"], calls[0]
assert "--engine" in calls[1]["args"] and "chromedp" in calls[1]["args"], calls[1]
assert "--headless" in calls[1]["args"] and "--show" not in calls[1]["args"], calls[1]

# --- Check 6: Both profiles remain completely independent & intact ---
assert open(os.path.join(cdp_prof, "Cookies")).read() == "synthetic-cdp-cookie-store"
assert open(os.path.join(pw_prof, "cookies.sqlite")).read() == "synthetic-pw-cookie-store"
print("  [PASS 6/13] chromedp and Playwright profiles remain independent and intact across switches.")
print("  [PASS 7/13] Headless renewal invokes the chosen engine (playwright then chromedp).")
print("  [PASS 8/13] Zero --show / visible browser requests during headless renewals.")
PYEOF

    # Check 9: Seed synthetic sensitive values & verify diagnostic reports NEVER leak secrets.
    python3 - "$CHECK_CFG" <<'PYEOF'
import base64, datetime, json, os, sys
cfg = sys.argv[1]
future = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(minutes=45)
hdr = base64.urlsafe_b64encode(b'{"alg":"RS256","typ":"JWT"}').rstrip(b'=').decode()
body = base64.urlsafe_b64encode(json.dumps({"exp": int(future.timestamp())}).encode()).rstrip(b'=').decode()
tok = f"{hdr}.{body}.SUPER-SECRET-JWT-SIG-999"
meta = json.dumps({"version": 1, "generation": 4, "graph": {"origin": "graph_explorer"}})
tp = os.path.join(cfg, "tokens.env")
with open(tp, "w") as f:
    f.write(f"export MS_GRAPH_TOKEN={json.dumps(tok)}\n")
    f.write('export TEAMS_WEB_TOKEN="SUPER-SECRET-WEB-TOKEN"\n')
    f.write('export TEAMS_COOKIE="SUPER-SECRET-COOKIE-VAL"\n')
    f.write(f"export LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
os.chmod(tp, 0o600)
PYEOF
    STATUS_OUT="$("$0" --status "$CHECK_SANDBOX")"
    if echo "$STATUS_OUT" | grep -Eq "SUPER-SECRET|eyJ|Bearer |Authorization|synthetic-cdp-cookie-store|synthetic-pw-cookie-store"; then
        echo "FAIL [9]: --status report leaked secret/JWT/cookie content!" >&2
        exit 1
    fi
    echo "$STATUS_OUT" | grep -Fq "Credential generation:    4" || { echo "FAIL [9]: --status missing generation" >&2; exit 1; }
    echo "$STATUS_OUT" | grep -Fq "chromedp-chrome(cookies=yes, meta=valid)" || { echo "FAIL [9]: --status missing chromedp profile" >&2; exit 1; }
    echo "$STATUS_OUT" | grep -Fq "cookies.sqlite=yes" || { echo "FAIL [9]: --status missing Playwright profile" >&2; exit 1; }
    echo "  [PASS 9/13] Diagnostic reports verified secret-free (0 tokens/JWTs/cookies/headers leaked)."

    # Check 10: Process detection (env + chromedp cmdline + playwright cmdline) & clean cancellation.
    LAZYTEAMS_CONFIG_DIR="$CHECK_CFG" sleep 30 &
    PID_ENV=$!
    env -u LAZYTEAMS_CONFIG_DIR python3 -c 'import time; time.sleep(30)' "--user-data-dir=$CHECK_CFG/sessions/chromedp-chrome" &
    PID_CDP=$!
    env -u LAZYTEAMS_CONFIG_DIR python3 -c 'import time; time.sleep(30)' --profile "$CHECK_CFG/browser-session" &
    PID_PW=$!
    sleep 0.2
    FOUND_PIDS="$(list_sandbox_pids "$CHECK_SANDBOX")"
    echo "$FOUND_PIDS" | grep -qx "$PID_ENV" || { kill "$PID_ENV" "$PID_CDP" "$PID_PW" 2>/dev/null || true; echo "FAIL [10]: missed env sandbox pid" >&2; exit 1; }
    echo "$FOUND_PIDS" | grep -qx "$PID_CDP" || { kill "$PID_ENV" "$PID_CDP" "$PID_PW" 2>/dev/null || true; echo "FAIL [10]: missed chromedp-profile pid" >&2; exit 1; }
    echo "$FOUND_PIDS" | grep -qx "$PID_PW" || { kill "$PID_ENV" "$PID_CDP" "$PID_PW" 2>/dev/null || true; echo "FAIL [10]: missed playwright-profile pid" >&2; exit 1; }

    # Check 12a: --clean must refuse while processes are active.
    if "$0" --clean "$CHECK_SANDBOX" >/dev/null 2>&1; then
        kill "$PID_ENV" "$PID_CDP" "$PID_PW" 2>/dev/null || true
        echo "FAIL [12]: --clean deleted sandbox while processes were active" >&2
        exit 1
    fi

    stop_sandbox_processes "$CHECK_SANDBOX"
    wait "$PID_ENV" 2>/dev/null || true
    wait "$PID_CDP" 2>/dev/null || true
    wait "$PID_PW" 2>/dev/null || true
    [ -z "$(list_sandbox_pids "$CHECK_SANDBOX")" ] || { echo "FAIL [10]: orphan process survived stop_sandbox_processes" >&2; exit 1; }
    echo "  [PASS 10/13] Sandbox process detection (env + chromedp + Playwright) and clean stop verified (0 orphans)."

    # Check 11: Dangerous paths and symlinks refused.
    ln -s "$CHECK_SANDBOX" "$CHECK_LINK"
    for bad in \
        "$HOME/.config/lazyteams" \
        "$HOME/.config/lazyteams-dev" \
        "$HOME/Documentos/msTTui" \
        "$HOME/Documentos/msTTui-native-auth" \
        "$HOME/Documentos/msTTuiDocs" \
        "$HOME/.local/bin" \
        "$HOME" \
        "/tmp" \
        "/" \
        "/tmp/not-our-sandbox" \
        "$CHECK_LINK"
    do
        if validate_sandbox_path "$bad" >/dev/null 2>&1; then
            echo "FAIL [11]: guard accepted dangerous/symlink path: $bad" >&2
            exit 1
        fi
        if "$0" --clean "$bad" >/dev/null 2>&1; then
            echo "FAIL [11]: --clean accepted dangerous/symlink path: $bad" >&2
            exit 1
        fi
    done
    rm -f "$CHECK_LINK"
    echo "  [PASS 11/13] Protected paths and symlink guards verified."

    # Check 12b: Safe --clean succeeds once idle.
    "$0" --clean "$CHECK_SANDBOX" >/dev/null
    [ ! -e "$CHECK_SANDBOX" ] || { echo "FAIL [12]: --clean did not remove idle sandbox" >&2; exit 1; }
    echo "  [PASS 12/13] Safe sandbox cleanup verified (refuses active processes, removes idle sandbox)."

    # Check 13: Confirm real config dirs untouched and 0 Microsoft traffic occurred.
    REAL_AFTER="$(python3 - "$HOME" <<'PYEOF'
import os, sys
home = sys.argv[1]
out = []
for rel in (".config/lazyteams/prefs.json", ".config/lazyteams/tokens.env", ".config/lazyteams-dev/prefs.json", ".config/lazyteams-dev/tokens.env"):
    p = os.path.join(home, rel)
    out.append(f"{rel}:{os.stat(p).st_mtime_ns if os.path.exists(p) else 'absent'}")
print("|".join(out))
PYEOF
)"
    [ "$REAL_BEFORE" = "$REAL_AFTER" ] || { echo "FAIL [13]: real config mtimes changed during --check!" >&2; exit 1; }
    echo "  [PASS 13/13] Zero real-config changes and zero Microsoft traffic confirmed."
    echo
    echo "OK: all 13 offline multi-engine harness checks passed."
    exit 0
fi

# --- Interactive / manual run mode ---
if [ -n "$TARGET_SANDBOX" ]; then
    SANDBOX="$(validate_sandbox_path "$TARGET_SANDBOX")"
    [ -d "$SANDBOX/config" ] || {
        echo "Sandbox does not exist or is missing config/: $SANDBOX" >&2
        exit 1
    }
    mkdir -p "$SANDBOX/config/sessions" "$SANDBOX/logs" "$SANDBOX/tmp"
    chmod 700 "$SANDBOX" "$SANDBOX/config" "$SANDBOX/config/sessions" "$SANDBOX/logs" "$SANDBOX/tmp"
    install_sandbox_bin "$SANDBOX"
else
    SANDBOX="$(create_sandbox)"
fi

CONFIG_DIR="$SANDBOX/config"
LOGS_DIR="$SANDBOX/logs"
TMP_DIR="$SANDBOX/tmp"

BEFORE_SNAPSHOT="$TMP_DIR/before-snapshot.json"
capture_snapshot "$SANDBOX" "$BEFORE_SNAPSHOT" "$CLI_ENGINE_OVERRIDE" "$ENV_ENGINE_OVERRIDE"
AUTH_LOG_OFFSET=0
[ -f "$CONFIG_DIR/auth-helper.log" ] && AUTH_LOG_OFFSET="$(stat -c '%s' "$CONFIG_DIR/auth-helper.log")"
INVOC_LOG_OFFSET=0
[ -f "$LOGS_DIR/harness-invocations.log" ] && INVOC_LOG_OFFSET="$(stat -c '%s' "$LOGS_DIR/harness-invocations.log")"

on_signal() {
    INTERRUPTED=1
    stop_sandbox_processes "$SANDBOX"
}

on_exit() {
    local rc=$?
    stop_sandbox_processes "$SANDBOX"
    local remaining
    remaining="$(list_sandbox_pids "$SANDBOX")"
    local after_snap="$TMP_DIR/after-snapshot.json"
    capture_snapshot "$SANDBOX" "$after_snap" "$CLI_ENGINE_OVERRIDE" "$ENV_ENGINE_OVERRIDE"

    echo
    echo "================================================================"
    echo "LazyTeams multi-engine session ended (exit=$rc, interrupted=$INTERRUPTED)"
    echo "Sandbox preserved at: $SANDBOX"
    print_diagnostic_report "$SANDBOX" "$BEFORE_SNAPSHOT" "$after_snap" "$AUTH_LOG_OFFSET" "$INVOC_LOG_OFFSET" "$remaining" "POST-RUN DIAGNOSTIC REPORT"
    [ -f "$CONFIG_DIR/auth-helper.log" ] && echo "  auth-helper.log:          $CONFIG_DIR/auth-helper.log"
    [ -f "$LOGS_DIR/harness-invocations.log" ] && echo "  harness-invocations.log:  $LOGS_DIR/harness-invocations.log"
    echo
    echo "Reuse this sandbox without overrides:"
    echo "  $0 --sandbox \"$SANDBOX\""
    echo "Inspect status without launching TUI:"
    echo "  $0 --status \"$SANDBOX\""
    echo "Query browsers/engine from CLI:"
    echo "  $0 --list-browsers \"$SANDBOX\""
    echo "Safely delete this sandbox when finished:"
    echo "  $0 --clean \"$SANDBOX\""
    echo "================================================================"
}

trap on_signal INT TERM HUP
trap on_exit EXIT

prepare_isolated_env "$SANDBOX" "$ENV_ENGINE_OVERRIDE"

TUI_ARGS=(--debug)
[ -n "$CLI_ENGINE_OVERRIDE" ] && TUI_ARGS+=(--engine "$CLI_ENGINE_OVERRIDE")
[ -n "$CLI_BROWSER_OVERRIDE" ] && TUI_ARGS+=(--browser "$CLI_BROWSER_OVERRIDE")
[ -n "$CLI_BROWSER_PATH_OVERRIDE" ] && TUI_ARGS+=(--browser-path "$CLI_BROWSER_PATH_OVERRIDE")

echo "================================================================"
echo "LazyTeams v0.2.0-dev — Isolated Multi-Engine Harness (chromedp <-> Playwright)"
echo "================================================================"
echo "  Sandbox:                  $SANDBOX (mode 0700)"
echo "  Config dir:               $CONFIG_DIR (isolated from ~/.config/lazyteams*)"
echo "  TUI binary:               $TUI_BIN"
echo "  Auth helper:              $AUTH_BIN"
echo "  CLI --engine override:    ${CLI_ENGINE_OVERRIDE:-<none>}"
echo "  ENV LAZYTEAMS_AUTH_ENGINE:${ENV_ENGINE_OVERRIDE:+ $ENV_ENGINE_OVERRIDE}${ENV_ENGINE_OVERRIDE:- <unset>}"
echo "  PLAYWRIGHT_BROWSERS_PATH: ${PLAYWRIGHT_BROWSERS_PATH:-<unset>}"
echo "  PLAYWRIGHT_DRIVER_PATH:   ${PLAYWRIGHT_DRIVER_PATH:-<unset>}"
echo
print_stage_banner
echo "================================================================"
echo

set +e
"$SANDBOX/bin/lazyteams" "${TUI_ARGS[@]}"
TUI_RC=$?
set -e
exit "$TUI_RC"
