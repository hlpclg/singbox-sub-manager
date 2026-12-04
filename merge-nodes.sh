#!/usr/bin/env bash
set -euo pipefail

BASE_DIR="/etc/singbox-sub-manager"
NODES_FILE="${1:-$BASE_DIR/nodes.conf}"
NODES_CONF="${NODES_CONF:-$BASE_DIR/nodes.conf}"
INSTALL_JSON="${INSTALL_JSON:-$BASE_DIR/install.json}"
STATE_DIR="/var/lib/singbox-sub-manager"
TOKEN_FILE="${TOKEN_FILE:-$STATE_DIR/token}"
SUB_ROOT="${SUB_ROOT:-/var/www/proxy-sub}"
PROXYCTL_BIN="${PROXYCTL_BIN:-/usr/local/bin/proxyctl}"
PROXYCTL_REPOSITORY="${PROXYCTL_REPOSITORY:-hlpclg/singbox-sub-manager}"
PROXYCTL_VERSION="${PROXYCTL_VERSION:-v0.11.0}"
PROXYCTL_VALIDATED_BIN=""

# v0.10 shared lock ordering (spec §11.1, §11.3): the whole run holds L1
# then L2, in that order, so it serializes with publish, install, update,
# rollback, backup, restore and monitor. Paths are injectable so tests
# never touch real system paths; production defaults match install-proxy.sh.
LOCK_FILE="${LOCK_FILE:-/run/lock/singbox-sub-manager.lock}"
LOCK2_FILE="${LOCK2_FILE:-/run/lock/singbox-sub-manager-monitor.lock}"
REALITY_LOCK_FILE="${REALITY_LOCK_FILE:-/run/lock/proxyctl-reality.lock}"
L3_WAIT="${L3_WAIT:-10}"
SHOW_TIMEOUT="${SHOW_TIMEOUT:-15}"
REALITY_STATE_DIR="${REALITY_STATE_DIR:-/var/lib/proxyctl-reality}"
REALITY_CONFIG_DIR="${REALITY_CONFIG_DIR:-/etc/proxyctl-reality}"
REALITY_UNIT_FILE="${REALITY_UNIT_FILE:-/etc/systemd/system/proxyctl-reality.service}"
REALITY_BIN_DIR="${REALITY_BIN_DIR:-/usr/local/lib/proxyctl-reality}"
REALITY_TXN_DIR="${REALITY_TXN_DIR:-/var/lib/proxyctl-reality-txn}"
REALITY_TOMB_GLOB="${REALITY_TOMB_GLOB:-/var/lib/.proxyctl-reality-txn.tomb-*}"
HY2_LOCK_FILE="${HY2_LOCK_FILE:-/run/lock/proxyctl-hysteria2.lock}"
L4_WAIT="${L4_WAIT:-10}"
HY2_STATE_DIR="${HY2_STATE_DIR:-/var/lib/proxyctl-hy2}"
HY2_CONFIG_DIR="${HY2_CONFIG_DIR:-/etc/proxyctl-hy2}"
HY2_UNIT_FILE="${HY2_UNIT_FILE:-/etc/systemd/system/proxyctl-hy2.service}"
HY2_BIN_DIR="${HY2_BIN_DIR:-/usr/local/lib/proxyctl-hy2}"
HY2_TXN_DIR="${HY2_TXN_DIR:-/var/lib/proxyctl-hy2-txn}"
HY2_TOMB_GLOB="${HY2_TOMB_GLOB:-/var/lib/.proxyctl-hy2-txn.tomb-*}"
PUBLISH_TXN_DIR="${PUBLISH_TXN_DIR:-$STATE_DIR/publish}"
PUBLISH_TOMB_GLOB="${PUBLISH_TOMB_GLOB:-$STATE_DIR/.publish.tomb-*}"

BG_PID=""
BG_GROUP=0
BG_PGID_FILE=""
SIGNAL_SEEN=0
TMP_PATHS=()

cleanup() {
  trap - EXIT
  if [[ -n "$BG_PID" ]]; then
    local real_pgid="" cpgid=""
    if [[ -n "${BG_PGID_FILE:-}" && -f "$BG_PGID_FILE" ]]; then
      real_pgid="$(tr -dc '0-9' < "$BG_PGID_FILE" 2>/dev/null || true)"
      if [[ -n "$real_pgid" ]]; then
        kill -KILL -- "-$real_pgid" 2>/dev/null || true
      fi
    fi
    if [[ "$BG_GROUP" -eq 1 ]]; then
      while IFS= read -r cpgid; do
        cpgid="${cpgid//[[:space:]]/}"
        if [[ -n "$cpgid" && "$cpgid" =~ ^[0-9]+$ ]]; then
          kill -KILL -- "-$cpgid" 2>/dev/null || true
        fi
      done < <(ps -o pgid= --ppid "$BG_PID" 2>/dev/null || true)
      kill -KILL -- "-$BG_PID" 2>/dev/null || true
    fi
    kill -KILL "$BG_PID" 2>/dev/null || true
    wait "$BG_PID" 2>/dev/null || true
    if [[ -n "${BG_PGID_FILE:-}" && -f "$BG_PGID_FILE" ]]; then
      real_pgid="$(tr -dc '0-9' < "$BG_PGID_FILE" 2>/dev/null || true)"
      if [[ -n "$real_pgid" ]]; then
        kill -KILL -- "-$real_pgid" 2>/dev/null || true
      fi
      rm -f -- "$BG_PGID_FILE"
    fi
    BG_PID=""
    BG_GROUP=0
    BG_PGID_FILE=""
  fi
  if [[ ${#TMP_PATHS[@]} -gt 0 ]]; then
    rm -rf -- "${TMP_PATHS[@]}"
  fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM

bg_arm() {
  SIGNAL_SEEN=0
  trap 'SIGNAL_SEEN=1' INT TERM
}

bg_disarm() {
  trap 'exit 1' INT TERM
  if [[ "$SIGNAL_SEEN" -ne 0 ]]; then
    exit 1
  fi
}

wait_bg() {
  local rc=0
  wait "$BG_PID" || rc=$?
  BG_PID=""
  BG_GROUP=0
  return "$rc"
}

die() {
  echo "$1" >&2
  exit 1
}

acquire_l3() {
  if ! exec 7>"$REALITY_LOCK_FILE"; then
    die "无法打开 Reality 实例锁文件：$REALITY_LOCK_FILE"
  fi
  bg_arm
  flock -w "$L3_WAIT" 7 &
  BG_PID=$!
  bg_disarm
  if ! wait_bg; then
    exec 7>&-
    die "无法在 ${L3_WAIT}s 内获取 Reality 实例锁（$1），未替换任何二进制"
  fi
}

acquire_l4() {
  if ! exec 6>"$HY2_LOCK_FILE"; then
    die "无法打开 Hysteria2 实例锁文件：$HY2_LOCK_FILE"
  fi
  bg_arm
  flock -w "$L4_WAIT" 6 &
  BG_PID=$!
  bg_disarm
  if ! wait_bg; then
    exec 6>&-
    die "无法在 ${L4_WAIT}s 内获取 Hysteria2 实例锁（$1），未替换任何二进制"
  fi
}

require_no_pending_reality_txn() {
  if [[ -e "$REALITY_TXN_DIR" || -L "$REALITY_TXN_DIR" ]] || compgen -G "$REALITY_TOMB_GLOB" >/dev/null; then
    die "存在未完成的 Reality 实例事务（${REALITY_TXN_DIR} 或墓碑存在），请先运行 sudo proxyctl node service recover"
  fi
}

require_no_pending_hy2_txn() {
  if [[ -e "$HY2_TXN_DIR" || -L "$HY2_TXN_DIR" ]] || compgen -G "$HY2_TOMB_GLOB" >/dev/null; then
    die "存在未完成的 Hysteria2 实例事务（${HY2_TXN_DIR} 或墓碑存在），请先运行 sudo proxyctl node service recover --type hysteria2"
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

# compat_check_reality_candidate runs the unified read-only Reality and
# Hysteria2 show gates (spec §4.2 / §4.3) while L1 (fd 9) and L2 (fd 8) are
# held. Returns with L3 (fd 7) and L4 (fd 6) held and verified so the caller
# can atomically replace PROXYCTL_BIN.
compat_check_reality_candidate() {
  local cand="$1" before after role_before role_after timeout_cmd rc=0 has_reality=0 has_hy2=0

  acquire_l3 "兼容检查前"
  acquire_l4 "兼容检查前"
  require_no_pending_reality_txn
  require_no_pending_hy2_txn
  if ! reality_assets_absent; then
    has_reality=1
  fi
  if ! hy2_assets_absent; then
    has_hy2=1
  fi
  if [[ "$has_reality" -eq 0 && "$has_hy2" -eq 0 ]]; then
    return 0
  fi

  role_before="$(detect_subscription_center_role)"
  [[ "$role_before" == "yes" ]] || die "当前主机不是有效订阅中心（role=$role_before），拒绝在存在节点服务资产时替换 proxyctl"

  [[ "${SHOW_TIMEOUT:-}" =~ ^([1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$ ]] || die "SHOW_TIMEOUT 配置无效：${SHOW_TIMEOUT:-}"
  command -v setsid >/dev/null 2>&1 || die "缺少 setsid，无法执行节点服务兼容检查"
  if ! timeout_cmd="$(command -v gnutimeout || command -v timeout)" ||
    [[ "$("$timeout_cmd" --version 2>/dev/null)" != *"GNU coreutils"* ]]; then
    die "需要 GNU timeout 执行节点服务兼容检查"
  fi

  before="$(snapshot_reality_assets)" || die "无法读取节点服务资产指纹，已中止替换"

  exec 6>&- 7>&-
  local had_monitor=0
  [[ "$-" == *m* ]] && had_monitor=1

  if [[ "$has_reality" -eq 1 ]]; then
    rc=0
    BG_PGID_FILE="$(mktemp "/tmp/.proxyctl-merge-pgid.XXXXXX")"
    TMP_PATHS+=("$BG_PGID_FILE")
    bg_arm
    BG_GROUP=1
    set +m
    # shellcheck disable=SC2016
    setsid --wait sh -c 'printf "%s\n" "$$" > "$1"; shift; exec "$@"' _ "$BG_PGID_FILE" \
      "$timeout_cmd" -s KILL "$SHOW_TIMEOUT" "$cand" node service show >/dev/null 6>&- 7>&- 8>&- 9>&- </dev/null &
    BG_PID=$!
    [[ "$had_monitor" -eq 1 ]] && set -m
    bg_disarm
    wait_bg || rc=$?
    rm -f -- "$BG_PGID_FILE"
    BG_PGID_FILE=""
    if [[ "$rc" -ne 0 ]]; then
      if [[ "$rc" -eq 124 || "$rc" -eq 137 ]]; then
        die "候选 proxyctl 的 Reality 兼容检查（node service show）超过 ${SHOW_TIMEOUT}s 超时，未替换任何文件"
      fi
      die "候选 proxyctl 的 Reality 兼容检查（node service show）失败（exit $rc），未替换任何文件"
    fi
  fi

  if [[ "$has_hy2" -eq 1 ]]; then
    rc=0
    BG_PGID_FILE="$(mktemp "/tmp/.proxyctl-merge-pgid.XXXXXX")"
    TMP_PATHS+=("$BG_PGID_FILE")
    bg_arm
    BG_GROUP=1
    set +m
    # shellcheck disable=SC2016
    setsid --wait sh -c 'printf "%s\n" "$$" > "$1"; shift; exec "$@"' _ "$BG_PGID_FILE" \
      "$timeout_cmd" -s KILL "$SHOW_TIMEOUT" "$cand" node service show --type hysteria2 >/dev/null 6>&- 7>&- 8>&- 9>&- </dev/null &
    BG_PID=$!
    [[ "$had_monitor" -eq 1 ]] && set -m
    bg_disarm
    wait_bg || rc=$?
    rm -f -- "$BG_PGID_FILE"
    BG_PGID_FILE=""
    if [[ "$rc" -ne 0 ]]; then
      if [[ "$rc" -eq 124 || "$rc" -eq 137 ]]; then
        die "候选 proxyctl 的 Hysteria2 兼容检查（node service show --type hysteria2）超过 ${SHOW_TIMEOUT}s 超时，未替换任何文件"
      fi
      die "候选 proxyctl 的 Hysteria2 兼容检查（node service show --type hysteria2）失败（exit $rc），未替换任何文件"
    fi
  fi

  acquire_l3 "兼容检查后"
  acquire_l4 "兼容检查后"
  role_after="$(detect_subscription_center_role)"
  [[ "$role_after" == "yes" ]] || die "兼容检查期间订阅中心角色发生变化（role=$role_after），已中止替换"
  require_no_pending_reality_txn
  require_no_pending_hy2_txn
  after="$(snapshot_reality_assets)" || die "无法在兼容检查后复查节点服务资产指纹，已中止替换"
  if [[ "$after" != "$before" ]]; then
    die "兼容检查期间节点服务资产发生变化，已中止替换，请重试"
  fi
}

arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) die "不支持的架构" ;;
  esac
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

install_proxyctl_binary() {
  local cli_arch="$1"
  local base_url="https://github.com/$PROXYCTL_REPOSITORY/releases/download/$PROXYCTL_VERSION"
  local binary_name="proxyctl-linux-$cli_arch"
  local tmp_dir expected expected_count actual

  tmp_dir="$(mktemp -d /tmp/proxyctl.XXXXXX)"
  TMP_PATHS+=("$tmp_dir")
  echo "正在下载 proxyctl $PROXYCTL_VERSION: linux-$cli_arch"
  if ! curl -fsSL "$base_url/$binary_name" -o "$tmp_dir/$binary_name" 6>&- 7>&- 8>&- 9>&- || ! curl -fsSL "$base_url/checksums.txt" -o "$tmp_dir/checksums.txt" 6>&- 7>&- 8>&- 9>&-; then
    rm -rf "$tmp_dir"
    return 1
  fi
  expected_count="$(awk -v file="$binary_name" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && ($2 == file || $2 == "*" file) { count++ } END { print count+0 }' "$tmp_dir/checksums.txt")"
  expected="$(awk -v file="$binary_name" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && ($2 == file || $2 == "*" file) { print tolower($1) }' "$tmp_dir/checksums.txt")"
  actual="$(sha256_file "$tmp_dir/$binary_name" 2>/dev/null || true)"
  if [[ "$expected_count" != "1" || -z "$expected" || "$expected" != "$actual" ]]; then
    rm -rf "$tmp_dir"
    return 1
  fi
  chmod 0755 "$tmp_dir/$binary_name"
  local ver_out
  ver_out="$("$tmp_dir/$binary_name" version 6>&- 7>&- 8>&- 9>&- 2>/dev/null || true)"
  if [[ "$ver_out" != "$PROXYCTL_VERSION" ]]; then
    rm -rf "$tmp_dir"
    return 1
  fi

  compat_check_reality_candidate "$tmp_dir/$binary_name"

  local bin_dir bin_tmp sidecar_tmp
  bin_dir="$(dirname "$PROXYCTL_BIN")"
  install -d -m 0755 "$bin_dir"
  bin_tmp="$(mktemp "$bin_dir/.proxyctl.tmp.XXXXXX")"
  TMP_PATHS+=("$bin_tmp")
  sidecar_tmp="$(mktemp "$bin_dir/.proxyctl.sha256.tmp.XXXXXX")"
  TMP_PATHS+=("$sidecar_tmp")
  install -m 0755 "$tmp_dir/$binary_name" "$bin_tmp"
  printf '%s\n' "$expected" > "$sidecar_tmp"
  chmod 0644 "$sidecar_tmp"
  mv -f "$bin_tmp" "$PROXYCTL_BIN"
  mv -f "$sidecar_tmp" "${PROXYCTL_BIN}.sha256"
  exec 6>&- 7>&-
  rm -rf "$tmp_dir"
  hash -r 2>/dev/null || true
  PROXYCTL_VALIDATED_BIN="$PROXYCTL_BIN"
  return 0
}

[[ $(id -u) -eq 0 ]] || die "请用 sudo 运行：sudo bash merge-nodes.sh [nodes.conf]"

# v0.10 §11.3: take L1 then L2 for the whole run, so this serializes with
# publish, install, update, rollback, backup, restore and monitor.
exec 9>"$LOCK_FILE"
flock -w 30 9 || die "另一个操作正在进行，请稍候重试"
exec 8>"$LOCK2_FILE"
flock -w 30 8 || die "另一个操作正在进行，请稍候重试"

# §11.2: after both locks are held, refuse to run over a leftover publish
# transaction or tombstone.
if [[ -e "$PUBLISH_TXN_DIR" || -L "$PUBLISH_TXN_DIR" ]]; then
  die "存在遗留的发布事务（$PUBLISH_TXN_DIR），请先运行 proxyctl node publish --recover"
fi
shopt -s nullglob
for tomb in $PUBLISH_TOMB_GLOB; do
  shopt -u nullglob
  die "存在遗留的发布事务墓碑（$tomb），请先运行 proxyctl node publish --recover"
done
shopt -u nullglob

[[ -f "$NODES_FILE" ]] || die "找不到节点文件：$NODES_FILE"
[[ -f "$TOKEN_FILE" ]] || die "找不到 $TOKEN_FILE；请在订阅中心服务器运行。"

TOKEN="$(tr -d '[:space:]' < "$TOKEN_FILE")"
[[ "$TOKEN" =~ ^[A-Za-z0-9_-]{16,128}$ ]] || die "订阅 token 格式异常"
OUT="$SUB_ROOT/$TOKEN"

if [[ -x "$PROXYCTL_BIN" && -f "${PROXYCTL_BIN}.sha256" ]]; then
  existing_sha="$(sha256_file "$PROXYCTL_BIN" 2>/dev/null || true)"
  recorded_sha="$(tr -d '[:space:]' < "${PROXYCTL_BIN}.sha256")"
  if [[ -n "$existing_sha" && "$recorded_sha" == "$existing_sha" ]]; then
    existing_ver="$("$PROXYCTL_BIN" version 7>&- 8>&- 9>&- 2>/dev/null || true)"
  else
    existing_ver=""
  fi
  if [[ "$existing_ver" == "$PROXYCTL_VERSION" ]]; then
    PROXYCTL_VALIDATED_BIN="$PROXYCTL_BIN"
  fi
fi

if [[ -z "$PROXYCTL_VALIDATED_BIN" ]]; then
  install_proxyctl_binary "$(arch)" || die "无法下载或校验 proxyctl ${PROXYCTL_VERSION}。请检查 GitHub Release 是否已发布。"
fi

if [[ -z "$PROXYCTL_VALIDATED_BIN" || ! -x "$PROXYCTL_VALIDATED_BIN" ]]; then
  die "proxyctl ${PROXYCTL_VERSION} 未通过校验或无法执行"
fi

mkdir -p "$OUT"

PROBE_TIMEOUT="${PROBE_TIMEOUT:-10}"

probe_proxyctl_merge_fd_handoff() {
  local bin="$1" timeout_cmd="" out="" rc=0
  timeout_cmd="$(command -v gnutimeout || command -v timeout)" || return 1
  [[ "$("$timeout_cmd" --version 2>/dev/null)" == *"GNU coreutils"* ]] || return 1
  [[ "${PROBE_TIMEOUT:-}" =~ ^[1-9][0-9]*$ ]] || return 1
  out="$("$timeout_cmd" -s KILL "$PROBE_TIMEOUT" "$bin" merge --help </dev/null 2>&1 8>&- 9>&-)" || rc=$?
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
}

MERGE_HANDOFF_MODE="$(probe_proxyctl_merge_fd_handoff "$PROXYCTL_VALIDATED_BIN")" || \
  die "无法探测 proxyctl merge 锁交接能力，已拒绝执行"
if [[ "$MERGE_HANDOFF_MODE" == "supported" ]]; then
  "$PROXYCTL_VALIDATED_BIN" merge --l1-fd=9 --l2-fd=8 --nodes "$NODES_FILE" --output "$OUT"
else
  "$PROXYCTL_VALIDATED_BIN" merge --nodes "$NODES_FILE" --output "$OUT" 8>&- 9>&-
fi
chown -R caddy:caddy "$SUB_ROOT"
find "$SUB_ROOT" -type d -exec chmod 755 {} +
find "$SUB_ROOT" -type f -exec chmod 644 {} +

echo "统一订阅已生成："
echo "  $OUT/clash.yaml"
echo "  $OUT/sr.txt"
