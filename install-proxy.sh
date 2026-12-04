#!/usr/bin/env bash
set -euo pipefail

umask 077

DOMAIN=""
EMAIL="admin@example.com"
EMAIL_EXPLICIT=false

usage() {
  cat >&2 <<'EOF'
Usage:
  sudo ./install-proxy.sh [install] <domain> [email]
  sudo ./install-proxy.sh [install] --domain <domain> [--email <email>]
  sudo ./install-proxy.sh update
  sudo ./install-proxy.sh rollback [--to <session-or-archive>]

Example:
  sudo ./install-proxy.sh sub.example.com admin@example.com
  sudo ./install-proxy.sh update
EOF
}


# Standard Directories
BASE_DIR="/etc/singbox-sub-manager"
NODES_CONF="${NODES_CONF:-$BASE_DIR/nodes.conf}"
INSTALL_JSON="${INSTALL_JSON:-$BASE_DIR/install.json}"
STATE_DIR="/var/lib/singbox-sub-manager"
TOKEN_FILE="${TOKEN_FILE:-$STATE_DIR/token}"
MIGRATION_FILE="$STATE_DIR/migration-v0.2.done"
LOG_DIR="/var/log/singbox-sub-manager"
LOG_FILE="$LOG_DIR/installer.log"
SUB_ROOT="${SUB_ROOT:-/var/www/proxy-sub}"
CADDYFILE_PATH="${CADDYFILE_PATH:-/etc/caddy/Caddyfile}"
LEGACY_SINGBOX_CONF="${LEGACY_SINGBOX_CONF:-/etc/sing-box/config.json}"
LEGACY_SINGBOX_UNIT="${LEGACY_SINGBOX_UNIT:-/etc/systemd/system/sing-box.service}"
readonly PURE_CENTER_MIN_VERSION="v0.11.0"
LOCK_FILE="${LOCK_FILE:-/run/lock/singbox-sub-manager.lock}"
LOCK2_FILE="${LOCK2_FILE:-/run/lock/singbox-sub-manager-monitor.lock}"
REALITY_LOCK_FILE="${REALITY_LOCK_FILE:-/run/lock/proxyctl-reality.lock}"
HY2_LOCK_FILE="${HY2_LOCK_FILE:-/run/lock/proxyctl-hysteria2.lock}"
L3_WAIT="${L3_WAIT:-10}"
L4_WAIT="${L4_WAIT:-10}"
SHOW_TIMEOUT="${SHOW_TIMEOUT:-15}"
RESTORE_TIMEOUT="${RESTORE_TIMEOUT:-120}"
ACTIVE_BG_PGID=""
ACTIVE_PGID_FILE=""
SIGNAL_SEEN=0
REALITY_BASELINE_SNAPSHOT=""
LOG_FILE_READY=0

# v0.10 reverse-guard paths (spec §11.5, §11.2): a Reality node instance and
# this subscription-center installer must never coexist on the same host,
# and install/update/rollback must not run over a leftover publish
# transaction. Injectable via env vars so tests never touch real system
# paths.
REALITY_UNIT_FILE="${REALITY_UNIT_FILE:-/etc/systemd/system/proxyctl-reality.service}"
REALITY_CONFIG_DIR="${REALITY_CONFIG_DIR:-/etc/proxyctl-reality}"
REALITY_STATE_DIR="${REALITY_STATE_DIR:-/var/lib/proxyctl-reality}"
REALITY_BIN_DIR="${REALITY_BIN_DIR:-/usr/local/lib/proxyctl-reality}"
REALITY_TXN_DIR="${REALITY_TXN_DIR:-/var/lib/proxyctl-reality-txn}"
REALITY_TOMB_GLOB="${REALITY_TOMB_GLOB:-/var/lib/.proxyctl-reality-txn.tomb-*}"
HY2_UNIT_FILE="${HY2_UNIT_FILE:-/etc/systemd/system/proxyctl-hy2.service}"
HY2_CONFIG_DIR="${HY2_CONFIG_DIR:-/etc/proxyctl-hy2}"
HY2_STATE_DIR="${HY2_STATE_DIR:-/var/lib/proxyctl-hy2}"
HY2_BIN_DIR="${HY2_BIN_DIR:-/usr/local/lib/proxyctl-hy2}"
HY2_TXN_DIR="${HY2_TXN_DIR:-/var/lib/proxyctl-hy2-txn}"
HY2_TOMB_GLOB="${HY2_TOMB_GLOB:-/var/lib/.proxyctl-hy2-txn.tomb-*}"
PUBLISH_TXN_DIR="${PUBLISH_TXN_DIR:-/var/lib/singbox-sub-manager/publish}"
PUBLISH_TOMB_GLOB="${PUBLISH_TOMB_GLOB:-/var/lib/singbox-sub-manager/.publish.tomb-*}"

# Not fully used in v0.2.0, pre-created for v0.3.0
TEMPLATE_DIR="/usr/share/singbox-sub-manager/templates"
EXAMPLES_DIR="/usr/share/singbox-sub-manager/examples"
CADDY_KEYRING="/usr/share/keyrings/caddy-stable-archive-keyring.gpg"
CADDY_APT_LIST="/etc/apt/sources.list.d/caddy-stable.list"
CADDY_GPG_URL="https://dl.cloudsmith.io/public/caddy/stable/gpg.key"
CADDY_APT_SOURCE_URL="https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt"
CADDY_SIGNING_FINGERPRINT="2F5C3BE9886ACD2913299EFBABA1F9B8875A6661"
CADDY_APT_BACKUP_ORIGINALS=()
CADDY_APT_BACKUP_FILES=()
CADDY_APT_BOOTSTRAP_ORIGINALS=()
CADDY_APT_BOOTSTRAP_FILES=()
PROXYCTL_BIN="${PROXYCTL_BIN:-/usr/local/bin/proxyctl}"
PROXYCTL_REPOSITORY="${PROXYCTL_REPOSITORY:-hlpclg/singbox-sub-manager}"
PROXYCTL_VERSION="${PROXYCTL_VERSION:-v0.11.0}"
PROXYCTL_VALIDATED_BIN=""
UPDATES_DIR="${UPDATES_DIR:-$STATE_DIR/updates}"
BACKUPS_DIR="${BACKUPS_DIR:-$STATE_DIR/backups}"
DOWNLOAD_TIMEOUT="${DOWNLOAD_TIMEOUT:-120}"
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-120}"
PROBE_TIMEOUT="${PROBE_TIMEOUT:-10}"

# 1. OS & Root Check. Each command runs this after parsing its own arguments,
# so --help and argument errors still answer a non-root caller the way they
# always have.
require_root() {
  if [[ "$(id -u)" -ne 0 ]]; then
    echo "ERROR: Please run as root (sudo)" >&2
    exit 1
  fi
}

require_supported_os() {
  if [[ -f /etc/os-release ]]; then
    # shellcheck disable=SC1091
    source /etc/os-release
    OS="${ID:-}"
    VER="${VERSION_ID:-}"
    if [[ "$OS" == "ubuntu" ]]; then
      if [[ "$VER" != "22.04" && "$VER" != "24.04" && "$VER" != "26.04" ]]; then
        echo "ERROR: Only Ubuntu 22.04, 24.04, and 26.04 are supported" >&2
        exit 1
      fi
    elif [[ "$OS" == "debian" ]]; then
      if [[ "$VER" != "12" ]]; then
        echo "ERROR: Only Debian 12 is supported" >&2
        exit 1
      fi
    else
      echo "ERROR: Only Ubuntu and Debian are supported" >&2
      exit 1
    fi
  else
    echo "ERROR: Could not determine OS" >&2
    exit 1
  fi
}

arch(){ case "$(uname -m)" in x86_64|amd64) echo amd64;; aarch64|arm64) echo arm64;; *) echo "ERROR: Unsupported architecture" >&2; exit 1;; esac; }

prepare_runtime_dirs() {
  mkdir -p "$BASE_DIR" "$STATE_DIR" "$LOG_DIR" "$SUB_ROOT" "$TEMPLATE_DIR" "$EXAMPLES_DIR"
  LOG_FILE_READY=1
}

# acquire_installer_lock keeps installs, upgrades and rollbacks from running
# over each other.
acquire_installer_lock() {
  exec 9> "$LOCK_FILE"
  if ! flock -n 9; then
    echo "Another installation is in progress. Please wait." >&2
    exit 1
  fi
}

# acquire_monitor_lock takes L2 after L1 (spec §4.1: L1 -> L2) so install
# serializes with backup, restore, monitor, publish, and merge.
acquire_monitor_lock() {
  exec 8> "$LOCK2_FILE"
  if ! flock -w 30 8; then
    exec 8>&-
    echo "Another operation is in progress (recovery lock busy). Please wait." >&2
    exit 1
  fi
}

# probe_proxyctl_fd_handoff implements the 3-state capability probe for
# restore/merge inherited-fd handoff:
#   1. Exclude execution failures, timeouts, and unexpected exit codes first
#      (even if complete help text was printed).
#   2. Verify the subcommand's known usage anchor.
#   3. Classify as "supported" (all required fd flags present), "legacy"
#      (no fd flags present), or error (partial/unexpected output).
# Prints "supported" or "legacy" to stdout and returns 0; returns 1 on probe error.
probe_proxyctl_fd_handoff() {
  local bin="$1" subcmd="$2" timeout_cmd="" out="" rc=0
  timeout_cmd="$(command -v gnutimeout || command -v timeout)" || return 1
  [[ "$("$timeout_cmd" --version 2>/dev/null)" == *"GNU coreutils"* ]] || return 1
  [[ "${PROBE_TIMEOUT:-}" =~ ^[1-9][0-9]*$ ]] || return 1
  out="$("$timeout_cmd" -s KILL "$PROBE_TIMEOUT" "$bin" "$subcmd" --help </dev/null 2>&1 8>&- 9>&-)" || rc=$?
  case "$subcmd" in
    restore)
      [[ "$rc" -eq 0 ]] || return 1
      [[ "$out" == *"usage: proxyctl restore"* ]] || return 1
      if [[ "$out" == *"--l1-fd"* || "$out" == *"-l1-fd"* ]]; then
        printf 'supported\n'
      else
        printf 'legacy\n'
      fi
      ;;
    merge)
      [[ "$rc" -eq 0 || "$rc" -eq 2 ]] || return 1
      if [[ "$out" != *"Usage of merge:"* ]] && { [[ "$out" != *"-nodes"* ]] || [[ "$out" != *"-output"* ]]; }; then
        return 1
      fi
      local has_l1=0 has_l2=0
      [[ "$out" == *"-l1-fd"* ]] && has_l1=1
      [[ "$out" == *"-l2-fd"* ]] && has_l2=1
      if [[ "$has_l1" -eq 1 && "$has_l2" -eq 1 ]]; then
        printf 'supported\n'
      elif [[ "$has_l1" -eq 0 && "$has_l2" -eq 0 ]]; then
        printf 'legacy\n'
      else
        return 1
      fi
      ;;
    *)
      return 1
      ;;
  esac
}

reap_active_bg() {
  local real_pgid="" cpgid=""
  if [[ -n "${ACTIVE_PGID_FILE:-}" && -f "$ACTIVE_PGID_FILE" ]]; then
    real_pgid="$(tr -dc '0-9' < "$ACTIVE_PGID_FILE" 2>/dev/null || true)"
    if [[ -n "$real_pgid" ]]; then
      kill -KILL -- "-$real_pgid" 2>/dev/null || true
    fi
  fi
  if [[ -n "${ACTIVE_BG_PGID:-}" ]]; then
    while IFS= read -r cpgid; do
      cpgid="${cpgid//[[:space:]]/}"
      if [[ -n "$cpgid" && "$cpgid" =~ ^[0-9]+$ ]]; then
        kill -KILL -- "-$cpgid" 2>/dev/null || true
      fi
    done < <(ps -o pgid= --ppid "$ACTIVE_BG_PGID" 2>/dev/null || true)
    kill -KILL -- "-$ACTIVE_BG_PGID" 2>/dev/null || true
    kill -KILL "$ACTIVE_BG_PGID" 2>/dev/null || true
    wait "$ACTIVE_BG_PGID" 2>/dev/null || true
    ACTIVE_BG_PGID=""
  fi
  if [[ -n "${ACTIVE_PGID_FILE:-}" && -f "$ACTIVE_PGID_FILE" ]]; then
    real_pgid="$(tr -dc '0-9' < "$ACTIVE_PGID_FILE" 2>/dev/null || true)"
    if [[ -n "$real_pgid" ]]; then
      kill -KILL -- "-$real_pgid" 2>/dev/null || true
    fi
    rm -f -- "$ACTIVE_PGID_FILE"
    ACTIVE_PGID_FILE=""
  fi
}

# acquire_reality_lock takes L3 (fd 7) then L4 (fd 6) in monotonic order after
# L1 (and L2 when held).
acquire_reality_lock() {
  local what="${1:-waiting for the node instance locks}"
  if ! exec 7> "$REALITY_LOCK_FILE"; then
    echo "ERROR: cannot open Reality instance lock file $REALITY_LOCK_FILE" >&2
    return 1
  fi
  if ! flock -w "$L3_WAIT" 7; then
    exec 7>&-
    echo "ERROR: could not acquire Reality instance lock within ${L3_WAIT}s ($what)" >&2
    return 1
  fi
  if ! exec 6> "$HY2_LOCK_FILE"; then
    exec 7>&-
    echo "ERROR: cannot open Hysteria2 instance lock file $HY2_LOCK_FILE" >&2
    return 1
  fi
  if ! flock -w "$L4_WAIT" 6; then
    exec 6>&- 7>&-
    echo "ERROR: could not acquire Hysteria2 instance lock within ${L4_WAIT}s ($what)" >&2
    return 1
  fi
}

# release_reality_lock releases L4 (fd 6) then L3 (fd 7) in strict LIFO order.
release_reality_lock() {
  exec 6>&- 7>&-
}

# require_no_publish_txn unconditionally refuses to proceed when a leftover
# publish transaction or tombstone exists, even if no Reality instance exists.
require_no_publish_txn() {
  if [[ -e "$PUBLISH_TXN_DIR" || -L "$PUBLISH_TXN_DIR" ]]; then
    echo "ERROR: a leftover publish transaction exists ($PUBLISH_TXN_DIR); run 'proxyctl node publish --recover' first" >&2
    exit 1
  fi
  local tomb
  shopt -s nullglob
  for tomb in $PUBLISH_TOMB_GLOB; do
    shopt -u nullglob
    echo "ERROR: a leftover publish transaction tombstone exists ($tomb); run 'proxyctl node publish --recover' first" >&2
    exit 1
  done
  shopt -u nullglob
}

require_no_pending_reality_txn() {
  if [[ -e "$REALITY_TXN_DIR" || -L "$REALITY_TXN_DIR" ]]; then
    echo "ERROR: an unfinished Reality instance transaction exists ($REALITY_TXN_DIR); run 'sudo proxyctl node service recover' first" >&2
    return 1
  fi
  local tomb
  shopt -s nullglob
  for tomb in $REALITY_TOMB_GLOB; do
    shopt -u nullglob
    echo "ERROR: a Reality node transaction tombstone exists ($tomb); run 'sudo proxyctl node service recover' first" >&2
    return 1
  done
  shopt -u nullglob
  if [[ -e "$HY2_TXN_DIR" || -L "$HY2_TXN_DIR" ]]; then
    echo "ERROR: an unfinished Hysteria2 instance transaction exists ($HY2_TXN_DIR); run 'sudo proxyctl node service recover --type hysteria2' first" >&2
    return 1
  fi
  shopt -s nullglob
  for tomb in $HY2_TOMB_GLOB; do
    shopt -u nullglob
    echo "ERROR: a Hysteria2 node transaction tombstone exists ($tomb); run 'sudo proxyctl node service recover --type hysteria2' first" >&2
    return 1
  done
  shopt -u nullglob
}

# detect_subscription_center_role prints yes, no, or uncertain, matching
# internal/role.DetectSubscriptionCenter (spec §4.2).
detect_subscription_center_role() {
  if [[ ! -e "$INSTALL_JSON" && ! -L "$INSTALL_JSON" && \
        ! -e "$TOKEN_FILE" && ! -L "$TOKEN_FILE" && \
        ! -e "$NODES_CONF" && ! -L "$NODES_CONF" ]]; then
    printf 'no\n'
    return 0
  fi
  if ! command -v python3 >/dev/null 2>&1; then
    printf 'uncertain\n'
    return 0
  fi
  python3 - "$INSTALL_JSON" "$NODES_CONF" <<'PY'
import json, os, re, sys

install_json, nodes_conf = sys.argv[1], sys.argv[2]
try:
    with open(install_json, "r", encoding="utf-8") as f:
        data = json.load(f)
    if not isinstance(data, dict):
        print("uncertain")
        sys.exit(0)
    domain = data.get("domain")
    sub_root = data.get("subscription_root")
    token_file = data.get("token_file")
    if not isinstance(domain, str) or not domain:
        print("uncertain")
        sys.exit(0)
    if not isinstance(sub_root, str) or not os.path.isabs(sub_root) or not os.path.isdir(sub_root):
        print("uncertain")
        sys.exit(0)
    if not isinstance(token_file, str) or not token_file:
        print("uncertain")
        sys.exit(0)
    with open(token_file, "r", encoding="utf-8") as tf:
        tok = tf.read().strip()
    if not re.match(r"^[A-Za-z0-9_-]{16,128}$", tok):
        print("uncertain")
        sys.exit(0)
    if not os.path.isfile(nodes_conf):
        print("uncertain")
        sys.exit(0)
    print("yes")
except Exception:
    print("uncertain")
PY
}

require_subscription_center_role() {
  local role
  role="$(detect_subscription_center_role)"
  if [[ "$role" != "yes" ]]; then
    echo "ERROR: this host is not a valid subscription center (role=$role); refusing to run update/rollback here" >&2
    return 1
  fi
}

reality_roots() {
  printf '%s\n' "$REALITY_STATE_DIR" "$REALITY_CONFIG_DIR" "$REALITY_UNIT_FILE" "$REALITY_BIN_DIR"
}

hy2_roots() {
  printf '%s\n' "$HY2_STATE_DIR" "$HY2_CONFIG_DIR" "$HY2_UNIT_FILE" "$HY2_BIN_DIR"
}

all_instance_roots() {
  reality_roots
  hy2_roots
}

reality_assets_absent() {
  local root
  while IFS= read -r root; do
    if [[ -e "$root" || -L "$root" ]]; then
      return 1
    fi
  done < <(reality_roots)
  return 0
}

hy2_assets_absent() {
  local root
  while IFS= read -r root; do
    if [[ -e "$root" || -L "$root" ]]; then
      return 1
    fi
  done < <(hy2_roots)
  return 0
}

sha256_stdin() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 | awk '{print $1}'
  else
    return 1
  fi
}

snapshot_reality_assets() {
  local root listing path meta extra
  while IFS= read -r root; do
    printf 'ROOT %s\n' "$root"
    if [[ ! -e "$root" && ! -L "$root" ]]; then
      printf 'ABSENT\n'
      continue
    fi
    listing="$(find -P "$root" 2>/dev/null | LC_ALL=C sort)" || return 1
    while IFS= read -r path; do
      meta="$(stat -c '%F|%u:%g|%a' -- "$path" 2>/dev/null)" || return 1
      extra=""
      if [[ -L "$path" ]]; then
        extra="$(readlink -n -- "$path" | sha256_stdin)" || return 1
      elif [[ -f "$path" ]]; then
        extra="$(sha256_file "$path")" || return 1
      fi
      printf '%s|%s|%s\n' "$path" "$meta" "$extra"
    done <<<"$listing"
  done < <(all_instance_roots)
}

# check_reality_cohost_guard validates Reality instance state and listen_port
# for install-proxy.sh install (spec §4.2 #2).
check_reality_cohost_guard() {
  if reality_assets_absent; then
    return 0
  fi
  if ! command -v python3 >/dev/null 2>&1; then
    echo "ERROR: python3 is required to inspect existing Reality instance state" >&2
    return 1
  fi
  python3 - "$REALITY_UNIT_FILE" "$REALITY_CONFIG_DIR" "$REALITY_STATE_DIR" "$REALITY_BIN_DIR" <<'PY'
import hashlib, json, os, stat, sys

unit_file, config_dir, state_dir, bin_dir = sys.argv[1:5]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

def lstat_opt(p):
    try:
        return os.lstat(p)
    except FileNotFoundError:
        return None
    except OSError as e:
        fail(f"cannot inspect {p}: {e}")

st_unit = lstat_opt(unit_file)
st_cfg = lstat_opt(config_dir)
st_state = lstat_opt(state_dir)
st_bin = lstat_opt(bin_dir)

if st_unit is None and st_cfg is None and st_state is None and st_bin is None:
    sys.exit(0)

if st_state is None or not stat.S_ISDIR(st_state.st_mode) or stat.S_ISLNK(st_state.st_mode):
    fail(f"inconsistent Reality instance assets (missing or invalid {state_dir})")

manifest_path = os.path.join(state_dir, "manifest.json")
secrets_path = os.path.join(state_dir, "secrets.json")
instance_path = os.path.join(state_dir, "instance.json")

for p in (manifest_path, secrets_path, instance_path):
    st = lstat_opt(p)
    if st is None or not stat.S_ISREG(st.st_mode) or stat.S_ISLNK(st.st_mode):
        fail(f"inconsistent Reality instance assets (missing or non-regular {p})")

try:
    with open(manifest_path, "r", encoding="utf-8") as f:
        manifest = json.load(f)
except Exception as e:
    fail(f"cannot parse Reality manifest {manifest_path}: {e}")

if not isinstance(manifest, dict) or manifest.get("schema") != 1:
    fail("inconsistent Reality manifest schema")
mstate = manifest.get("state")
entries = manifest.get("entries")
if mstate not in ("installed", "uninstalled") or not isinstance(entries, list) or len(entries) == 0:
    fail(f"inconsistent Reality manifest state ({mstate})")

for e in entries:
    if not isinstance(e, dict) or e.get("path") == manifest_path:
        fail("invalid Reality manifest entry")

def validate_entry(e):
    path = e.get("path")
    mode = e.get("mode")
    uid = e.get("uid")
    gid = e.get("gid")
    sha = e.get("sha256", "")
    schema = e.get("schema", 0)
    if not isinstance(path, str) or not path:
        fail("manifest entry missing path")
    if sha and schema:
        fail(f"manifest entry {path} has conflicting sha256 and schema")
    st = lstat_opt(path)
    if st is None or stat.S_ISLNK(st.st_mode):
        fail(f"inconsistent Reality asset: {path} missing or symlink")
    if stat.S_IMODE(st.st_mode) != mode:
        fail(f"inconsistent Reality asset: {path} mode mismatch")
    if st.st_uid != uid or st.st_gid != gid:
        fail(f"inconsistent Reality asset: {path} owner mismatch")
    if not sha and not schema:
        if not stat.S_ISDIR(st.st_mode):
            fail(f"inconsistent Reality asset: {path} is not a directory")
    elif sha:
        if not stat.S_ISREG(st.st_mode):
            fail(f"inconsistent Reality asset: {path} is not a regular file")
        h = hashlib.sha256()
        with open(path, "rb") as f:
            for chunk in iter(lambda: f.read(65536), b""):
                h.update(chunk)
        if h.hexdigest() != sha.lower():
            fail(f"inconsistent Reality asset: {path} sha256 mismatch")
    else:
        if schema != 1 or not stat.S_ISREG(st.st_mode):
            fail(f"inconsistent Reality asset: {path} invalid dynamic entry")
        try:
            with open(path, "r", encoding="utf-8") as f:
                doc = json.load(f)
        except Exception as exc:
            fail(f"inconsistent Reality asset: {path} unparseable JSON: {exc}")
        if not isinstance(doc, dict) or doc.get("schema") != 1:
            fail(f"inconsistent Reality asset: {path} invalid schema")

if mstate == "installed":
    if st_unit is None or not stat.S_ISREG(st_unit.st_mode) or stat.S_ISLNK(st_unit.st_mode):
        fail("inconsistent Reality instance: unit file missing or invalid")
    if st_cfg is None or not stat.S_ISDIR(st_cfg.st_mode) or stat.S_ISLNK(st_cfg.st_mode):
        fail("inconsistent Reality instance: config dir missing or invalid")
    if st_bin is None or not stat.S_ISDIR(st_bin.st_mode) or stat.S_ISLNK(st_bin.st_mode):
        fail("inconsistent Reality instance: bin dir missing or invalid")
    for e in entries:
        validate_entry(e)
else:
    if st_unit is not None or st_cfg is not None or st_bin is not None:
        fail("inconsistent Reality instance: uninstalled state still has unit/config/bin assets")
    by_path = {e.get("path"): e for e in entries if isinstance(e, dict)}
    for req in (secrets_path, instance_path):
        ent = by_path.get(req)
        if ent is None or ent.get("sha256") or ent.get("schema") != 1:
            fail(f"inconsistent Reality instance: missing dynamic manifest entry for {req}")
        validate_entry(ent)

try:
    with open(secrets_path, "r", encoding="utf-8") as f:
        sec = json.load(f)
    if not isinstance(sec, dict) or sec.get("schema") != 1 or not all(
        isinstance(sec.get(k), str) and sec.get(k) for k in ("uuid", "private_key", "short_id")
    ):
        fail("inconsistent Reality secrets.json")
except SystemExit:
    raise
except Exception as e:
    fail(f"cannot read Reality secrets.json: {e}")

try:
    with open(instance_path, "r", encoding="utf-8") as f:
        inst = json.load(f)
except Exception as e:
    fail(f"cannot read Reality instance.json: {e}")

if not isinstance(inst, dict) or inst.get("schema") != 1:
    fail("inconsistent Reality instance.json schema")
if not all(isinstance(inst.get(k), str) and inst.get(k) for k in ("name", "server", "sni")):
    fail("inconsistent Reality instance.json fields")
port = inst.get("listen_port")
if isinstance(port, bool) or not isinstance(port, int) or port < 1 or port > 65535:
    fail("cannot determine trusted Reality listen_port from instance.json")
if port in (80, 443):
    fail(f"existing Reality instance uses port {port}, which conflicts with subscription center ports 80/443")
PY
}

# reject_if_incompatible_host implements spec §4.2 #2 for install-proxy.sh install:
# unconditional publish txn protection, reject StatusUncertain center role,
# reject unfinished Reality txn/tombstone, reject inconsistent or 80/443
# Reality instances, and allow valid non-80/443 Reality co-hosting.
# check_hy2_cohost_guard validates standalone Hysteria2 instance state for
# install-proxy.sh install (spec §4.2 / §6.1): rejects Inconsistent assets,
# allows clean Installed / UninstalledKeepIdentity coexistence (UDP does not
# conflict with subscription-center TCP 80/443).
check_hy2_cohost_guard() {
  if hy2_assets_absent; then
    return 0
  fi
  if ! command -v python3 >/dev/null 2>&1; then
    echo "ERROR: python3 is required to inspect existing Hysteria2 instance state" >&2
    return 1
  fi
  python3 - "$HY2_UNIT_FILE" "$HY2_CONFIG_DIR" "$HY2_STATE_DIR" "$HY2_BIN_DIR" <<'PY'
import hashlib, json, os, stat, sys

unit_file, config_dir, state_dir, bin_dir = sys.argv[1:5]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

def lstat_opt(p):
    try:
        return os.lstat(p)
    except FileNotFoundError:
        return None
    except OSError as e:
        fail(f"cannot inspect {p}: {e}")

st_unit = lstat_opt(unit_file)
st_cfg = lstat_opt(config_dir)
st_state = lstat_opt(state_dir)
st_bin = lstat_opt(bin_dir)

if st_unit is None and st_cfg is None and st_state is None and st_bin is None:
    sys.exit(0)

if st_state is None or not stat.S_ISDIR(st_state.st_mode) or stat.S_ISLNK(st_state.st_mode):
    fail(f"inconsistent Hysteria2 instance assets (missing or invalid {state_dir})")

manifest_path = os.path.join(state_dir, "manifest.json")
secrets_path = os.path.join(state_dir, "secrets.json")
instance_path = os.path.join(state_dir, "instance.json")

st_man = lstat_opt(manifest_path)
if st_man is None or not stat.S_ISREG(st_man.st_mode) or stat.S_ISLNK(st_man.st_mode):
    fail(f"inconsistent Hysteria2 instance assets (missing or invalid {manifest_path})")
if stat.S_IMODE(st_man.st_mode) != 0o600:
    fail(f"inconsistent Hysteria2 manifest mode on {manifest_path} (want 0600)")

try:
    with open(manifest_path, "rb") as f:
        man = json.load(f)
except Exception as e:
    fail(f"invalid Hysteria2 manifest {manifest_path}: {e}")

if not isinstance(man, dict) or man.get("schema") != 1:
    fail("unsupported Hysteria2 manifest schema")

state = man.get("state")
if state not in ("installed", "uninstalled"):
    fail(f"unknown Hysteria2 manifest state: {state!r}")

entries = man.get("entries")
if not isinstance(entries, list) or not entries:
    fail("Hysteria2 manifest has no entries")

seen = set()
for e in entries:
    if not isinstance(e, dict) or not e.get("path"):
        fail("invalid Hysteria2 manifest entry")
    p = e["path"]
    if p in seen:
        fail(f"duplicate Hysteria2 manifest entry: {p}")
    seen.add(p)
    sha = e.get("sha256", "")
    sch = e.get("schema", 0)
    if sha and sch:
        fail(f"conflicting Hysteria2 manifest entry: {p}")
    st = lstat_opt(p)
    if st is None or stat.S_ISLNK(st.st_mode):
        fail(f"missing or symlinked Hysteria2 asset: {p}")
    if not sha and not sch:
        if not stat.S_ISDIR(st.st_mode):
            fail(f"expected directory for Hysteria2 asset: {p}")
    else:
        if not stat.S_ISREG(st.st_mode):
            fail(f"expected regular file for Hysteria2 asset: {p}")
    if stat.S_IMODE(st.st_mode) != e.get("mode"):
        fail(f"mode mismatch on Hysteria2 asset: {p}")
    if st.st_uid != e.get("uid") or st.st_gid != e.get("gid"):
        fail(f"owner mismatch on Hysteria2 asset: {p}")
    if sha:
        with open(p, "rb") as f:
            got = hashlib.sha256(f.read()).hexdigest()
        if got != sha:
            fail(f"sha256 mismatch on Hysteria2 asset: {p}")
    elif sch:
        if sch != 1:
            fail(f"unsupported dynamic file schema on Hysteria2 asset: {p}")
        try:
            with open(p, "rb") as f:
                obj = json.load(f)
        except Exception as exc:
            fail(f"invalid dynamic JSON on Hysteria2 asset {p}: {exc}")
        if p == secrets_path:
            if not isinstance(obj, dict) or obj.get("schema") != 1 or not obj.get("password") or not obj.get("obfs_password"):
                fail("invalid Hysteria2 secrets.json")
        elif p == instance_path:
            port = obj.get("listen_port") if isinstance(obj, dict) else None
            sport = obj.get("selfcheck_port") if isinstance(obj, dict) else None
            if (not isinstance(obj, dict) or obj.get("schema") != 1 or not obj.get("name") or
                not obj.get("server") or not obj.get("sni") or
                not isinstance(port, int) or port < 1 or port > 65535 or
                not isinstance(sport, int) or sport < 1 or sport > 65535):
                fail("invalid Hysteria2 instance.json")

if state == "installed":
    cur = man.get("singbox_current", "")
    if not cur or "/" in cur or "\\" in cur or cur in (".", ".."):
        fail("Hysteria2 manifest missing valid singbox_current")
    bin_path = os.path.join(bin_dir, "versions", cur, "sing-box")
    cfg_path = os.path.join(config_dir, "config.json")
    cert_dir = os.path.join(config_dir, "certs")
    cert_path = os.path.join(cert_dir, "server.crt")
    key_path = os.path.join(cert_dir, "server.key")
    required = [unit_file, config_dir, cfg_path, cert_dir, cert_path, key_path, state_dir, secrets_path, instance_path, bin_dir, bin_path]
    for req in required:
        if req not in seen:
            fail(f"Hysteria2 manifest missing required installed asset: {req}")
else:
    for req in (state_dir, secrets_path, instance_path):
        if req not in seen:
            fail(f"Hysteria2 manifest missing required keep-identity asset: {req}")
    for forb in (unit_file, config_dir, bin_dir):
        if lstat_opt(forb) is not None:
            fail(f"unexpected leftover Hysteria2 asset in uninstalled state: {forb}")
PY
}

reject_if_incompatible_host() {
  require_no_publish_txn
  local role
  role="$(detect_subscription_center_role)"
  if [[ "$role" == "uncertain" ]]; then
    echo "ERROR: subscription-center host role is uncertain; repair or clean partial center files before installing" >&2
    exit 1
  fi
  require_no_pending_reality_txn || exit 1
  check_reality_cohost_guard || exit 1
  check_hy2_cohost_guard || exit 1
}

# run_service_show_check runs `<cand> node service show [extra args...]` in an
# isolated session/process group with closed lock fds and a hard SHOW_TIMEOUT.
run_service_show_check() {
  local cand="$1" label="$2"
  shift 2
  local timeout_cmd rc=0 prev_int prev_term
  [[ "${SHOW_TIMEOUT:-}" =~ ^([1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$ ]] || { echo "ERROR: invalid SHOW_TIMEOUT (${SHOW_TIMEOUT:-})" >&2; return 1; }
  command -v setsid >/dev/null 2>&1 || { echo "ERROR: setsid is required for $label compatibility check" >&2; return 1; }
  if ! timeout_cmd="$(command -v gnutimeout || command -v timeout)" ||
    [[ "$("$timeout_cmd" --version 2>/dev/null)" != *"GNU coreutils"* ]]; then
    echo "ERROR: GNU timeout is required for $label compatibility check" >&2
    return 1
  fi

  local had_monitor=0
  [[ "$-" == *m* ]] && had_monitor=1
  prev_int="$(trap -p INT)"
  prev_term="$(trap -p TERM)"
  ACTIVE_PGID_FILE="$(mktemp "/tmp/.proxyctl-show-pgid.XXXXXX")"
  SIGNAL_SEEN=0
  trap 'SIGNAL_SEEN=1' INT TERM
  set +m
  # shellcheck disable=SC2016
  setsid --wait sh -c 'printf "%s\n" "$$" > "$1"; shift; exec "$@"' _ "$ACTIVE_PGID_FILE" \
    "$timeout_cmd" -s KILL "$SHOW_TIMEOUT" "$cand" node service show "$@" >/dev/null 6>&- 7>&- 8>&- 9>&- </dev/null &
  ACTIVE_BG_PGID=$!
  [[ "$had_monitor" -eq 1 ]] && set -m
  trap 'reap_active_bg; SIGNAL_SEEN=1' INT TERM
  if [[ "$SIGNAL_SEEN" -ne 0 ]]; then
    reap_active_bg
    rc=130
  else
    wait "$ACTIVE_BG_PGID" || rc=$?
    ACTIVE_BG_PGID=""
    rm -f -- "$ACTIVE_PGID_FILE"
    ACTIVE_PGID_FILE=""
    if [[ "$SIGNAL_SEEN" -ne 0 ]]; then
      rc=130
    fi
  fi
  if [[ -n "$prev_int" ]]; then eval "$prev_int"; else trap - INT; fi
  if [[ -n "$prev_term" ]]; then eval "$prev_term"; else trap - TERM; fi

  if [[ "$rc" -ne 0 ]]; then
    if [[ "$rc" -eq 130 ]]; then
      echo "ERROR: $label compatibility check interrupted by signal; nothing was replaced" >&2
    elif [[ "$rc" -eq 124 || "$rc" -eq 137 ]]; then
      echo "ERROR: $label compatibility check timed out after ${SHOW_TIMEOUT}s; nothing was replaced" >&2
    else
      echo "ERROR: $label compatibility check failed with exit code $rc; nothing was replaced" >&2
    fi
    return "$rc"
  fi
  return 0
}

run_reality_show_check() {
  run_service_show_check "$1" "Reality"
}

run_hy2_show_check() {
  run_service_show_check "$1" "Hysteria2" --type hysteria2
}

# compat_check_reality_candidate executes the unified spec §4.2 / §4.3
# compatibility gate for candidate binary $1 (mode: "install" or "center"). On
# success, L3 (fd 7) and L4 (fd 6) remain held and REALITY_BASELINE_SNAPSHOT
# holds the verified baseline across both Reality and Hysteria2 roots.
compat_check_reality_candidate() {
  local cand="$1" mode="${2:-center}" after rc=0 has_reality=0 has_hy2=0 role_before="" role_after=""
  acquire_reality_lock "before compatibility check" || return 1
  if ! require_no_pending_reality_txn; then
    release_reality_lock
    return 1
  fi
  role_before="$(detect_subscription_center_role)"
  REALITY_BASELINE_SNAPSHOT="$(snapshot_reality_assets)" || {
    release_reality_lock
    echo "ERROR: cannot snapshot node instance assets before compatibility check" >&2
    return 1
  }
  if ! reality_assets_absent; then
    has_reality=1
  fi
  if ! hy2_assets_absent; then
    has_hy2=1
  fi
  if [[ "$has_reality" -eq 0 && "$has_hy2" -eq 0 ]]; then
    return 0
  fi

  release_reality_lock
  if [[ "$has_reality" -eq 1 ]]; then
    run_reality_show_check "$cand" || rc=$?
    if [[ "$rc" -ne 0 ]]; then
      return "$rc"
    fi
  fi
  if [[ "$has_hy2" -eq 1 ]]; then
    run_hy2_show_check "$cand" || rc=$?
    if [[ "$rc" -ne 0 ]]; then
      return "$rc"
    fi
  fi

  acquire_reality_lock "after compatibility check" || return 1
  role_after="$(detect_subscription_center_role)"
  if [[ "$role_after" != "$role_before" ]]; then
    release_reality_lock
    echo "ERROR: subscription-center role changed during compatibility check ($role_before -> $role_after); nothing was replaced" >&2
    return 1
  fi
  if [[ "$mode" == "center" ]]; then
    if ! require_subscription_center_role; then
      release_reality_lock
      return 1
    fi
  else
    if ! ( reject_if_incompatible_host ); then
      release_reality_lock
      return 1
    fi
  fi
  if ! require_no_pending_reality_txn; then
    release_reality_lock
    return 1
  fi
  after="$(snapshot_reality_assets)" || {
    release_reality_lock
    echo "ERROR: cannot snapshot node instance assets after compatibility check" >&2
    return 1
  }
  if [[ "$after" != "$REALITY_BASELINE_SNAPSHOT" ]]; then
    release_reality_lock
    echo "ERROR: node instance assets changed during compatibility check; nothing was replaced" >&2
    return 1
  fi
  return 0
}

# version_ge_semver returns 0 iff both $1 and $2 are strict numeric vX.Y.Z
# tags and $1 >= $2.
version_ge_semver() {
  local ver="$1" min="$2"
  local re='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
  [[ "$ver" =~ $re ]] || return 1
  local v1="${BASH_REMATCH[1]}" v2="${BASH_REMATCH[2]}" v3="${BASH_REMATCH[3]}"
  [[ "$min" =~ $re ]] || return 1
  local m1="${BASH_REMATCH[1]}" m2="${BASH_REMATCH[2]}" m3="${BASH_REMATCH[3]}"
  if (( v1 != m1 )); then (( v1 > m1 )); return $?; fi
  if (( v2 != m2 )); then (( v2 > m2 )); return $?; fi
  (( v3 >= m3 ))
}

# require_no_legacy_singbox enforces spec §5.1's hard precondition: refuse
# pure-center install or update while legacy sing-box config or systemd unit
# still exist, printing the one-shot migration cleanup command.
require_no_legacy_singbox() {
  if [[ -e "$LEGACY_SINGBOX_CONF" || -L "$LEGACY_SINGBOX_CONF" || -e "$LEGACY_SINGBOX_UNIT" || -L "$LEGACY_SINGBOX_UNIT" ]]; then
    echo "ERROR: legacy sing-box service or config detected ($LEGACY_SINGBOX_CONF / $LEGACY_SINGBOX_UNIT)." >&2
    echo "Clean up legacy sing-box first before installing or updating a pure subscription center:" >&2
    echo "  sudo systemctl disable --now sing-box && sudo rm -f /etc/systemd/system/sing-box.service /etc/sing-box/config.json && sudo systemctl daemon-reload" >&2
    return 1
  fi
  return 0
}

# install_json_is_pure_center returns 0 iff INSTALL_JSON parses as JSON with
# "mode" == "center".
install_json_is_pure_center() {
  [[ -f "$INSTALL_JSON" ]] || return 1
  command -v python3 >/dev/null 2>&1 || return 1
  python3 - "$INSTALL_JSON" <<'PY' >/dev/null 2>&1
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as f:
    data = json.load(f)
if not isinstance(data, dict) or data.get("mode") != "center":
    sys.exit(1)
PY
}

# caddyfile_has_health_route lexes a complete Caddyfile (preserving multi-line
# double-quoted and backtick strings and stripping unquoted # comments) and
# returns 0 only when an actual route or path matcher directive matches
# /.well-known/proxyctl-health.
caddyfile_has_health_route() {
  local path="$1"
  [[ -f "$path" ]] || return 1
  command -v python3 >/dev/null 2>&1 || return 1
  python3 - "$path" <<'PY' >/dev/null 2>&1
import sys

HEALTH = "/.well-known/proxyctl-health"
ROUTE_DIRS = {"handle", "handle_path", "route", "respond", "redir", "reverse_proxy", "file_server"}

def lex_lines(content):
    lines = []
    line = []
    cur = []
    quote = ""
    in_token = False
    in_comment = False
    i = 0
    n = len(content)
    while i < n:
        ch = content[i]
        if in_comment:
            if ch == "\n":
                in_comment = False
                if in_token:
                    line.append("".join(cur))
                    cur = []
                    in_token = False
                if line:
                    lines.append(line)
                    line = []
        elif quote:
            if quote == '"' and ch == "\\" and i + 1 < n:
                i += 1
                cur.append(content[i])
            elif ch == quote:
                quote = ""
                line.append("".join(cur))
                cur = []
                in_token = False
            else:
                cur.append(ch)
        elif ch == "#":
            if in_token:
                line.append("".join(cur))
                cur = []
                in_token = False
            in_comment = True
        elif ch in ('"', '`') and not in_token:
            quote = ch
            in_token = True
        elif ch == "\n":
            if in_token:
                line.append("".join(cur))
                cur = []
                in_token = False
            if line:
                lines.append(line)
                line = []
        elif ch in (" ", "\t", "\r"):
            if in_token:
                line.append("".join(cur))
                cur = []
                in_token = False
        else:
            cur.append(ch)
            in_token = True
        i += 1
    if in_token:
        line.append("".join(cur))
    if line:
        lines.append(line)
    return lines

with open(sys.argv[1], "r", encoding="utf-8") as f:
    content = f.read()

for toks in lex_lines(content):
    if len(toks) < 2:
        continue
    d = toks[0]
    if d in ROUTE_DIRS and toks[1] == HEALTH:
        sys.exit(0)
    if d == "path" and HEALTH in toks[1:]:
        sys.exit(0)
    if d.startswith("@") and len(toks) >= 3 and toks[1] == "path" and HEALTH in toks[2:]:
        sys.exit(0)
sys.exit(1)
PY
}

# require_pure_center_migrated enforces spec §4.2 item 3 for `update`:
# install.json has mode=="center", Caddyfile contains /.well-known/proxyctl-health,
# and neither legacy sing-box config nor systemd unit exists.
require_pure_center_migrated() {
  require_no_legacy_singbox || return 1
  if ! install_json_is_pure_center; then
    echo "ERROR: this subscription center has not been migrated to pure-center mode (install.json missing \"mode\": \"center\")." >&2
    echo "Re-run 'sudo ./install-proxy.sh <domain> [email]' to complete the one-shot pure-center migration before updating." >&2
    return 1
  fi
  if ! caddyfile_has_health_route "$CADDYFILE_PATH"; then
    echo "ERROR: $CADDYFILE_PATH is missing the /.well-known/proxyctl-health route required by pure-center mode." >&2
    echo "Re-run 'sudo ./install-proxy.sh <domain> [email]' to refresh Caddyfile before updating." >&2
    return 1
  fi
  return 0
}

# health_json_only_uninitialized_warn returns 0 iff $1 is valid proxyctl health
# JSON with a non-empty checks array where every non-pass entry has
# status=="warn" and code=="uninitialized_subscription" (spec §5.3).
health_json_only_uninitialized_warn() {
  local raw="$1"
  [[ -n "$raw" ]] || return 1
  command -v python3 >/dev/null 2>&1 || return 1
  python3 - "$raw" <<'PY' >/dev/null 2>&1
import json, sys
try:
    data = json.loads(sys.argv[1])
except Exception:
    sys.exit(1)
if not isinstance(data, dict):
    sys.exit(1)
checks = data.get("checks")
if not isinstance(checks, list) or len(checks) == 0:
    sys.exit(1)
saw_uninit = False
for c in checks:
    if not isinstance(c, dict):
        sys.exit(1)
    st = c.get("status")
    if st == "pass":
        continue
    if st == "warn" and c.get("code") == "uninitialized_subscription":
        saw_uninit = True
        continue
    sys.exit(1)
sys.exit(0 if saw_uninit else 1)
PY
}

# nodes_conf_has_enabled_nodes returns 0 iff $1 contains at least one enabled
# node (supports both sectioned and legacy formats).
nodes_conf_has_enabled_nodes() {
  local file="$1"
  [[ -f "$file" ]] || return 1
  if ! grep -Eqv '^[[:space:]]*(#|$)' "$file"; then
    return 1
  fi
  if ! nodes_conf_is_sectioned "$file"; then
    return 0
  fi
  awk '
    /^[[:space:]]*#/ || /^[[:space:]]*$/ { next }
    /^[[:space:]]*\[.*\][[:space:]]*$/ {
      if (in_sec && enabled) found = 1
      in_sec = 1
      enabled = 1
      next
    }
    in_sec && /^[[:space:]]*ENABLED[[:space:]]*=/ {
      val = $0
      sub(/^[[:space:]]*ENABLED[[:space:]]*=[[:space:]]*/, "", val)
      sub(/[[:space:]]*$/, "", val)
      if (tolower(val) == "false") enabled = 0
      else enabled = 1
    }
    END {
      if (in_sec && enabled) found = 1
      exit(found ? 0 : 1)
    }
  ' "$file"
}

install_preflight() {
  require_root
  require_supported_os
  acquire_installer_lock
  acquire_monitor_lock
  require_no_legacy_singbox || exit 1
  reject_if_incompatible_host
}

installer_preflight() {
  require_root
  require_supported_os
  acquire_installer_lock
  require_no_publish_txn
  require_subscription_center_role || exit 1
  prepare_runtime_dirs
}

log() {
  local msg="$1"
  echo -e "\n>>> $msg"
  if [[ "${LOG_FILE_READY:-0}" -eq 1 && -d "$LOG_DIR" ]]; then echo -e ">>> $msg" >> "$LOG_FILE"; fi
}

log_warn() {
  local msg="$1"
  echo -e "WARN: $msg" >&2
  if [[ "${LOG_FILE_READY:-0}" -eq 1 && -d "$LOG_DIR" ]]; then echo -e "WARN: $msg" >> "$LOG_FILE"; fi
}

log_error() {
  local msg="$1"
  echo -e "ERROR: $msg" >&2
  if [[ "${LOG_FILE_READY:-0}" -eq 1 && -d "$LOG_DIR" ]]; then echo -e "ERROR: $msg" >> "$LOG_FILE"; fi
}

die() {
  log_error "$1"
  exit 1
}

apt_update_or_die() {
  local err
  err="$(mktemp "/tmp/apt-update.err.XXXXXX")"
  if apt-get update -y > /dev/null 2>"$err"; then
    rm -f "$err"
    return
  fi

  if grep -qE 'NO_PUBKEY|EXPKEYSIG|KEYEXPIRED|not signed' "$err"; then
    log_error "apt-get update failed because an APT repository signature could not be verified."
  else
    log_error "apt-get update failed."
  fi
  sed 's/^/apt: /' "$err" >&2
  if [[ "${LOG_FILE_READY:-0}" -eq 1 && -d "$LOG_DIR" ]]; then
    sed 's/^/apt: /' "$err" >> "$LOG_FILE"
  fi
  rm -f "$err"
  return 1
}

validate_caddy_apt_source() {
  local source_file="$1" line normalized deb_count=0
  local repo="https://dl.cloudsmith.io/public/caddy/stable/deb/debian any-version main"
  local expected_deb="deb [signed-by=$CADDY_KEYRING] $repo"
  local expected_deb_src="deb-src [signed-by=$CADDY_KEYRING] $repo"

  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ "$line" =~ ^[[:space:]]*($|#) ]] && continue
    normalized="$(printf '%s' "$line" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' -e 's/[[:space:]][[:space:]]*/ /g')"
    if [[ "$normalized" == "$expected_deb" ]]; then
      ((deb_count += 1))
    elif [[ "$normalized" == "$expected_deb_src" ]]; then
      : # official source-package entry; cloudsmith now ships this alongside deb
    else
      return 1
    fi
  done < "$source_file"

  [[ "$deb_count" -eq 1 ]]
}

backup_caddy_apt_state() {
  local backup_dir="$1" source_dir source_file backup_file index=0 count
  source_dir="$(dirname "$CADDY_APT_LIST")"
  CADDY_APT_BACKUP_ORIGINALS=()
  CADDY_APT_BACKUP_FILES=()
  CADDY_APT_BACKUP_COMPLETE=0

  if [[ -f "$CADDY_KEYRING" || -L "$CADDY_KEYRING" ]]; then
    CADDY_APT_BACKUP_ORIGINALS+=("$CADDY_KEYRING")
  fi
  if [[ -L "$CADDY_APT_LIST" ]]; then
    CADDY_APT_BACKUP_ORIGINALS+=("$CADDY_APT_LIST")
  fi
  while IFS= read -r -d '' source_file; do
    if [[ "$source_file" == "$CADDY_APT_LIST" ]] || grep -q 'dl.cloudsmith.io/public/caddy/stable' "$source_file" 2>/dev/null; then
      if [[ "$source_file" != "$CADDY_APT_LIST" ]] && ! validate_caddy_apt_source "$source_file"; then
        log_error "Legacy Caddy source is mixed with or differs from the official repository: $source_file"
        return 1
      fi
      CADDY_APT_BACKUP_ORIGINALS+=("$source_file")
    fi
  done < <(find "$source_dir" -maxdepth 1 -type f \( -name '*.list' -o -name '*.sources' \) -print0 2>/dev/null)

  count="${#CADDY_APT_BACKUP_ORIGINALS[@]}"
  for ((index = 0; index < count; index += 1)); do
    source_file="${CADDY_APT_BACKUP_ORIGINALS[$index]}"
    backup_file="$backup_dir/$index"
    if ! mv "$source_file" "$backup_file"; then
      local j backed_up="${#CADDY_APT_BACKUP_FILES[@]}" rollback_ok=1
      for ((j = 0; j < backed_up; j += 1)); do
        if [[ -e "${CADDY_APT_BACKUP_FILES[$j]}" || -L "${CADDY_APT_BACKUP_FILES[$j]}" ]]; then
          if ! mv "${CADDY_APT_BACKUP_FILES[$j]}" "${CADDY_APT_BACKUP_ORIGINALS[$j]}"; then
            rollback_ok=0
          fi
        fi
      done
      if [[ "$rollback_ok" -eq 1 ]]; then
        rm -rf "$backup_dir"
      fi
      CADDY_APT_BACKUP_ORIGINALS=()
      CADDY_APT_BACKUP_FILES=()
      CADDY_APT_BACKUP_COMPLETE=0
      return 1
    fi
    CADDY_APT_BACKUP_FILES+=("$backup_file")
  done
  CADDY_APT_BACKUP_COMPLETE=1
}

restore_caddy_apt_state() {
  local backup_dir="$1" index count restore_ok=1
  [[ "${CADDY_APT_BACKUP_COMPLETE:-0}" -eq 1 && -d "$backup_dir" ]] || return 0
  rm -f "$CADDY_APT_LIST" "$CADDY_KEYRING"
  count="${#CADDY_APT_BACKUP_FILES[@]}"
  for ((index = 0; index < count; index += 1)); do
    if [[ -e "${CADDY_APT_BACKUP_FILES[$index]}" || -L "${CADDY_APT_BACKUP_FILES[$index]}" ]]; then
      if ! mv "${CADDY_APT_BACKUP_FILES[$index]}" "${CADDY_APT_BACKUP_ORIGINALS[$index]}"; then
        restore_ok=0
      fi
    fi
  done
  if [[ "$restore_ok" -eq 1 ]]; then
    rm -rf "$backup_dir"
  fi
  CADDY_APT_BACKUP_COMPLETE=0
}

discard_caddy_apt_state_backup() {
  rm -rf "$1"
}

prepare_caddy_apt_bootstrap() {
  local source_dir
  source_dir="$(dirname "$CADDY_APT_LIST")"
  install -d -m 0755 "$source_dir" "$(dirname "$CADDY_KEYRING")"
  CADDY_APT_BOOTSTRAP_DIR="$(mktemp -d "$source_dir/.caddy-apt-bootstrap.XXXXXX")"
  if ! backup_caddy_apt_state "$CADDY_APT_BOOTSTRAP_DIR"; then
    CADDY_APT_BOOTSTRAP_DIR=""
    return 1
  fi
  CADDY_APT_BOOTSTRAP_ORIGINALS=()
  CADDY_APT_BOOTSTRAP_FILES=()
  local index backup_count="${#CADDY_APT_BACKUP_ORIGINALS[@]}"
  for ((index = 0; index < backup_count; index += 1)); do
    CADDY_APT_BOOTSTRAP_ORIGINALS+=("${CADDY_APT_BACKUP_ORIGINALS[$index]}")
    CADDY_APT_BOOTSTRAP_FILES+=("${CADDY_APT_BACKUP_FILES[$index]}")
  done
}

restore_caddy_apt_bootstrap() {
  [[ -n "${CADDY_APT_BOOTSTRAP_DIR:-}" ]] || return 0
  CADDY_APT_BACKUP_ORIGINALS=()
  CADDY_APT_BACKUP_FILES=()
  local index bootstrap_count="${#CADDY_APT_BOOTSTRAP_ORIGINALS[@]}"
  for ((index = 0; index < bootstrap_count; index += 1)); do
    CADDY_APT_BACKUP_ORIGINALS+=("${CADDY_APT_BOOTSTRAP_ORIGINALS[$index]}")
    CADDY_APT_BACKUP_FILES+=("${CADDY_APT_BOOTSTRAP_FILES[$index]}")
  done
  CADDY_APT_BACKUP_COMPLETE=1
  restore_caddy_apt_state "$CADDY_APT_BOOTSTRAP_DIR"
  CADDY_APT_BOOTSTRAP_DIR=""
  CADDY_APT_BOOTSTRAP_ORIGINALS=()
  CADDY_APT_BOOTSTRAP_FILES=()
}

bootstrap_caddy_apt_before_dependencies() {
  prepare_caddy_apt_bootstrap || return 1
  if ! apt_update_or_die; then
    restore_caddy_apt_bootstrap
    return 1
  fi
}

install_caddy_apt_source() {
  (
  local key_tmp source_tmp keyring_tmp source_install_tmp state_backup
  local keyring_dir source_dir activated=0
  keyring_dir="$(dirname "$CADDY_KEYRING")"
  source_dir="$(dirname "$CADDY_APT_LIST")"
  install -d -m 0755 "$keyring_dir" "$source_dir"

  key_tmp="$(mktemp "/tmp/caddy-key.XXXXXX")"
  source_tmp="$(mktemp "/tmp/caddy-source.XXXXXX")"
  keyring_tmp="$(mktemp "$keyring_dir/.caddy-keyring.tmp.XXXXXX")"
  source_install_tmp="$(mktemp "$source_dir/.caddy-source.tmp.XXXXXX")"
  cleanup_caddy_apt_source() {
    rm -f "$key_tmp" "$source_tmp" "$keyring_tmp" "$source_install_tmp"
    if [[ "$activated" -eq 0 && -n "${state_backup:-}" ]]; then
      restore_caddy_apt_state "$state_backup"
    fi
  }
  trap cleanup_caddy_apt_source EXIT

  if ! curl -fsSL "$CADDY_GPG_URL" -o "$key_tmp"; then
    die "Failed to download Caddy APT signing key"
  fi

  if ! curl -fsSL "$CADDY_APT_SOURCE_URL" -o "$source_tmp"; then
    die "Failed to download the official Caddy APT source"
  fi

  if ! gpg --batch --show-keys --with-colons "$key_tmp" 2>/dev/null |
    awk -F: -v expected="$CADDY_SIGNING_FINGERPRINT" \
      '$1 == "fpr" && $10 == expected { found=1 } END { exit(found ? 0 : 1) }'
  then
    die "Downloaded Caddy signing key fingerprint mismatch"
  fi

  validate_caddy_apt_source "$source_tmp" || die "Downloaded Caddy APT source is not the exact official repository entry"

  if ! gpg --batch --yes --dearmor --output "$keyring_tmp" "$key_tmp"; then
    die "Failed to dearmor Caddy APT signing key"
  fi
  chmod 0644 "$keyring_tmp"
  install -m 0644 "$source_tmp" "$source_install_tmp"

  state_backup="$(mktemp -d "$source_dir/.caddy-apt-state.XXXXXX")"
  backup_caddy_apt_state "$state_backup" || die "Failed to safely back up existing Caddy APT configuration"
  mv -f "$keyring_tmp" "$CADDY_KEYRING" || die "Failed to activate Caddy APT signing key"
  mv -f "$source_install_tmp" "$CADDY_APT_LIST" || die "Failed to activate Caddy APT source"
  activated=1
  discard_caddy_apt_state_backup "$state_backup"
  cleanup_caddy_apt_source
  trap - EXIT
  )
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    return 1
  fi
}

install_proxyctl() {
  log "Installing proxyctl"
  PROXYCTL_VALIDATED_BIN=""

  local existing_sha recorded_sha existing_ver
  if [[ -x "$PROXYCTL_BIN" && -f "${PROXYCTL_BIN}.sha256" ]]; then
    existing_sha="$(sha256_file "$PROXYCTL_BIN" 2>/dev/null || true)"
    recorded_sha="$(tr -d '[:space:]' < "${PROXYCTL_BIN}.sha256")"
    if [[ -n "$existing_sha" && "$recorded_sha" == "$existing_sha" ]]; then
      existing_ver="$("$PROXYCTL_BIN" version 6>&- 7>&- 8>&- 9>&- 2>/dev/null || true)"
    else
      existing_ver=""
    fi
    if [[ "$existing_ver" == "$PROXYCTL_VERSION" ]] && "$PROXYCTL_BIN" monitor --help >/dev/null 2>&1 6>&- 7>&- 8>&- 9>&-; then
      PROXYCTL_VALIDATED_BIN="$PROXYCTL_BIN"
      return 0
    fi
    log "Installed proxyctl cannot be reused; downloading a verified replacement."
  fi

  local arch asset url tmp chk_url chk_tmp expected_sha256 expected_count
  case "$(uname -m)" in
    x86_64|amd64) arch="amd64" ;;
    aarch64|arm64) arch="arm64" ;;
    *)
      PROXYCTL_VALIDATED_BIN=""
      log_warn "Unsupported proxyctl architecture; using shell renderer."
      return 1
      ;;
  esac

  asset="proxyctl-linux-${arch}"
  url="https://github.com/${PROXYCTL_REPOSITORY}/releases/download/${PROXYCTL_VERSION}/${asset}"
  chk_url="https://github.com/${PROXYCTL_REPOSITORY}/releases/download/${PROXYCTL_VERSION}/checksums.txt"
  tmp="$(mktemp "/tmp/proxyctl.XXXXXX")"
  chk_tmp="$(mktemp "/tmp/proxyctl.checksums.XXXXXX")"

  if ! curl -fsSL "$url" -o "$tmp" 6>&- 7>&- 8>&- 9>&- || ! curl -fsSL "$chk_url" -o "$chk_tmp" 6>&- 7>&- 8>&- 9>&-; then
    rm -f "$tmp" "$chk_tmp"
    PROXYCTL_VALIDATED_BIN=""
    log_warn "Failed to download proxyctl or checksums; using shell renderer."
    return 1
  fi

  expected_count="$(awk -v asset="$asset" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && ($2 == asset || $2 == "*" asset) { count++ } END { print count+0 }' "$chk_tmp")"
  expected_sha256="$(awk -v asset="$asset" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && ($2 == asset || $2 == "*" asset) { print tolower($1) }' "$chk_tmp")"
  if [[ "$expected_count" != "1" || -z "$expected_sha256" ]]; then
    rm -f "$tmp" "$chk_tmp"
    PROXYCTL_VALIDATED_BIN=""
    log_warn "Checksum entry not found for $asset; using shell renderer."
    return 1
  fi
  if [[ "$(sha256_file "$tmp" 2>/dev/null || true)" != "$expected_sha256" ]]; then
    rm -f "$tmp" "$chk_tmp"
    PROXYCTL_VALIDATED_BIN=""
    log_warn "proxyctl checksum mismatch; using shell renderer."
    return 1
  fi
  rm -f "$chk_tmp"

  chmod 0755 "$tmp"
  local ver_out
  ver_out="$("$tmp" version 6>&- 7>&- 8>&- 9>&- 2>/dev/null || true)"
  if [[ "$ver_out" != "$PROXYCTL_VERSION" ]]; then
    rm -f "$tmp"
    PROXYCTL_VALIDATED_BIN=""
    log_warn "Downloaded proxyctl binary version mismatch ('$ver_out' != '$PROXYCTL_VERSION'); using shell renderer."
    return 1
  fi
  if ! "$tmp" monitor --help >/dev/null 2>&1 6>&- 7>&- 8>&- 9>&-; then
    rm -f "$tmp"
    PROXYCTL_VALIDATED_BIN=""
    log_warn "Downloaded proxyctl does not support monitor; using shell renderer."
    return 1
  fi

  if ! compat_check_reality_candidate "$tmp" install; then
    rm -f "$tmp"
    die "Candidate proxyctl failed Reality compatibility check; installation aborted without replacing $PROXYCTL_BIN."
  fi

  local bin_dir bin_tmp sidecar_tmp
  bin_dir="$(dirname "$PROXYCTL_BIN")"
  install -d -m 0755 "$bin_dir"
  bin_tmp="$(mktemp "$bin_dir/.proxyctl.tmp.XXXXXX")"
  sidecar_tmp="$(mktemp "$bin_dir/.proxyctl.sha256.tmp.XXXXXX")"
  install -m 0755 "$tmp" "$bin_tmp"
  printf '%s\n' "$expected_sha256" > "$sidecar_tmp"
  chmod 0644 "$sidecar_tmp"
  mv -f "$bin_tmp" "$PROXYCTL_BIN"
  mv -f "$sidecar_tmp" "${PROXYCTL_BIN}.sha256"
  release_reality_lock
  rm -f "$tmp"
  hash -r 2>/dev/null || true
  PROXYCTL_VALIDATED_BIN="$PROXYCTL_BIN"
  return 0
}

trim() {
  local value="$1"
  value="${value#"${value%%[![:space:]]*}"}"
  value="${value%"${value##*[![:space:]]}"}"
  printf '%s' "$value"
}

yaml_quote() {
  local value="$1"
  if [[ "$value" =~ [[:cntrl:]] ]]; then
    die "Invalid configuration value: contains control characters."
  fi
  value="${value//\\/\\\\}"
  value="${value//\"/\\\"}"
  printf '"%s"' "$value"
}

contains_control_chars() {
  local value="$1"
  [[ "$value" == *$'\n'* || "$value" == *$'\r'* || "$value" == *$'\t'* ]]
}

url_encode_component() {
  local value="$1"
  local i char hex
  local LC_ALL=C

  for ((i = 0; i < ${#value}; i++)); do
    char="${value:i:1}"
    case "$char" in
      [A-Za-z0-9.~_-]) printf '%s' "$char" ;;
      *) printf -v hex '%02X' "'$char"; printf '%%%s' "$hex" ;;
    esac
  done
}

validate_node_fields() {
  local line_no="$1"
  local name="$2"
  local server="$3"
  local port="$4"
  local password="$5"
  local obfs_password="$6"
  local sni="$7"

  for value in "$name" "$server" "$port" "$password" "$obfs_password" "$sni"; do
    if contains_control_chars "$value"; then
      die "nodes.conf line $line_no: control characters are not allowed"
    fi
  done

  if [[ -z "$name" || -z "$server" || -z "$port" || -z "$password" || -z "$obfs_password" || -z "$sni" ]]; then
    die "nodes.conf line $line_no: empty field"
  fi

  case "$name" in
    DIRECT|自动选择|节点选择)
      die "nodes.conf line $line_no: reserved node name: $name"
      ;;
    *"|"*)
      die "nodes.conf line $line_no: node name cannot contain pipe character"
      ;;
  esac

  if [[ "$server" == *" "* || "$server" == *"/"* || "$server" == *":"* || "$server" == *"|"* ]]; then
    die "nodes.conf line $line_no: server contains invalid characters"
  fi

  if [[ "$sni" == *" "* || "$sni" == *"/"* || "$sni" == *":"* || "$sni" == *"|"* ]]; then
    die "nodes.conf line $line_no: sni contains invalid characters"
  fi

  if [[ ! "$port" =~ ^[0-9]+$ || "$port" -lt 1 || "$port" -gt 65535 ]]; then
    die "nodes.conf line $line_no: invalid port"
  fi
  if [[ "$password" == *CHANGE_ME* || "$obfs_password" == *CHANGE_ME* ]]; then
    die "nodes.conf line $line_no: replace placeholder secrets"
  fi
}

# nodes_conf_is_sectioned reports (via exit status) whether $1's first
# meaningful (non-blank, non-comment) line starts a [section] header.
# Detection matches internal/nodes.detectFormat exactly.
nodes_conf_is_sectioned() {
  local file="$1"
  local line
  [[ -f "$file" && -r "$file" ]] || return 1
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="$(trim "$line")"
    [[ -z "$line" || "$line" == \#* ]] && continue
    [[ "$line" == \[*  ]] && return 0
    return 1
  done < "$file"
  return 1
}

write_subscriptions_with_shell() {
  local nodes_file="$1"
  local output_dir="$2"
  local clash_tmp sr_tmp line line_no
  local name server port password obfs_password sni extra
  local node_count=0 seen_nodes=$'\n'

  mkdir -p "$output_dir"
  clash_tmp="$(mktemp "$output_dir/.clash.yaml.tmp.XXXXXX")"
  sr_tmp="$(mktemp "$output_dir/.sr.txt.tmp.XXXXXX")"

  cat > "$clash_tmp" <<'EOF'
mixed-port: 7890
allow-lan: false
mode: rule
log-level: info
ipv6: false

tun:
  enable: true
  stack: mixed
  auto-route: true
  auto-redirect: true
  strict-route: true
  mtu: 1400
  dns-hijack:
    - any:53

dns:
  enable: true
  ipv6: false
  enhanced-mode: fake-ip
  fake-ip-range: 198.18.0.1/16
  nameserver:
    - https://dns.alidns.com/dns-query
    - https://doh.pub/dns-query
  fallback:
    - https://1.1.1.1/dns-query
    - https://8.8.8.8/dns-query
  proxy-server-nameserver:
    - https://1.1.1.1/dns-query
    - https://8.8.8.8/dns-query
  fake-ip-filter:
    - "*.lan"
    - "*.local"
    - "*.msftconnecttest.com"
    - "*.msftncsi.com"

proxies:
EOF

  line_no=0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line_no=$((line_no + 1))
    line="$(trim "$line")"
    [[ -z "$line" || "$line" == \#* ]] && continue

    IFS='|' read -r name server port password obfs_password sni extra <<< "$line"
    if [[ -n "${extra:-}" ]]; then
      die "nodes.conf line $line_no: expected 6 fields"
    fi
    name="$(trim "$name")"
    server="$(trim "$server")"
    port="$(trim "$port")"
    password="$(trim "$password")"
    obfs_password="$(trim "$obfs_password")"
    sni="$(trim "$sni")"
    validate_node_fields "$line_no" "$name" "$server" "$port" "$password" "$obfs_password" "$sni"
    if [[ "$seen_nodes" == *$'\n'"$name"$'\n'* ]]; then
      die "nodes.conf line $line_no: duplicate node name $name"
    fi
    seen_nodes+="$name"$'\n'
    node_count=$((node_count + 1))

    {
      printf '  - name: %s\n' "$(yaml_quote "$name")"
      printf '    type: hysteria2\n'
      printf '    server: %s\n' "$(yaml_quote "$server")"
      printf '    port: %s\n' "$port"
      printf '    password: %s\n' "$(yaml_quote "$password")"
      printf '    obfs: salamander\n'
      printf '    obfs-password: %s\n' "$(yaml_quote "$obfs_password")"
      printf '    sni: %s\n' "$(yaml_quote "$sni")"
      printf '    skip-cert-verify: true\n'
      printf '    alpn: [h3]\n'
    } >> "$clash_tmp"

    {
      printf 'hysteria2://%s@%s:%s/?sni=%s&insecure=1&obfs=salamander&obfs-password=%s#%s\n' \
        "$(url_encode_component "$password")" \
        "$server" \
        "$port" \
        "$(url_encode_component "$sni")" \
        "$(url_encode_component "$obfs_password")" \
        "$(url_encode_component "$name")"
    } >> "$sr_tmp"
  done < "$nodes_file"

  if [[ "$node_count" -eq 0 ]]; then
    die "nodes.conf has no nodes"
  fi

  cat >> "$clash_tmp" <<'EOF'

proxy-groups:
  - name: 节点选择
    type: select
    proxies:
      - 自动选择
EOF

  while IFS= read -r line || [[ -n "$line" ]]; do
    line="$(trim "$line")"
    [[ -z "$line" || "$line" == \#* ]] && continue
    IFS='|' read -r name _ <<< "$line"
    name="$(trim "$name")"
    printf '      - %s\n' "$(yaml_quote "$name")" >> "$clash_tmp"
  done < "$nodes_file"

  cat >> "$clash_tmp" <<'EOF'
      - DIRECT

  - name: 自动选择
    type: url-test
    url: http://www.gstatic.com/generate_204
    interval: 300
    tolerance: 50
    proxies:
EOF

  while IFS= read -r line || [[ -n "$line" ]]; do
    line="$(trim "$line")"
    [[ -z "$line" || "$line" == \#* ]] && continue
    IFS='|' read -r name _ <<< "$line"
    name="$(trim "$name")"
    printf '      - %s\n' "$(yaml_quote "$name")" >> "$clash_tmp"
  done < "$nodes_file"

  cat >> "$clash_tmp" <<'EOF'

rule-providers:
  private:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/private.yaml
    path: ./ruleset/private.yaml
    interval: 86400
  cn:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/cn.yaml
    path: ./ruleset/cn.yaml
    interval: 86400
  geolocation-cn:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/geolocation-cn.yaml
    path: ./ruleset/geolocation-cn.yaml
    interval: 86400
  geolocation-not-cn:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/geolocation-!cn.yaml
    path: ./ruleset/geolocation-not-cn.yaml
    interval: 86400
  google:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/google.yaml
    path: ./ruleset/google.yaml
    interval: 86400
  openai:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/openai.yaml
    path: ./ruleset/openai.yaml
    interval: 86400
  anthropic:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/anthropic.yaml
    path: ./ruleset/anthropic.yaml
    interval: 86400
  github:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/github.yaml
    path: ./ruleset/github.yaml
    interval: 86400
  apple-cn:
    type: http
    behavior: domain
    url: https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/apple-cn.yaml
    path: ./ruleset/apple-cn.yaml
    interval: 86400

rules:
  - DOMAIN,play.googleapis.com,节点选择
  - DOMAIN,android.clients.google.com,节点选择
  - DOMAIN,android.googleapis.com,节点选择
  - DOMAIN-SUFFIX,play.google.com,节点选择
  - DOMAIN-SUFFIX,googleplay.com,节点选择
  - DOMAIN-SUFFIX,googleapis.com,节点选择
  - DOMAIN-SUFFIX,googleapis.cn,节点选择
  - DOMAIN-SUFFIX,gvt1.com,节点选择
  - DOMAIN-SUFFIX,gvt2.com,节点选择
  - DOMAIN-SUFFIX,ggpht.com,节点选择
  - DOMAIN-SUFFIX,googleusercontent.com,节点选择
  - DOMAIN-SUFFIX,googleusercontent.cn,节点选择
  - DOMAIN-SUFFIX,android.com,节点选择
  - DOMAIN-SUFFIX,google.com,节点选择
  - DOMAIN-SUFFIX,chatgpt.com,节点选择
  - DOMAIN-SUFFIX,openai.com,节点选择
  - DOMAIN-SUFFIX,oaistatic.com,节点选择
  - DOMAIN-SUFFIX,oaiusercontent.com,节点选择
  - DOMAIN-SUFFIX,anthropic.com,节点选择
  - DOMAIN-SUFFIX,claude.ai,节点选择
  - DOMAIN-SUFFIX,github.com,节点选择
  - DOMAIN-SUFFIX,githubusercontent.com,节点选择
  - RULE-SET,google,节点选择
  - RULE-SET,openai,节点选择
  - RULE-SET,anthropic,节点选择
  - RULE-SET,github,节点选择
  - RULE-SET,private,DIRECT
  - RULE-SET,apple-cn,DIRECT
  - RULE-SET,cn,DIRECT
  - RULE-SET,geolocation-cn,DIRECT
  - RULE-SET,geolocation-not-cn,节点选择
  - GEOIP,CN,DIRECT
  - MATCH,节点选择
EOF

  mv "$clash_tmp" "$output_dir/clash.yaml"
  mv "$sr_tmp" "$output_dir/sr.txt"
  chmod 0644 "$output_dir/clash.yaml" "$output_dir/sr.txt"
  log "Generated $node_count node subscription files with shell renderer (no service policy groups)"
}

run_proxyctl_merge() {
  local nodes_file="$1"
  local output_dir="$2"

  if [[ -n "$PROXYCTL_VALIDATED_BIN" && -x "$PROXYCTL_VALIDATED_BIN" ]]; then
    local handoff_mode
    handoff_mode="$(probe_proxyctl_fd_handoff "$PROXYCTL_VALIDATED_BIN" merge)" || \
      die "Cannot probe proxyctl merge fd-handoff capability; refusing to run."
    if [[ "$handoff_mode" == "supported" ]]; then
      "$PROXYCTL_VALIDATED_BIN" merge --l1-fd=9 --l2-fd=8 --nodes "$nodes_file" --output "$output_dir"
    else
      "$PROXYCTL_VALIDATED_BIN" merge --nodes "$nodes_file" --output "$output_dir" 8>&- 9>&-
    fi
  else
    if nodes_conf_is_sectioned "$nodes_file"; then
      die "nodes.conf is in sectioned format; the shell fallback renderer only supports legacy Hysteria2 format. Install a validated proxyctl binary and re-run merge."
    fi
    log_warn "Validated proxyctl unavailable; falling back to shell renderer (no service policy groups). Install proxyctl ${PROXYCTL_VERSION} and re-run merge to regenerate the full subscription."
    write_subscriptions_with_shell "$nodes_file" "$output_dir"
  fi
}



# 2. Disk Check
check_disk() {
  local mnt="$1"
  local avail
  avail=$(df -m "$mnt" | awk 'NR==2 {print $4}')
  if [[ "$avail" -lt 512 ]]; then
    die "Insufficient disk space on $mnt. At least 512MB required."
  fi
}

# cmd_install performs the installation. Its body is the original top-level
# script moved verbatim: the lines are deliberately not re-indented, so this
# refactor stays auditable line by line (git diff -w shows only the wrapper)
# and the heredocs that generate configuration files keep their exact bytes.
cmd_install() {
POSITIONAL=()

while [[ "$#" -gt 0 ]]; do
  case "$1" in
    install) shift ;;
    --domain)
      [[ $# -ge 2 && "$2" != --* ]] || { echo "Missing value for --domain" >&2; usage; exit 1; }
      DOMAIN="$2"
      shift 2
      ;;
    --email)
      [[ $# -ge 2 && "$2" != --* ]] || { echo "Missing value for --email" >&2; usage; exit 1; }
      EMAIL="$2"
      EMAIL_EXPLICIT=true
      shift 2
      ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "Unknown parameter: $1" >&2; usage; exit 1 ;;
    *) POSITIONAL+=("$1"); shift ;;
  esac
done

if [[ ${#POSITIONAL[@]} -gt 2 ]]; then
  echo "Too many positional parameters: ${POSITIONAL[*]}" >&2
  usage
  exit 1
fi

if [[ ${#POSITIONAL[@]} -ge 1 ]]; then
  if [[ -n "$DOMAIN" ]]; then
    echo "Domain provided both positionally and with --domain" >&2
    usage
    exit 1
  fi
  DOMAIN="${POSITIONAL[0]}"
fi

if [[ ${#POSITIONAL[@]} -ge 2 ]]; then
  if [[ "$EMAIL_EXPLICIT" == true ]]; then
    echo "Email provided both positionally and with --email" >&2
    usage
    exit 1
  fi
  EMAIL="${POSITIONAL[1]}"
fi

if [[ -z "$DOMAIN" ]]; then
  echo "Missing required domain" >&2
  usage
  exit 1
fi

if [[ "$DOMAIN" =~ :// || "$DOMAIN" == */* || "$DOMAIN" == *:* || "$DOMAIN" == *[[:space:]]* || "$DOMAIN" != *.* ]]; then
  echo "Domain must be a hostname only, for example: sub.example.com" >&2
  exit 1
fi

install_preflight

check_disk "/"
check_disk "/tmp"

# 3. Port Check
log "Checking ports"
check_tcp_port() {
  local port="$1"
  local allowed_proc="$2"
  if ss -lntp | grep -qE "[:.]${port}[[:space:]]"; then
    local pids
    pids=$(ss -lntp | grep -E "[:.]${port}[[:space:]]" | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u)
    for pid in $pids; do
      local exe
      exe=$(readlink -f /proc/"$pid"/exe 2>/dev/null || echo "unknown")
      if [[ "$exe" != *"$allowed_proc"* ]]; then
         die "TCP $port is occupied by another process: PID $pid ($exe)"
      fi
    done
  fi
}
check_tcp_port 80 "caddy"
check_tcp_port 443 "caddy"

# Ensure curl is available on minimal Debian/Ubuntu hosts before downloading
# proxyctl, without creating any subscription-center config/state/log dirs yet.
# Always restore quarantined Caddy APT sources immediately afterwards so a
# subsequent proxyctl compatibility-check failure leaves APT state intact.
if ! command -v curl >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  if ! bootstrap_caddy_apt_before_dependencies; then
    die "apt-get update failed after quarantining the Caddy APT configuration"
  fi
  if ! apt-get install -y curl ca-certificates > /dev/null; then
    restore_caddy_apt_bootstrap
    die "Failed to install curl before proxyctl compatibility check"
  fi
  restore_caddy_apt_bootstrap
fi

# Install and compatibility-check proxyctl BEFORE creating runtime directories
# or mutating any config/state files, so a failed Reality compatibility check
# leaves disk untouched and fresh-install role rechecks stay StatusNo.
if ! install_proxyctl; then
  log_error "proxyctl with monitor support is required; installation cannot enable monitoring."
  die "proxyctl installation failed."
fi

prepare_runtime_dirs

# 4. Old Config Migration
if [[ ! -f "$MIGRATION_FILE" ]]; then
  log "Checking migrations"
  migrated=false
  if [[ ! -f "$TOKEN_FILE" && -f "/etc/proxy-sub-token" ]]; then
    log "Migrating old proxy-sub-token to $TOKEN_FILE"
    cp -p "/etc/proxy-sub-token" "$TOKEN_FILE"
    chmod 600 "$TOKEN_FILE"
    migrated=true
  fi
  migration_tmp="$(mktemp "$STATE_DIR/.migration.tmp.XXXXXX")"
  {
    printf 'completed_at=%s\n' "$(date -Is)"
    printf 'migrated=%s\n' "$migrated"
  } > "$migration_tmp"
  chmod 0600 "$migration_tmp"
  mv "$migration_tmp" "$MIGRATION_FILE"
fi

# 5. Load or Generate Subscription Token
log "Setting up subscription token"
if [[ -f "$TOKEN_FILE" ]]; then
  TOKEN="$(tr -d '[:space:]' < "$TOKEN_FILE")"
  if [[ ! "$TOKEN" =~ ^[A-Fa-f0-9]{32}$ ]]; then
    die "Invalid token file: must be a 32-character hex string. Please repair or remove it."
  fi
else
  TOKEN="$(openssl rand -hex 16)"
  printf '%s\n' "$TOKEN" > "$TOKEN_FILE"
  chmod 600 "$TOKEN_FILE"
fi

OUT="$SUB_ROOT/$TOKEN"
mkdir -p "$OUT"

# 6. Install Dependencies & Caddy
log "Installing dependencies"
export DEBIAN_FRONTEND=noninteractive
if ! bootstrap_caddy_apt_before_dependencies; then
  die "apt-get update failed after quarantining the Caddy APT configuration"
fi
if ! apt-get install -y curl wget tar openssl ca-certificates gnupg debian-keyring debian-archive-keyring apt-transport-https qrencode > /dev/null; then
  restore_caddy_apt_bootstrap
  die "Failed to install dependencies after quarantining the Caddy APT configuration"
fi

log "Installing Caddy"
if ! install_caddy_apt_source; then
  restore_caddy_apt_bootstrap
  die "Failed to install the verified Caddy APT configuration"
fi
if ! apt_update_or_die; then
  restore_caddy_apt_bootstrap
  die "apt-get update failed after installing the verified Caddy APT configuration"
fi
discard_caddy_apt_state_backup "$CADDY_APT_BOOTSTRAP_DIR"
CADDY_APT_BOOTSTRAP_DIR=""
if ! command -v caddy >/dev/null 2>&1; then
  apt-get install -y caddy > /dev/null
fi

# 9. Configure Nodes
log "Configuring nodes"
if [[ ! -f "$NODES_CONF" ]]; then
  printf '# schema-version: 2\n' > "$NODES_CONF"
  chmod 0600 "$NODES_CONF"
fi

if nodes_conf_has_enabled_nodes "$NODES_CONF"; then
  run_proxyctl_merge "$NODES_CONF" "$OUT"
else
  log "No enabled nodes in $NODES_CONF yet; skipping initial subscription merge."
  log "Add and publish your first node with: sudo proxyctl node add --publish ..."
fi

# Caddy runs as the caddy user and must be able to traverse the subscription path.
chown root:root /var/www
chmod 0755 /var/www
chown -R caddy:caddy "$SUB_ROOT"
find "$SUB_ROOT" -type d -exec chmod 755 {} +
find "$SUB_ROOT" -type f -exec chmod 644 {} +

# 10. Configure Caddy
log "Configuring Caddy"
TS="$(date +%Y%m%d%H%M%S)"
CADDY_TMP="$(mktemp "/etc/caddy/.Caddyfile.tmp.XXXXXX")"
cat > "$CADDY_TMP" <<EOF
{
  email $EMAIL
  http_port 80
  servers {
    protocols h1 h2
  }
}
$DOMAIN {
  handle /.well-known/proxyctl-health {
    respond "ok" 200
  }
  root * $SUB_ROOT
  file_server
}
EOF

caddy fmt --overwrite "$CADDY_TMP" >/dev/null
if ! CADDY_VALIDATE_ERROR="$(caddy validate --config "$CADDY_TMP" --adapter caddyfile 2>&1)"; then
  log_error "caddy validate failed: $CADDY_VALIDATE_ERROR"
  rm -f "$CADDY_TMP"
  die "caddy validate failed. Review the Caddy error above and $LOG_FILE."
fi

if [[ -f "/etc/caddy/Caddyfile" ]]; then
  cp -p "/etc/caddy/Caddyfile" "/etc/caddy/Caddyfile.previous.$TS"
fi
chown root:caddy "$CADDY_TMP"
chmod 0640 "$CADDY_TMP"
mv "$CADDY_TMP" "/etc/caddy/Caddyfile"

if systemctl is-active --quiet caddy; then
  if ! caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
    log_error "caddy reload failed, restoring previous config"
    if [[ -f "/etc/caddy/Caddyfile.previous.$TS" ]]; then
      mv "/etc/caddy/Caddyfile.previous.$TS" "/etc/caddy/Caddyfile"
      caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1 || true
      if ! systemctl is-active --quiet caddy; then
        die "caddy health check failed even after rollback."
      fi
    fi
    die "Failed to reload caddy with new config."
  fi
else
  if ! systemctl enable --now caddy; then
    log_error "Failed to start caddy with new config."
    if [[ -f "/etc/caddy/Caddyfile.previous.$TS" ]]; then
      mv "/etc/caddy/Caddyfile.previous.$TS" "/etc/caddy/Caddyfile"
      systemctl restart caddy || true
    else
      rm -f /etc/caddy/Caddyfile
      systemctl stop caddy || true
    fi
    die "Caddy failed to start. Configuration reverted."
  fi
fi

# Check external & local access via built-in /.well-known/proxyctl-health
CADDY_PROBE_ROLLED_BACK=0
rollback_caddy_after_probe() {
  trap '' INT TERM
  if [[ "$CADDY_PROBE_ROLLED_BACK" -eq 1 ]]; then
    return 0
  fi
  CADDY_PROBE_ROLLED_BACK=1
  rm -f "$health_body_tmp"
  log_error "Restoring previous Caddyfile."
  if [[ -f "/etc/caddy/Caddyfile.previous.$TS" ]]; then
    mv "/etc/caddy/Caddyfile.previous.$TS" "/etc/caddy/Caddyfile"
    caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1 || log_warn "Restored Caddyfile failed validation"
    systemctl restart caddy || true
  else
    rm -f /etc/caddy/Caddyfile
    systemctl stop caddy || true
  fi
}

status="000"
health_body=""
curl_err=""
health_body_tmp="$(mktemp "/tmp/.proxyctl-caddy-health.XXXXXX")"
trap 'rm -f "$health_body_tmp"' EXIT
trap 'rollback_caddy_after_probe; exit 130' INT
trap 'rollback_caddy_after_probe; exit 143' TERM
for i in $(seq 1 24); do
  : > "$health_body_tmp"
  curl_out="$(
    curl -sk \
      -o "$health_body_tmp" \
      -w '%{http_code}' \
      --resolve "$DOMAIN:443:127.0.0.1" \
      --connect-timeout 5 \
      --max-time 10 \
      "https://$DOMAIN/.well-known/proxyctl-health" 2>&1 || true
  )"

  if [[ "$curl_out" =~ ^[0-9]{3}$ ]]; then
    status="$curl_out"
    curl_err=""
    health_body="$(tr -d '[:space:]' < "$health_body_tmp" 2>/dev/null || true)"
  else
    status="000"
    curl_err="$curl_out"
    health_body=""
  fi

  [[ "$status" == "200" && "$health_body" == "ok" ]] && break

  if [[ "$status" == "403" ]]; then
    log_error "Caddy returned HTTP 403. Check /etc/caddy/Caddyfile."
    break
  fi
  sleep 5
done
rm -f "$health_body_tmp"
trap - EXIT INT TERM

if [[ "$status" != "200" || "$health_body" != "ok" ]]; then
  if [[ -n "$curl_err" ]]; then
    log_error "Local Caddy health check failed. Last curl error: $curl_err"
  else
    log_error "Local Caddy health check failed with HTTP $status (body='${health_body}')."
  fi
  rollback_caddy_after_probe
  die "Caddy health check failed."
fi

if ! curl -sf --connect-timeout 10 --max-time 15 "https://$DOMAIN/.well-known/proxyctl-health" >/dev/null; then
  log_warn "External curl check to Caddy failed. This may be due to DNS propagation."
fi

# 11. Monitor
MONITOR_UNIT_DIR="${MONITOR_UNIT_DIR:-/etc/systemd/system}"
MONITOR_SVC_TMP="$(mktemp "$MONITOR_UNIT_DIR/.proxyctl-monitor.service.tmp.XXXXXX")"
MONITOR_TIMER_TMP="$(mktemp "$MONITOR_UNIT_DIR/.proxyctl-monitor.timer.tmp.XXXXXX")"

cat > "$MONITOR_SVC_TMP" <<'EOF2'
[Unit]
Description=Proxyctl Health Monitor

[Service]
Type=oneshot
ExecStart=/usr/local/bin/proxyctl monitor
SuccessExitStatus=2
EOF2

cat > "$MONITOR_TIMER_TMP" <<'EOF2'
[Unit]
Description=Proxyctl Health Monitor Timer

[Timer]
OnCalendar=*:0/5
Persistent=true
AccuracySec=15s
RandomizedDelaySec=15s

[Install]
WantedBy=timers.target
EOF2

chmod 0644 "$MONITOR_SVC_TMP" "$MONITOR_TIMER_TMP"
MONITOR_BACKUP_DIR="$(mktemp -d /tmp/proxyctl-monitor-backup.XXXXXX)"
monitor_cleanup_on_error() {
  rm -f "$MONITOR_SVC_TMP" "$MONITOR_TIMER_TMP"
  rm -rf "$MONITOR_BACKUP_DIR"
}
trap monitor_cleanup_on_error EXIT
MONITOR_HAD_SVC=false
MONITOR_HAD_TIMER=false
MONITOR_ENABLEMENT_STATE=""
MONITOR_WAS_ACTIVE=false
if [[ -e "$MONITOR_UNIT_DIR/proxyctl-monitor.service" ]]; then
  cp -a "$MONITOR_UNIT_DIR/proxyctl-monitor.service" "$MONITOR_BACKUP_DIR/service"
  MONITOR_HAD_SVC=true
fi
if [[ -e "$MONITOR_UNIT_DIR/proxyctl-monitor.timer" ]]; then
  cp -a "$MONITOR_UNIT_DIR/proxyctl-monitor.timer" "$MONITOR_BACKUP_DIR/timer"
  MONITOR_HAD_TIMER=true
  MONITOR_ENABLEMENT_STATE=""
  if ! MONITOR_ENABLEMENT_STATE="$(systemctl is-enabled proxyctl-monitor.timer 2>/dev/null)"; then
    case "$MONITOR_ENABLEMENT_STATE" in
      disabled|indirect|static|masked) ;;
      *) die "Unable to determine proxyctl-monitor timer enablement state." ;;
    esac
  fi
  case "$MONITOR_ENABLEMENT_STATE" in
    enabled|enabled-runtime|disabled|indirect|static|masked) ;;
    *) die "Unable to determine proxyctl-monitor timer enablement state." ;;
  esac

  MONITOR_ACTIVE_STATE=""
  if ! MONITOR_ACTIVE_STATE="$(systemctl is-active proxyctl-monitor.timer 2>/dev/null)"; then
    case "$MONITOR_ACTIVE_STATE" in
      inactive|failed|deactivating|activating) ;;
      *) die "Unable to determine proxyctl-monitor timer active state." ;;
    esac
  fi
  case "$MONITOR_ACTIVE_STATE" in
    active) MONITOR_WAS_ACTIVE=true ;;
    inactive|failed|deactivating|activating) MONITOR_WAS_ACTIVE=false ;;
    *) die "Unable to determine proxyctl-monitor timer active state." ;;
  esac
fi

restore_monitor_units() {
  systemctl disable --now proxyctl-monitor.timer >/dev/null 2>&1 || true
  if [[ "$MONITOR_HAD_SVC" == true ]]; then
    mv -f "$MONITOR_BACKUP_DIR/service" "$MONITOR_UNIT_DIR/proxyctl-monitor.service"
  else
    rm -f "$MONITOR_UNIT_DIR/proxyctl-monitor.service"
  fi
  if [[ "$MONITOR_HAD_TIMER" == true ]]; then
    mv -f "$MONITOR_BACKUP_DIR/timer" "$MONITOR_UNIT_DIR/proxyctl-monitor.timer"
  else
    rm -f "$MONITOR_UNIT_DIR/proxyctl-monitor.timer"
  fi
  systemctl daemon-reload || true
  if [[ "$MONITOR_HAD_TIMER" == true ]]; then
    case "$MONITOR_ENABLEMENT_STATE" in
      enabled) systemctl enable proxyctl-monitor.timer >/dev/null 2>&1 || true ;;
      enabled-runtime) systemctl enable --runtime proxyctl-monitor.timer >/dev/null 2>&1 || true ;;
      disabled|indirect|static|masked) systemctl disable proxyctl-monitor.timer >/dev/null 2>&1 || true ;;
    esac
    if [[ "$MONITOR_WAS_ACTIVE" == true ]]; then
      systemctl start proxyctl-monitor.timer >/dev/null 2>&1 || true
    else
      systemctl stop proxyctl-monitor.timer >/dev/null 2>&1 || true
    fi
  fi
  rm -rf "$MONITOR_BACKUP_DIR"
}

if ! mv "$MONITOR_SVC_TMP" "$MONITOR_UNIT_DIR/proxyctl-monitor.service" ||
   ! mv "$MONITOR_TIMER_TMP" "$MONITOR_UNIT_DIR/proxyctl-monitor.timer" ||
   ! systemctl daemon-reload ||
   ! systemctl enable --now proxyctl-monitor.timer; then
  log_error "Failed to activate proxyctl-monitor units; restoring previous units."
  rm -f "$MONITOR_SVC_TMP" "$MONITOR_TIMER_TMP"
  restore_monitor_units
  die "Failed to activate proxyctl-monitor timer."
fi
rm -rf "$MONITOR_BACKUP_DIR"
trap - EXIT

# 12. Sysctl
cat > /etc/sysctl.d/99-proxy-installer.conf <<'EOF'
net.core.default_qdisc=fq
net.ipv4.tcp_congestion_control=bbr
EOF
sysctl --system >/dev/null 2>&1 || true

# 13. Write install state
INSTALL_JSON="$BASE_DIR/install.json"
INSTALL_JSON_TMP="$(mktemp "$BASE_DIR/.install.json.tmp.XXXXXX")"
trap 'rm -f "$INSTALL_JSON_TMP"' EXIT
cat > "$INSTALL_JSON_TMP" <<EOF2
{
  "mode": "center",
  "domain": "$DOMAIN",
  "caddy_config": "/etc/caddy/Caddyfile",
  "subscription_root": "$SUB_ROOT",
  "token_file": "$TOKEN_FILE"
}
EOF2
chmod 0644 "$INSTALL_JSON_TMP"
mv "$INSTALL_JSON_TMP" "$INSTALL_JSON"

# Masked Token for log
MASKED_TOKEN="${TOKEN:0:4}****${TOKEN: -4}"

echo
echo "Deployment successful"
echo "FlClash:      https://$DOMAIN/$TOKEN/clash.yaml"
echo "Shadowrocket: https://$DOMAIN/$TOKEN/sr.txt"
echo "Note: Firewall / Security Groups require TCP 80 and TCP 443 to be open."
echo "Token (masked for log): $MASKED_TOKEN"

trap - EXIT
}

# --- v0.7 upgrade and rollback ---------------------------------------------
# The functions below are top level so the test harness can extract and drive
# them one at a time. Downloading, release lookup and the health check are
# separate seams for the same reason.

fetch_url() {
  curl -fsSL --max-time "$DOWNLOAD_TIMEOUT" "$1" -o "$2"
}

latest_proxyctl_tag() {
  curl -fsSL --max-time "$DOWNLOAD_TIMEOUT" "https://api.github.com/repos/${PROXYCTL_REPOSITORY}/releases/latest" \
    | sed -n 's/.*"tag_name": "\([^"]*\)".*/\1/p' | head -1
}

run_proxyctl_health() {
  local out="" rc=0
  out="$(timeout "$HEALTH_TIMEOUT" "$1" health --json 6>&- 7>&- 8>&- 9>&- 2>/dev/null)" || rc=$?
  if [[ "$rc" -eq 0 ]]; then
    return 0
  fi
  if [[ "$rc" -eq 2 ]]; then
    health_json_only_uninitialized_warn "$out"
    return $?
  fi
  return 1
}

# proxyctl_supports_config_snapshot distinguishes three outcomes (bounded by
# timeout -s KILL so a hung binary can never block):
#   0: confirmed backup + restore support (restore passes 3-state probe)
#   2: confirmed legacy binary without backup/restore (v0.6 and older, both
#      subcommands exit 2 without restore usage anchor)
#   1: probe failure (timeout, execution error, or unexpected exit code even
#      when complete help text was printed); callers must abort rather than
#      degrading to a snapshot-free upgrade.
proxyctl_supports_config_snapshot() {
  local bin="$1" timeout_cmd="" b_out="" b_rc=0 r_out="" r_rc=0
  timeout_cmd="$(command -v gnutimeout || command -v timeout)" || return 1
  [[ "$("$timeout_cmd" --version 2>/dev/null)" == *"GNU coreutils"* ]] || return 1
  [[ "${PROBE_TIMEOUT:-}" =~ ^[1-9][0-9]*$ ]] || return 1
  b_out="$("$timeout_cmd" -s KILL "$PROBE_TIMEOUT" "$bin" backup --help </dev/null 2>&1 8>&- 9>&-)" || b_rc=$?
  if [[ "$b_rc" -eq 0 ]]; then
    if probe_proxyctl_fd_handoff "$bin" restore >/dev/null; then
      return 0
    fi
    return 1
  fi
  if [[ "$b_rc" -eq 2 && "$b_out" == *"usage: proxyctl <command>"* && "$b_out" != *"usage: proxyctl backup"* ]]; then
    r_out="$("$timeout_cmd" -s KILL "$PROBE_TIMEOUT" "$bin" restore --help </dev/null 2>&1 8>&- 9>&-)" || r_rc=$?
    if [[ "$r_rc" -eq 2 && "$r_out" == *"usage: proxyctl <command>"* && "$r_out" != *"usage: proxyctl restore"* ]]; then
      return 2
    fi
  fi
  return 1
}

# sync_path flushes one path to disk. GNU coreutils (the supported targets)
# implements the per-file form; elsewhere it is a no-op rather than a
# whole-system sync.
sync_path() {
  sync "$1" 2>/dev/null || true
}

# replace_file_atomic publishes src at dest through a same-directory temporary
# file, so the live file is either the old one or the complete new one.
replace_file_atomic() {
  local src="$1" dest="$2" mode="$3" dir tmp
  dir="$(dirname "$dest")"
  tmp="$(mktemp "$dir/.proxyctl-replace.XXXXXX")" || return 1
  if ! cat "$src" > "$tmp"; then
    rm -f "$tmp"
    return 1
  fi
  chmod "$mode" "$tmp" || { rm -f "$tmp"; return 1; }
  sync_path "$tmp"
  mv -f "$tmp" "$dest" || { rm -f "$tmp"; return 1; }
  sync_path "$dir"
}

session_meta_get() {
  local file="$1" key="$2"
  [[ -f "$file" ]] || return 1
  awk -v k="$key" 'index($0, k "=") == 1 { sub(/^[^=]*=/, ""); print; exit }' "$file"
}

# write_session_meta lands the metadata atomically. Nothing may replace the
# live binary before this file is on disk: it is the only record of what the
# rollback has to put back.
write_session_meta() {
  local dir="$1"
  shift
  local tmp
  tmp="$(mktemp "$dir/.session.meta.XXXXXX")" || return 1
  printf '%s\n' "$@" > "$tmp" || { rm -f "$tmp"; return 1; }
  chmod 0600 "$tmp" || { rm -f "$tmp"; return 1; }
  sync_path "$tmp"
  mv -f "$tmp" "$dir/session.meta" || { rm -f "$tmp"; return 1; }
  sync_path "$dir"
}

set_session_status() {
  local dir="$1" status="$2" tmp
  [[ -f "$dir/session.meta" ]] || return 1
  tmp="$(mktemp "$dir/.session.meta.XXXXXX")" || return 1
  awk -v s="$status" 'index($0, "status=") == 1 { print "status=" s; next } { print }' "$dir/session.meta" > "$tmp" || { rm -f "$tmp"; return 1; }
  chmod 0600 "$tmp"
  sync_path "$tmp"
  mv -f "$tmp" "$dir/session.meta"
  sync_path "$dir"
}

create_update_session() {
  local stamp dir i
  stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  install -d -m 0700 "$UPDATES_DIR"
  dir="$UPDATES_DIR/$stamp"
  i=1
  while ! mkdir "$dir" 2>/dev/null; do
    [[ -d "$dir" ]] || return 1
    dir="$UPDATES_DIR/${stamp}-${i}"
    i=$((i + 1))
    [[ "$i" -le 100 ]] || return 1
  done
  chmod 0700 "$dir"
  printf '%s\n' "$dir"
}

# latest_update_session ignores directories without metadata: an upgrade that
# died mid-staging must never become the target of a bare `rollback`.
latest_update_session() {
  local dir
  [[ -d "$UPDATES_DIR" ]] || return 0
  while IFS= read -r dir; do
    [[ -n "$dir" ]] || continue
    [[ -f "$dir/session.meta" ]] || continue
    printf '%s\n' "$dir"
  done < <(find "$UPDATES_DIR" -mindepth 1 -maxdepth 1 -type d | sort) | tail -1
}

# verify_staged_binary_pair refuses to roll back to a copy that changed while
# it was parked: both staged files must be regular (non-symlink) files, match
# session.meta, and the sidecar's recorded digest must match the binary digest.
verify_staged_binary_pair() {
  local dir="$1" meta="$1/session.meta" want_bin want_side got recorded
  [[ -f "$meta" && ! -L "$meta" ]] || return 1
  want_bin="$(session_meta_get "$meta" previous_binary_sha256 || true)"
  want_side="$(session_meta_get "$meta" previous_sidecar_sha256 || true)"
  [[ -n "$want_bin" && -n "$want_side" ]] || return 1
  [[ -f "$dir/proxyctl.previous" && ! -L "$dir/proxyctl.previous" ]] || return 1
  [[ -f "$dir/proxyctl.previous.sha256" && ! -L "$dir/proxyctl.previous.sha256" ]] || return 1
  got="$(sha256_file "$dir/proxyctl.previous" 2>/dev/null || true)"
  [[ "$got" == "$want_bin" ]] || return 1
  got="$(sha256_file "$dir/proxyctl.previous.sha256" 2>/dev/null || true)"
  [[ "$got" == "$want_side" ]] || return 1
  recorded="$(tr -d '[:space:]' < "$dir/proxyctl.previous.sha256" 2>/dev/null | tr 'A-F' 'a-f' || true)"
  [[ "$recorded" == "$want_bin" ]] || return 1
  return 0
}

restore_binary_pair() {
  local dir="$1" want_bin want_side got_bin got_side prev_int prev_term rc=0
  verify_staged_binary_pair "$dir" || return 1
  want_bin="$(session_meta_get "$dir/session.meta" previous_binary_sha256 || true)"
  want_side="$(session_meta_get "$dir/session.meta" previous_sidecar_sha256 || true)"

  # Shield the binary + sidecar replacement pair from INT/TERM so a signal
  # between the two atomic renames can never leave a mismatched pair on disk.
  prev_int="$(trap -p INT)"
  prev_term="$(trap -p TERM)"
  trap '' INT TERM
  if ! ( trap '' INT TERM; replace_file_atomic "$dir/proxyctl.previous" "$PROXYCTL_BIN" 0755 ); then
    rc=1
  elif ! ( trap '' INT TERM; replace_file_atomic "$dir/proxyctl.previous.sha256" "${PROXYCTL_BIN}.sha256" 0644 ); then
    rc=1
  else
    hash -r 2>/dev/null || true
    got_bin="$(sha256_file "$PROXYCTL_BIN" 2>/dev/null || true)"
    got_side="$(sha256_file "${PROXYCTL_BIN}.sha256" 2>/dev/null || true)"
    [[ "$got_bin" == "$want_bin" && "$got_side" == "$want_side" ]] || rc=1
  fi
  if [[ -n "$prev_int" ]]; then eval "$prev_int"; else trap - INT; fi
  if [[ -n "$prev_term" ]]; then eval "$prev_term"; else trap - TERM; fi
  return "$rc"
}

restore_config_snapshot() {
  local snapshot="$1" handoff_mode="" timeout_cmd rc=0 prev_int prev_term
  if ! handoff_mode="$(probe_proxyctl_fd_handoff "$PROXYCTL_BIN" restore)"; then
    log_error "Cannot probe proxyctl restore fd-handoff capability; refusing to restore."
    return 1
  fi
  [[ "${RESTORE_TIMEOUT:-}" =~ ^([1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$ ]] || { log_error "Invalid RESTORE_TIMEOUT (${RESTORE_TIMEOUT:-})."; return 1; }
  command -v setsid >/dev/null 2>&1 || { log_error "setsid is required to run proxyctl restore."; return 1; }
  if ! timeout_cmd="$(command -v gnutimeout || command -v timeout)" ||
    [[ "$("$timeout_cmd" --version 2>/dev/null)" != *"GNU coreutils"* ]]; then
    log_error "GNU timeout is required to run proxyctl restore."
    return 1
  fi

  local had_monitor=0
  [[ "$-" == *m* ]] && had_monitor=1
  prev_int="$(trap -p INT)"
  prev_term="$(trap -p TERM)"
  ACTIVE_PGID_FILE="$(mktemp "/tmp/.proxyctl-restore-pgid.XXXXXX")"
  SIGNAL_SEEN=0
  trap 'SIGNAL_SEEN=1' INT TERM
  set +m
  if [[ "$handoff_mode" == "supported" ]]; then
    # shellcheck disable=SC2016
    setsid --wait sh -c 'printf "%s\n" "$$" > "$1"; shift; exec "$@"' _ "$ACTIVE_PGID_FILE" \
      "$timeout_cmd" -s KILL "$RESTORE_TIMEOUT" "$PROXYCTL_BIN" restore --l1-fd=9 "$snapshot" 6>&- 7>&- 8>&- </dev/null &
  else
    # shellcheck disable=SC2016
    setsid --wait sh -c 'printf "%s\n" "$$" > "$1"; shift; exec "$@"' _ "$ACTIVE_PGID_FILE" \
      "$timeout_cmd" -s KILL "$RESTORE_TIMEOUT" "$PROXYCTL_BIN" restore "$snapshot" 6>&- 7>&- 8>&- 9>&- </dev/null &
  fi
  ACTIVE_BG_PGID=$!
  [[ "$had_monitor" -eq 1 ]] && set -m
  trap 'reap_active_bg; SIGNAL_SEEN=1' INT TERM
  if [[ "$SIGNAL_SEEN" -ne 0 ]]; then
    reap_active_bg
    rc=130
  else
    wait "$ACTIVE_BG_PGID" || rc=$?
    ACTIVE_BG_PGID=""
    rm -f -- "$ACTIVE_PGID_FILE"
    ACTIVE_PGID_FILE=""
    if [[ "$SIGNAL_SEEN" -ne 0 ]]; then
      rc=130
    fi
  fi
  if [[ -n "$prev_int" ]]; then eval "$prev_int"; else trap - INT; fi
  if [[ -n "$prev_term" ]]; then eval "$prev_term"; else trap - TERM; fi
  return "$rc"
}

# prune_successful_sessions keeps the newest successful session so a later
# manual rollback still has a binary to go back to. Failed and interrupted
# sessions are never removed automatically.
prune_successful_sessions() {
  local keep="$1" dir
  [[ -d "$UPDATES_DIR" ]] || return 0
  while IFS= read -r dir; do
    [[ -n "$dir" ]] || continue
    [[ "$dir" != "$keep" ]] || continue
    if [[ "$(session_meta_get "$dir/session.meta" status || true)" == "success" ]]; then
      rm -rf "$dir" || log_warn "Cannot prune the old update session $dir"
    fi
  done < <(find "$UPDATES_DIR" -mindepth 1 -maxdepth 1 -type d | sort)
}

UPDATE_TMP_FILES=()
UPDATE_SESSION_DIR=""

update_signal_cleanup() {
  reap_active_bg
  release_reality_lock
  local f
  for f in "${UPDATE_TMP_FILES[@]:-}"; do
    [[ -n "$f" ]] && rm -f "$f"
  done
  if [[ -n "${UPDATE_SESSION_DIR:-}" && ! -f "${UPDATE_SESSION_DIR}/session.meta" ]]; then
    rm -rf "$UPDATE_SESSION_DIR"
    log_error "Interrupted before the update session was complete; the incomplete session was removed and nothing was changed."
    exit 130
  fi
  log_error "Interrupted. The update session was kept so 'rollback' can still use it."
  exit 130
}

cmd_update() {
  if [[ $# -gt 0 ]]; then
    echo "Unknown parameter for update: $1" >&2
    usage
    exit 1
  fi

  installer_preflight
  require_pure_center_migrated || exit 1

  local target_tag current_version session_dir snapshot=""
  local arch_name asset url chk_url bin_tmp chk_tmp expected_sha256 expected_count
  local prev_bin_sha prev_side_sha sidecar_tmp after_snap cand_ver

  [[ -f "$PROXYCTL_BIN" && ! -L "$PROXYCTL_BIN" && -x "$PROXYCTL_BIN" ]] || die "No executable regular proxyctl at $PROXYCTL_BIN. Run the installer first."
  [[ -f "${PROXYCTL_BIN}.sha256" && ! -L "${PROXYCTL_BIN}.sha256" ]] || die "Missing regular ${PROXYCTL_BIN}.sha256; refusing to upgrade without a verifiable rollback copy."

  target_tag="$(latest_proxyctl_tag || true)"
  [[ -n "$target_tag" ]] || die "Cannot determine the latest proxyctl release."
  version_ge_semver "$target_tag" "$PURE_CENTER_MIN_VERSION" \
    || die "Refusing to update pure subscription center to '$target_tag' (minimum required: $PURE_CENTER_MIN_VERSION)."

  case "$(uname -m)" in
    x86_64|amd64) arch_name="amd64" ;;
    aarch64|arm64) arch_name="arm64" ;;
    *) die "Unsupported architecture for a proxyctl upgrade." ;;
  esac

  current_version="$("$PROXYCTL_BIN" version 6>&- 7>&- 8>&- 9>&- 2>/dev/null || true)"
  log "Upgrading proxyctl ${current_version:-unknown} to $target_tag"

  session_dir="$(create_update_session)" || die "Cannot create an update session directory."
  UPDATE_SESSION_DIR="$session_dir"
  # Armed before anything is staged: a signal now can only find a session that
  # is still incomplete, and update_signal_cleanup removes exactly those.
  trap update_signal_cleanup INT TERM

  local snap_rc=0
  proxyctl_supports_config_snapshot "$PROXYCTL_BIN" || snap_rc=$?
  if [[ "$snap_rc" -eq 0 ]]; then
    snapshot="$session_dir/config-snapshot.tar.gz"
    if ! "$PROXYCTL_BIN" backup --out "$snapshot" >/dev/null 6>&- 7>&- 8>&- 9>&-; then
      rm -f "$snapshot"
      die "Could not create the pre-upgrade configuration snapshot; the installed binary was not touched."
    fi
    chmod 0600 "$snapshot"
    sync_path "$snapshot"
    if ! timeout -s KILL "$PROBE_TIMEOUT" "$PROXYCTL_BIN" restore --dry-run "$snapshot" >/dev/null 2>&1 6>&- 7>&- 8>&- 9>&-; then
      rm -f "$snapshot"
      die "Pre-upgrade configuration snapshot failed restore --dry-run validation; aborting update without modifying live binary or config."
    fi
  elif [[ "$snap_rc" -eq 2 ]]; then
    log_warn "The installed proxyctl has no backup/restore subcommands. This is a binary-only upgrade: no configuration snapshot is created and a failed upgrade can only roll the binary back."
  else
    die "Cannot probe backup/restore capability of $PROXYCTL_BIN; refusing to upgrade."
  fi

  cp "$PROXYCTL_BIN" "$session_dir/proxyctl.previous"
  cp "${PROXYCTL_BIN}.sha256" "$session_dir/proxyctl.previous.sha256"
  chmod 0600 "$session_dir/proxyctl.previous" "$session_dir/proxyctl.previous.sha256"
  sync_path "$session_dir/proxyctl.previous"
  sync_path "$session_dir/proxyctl.previous.sha256"
  prev_bin_sha="$(sha256_file "$session_dir/proxyctl.previous")" || die "Cannot hash the staged binary copy."
  prev_side_sha="$(sha256_file "$session_dir/proxyctl.previous.sha256")" || die "Cannot hash the staged sidecar copy."

  write_session_meta "$session_dir" \
    "schema_version=1" \
    "created_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    "from_version=${current_version:-unknown}" \
    "to_version=$target_tag" \
    "previous_binary=proxyctl.previous" \
    "previous_binary_sha256=$prev_bin_sha" \
    "previous_sidecar=proxyctl.previous.sha256" \
    "previous_sidecar_sha256=$prev_side_sha" \
    "config_snapshot=$(basename "${snapshot:-}")" \
    "status=in_progress" \
    || die "Cannot record the update session metadata; the installed binary was not touched."

  asset="proxyctl-linux-${arch_name}"
  url="https://github.com/${PROXYCTL_REPOSITORY}/releases/download/${target_tag}/${asset}"
  chk_url="https://github.com/${PROXYCTL_REPOSITORY}/releases/download/${target_tag}/checksums.txt"
  bin_tmp="$(mktemp "/tmp/proxyctl-update.XXXXXX")"
  UPDATE_TMP_FILES+=("$bin_tmp")
  chk_tmp="$(mktemp "/tmp/proxyctl-update.checksums.XXXXXX")"
  UPDATE_TMP_FILES+=("$chk_tmp")

  if ! fetch_url "$url" "$bin_tmp" || ! fetch_url "$chk_url" "$chk_tmp"; then
    rm -f "$bin_tmp" "$chk_tmp"
    set_session_status "$session_dir" failed || true
    die "Download failed; the installed proxyctl and its checksum file are unchanged."
  fi

  expected_count="$(awk -v asset="$asset" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && ($2 == asset || $2 == "*" asset) { count++ } END { print count+0 }' "$chk_tmp")"
  expected_sha256="$(awk -v asset="$asset" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && ($2 == asset || $2 == "*" asset) { print tolower($1) }' "$chk_tmp")"
  if [[ "$expected_count" != "1" || -z "$expected_sha256" ]]; then
    rm -f "$bin_tmp" "$chk_tmp"
    set_session_status "$session_dir" failed || true
    die "No checksum entry for $asset; the installed proxyctl is unchanged."
  fi
  if [[ "$(sha256_file "$bin_tmp" 2>/dev/null || true)" != "$expected_sha256" ]]; then
    rm -f "$bin_tmp" "$chk_tmp"
    set_session_status "$session_dir" failed || true
    die "Checksum mismatch for the downloaded proxyctl; the installed proxyctl is unchanged."
  fi
  rm -f "$chk_tmp"
  chmod 0755 "$bin_tmp"

  cand_ver="$(timeout -s KILL "$PROBE_TIMEOUT" "$bin_tmp" version </dev/null 2>/dev/null 6>&- 7>&- 8>&- 9>&- | tr -d '[:space:]' || true)"
  if ! version_ge_semver "$cand_ver" "$PURE_CENTER_MIN_VERSION"; then
    rm -f "$bin_tmp"
    set_session_status "$session_dir" failed || true
    die "Candidate proxyctl version '${cand_ver:-unknown}' is below pure-center minimum $PURE_CENTER_MIN_VERSION; the installed proxyctl is unchanged."
  fi

  if [[ -n "$snapshot" ]]; then
    if ! timeout -s KILL "$PROBE_TIMEOUT" "$bin_tmp" restore --dry-run "$snapshot" >/dev/null 2>&1 6>&- 7>&- 8>&- 9>&-; then
      rm -f "$bin_tmp"
      set_session_status "$session_dir" failed || true
      die "Pre-upgrade configuration snapshot failed candidate pure-center restore --dry-run validation; aborting update without modifying live binary or config."
    fi
  fi

  local compat_rc=0
  compat_check_reality_candidate "$bin_tmp" center || compat_rc=$?
  if [[ "$compat_rc" -ne 0 ]]; then
    rm -f "$bin_tmp"
    set_session_status "$session_dir" failed || true
    if [[ "$compat_rc" -eq 130 ]]; then
      update_signal_cleanup
    fi
    die "Candidate proxyctl failed Reality compatibility check; the installed proxyctl is unchanged."
  fi

  sidecar_tmp="$(mktemp "/tmp/proxyctl-update.sidecar.XXXXXX")"
  UPDATE_TMP_FILES+=("$sidecar_tmp")
  printf '%s\n' "$expected_sha256" > "$sidecar_tmp"

  if ! replace_file_atomic "$bin_tmp" "$PROXYCTL_BIN" 0755; then
    release_reality_lock
    rm -f "$bin_tmp" "$sidecar_tmp"
    set_session_status "$session_dir" failed || true
    die "Could not install the new proxyctl; the previous binary is still in place."
  fi
  if ! replace_file_atomic "$sidecar_tmp" "${PROXYCTL_BIN}.sha256" 0644; then
    rm -f "$bin_tmp" "$sidecar_tmp"
    log_error "Could not install the new checksum file; rolling the binary back."
    restore_binary_pair "$session_dir" || {
      release_reality_lock
      die "The binary rollback failed as well. $PROXYCTL_BIN and its checksum file need manual attention; the session is kept at $session_dir."
    }
    release_reality_lock
    set_session_status "$session_dir" failed || true
    die "Upgrade aborted; the previous proxyctl and checksum file were restored."
  fi
  release_reality_lock
  rm -f "$bin_tmp" "$sidecar_tmp"
  UPDATE_TMP_FILES=()
  hash -r 2>/dev/null || true

  log "Running the health check with the new binary"
  if run_proxyctl_health "$PROXYCTL_BIN"; then
    if set_session_status "$session_dir" success; then
      prune_successful_sessions "$session_dir"
    else
      log_warn "Cannot mark the update session successful; older sessions were left alone."
    fi
    log "proxyctl upgraded to $target_tag. The previous binary is kept at $session_dir for a manual rollback."
    trap - INT TERM
    return 0
  fi

  # Health check failed: auto-rollback with L3 released (only L1 held).
  log_error "The health check failed after the upgrade; rolling back."
  if [[ -n "$snapshot" ]]; then
    if ! restore_config_snapshot "$snapshot"; then
      set_session_status "$session_dir" rollback_failed || true
      trap - INT TERM
      log_error "Restoring the configuration snapshot failed; aborting without reverting proxyctl. Manual attention required; session kept at $session_dir."
      exit 5
    fi
    log "Configuration restored from the upgrade snapshot."
  fi
  if ! verify_staged_binary_pair "$session_dir"; then
    set_session_status "$session_dir" rollback_failed || true
    trap - INT TERM
    log_error "Staged previous proxyctl pair verification failed; $PROXYCTL_BIN needs manual attention; session kept at $session_dir."
    exit 5
  fi
  if ! acquire_reality_lock "before auto-rollback binary restore"; then
    set_session_status "$session_dir" rollback_failed || true
    trap - INT TERM
    log_error "Could not acquire Reality instance lock for binary rollback; $PROXYCTL_BIN needs manual attention; session kept at $session_dir."
    exit 5
  fi
  if ! require_no_pending_reality_txn || ! after_snap="$(snapshot_reality_assets)" || [[ "$after_snap" != "$REALITY_BASELINE_SNAPSHOT" ]]; then
    release_reality_lock
    set_session_status "$session_dir" rollback_failed || true
    trap - INT TERM
    log_error "Reality instance state changed during auto-rollback; refusing to revert $PROXYCTL_BIN. Manual attention required; session kept at $session_dir."
    exit 5
  fi
  if ! restore_binary_pair "$session_dir"; then
    release_reality_lock
    set_session_status "$session_dir" rollback_failed || true
    trap - INT TERM
    log_error "Restoring the previous proxyctl failed. $PROXYCTL_BIN needs manual attention; the session is kept at $session_dir."
    exit 5
  fi
  release_reality_lock
  set_session_status "$session_dir" rolled_back || true
  trap - INT TERM
  log_error "The upgrade was rolled back: the previous proxyctl, its checksum file and the configuration are back in place."
  return 1
}

cmd_rollback() {
  local target="" session="" snapshot=""

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --to)
        [[ $# -ge 2 && "$2" != --* ]] || { echo "Missing value for --to" >&2; usage; exit 1; }
        target="$2"
        shift 2
        ;;
      *)
        echo "Unknown parameter for rollback: $1" >&2
        usage
        exit 1
        ;;
    esac
  done

  # Step 1: hold L1, enforce publish txn protection and StatusYes center role.
  installer_preflight

  if [[ -n "$target" ]]; then
    if [[ "$target" != */* ]]; then
      case "$target" in
        ""|.|..) die "Invalid --to value '$target'." ;;
      esac
    fi
    if [[ "$target" != */* && -d "$UPDATES_DIR/$target" ]]; then
      session="$UPDATES_DIR/$target"
    elif [[ -f "$BACKUPS_DIR/$target" ]]; then
      snapshot="$BACKUPS_DIR/$target"
    elif [[ -f "$target" ]]; then
      snapshot="$target"
    else
      die "No update session or backup archive named '$target'."
    fi
  else
    session="$(latest_update_session)"
    [[ -n "$session" ]] || die "There is no update session to roll back. Pass --to <archive> to restore a configuration backup instead."
  fi

  # --to <archive>: config-only restore path (never touches binary or session.meta).
  if [[ -n "$snapshot" ]]; then
    local rc=0
    restore_config_snapshot "$snapshot" || rc=$?
    if [[ "$rc" -ne 0 ]]; then
      log_error "Restoring the configuration from $snapshot failed (exit $rc)."
      exit "$rc"
    fi
    log "Configuration restored from $snapshot. The proxyctl binary was not changed."
    return 0
  fi

  # Session rollback: strict 5-step sequence (spec §4.3).
  # Step 2: verify staged binary & sidecar BEFORE any write or candidate show.
  verify_staged_binary_pair "$session" \
    || die "Staged binary pair in $session failed verification (missing, non-regular, or hash mismatch); aborting without executing candidate or modifying config."

  local pure_center_host=0
  if install_json_is_pure_center; then
    pure_center_host=1
    local meta_from_ver=""
    meta_from_ver="$(session_meta_get "$session/session.meta" from_version || true)"
    if [[ -n "$meta_from_ver" && "$meta_from_ver" != "unknown" ]]; then
      version_ge_semver "$meta_from_ver" "$PURE_CENTER_MIN_VERSION" \
        || die "Refusing to roll back pure subscription center to '$meta_from_ver' (minimum required: $PURE_CENTER_MIN_VERSION); neither config nor live binary was modified."
    fi
  fi

  # Step 3: Reality read-only show compatibility gate + baseline snapshot,
  # then release L3 (keeping only L1) before Step 4.
  local cand_tmp="" want_bin="" compat_rc=0 cand_ver=""
  want_bin="$(session_meta_get "$session/session.meta" previous_binary_sha256 || true)"
  cand_tmp="$(mktemp "/tmp/proxyctl-rollback-cand.XXXXXX")"
  UPDATE_TMP_FILES=("$cand_tmp")
  trap 'reap_active_bg; release_reality_lock; rm -f "${UPDATE_TMP_FILES[@]:-}"; exit 130' INT TERM
  cp "$session/proxyctl.previous" "$cand_tmp" || { rm -f "$cand_tmp"; die "Cannot stage rollback candidate for compatibility check."; }
  chmod 0700 "$cand_tmp"
  if [[ "$(sha256_file "$cand_tmp" 2>/dev/null || true)" != "$want_bin" ]]; then
    rm -f "$cand_tmp"
    die "Staged rollback candidate checksum mismatch before compatibility check."
  fi
  if [[ "$pure_center_host" -eq 1 ]]; then
    cand_ver="$(timeout -s KILL "$PROBE_TIMEOUT" "$cand_tmp" version </dev/null 2>/dev/null 6>&- 7>&- 8>&- 9>&- | tr -d '[:space:]' || true)"
    if ! version_ge_semver "$cand_ver" "$PURE_CENTER_MIN_VERSION"; then
      rm -f "$cand_tmp"
      UPDATE_TMP_FILES=()
      trap - INT TERM
      die "Refusing to roll back pure subscription center to binary version '${cand_ver:-unknown}' (minimum required: $PURE_CENTER_MIN_VERSION); neither config nor live binary was modified."
    fi
  fi
  compat_check_reality_candidate "$cand_tmp" center || compat_rc=$?
  rm -f "$cand_tmp"
  UPDATE_TMP_FILES=()
  if [[ "$compat_rc" -ne 0 ]]; then
    trap - INT TERM
    die "Rollback target proxyctl failed Reality compatibility check (exit $compat_rc); neither config nor live binary was modified."
  fi
  release_reality_lock

  # Step 4: inspect config_snapshot in session.meta and run restore if declared.
  if ! grep -q '^config_snapshot=' "$session/session.meta"; then
    trap - INT TERM
    die "Session metadata $session/session.meta is missing config_snapshot field; refusing to replace binary."
  fi
  local snapshot_name
  snapshot_name="$(session_meta_get "$session/session.meta" config_snapshot || true)"
  if [[ -z "$snapshot_name" ]]; then
    log_warn "Session metadata explicitly records no configuration snapshot (binary-only upgrade); skipping configuration restore."
  else
    if [[ "$snapshot_name" == */* || "$snapshot_name" == "." || "$snapshot_name" == ".." ]]; then
      trap - INT TERM
      die "Invalid config_snapshot name '$snapshot_name' in $session/session.meta; refusing to replace binary."
    fi
    if [[ ! -f "$session/$snapshot_name" || -L "$session/$snapshot_name" ]]; then
      trap - INT TERM
      die "Declared configuration snapshot $session/$snapshot_name is missing or not a regular file; refusing to replace binary."
    fi
    local restore_rc=0
    restore_config_snapshot "$session/$snapshot_name" || restore_rc=$?
    if [[ "$restore_rc" -ne 0 ]]; then
      trap - INT TERM
      log_error "Restoring the configuration from the session snapshot failed (exit $restore_rc); the binary was not changed."
      exit "$restore_rc"
    fi
    log "Configuration restored from the session snapshot."
  fi

  # Step 5: re-acquire L3, re-verify role/txn/snapshot, atomically replace binary & sidecar.
  acquire_reality_lock "before rollback binary replacement" \
    || { trap - INT TERM; die "Could not acquire Reality instance lock before replacing binary; $PROXYCTL_BIN was not changed."; }
  local after_snap=""
  if ! require_subscription_center_role || ! require_no_pending_reality_txn || ! after_snap="$(snapshot_reality_assets)" || [[ "$after_snap" != "$REALITY_BASELINE_SNAPSHOT" ]]; then
    release_reality_lock
    trap - INT TERM
    die "Host role or Reality instance state changed during rollback; refusing to replace $PROXYCTL_BIN."
  fi
  if ! restore_binary_pair "$session"; then
    release_reality_lock
    trap - INT TERM
    die "Restoring the previous proxyctl failed; $PROXYCTL_BIN needs manual attention."
  fi
  release_reality_lock
  trap - INT TERM
  log "The previous proxyctl and its checksum file were restored from $session."
  return 0
}

main() {
  case "${1:-}" in
    update)
      shift
      cmd_update "$@"
      ;;
    rollback)
      shift
      cmd_rollback "$@"
      ;;
    install)
      shift
      cmd_install "$@"
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      cmd_install "$@"
      ;;
  esac
}

main "$@"
