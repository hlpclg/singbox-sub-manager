#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317,SC2329
# SC2317/SC2329: some helpers here are invoked only inside a subshell or a
# background job, which shellcheck can't always trace as "reachable".
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf "$TEST_DIR"' EXIT

pass=0
fail=0

ok() {
  echo "PASS: $1"
  pass=$((pass + 1))
}

bad() {
  echo "FAIL: $1" >&2
  fail=$((fail + 1))
}

# ---------------------------------------------------------------------------
# install-proxy.sh: reject_if_incompatible_host (spec §11.5)
# ---------------------------------------------------------------------------

extract_function() {
  local function_name="$1"
  awk -v name="$function_name" '
    $0 ~ "^" name "\\(\\)[[:space:]]*\\{" { active=1 }
    active {
      print
      line=$0; opens=gsub(/\{/, "", line)
      line=$0; closes=gsub(/\}/, "", line)
      depth += opens - closes
      if (depth == 0) exit
    }
  ' "$REPO_ROOT/install-proxy.sh"
}

GUARD_HARNESS="$TEST_DIR/guard_harness.sh"
{
  printf '%s\n' '#!/usr/bin/env bash'
  printf '%s\n' 'set -euo pipefail'
  printf '%s\n' 'L3_WAIT="${L3_WAIT:-5}"'
  printf '%s\n' 'L4_WAIT="${L4_WAIT:-5}"'
  printf '%s\n' 'SHOW_TIMEOUT="${SHOW_TIMEOUT:-5}"'
  printf '%s\n' 'ACTIVE_BG_PGID=""'
  printf '%s\n' 'ACTIVE_PGID_FILE=""'
  printf '%s\n' 'SIGNAL_SEEN=0'
  printf '%s\n' 'REALITY_BASELINE_SNAPSHOT=""'
  printf '%s\n' 'HY2_LOCK_FILE="${HY2_LOCK_FILE:-'"$TEST_DIR"'/default-l4.lock}"'
  printf '%s\n' 'HY2_UNIT_FILE="${HY2_UNIT_FILE:-'"$TEST_DIR"'/no-hy2.service}"'
  printf '%s\n' 'HY2_CONFIG_DIR="${HY2_CONFIG_DIR:-'"$TEST_DIR"'/no-hy2-cfg}"'
  printf '%s\n' 'HY2_STATE_DIR="${HY2_STATE_DIR:-'"$TEST_DIR"'/no-hy2-state}"'
  printf '%s\n' 'HY2_BIN_DIR="${HY2_BIN_DIR:-'"$TEST_DIR"'/no-hy2-bin}"'
  printf '%s\n' 'HY2_TXN_DIR="${HY2_TXN_DIR:-'"$TEST_DIR"'/no-hy2-txn}"'
  printf '%s\n' 'HY2_TOMB_GLOB="${HY2_TOMB_GLOB:-'"$TEST_DIR"'/no-hy2-tomb-*}"'
  printf '%s\n' 'log() { :; }'
  printf '%s\n' 'log_warn() { :; }'
  printf '%s\n' 'log_error() { echo "ERROR: $1" >&2; }'
  printf '%s\n' 'die() { echo "ERROR: $1" >&2; exit 1; }'
  for fn in sha256_file sha256_stdin reap_active_bg acquire_reality_lock release_reality_lock \
            require_no_legacy_singbox require_no_publish_txn require_no_pending_reality_txn \
            detect_subscription_center_role require_subscription_center_role \
            reality_roots hy2_roots all_instance_roots reality_assets_absent hy2_assets_absent snapshot_reality_assets \
            check_reality_cohost_guard check_hy2_cohost_guard reject_if_incompatible_host \
            run_service_show_check run_reality_show_check run_hy2_show_check compat_check_reality_candidate install_proxyctl; do
    extract_function "$fn"
  done
} > "$GUARD_HARNESS"
grep -q '^reject_if_incompatible_host()' "$GUARD_HARNESS" || {
  echo "reject_if_incompatible_host is missing from install-proxy.sh" >&2
  exit 1
}

guard_env() {
  local d="$1"
  echo "REALITY_UNIT_FILE=$d/unit REALITY_CONFIG_DIR=$d/cfgdir REALITY_STATE_DIR=$d/state REALITY_BIN_DIR=$d/bin REALITY_TXN_DIR=$d/txn REALITY_TOMB_GLOB=$d/tomb-* PUBLISH_TXN_DIR=$d/publish PUBLISH_TOMB_GLOB=$d/ptomb-* INSTALL_JSON=$d/install.json TOKEN_FILE=$d/token NODES_CONF=$d/nodes.conf"
}

setup_valid_reality_instance() {
  local d="$1" mstate="$2" port="$3"
  python3 - "$d" "$mstate" "$port" <<'PY'
import hashlib, json, os, sys

d, mstate, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
uid, gid = os.getuid(), os.getgid()

state_dir = os.path.join(d, "state")
cfg_dir = os.path.join(d, "cfgdir")
bin_dir = os.path.join(d, "bin")
unit_file = os.path.join(d, "unit")
os.makedirs(state_dir, mode=0o700, exist_ok=True)
os.chmod(state_dir, 0o700)

secrets_path = os.path.join(state_dir, "secrets.json")
instance_path = os.path.join(state_dir, "instance.json")
manifest_path = os.path.join(state_dir, "manifest.json")

with open(secrets_path, "w") as f:
    json.dump({"schema": 1, "uuid": "u-1", "private_key": "pk-1", "short_id": "01234567"}, f)
os.chmod(secrets_path, 0o600)

with open(instance_path, "w") as f:
    json.dump({
        "schema": 1, "name": "node1", "server": "1.2.3.4",
        "listen_port": port, "sni": "example.com", "selfcheck_port": 18443
    }, f)
os.chmod(instance_path, 0o600)

entries = [
    {"path": state_dir, "mode": 0o700, "uid": uid, "gid": gid},
    {"path": secrets_path, "mode": 0o600, "uid": uid, "gid": gid, "schema": 1},
    {"path": instance_path, "mode": 0o600, "uid": uid, "gid": gid, "schema": 1},
]

if mstate == "installed":
    os.makedirs(cfg_dir, mode=0o700, exist_ok=True)
    os.chmod(cfg_dir, 0o700)
    os.makedirs(bin_dir, mode=0o755, exist_ok=True)
    os.chmod(bin_dir, 0o755)
    with open(unit_file, "w") as f:
        f.write("[Unit]\nDescription=Reality\n")
    os.chmod(unit_file, 0o644)
    unit_sha = hashlib.sha256(open(unit_file, "rb").read()).hexdigest()
    entries.extend([
        {"path": cfg_dir, "mode": 0o700, "uid": uid, "gid": gid},
        {"path": bin_dir, "mode": 0o755, "uid": uid, "gid": gid},
        {"path": unit_file, "mode": 0o644, "uid": uid, "gid": gid, "sha256": unit_sha},
    ])

with open(manifest_path, "w") as f:
    json.dump({"schema": 1, "state": mstate, "singbox_current": "1.11.0", "entries": entries}, f)
os.chmod(manifest_path, 0o600)
PY
}

run_guard_case() {
  local name="$1" setup="$2" want_reject="$3"
  local d="$TEST_DIR/guard-$name"
  mkdir -p "$d"
  "$setup" "$d"
  set +e
  # shellcheck disable=SC2046
  env $(guard_env "$d") bash -c "source '$GUARD_HARNESS'; reject_if_incompatible_host" \
    >"$d/stdout" 2>"$d/stderr"
  local status=$?
  set -e
  if [[ "$want_reject" == "reject" ]]; then
    if [[ "$status" -eq 0 ]]; then
      bad "$name (expected rejection, got exit 0)"
    else
      ok "$name"
    fi
  else
    if [[ "$status" -ne 0 ]]; then
      bad "$name (expected success, got exit $status: $(cat "$d/stderr"))"
    else
      ok "$name"
    fi
  fi
}

setup_clear() { :; }
run_guard_case "clear-host-passes" setup_clear pass

setup_reality_installed_8443() { setup_valid_reality_instance "$1" installed 8443; }
run_guard_case "reality-installed-8443-passes" setup_reality_installed_8443 pass

setup_reality_uninstalled_8443() { setup_valid_reality_instance "$1" uninstalled 8443; }
run_guard_case "reality-uninstalled-keep-identity-8443-passes" setup_reality_uninstalled_8443 pass

setup_reality_installed_443() { setup_valid_reality_instance "$1" installed 443; }
run_guard_case "reality-installed-443-rejects" setup_reality_installed_443 reject

setup_reality_uninstalled_80() { setup_valid_reality_instance "$1" uninstalled 80; }
run_guard_case "reality-uninstalled-80-rejects" setup_reality_uninstalled_80 reject

setup_center_uncertain() { printf '{"domain":"sub.example.com"}\n' > "$1/install.json"; }
run_guard_case "center-role-uncertain-rejects" setup_center_uncertain reject

setup_reality_state_dir() { mkdir -p "$1/state"; }
run_guard_case "reality-state-dir-empty-rejects" setup_reality_state_dir reject

setup_reality_unit_file() { : > "$1/unit"; }
run_guard_case "reality-unit-file-orphan-rejects" setup_reality_unit_file reject

setup_reality_txn_dir() { mkdir -p "$1/txn"; }
run_guard_case "reality-txn-dir-rejects" setup_reality_txn_dir reject

setup_reality_tombstone() { mkdir -p "$1/tomb-abc123"; }
run_guard_case "reality-tombstone-glob-rejects" setup_reality_tombstone reject

setup_publish_txn() { mkdir -p "$1/publish"; }
run_guard_case "publish-txn-dir-rejects" setup_publish_txn reject

setup_publish_tombstone() { mkdir -p "$1/ptomb-xyz"; }
run_guard_case "publish-tombstone-glob-rejects" setup_publish_tombstone reject

setup_publish_dangling_symlink() { ln -s "$1/nonexistent-target" "$1/publish"; }
run_guard_case "publish-dangling-symlink-rejects" setup_publish_dangling_symlink reject

# ---------------------------------------------------------------------------
# merge-nodes.sh: L1 -> L2 real cross-process blocking (no sleep barriers:
# a FIFO write only happens after the holder genuinely holds the flock).
# ---------------------------------------------------------------------------

hold_lock_via_fifo() {
  local lock_file="$1" ready_fifo="$2" release_fifo="$3"
  exec 9>"$lock_file"
  flock 9
  echo ready > "$ready_fifo"
  read -r _ < "$release_fifo"
}

merge_env_for() {
  local d="$1"
  printf 'LOCK_FILE=%s LOCK2_FILE=%s PUBLISH_TXN_DIR=%s PUBLISH_TOMB_GLOB=%s TOKEN_FILE=%s SUB_ROOT=%s PROXYCTL_BIN=%s' \
    "$d/l1.lock" "$d/l2.lock" "$d/publish" "$d/tomb-*" "$d/token" "$d/out" "$d/fixed-proxyctl"
}

test_merge_blocks_on_held_lock() {
  local which="$1" # "l1" or "l2"
  local d="$TEST_DIR/merge-lock-$which"
  mkdir -p "$d/out"
  printf '%s\n' 'Node1|1.2.3.4|443|pass123|obfs123|example.com' > "$d/nodes.conf"
  printf '%s\n' 'abcdefghijklmnop' > "$d/token"

  local lock_path="$d/l1.lock"
  [[ "$which" == "l2" ]] && lock_path="$d/l2.lock"

  local ready_fifo="$d/ready.fifo" release_fifo="$d/release.fifo"
  mkfifo "$ready_fifo" "$release_fifo"

  hold_lock_via_fifo "$lock_path" "$ready_fifo" "$release_fifo" &
  local holder_pid=$!
  # Block until the holder genuinely holds the flock (pipe barrier, not a
  # fixed sleep): the write to ready_fifo only happens after `flock 9`
  # returns.
  read -r _ < "$ready_fifo"

  set +e
  # shellcheck disable=SC2046
  env $(merge_env_for "$d") timeout 3 bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" \
    >"$d/stdout" 2>"$d/stderr"
  local status=$?
  set -e

  # Release the holder and reap it regardless of the assertion outcome.
  echo go > "$release_fifo"
  wait "$holder_pid"

  # merge-nodes.sh's own flock waits up to 30s; bounding this run with
  # `timeout 3` means "blocked" shows up as a nonzero exit here (timeout's
  # 124, or flock's own failure once it gives up) rather than ever
  # succeeding while the lock is held.
  if [[ "$status" -eq 0 ]]; then
    bad "merge-nodes.sh did not block on a held $which"
  else
    ok "merge-nodes.sh blocks while $which is held by another holder"
  fi
}

test_merge_blocks_on_held_lock l1
test_merge_blocks_on_held_lock l2

# ---------------------------------------------------------------------------
# Task 2 (v0.11 M1): 3-state capability probe & inherited fd handoff
# ---------------------------------------------------------------------------

HANDOFF_HARNESS="$TEST_DIR/handoff_harness.sh"
{
  printf '%s\n' '#!/usr/bin/env bash'
  printf '%s\n' 'set -euo pipefail'
  # shellcheck disable=SC2016
  printf '%s\n' 'PROBE_TIMEOUT="${PROBE_TIMEOUT:-10}"'
  printf '%s\n' 'RESTORE_TIMEOUT="${RESTORE_TIMEOUT:-30}"'
  printf '%s\n' 'ACTIVE_BG_PGID=""'
  printf '%s\n' 'ACTIVE_PGID_FILE=""'
  printf '%s\n' 'SIGNAL_SEEN=0'
  printf '%s\n' 'log() { :; }'
  printf '%s\n' 'log_warn() { :; }'
  # shellcheck disable=SC2016
  printf '%s\n' 'log_error() { echo "ERROR: $1" >&2; }'
  # shellcheck disable=SC2016
  printf '%s\n' 'die() { echo "ERROR: $1" >&2; exit 1; }'
  extract_function reap_active_bg
  extract_function acquire_installer_lock
  extract_function acquire_monitor_lock
  extract_function probe_proxyctl_fd_handoff
  extract_function proxyctl_supports_config_snapshot
  extract_function run_proxyctl_merge
  extract_function restore_config_snapshot
} > "$HANDOFF_HARNESS"

test_probe_three_states() {
  local d="$TEST_DIR/probe-states"
  mkdir -p "$d"

  # 1. Supported binary
  cat > "$d/new-bin" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == "restore" && "${2:-}" == "--help" ]]; then
  echo "usage: proxyctl restore <archive-path> [--dry-run] [--no-restart] [--l1-fd N]"
  exit 0
fi
if [[ "$1" == "merge" && "${2:-}" == "--help" ]]; then
  cat >&2 <<'H'
Usage of merge:
  -l1-fd int
  -l2-fd int
  -nodes string
  -output string
H
  exit 2
fi
exit 1
EOF
  chmod +x "$d/new-bin"

  # 2. Legacy v0.10.2 binary (merge --help writes to stderr and exits 2)
  cat > "$d/legacy-bin" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == "restore" && "${2:-}" == "--help" ]]; then
  echo "usage: proxyctl restore <archive-path> [--dry-run] [--no-restart]"
  exit 0
fi
if [[ "$1" == "merge" && "${2:-}" == "--help" ]]; then
  cat >&2 <<'H'
Usage of merge:
  -nodes string
  -output string
H
  exit 2
fi
exit 1
EOF
  chmod +x "$d/legacy-bin"

  # 3. Complete help output BUT unexpected exit code (1 / 124) must be treated
  #    as probe failure and NEVER invoke the actual command.
  cat > "$d/bad-exit-bin" <<'EOF'
#!/usr/bin/env bash
if [[ "${2:-}" == "--help" ]]; then
  if [[ "$1" == "backup" ]]; then
    exit 0
  fi
  if [[ "$1" == "restore" ]]; then
    echo "usage: proxyctl restore <archive-path> [--dry-run] [--no-restart] [--l1-fd N]"
    exit 1
  fi
  if [[ "$1" == "merge" ]]; then
    cat >&2 <<'H'
Usage of merge:
  -l1-fd int
  -l2-fd int
  -nodes string
  -output string
H
    exit 124
  fi
fi
echo "INVOKED:$*" >> "$MARKER_FILE"
exit 0
EOF
  chmod +x "$d/bad-exit-bin"

  local got
  got="$(bash -c "source '$HANDOFF_HARNESS'; probe_proxyctl_fd_handoff '$d/new-bin' restore")"
  if [[ "$got" == "supported" ]]; then ok "probe restore supported"; else bad "probe restore supported (got=$got)"; fi

  got="$(bash -c "source '$HANDOFF_HARNESS'; probe_proxyctl_fd_handoff '$d/new-bin' merge")"
  if [[ "$got" == "supported" ]]; then ok "probe merge supported"; else bad "probe merge supported (got=$got)"; fi

  got="$(bash -c "source '$HANDOFF_HARNESS'; probe_proxyctl_fd_handoff '$d/legacy-bin' restore")"
  if [[ "$got" == "legacy" ]]; then ok "probe restore legacy"; else bad "probe restore legacy (got=$got)"; fi

  got="$(bash -c "source '$HANDOFF_HARNESS'; probe_proxyctl_fd_handoff '$d/legacy-bin' merge")"
  if [[ "$got" == "legacy" ]]; then ok "probe merge legacy (stderr + exit 2)"; else bad "probe merge legacy (got=$got)"; fi

  local marker="$d/invoked.log"
  set +e
  MARKER_FILE="$marker" PROXYCTL_VALIDATED_BIN="$d/bad-exit-bin" bash -c "source '$HANDOFF_HARNESS'; run_proxyctl_merge '$d/n' '$d/o'" >/dev/null 2>&1
  local rc_merge=$?
  MARKER_FILE="$marker" PROXYCTL_BIN="$d/bad-exit-bin" bash -c "source '$HANDOFF_HARNESS'; restore_config_snapshot '$d/s.tar.gz'" >/dev/null 2>&1
  local rc_restore=$?
  local snap_rc=0
  bash -c "source '$HANDOFF_HARNESS'; proxyctl_supports_config_snapshot '$d/bad-exit-bin'" >/dev/null 2>&1 || snap_rc=$?
  set -e
  if [[ "$rc_merge" -ne 0 && "$rc_restore" -ne 0 && "$snap_rc" -eq 1 && ! -e "$marker" ]]; then
    ok "probe unexpected exit with complete help aborts (snap_rc=1, not legacy=2) without invoking merge/restore"
  else
    bad "probe unexpected exit failed (rc_merge=$rc_merge rc_restore=$rc_restore snap_rc=$snap_rc marker=$(cat "$marker" 2>/dev/null || true))"
  fi

  # 4. Empty output with exit 2 must NOT be misclassified as legacy v0.6 (must
  #    return probe error 1, not legacy 2), and PROBE_TIMEOUT=0 must be rejected.
  cat > "$d/silent-exit2" <<'EOF'
#!/usr/bin/env bash
exit 2
EOF
  chmod +x "$d/silent-exit2"
  local silent_rc=0 zero_to_rc=0
  set +e
  bash -c "source '$HANDOFF_HARNESS'; proxyctl_supports_config_snapshot '$d/silent-exit2'" >/dev/null 2>&1 || silent_rc=$?
  PROBE_TIMEOUT=0 bash -c "source '$HANDOFF_HARNESS'; probe_proxyctl_fd_handoff '$d/new-bin' restore" >/dev/null 2>&1 || zero_to_rc=$?
  set -e
  if [[ "$silent_rc" -eq 1 && "$zero_to_rc" -ne 0 ]]; then
    ok "silent exit 2 is probe error (not legacy) and PROBE_TIMEOUT=0 is rejected"
  else
    bad "silent_rc=$silent_rc zero_to_rc=$zero_to_rc (want 1 and non-zero)"
  fi

  # 5. Binary that prints complete help then ignores SIGTERM and hangs must
  #    be killed by timeout -s KILL within PROBE_TIMEOUT (verified by elapsed time).
  cat > "$d/hang-ignore-term" <<'EOF'
#!/usr/bin/env bash
trap '' TERM
echo "usage: proxyctl restore <archive-path> [--dry-run] [--no-restart] [--l1-fd N]"
sleep 30
EOF
  chmod +x "$d/hang-ignore-term"
  local t0 t1 elapsed
  t0="$(date +%s)"
  set +e
  PROBE_TIMEOUT=1 bash -c "source '$HANDOFF_HARNESS'; probe_proxyctl_fd_handoff '$d/hang-ignore-term' restore" >/dev/null 2>&1
  local hang_rc=$?
  set -e
  t1="$(date +%s)"
  elapsed=$((t1 - t0))
  if [[ "$hang_rc" -ne 0 && "$elapsed" -lt 6 ]]; then
    ok "probe kills SIGTERM-ignoring hung binary within PROBE_TIMEOUT (${elapsed}s)"
  else
    bad "probe hang test failed (hang_rc=$hang_rc elapsed=${elapsed}s)"
  fi
}

test_probe_three_states

# Real compiled proxyctl integration tests (runs automatically whenever `go`
# is available, such as in CI and Go 1.22 containers, or when PROXYCTL_REAL_BIN
# is provided).
REAL_BIN="${PROXYCTL_REAL_BIN:-}"
if [[ -z "$REAL_BIN" ]] && command -v go >/dev/null 2>&1 && [[ "$(uname -s)" == "Linux" ]]; then
  REAL_BIN="$TEST_DIR/proxyctl-real"
  (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.12.0" -o "$REAL_BIN" ./cmd/proxyctl)
fi

if [[ -n "$REAL_BIN" && -x "$REAL_BIN" && -w /run/lock ]]; then
  test_real_proxyctl_handoffs() {
    local d="$TEST_DIR/real-handoff"
    mkdir -p "$d/out" "$d/src" "$d/fakebin"
    printf '%s\n' 'Node1|1.2.3.4|443|pass123|obfs123|example.com' > "$d/nodes.conf"
    printf '%s\n' 'abcdefghijklmnop' > "$d/token"
    sha256sum "$REAL_BIN" | awk '{print $1}' > "${REAL_BIN}.sha256"
    # Stub chown so merge-nodes.sh runs in environments without a caddy user.
    printf '#!/usr/bin/env bash\nexit 0\n' > "$d/fakebin/chown"
    chmod +x "$d/fakebin/chown"

    # 1. install-proxy.sh L1 -> L2 + run_proxyctl_merge against real proxyctl
    set +e
    LOCK_FILE="/run/lock/singbox-sub-manager.lock" \
    LOCK2_FILE="/run/lock/singbox-sub-manager-monitor.lock" \
    PROXYCTL_VALIDATED_BIN="$REAL_BIN" \
    bash -c "
      source '$HANDOFF_HARNESS'
      acquire_installer_lock
      acquire_monitor_lock
      run_proxyctl_merge '$d/nodes.conf' '$d/out'
    " >"$d/stdout" 2>"$d/stderr"
    local rc=$?
    set -e
    if [[ "$rc" -eq 0 && -f "$d/out/clash.yaml" && -f "$d/out/sr.txt" ]]; then
      ok "install-proxy.sh run_proxyctl_merge with real proxyctl succeeds without self-deadlock"
    else
      bad "install-proxy.sh run_proxyctl_merge with real proxyctl failed (rc=$rc stderr=$(cat "$d/stderr"))"
    fi

    # 2. install-proxy.sh L1 + restore_config_snapshot against real proxyctl
    printf 'not-a-tar\n' > "$d/bad.tar.gz"
    set +e
    LOCK_FILE="/run/lock/singbox-sub-manager.lock" \
    PROXYCTL_BIN="$REAL_BIN" \
    bash -c "
      source '$HANDOFF_HARNESS'
      acquire_installer_lock
      restore_config_snapshot '$d/bad.tar.gz'
    " >"$d/r_stdout" 2>"$d/r_stderr"
    local r_rc=$?
    set -e
    if [[ "$r_rc" -eq 3 ]]; then
      ok "install-proxy.sh restore_config_snapshot with real proxyctl adopts L1 fd without self-deadlock"
    else
      bad "install-proxy.sh restore_config_snapshot with real proxyctl got rc=$r_rc (want 3; stderr=$(cat "$d/r_stderr"))"
    fi

    # 3. merge-nodes.sh with real new proxyctl: run against /var/www/proxy-sub
    #    ONLY inside a single private mount namespace (one mount attempt; an
    #    out-of-band marker records mount success, else fall back to temp
    #    SUB_ROOT), so the global filesystem /var/www/proxy-sub is never mutated.
    if [[ "$(id -u)" -eq 0 ]]; then
      local live_root="/var/www/proxy-sub"
      local live_tok
      live_tok="testguard$(od -An -tx1 -N6 /dev/urandom | tr -d ' \n')"
      printf '%s\n' "$live_tok" > "$d/live-token"
      mkdir -p "$d/isolated-subroot" "$d/mn-new-out"

      local mn_rc=0 used_mount_iso=0 mount_marker="$d/mounted.ok"
      if [[ -d "$live_root" ]] && command -v unshare >/dev/null 2>&1; then
        rm -f "$mount_marker"
        set +e
        unshare -m bash -c "
          set -euo pipefail
          mount --bind '$d/isolated-subroot' '$live_root' 2>/dev/null || exit 0
          : > '$mount_marker'
          PATH='$d/fakebin:$PATH' \
          TOKEN_FILE='$d/live-token' \
          SUB_ROOT='$live_root' \
          PUBLISH_TXN_DIR='$d/no-pub' \
          PUBLISH_TOMB_GLOB='$d/no-ptomb-*' \
          PROXYCTL_BIN='$REAL_BIN' \
          timeout -s KILL 5 bash '$REPO_ROOT/merge-nodes.sh' '$d/nodes.conf'
        " >"$d/mn_out" 2>"$d/mn_err"
        mn_rc=$?
        set -e
        if [[ -f "$mount_marker" ]]; then
          used_mount_iso=1
        fi
      fi

      if [[ "$used_mount_iso" -eq 1 ]]; then
        if [[ "$mn_rc" -eq 0 && -f "$d/isolated-subroot/$live_tok/clash.yaml" ]]; then
          ok "merge-nodes.sh with real new proxyctl on mount-isolated /var/www/proxy-sub succeeds without self-deadlock"
        else
          bad "merge-nodes.sh with real new proxyctl on mount-isolated /var/www/proxy-sub failed (rc=$mn_rc stderr=$(cat "$d/mn_err"))"
        fi
      else
        set +e
        PATH="$d/fakebin:$PATH" \
        TOKEN_FILE="$d/live-token" \
        SUB_ROOT="$d/mn-new-out" \
        PUBLISH_TXN_DIR="$d/no-pub" \
        PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
        PROXYCTL_BIN="$REAL_BIN" \
        timeout -s KILL 5 bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mn_out" 2>"$d/mn_err"
        mn_rc=$?
        set -e
        if [[ "$mn_rc" -eq 0 && -f "$d/mn-new-out/$live_tok/clash.yaml" ]]; then
          ok "merge-nodes.sh with real new proxyctl succeeds (isolated temp SUB_ROOT)"
        else
          bad "merge-nodes.sh with real new proxyctl failed (rc=$mn_rc stderr=$(cat "$d/mn_err"))"
        fi
      fi

      # Dangling publish symlink must be rejected by merge-nodes.sh
      ln -s "$d/nonexistent-pub" "$d/dangling-pub"
      set +e
      PATH="$d/fakebin:$PATH" \
      TOKEN_FILE="$d/token" \
      SUB_ROOT="$d/mn-dangling-out" \
      PUBLISH_TXN_DIR="$d/dangling-pub" \
      PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
      PROXYCTL_BIN="$REAL_BIN" \
      bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mnd_out" 2>"$d/mnd_err"
      local mnd_rc=$?
      set -e
      if [[ "$mnd_rc" -ne 0 && ! -e "$d/mn-dangling-out/abcdefghijklmnop/clash.yaml" ]]; then
        ok "merge-nodes.sh rejects dangling publish symlink without writing"
      else
        bad "merge-nodes.sh failed to reject dangling publish symlink (rc=$mnd_rc)"
      fi

      # 4. merge-nodes.sh with real v0.10.2 binary (built from git tag when present)
      if command -v git >/dev/null 2>&1 && git -C "$REPO_ROOT" rev-parse -q --verify v0.10.2 >/dev/null 2>&1; then
        local old_src="$d/v0102-src" old_bin="$d/proxyctl-v0102"
        mkdir -p "$old_src" "$d/mn-old-out"
        git -C "$REPO_ROOT" archive v0.10.2 | tar -x -C "$old_src"
        (cd "$old_src" && go build -ldflags="-X main.Version=v0.10.2" -o "$old_bin" ./cmd/proxyctl)
        sha256sum "$old_bin" | awk '{print $1}' > "${old_bin}.sha256"
        set +e
        PATH="$d/fakebin:$PATH" \
        TOKEN_FILE="$d/token" \
        SUB_ROOT="$d/mn-old-out" \
        PUBLISH_TXN_DIR="$d/no-pub" \
        PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
        PROXYCTL_VERSION="v0.10.2" \
        PROXYCTL_BIN="$old_bin" \
        bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mno_out" 2>"$d/mno_err"
        local mno_rc=$?
        set -e
        if [[ "$mno_rc" -eq 0 && -f "$d/mn-old-out/abcdefghijklmnop/clash.yaml" ]]; then
          ok "merge-nodes.sh with real v0.10.2 proxyctl succeeds via legacy path"
        else
          bad "merge-nodes.sh with real v0.10.2 proxyctl failed (rc=$mno_rc stderr=$(cat "$d/mno_err"))"
        fi
      fi
    fi
  }
  test_real_proxyctl_handoffs
fi

# ---------------------------------------------------------------------------
# Task 4 (v0.11 M1): Reality show compat gate for install-proxy.sh install &
# merge-nodes.sh, plus merge-nodes.sh publish-txn/tombstone refusal without
# any Reality instance.
# ---------------------------------------------------------------------------

test_install_and_merge_reality_compat_gate() {
  local d="$TEST_DIR/compat-gate"
  mkdir -p "$d/fakebin" "$d/bin" "$d/out"
  setup_valid_reality_instance "$d" installed 8443

  # Candidate binary whose `node service show` behavior is controlled by STUB_SHOW_MODE
  local cand_src="$d/cand-src"
  cat > "$cand_src" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "version" ]]; then echo "v0.12.0"; exit 0; fi
if [[ "${1:-}" == "monitor" && "${2:-}" == "--help" ]]; then exit 0; fi
if [[ "${1:-}" == "merge" && "${2:-}" == "--help" ]]; then
  echo "Usage of merge:" >&2
  echo "  -l1-fd int" >&2
  echo "  -l2-fd int" >&2
  echo "  -nodes string" >&2
  echo "  -output string" >&2
  exit 2
fi
if [[ "${1:-}" == "merge" ]]; then
  out=""
  while [[ $# -gt 0 ]]; do
    case "$1" in --output) out="$2"; shift 2 ;; *) shift ;; esac
  done
  mkdir -p "$out"
  printf 'proxies:\n' > "$out/clash.yaml"
  printf 'sr\n' > "$out/sr.txt"
  exit 0
fi
if [[ "${1:-}" == "node" && "${2:-}" == "service" && "${3:-}" == "show" ]]; then
  printf '%s\n' "$*" >> "${SHOW_LOG:-/dev/null}"
  if [[ -n "${SHOW_DELETE_FILE:-}" ]]; then
    rm -f "$SHOW_DELETE_FILE"
  fi
  if [[ -n "${SHOW_MUTATE_FILE:-}" ]]; then
    printf 'tampered\n' >> "$SHOW_MUTATE_FILE"
  fi
  if [[ -n "${SHOW_PID_FILE:-}" && -n "${SHOW_READY_FIFO:-}" ]]; then
    printf '%s\n' "$$" > "$SHOW_PID_FILE"
    echo ready > "$SHOW_READY_FIFO"
  fi
  if [[ "${STUB_SHOW_MODE:-ok}" == "hang" ]]; then
    sleep 30 &
    wait $!
    exit 0
  fi
  if [[ "${STUB_SHOW_MODE:-ok}" == "fail" ]]; then
    exit 1
  fi
  exit 0
fi
exit 1
EOF
  chmod +x "$cand_src"
  local cand_sha
  cand_sha="$(sha256sum "$cand_src" | awk '{print $1}')"
  local arch_name
  case "$(uname -m)" in x86_64|amd64) arch_name=amd64 ;; *) arch_name=arm64 ;; esac
  printf '%s  proxyctl-linux-%s\n' "$cand_sha" "$arch_name" > "$d/checksums.txt"

  cat > "$d/fakebin/curl" <<EOF
#!/usr/bin/env bash
out=""
url=""
while [[ \$# -gt 0 ]]; do
  case "\$1" in
    -o) out="\$2"; shift 2 ;;
    -*) shift ;;
    *) url="\$1"; shift ;;
  esac
done
if [[ "\$url" == *checksums.txt ]]; then
  cp '$d/checksums.txt' "\$out"
else
  cp '$cand_src' "\$out"
fi
EOF
  chmod +x "$d/fakebin/curl"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$d/fakebin/chown"
  chmod +x "$d/fakebin/chown"

  # 1. install-proxy.sh install_proxyctl: show fails -> aborts without replacing binary
  printf '#!/usr/bin/env bash\necho old\n' > "$d/bin/proxyctl"
  chmod +x "$d/bin/proxyctl"
  local orig_hash
  orig_hash="$(sha256sum "$d/bin/proxyctl" | awk '{print $1}')"
  set +e
  PATH="$d/fakebin:$PATH" \
  PROXYCTL_BIN="$d/bin/proxyctl" \
  PROXYCTL_VERSION="v0.12.0" \
  PROXYCTL_REPOSITORY="example/repo" \
  REALITY_LOCK_FILE="$d/l3.lock" \
  HY2_LOCK_FILE="$d/l4.lock" \
  REALITY_UNIT_FILE="$d/unit" \
  REALITY_CONFIG_DIR="$d/cfgdir" \
  REALITY_STATE_DIR="$d/state" \
  REALITY_BIN_DIR="$d/bin_r" \
  REALITY_TXN_DIR="$d/txn" \
  REALITY_TOMB_GLOB="$d/tomb-*" \
  HY2_UNIT_FILE="$d/hy2-unit" \
  HY2_CONFIG_DIR="$d/hy2-cfgdir" \
  HY2_STATE_DIR="$d/hy2-state" \
  HY2_BIN_DIR="$d/hy2-bin" \
  HY2_TXN_DIR="$d/hy2-txn" \
  HY2_TOMB_GLOB="$d/hy2-tomb-*" \
  PUBLISH_TXN_DIR="$d/publish" \
  PUBLISH_TOMB_GLOB="$d/ptomb-*" \
  INSTALL_JSON="$d/install.json" \
  TOKEN_FILE="$d/token" \
  NODES_CONF="$d/nodes.conf" \
  STUB_SHOW_MODE="fail" \
  SHOW_LOG="$d/install-show.log" \
  bash -c "source '$GUARD_HARNESS'; install_proxyctl" >"$d/i_fail.out" 2>"$d/i_fail.err"
  local if_rc=$?
  set -e
  if [[ "$if_rc" -ne 0 && "$(sha256sum "$d/bin/proxyctl" | awk '{print $1}')" == "$orig_hash" ]] && grep -qx 'node service show' "$d/install-show.log"; then
    ok "install-proxy.sh install_proxyctl aborts on show failure without replacing binary"
  else
    bad "install-proxy.sh install_proxyctl show failure check failed (rc=$if_rc)"
  fi

  # 2. install-proxy.sh install_proxyctl: show passes -> installs binary
  : > "$d/install-show.log"
  set +e
  PATH="$d/fakebin:$PATH" \
  PROXYCTL_BIN="$d/bin/proxyctl" \
  PROXYCTL_VERSION="v0.12.0" \
  PROXYCTL_REPOSITORY="example/repo" \
  REALITY_LOCK_FILE="$d/l3.lock" \
  HY2_LOCK_FILE="$d/l4.lock" \
  REALITY_UNIT_FILE="$d/unit" \
  REALITY_CONFIG_DIR="$d/cfgdir" \
  REALITY_STATE_DIR="$d/state" \
  REALITY_BIN_DIR="$d/bin" \
  REALITY_TXN_DIR="$d/txn" \
  REALITY_TOMB_GLOB="$d/tomb-*" \
  HY2_UNIT_FILE="$d/hy2-unit" \
  HY2_CONFIG_DIR="$d/hy2-cfgdir" \
  HY2_STATE_DIR="$d/hy2-state" \
  HY2_BIN_DIR="$d/hy2-bin" \
  HY2_TXN_DIR="$d/hy2-txn" \
  HY2_TOMB_GLOB="$d/hy2-tomb-*" \
  PUBLISH_TXN_DIR="$d/publish" \
  PUBLISH_TOMB_GLOB="$d/ptomb-*" \
  INSTALL_JSON="$d/install.json" \
  TOKEN_FILE="$d/token" \
  NODES_CONF="$d/nodes.conf" \
  STUB_SHOW_MODE="ok" \
  SHOW_LOG="$d/install-show.log" \
  bash -c "source '$GUARD_HARNESS'; install_proxyctl" >"$d/i_ok.out" 2>"$d/i_ok.err"
  local io_rc=$?
  set -e
  if [[ "$io_rc" -eq 0 && "$(sha256sum "$d/bin/proxyctl" | awk '{print $1}')" == "$cand_sha" ]] && grep -qx 'node service show' "$d/install-show.log"; then
    ok "install-proxy.sh install_proxyctl passes show compat gate and installs binary"
  else
    bad "install-proxy.sh install_proxyctl show pass failed (rc=$io_rc err=$(cat "$d/i_ok.err"))"
  fi

  # 3. merge-nodes.sh: publish txn dir & tombstone refusal (no Reality instance)
  if [[ "$(id -u)" -eq 0 ]]; then
    printf '%s\n' 'Node1|1.2.3.4|443|pass123|obfs123|example.com' > "$d/nodes.conf"
    printf '%s\n' 'abcdefghijklmnop' > "$d/token"
    mkdir -p "$d/mn-compat-out"
    printf '{"domain":"sub.example.com","subscription_root":"%s","token_file":"%s"}\n' "$d/mn-compat-out" "$d/token" > "$d/install.json"
    mkdir -p "$d/pub-txn" "$d/mn-pub-out"
    set +e
    PATH="$d/fakebin:$PATH" \
    LOCK_FILE="$d/l1.lock" LOCK2_FILE="$d/l2.lock" \
    PUBLISH_TXN_DIR="$d/pub-txn" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
    TOKEN_FILE="$d/token" SUB_ROOT="$d/mn-pub-out" PROXYCTL_BIN="$d/bin/proxyctl" \
    bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mp1.out" 2>"$d/mp1.err"
    local mp1_rc=$?
    set -e
    if [[ "$mp1_rc" -eq 1 ]] && grep -q 'proxyctl node publish --recover' "$d/mp1.err" && [[ ! -e "$d/mn-pub-out/abcdefghijklmnop/clash.yaml" ]]; then
      ok "merge-nodes.sh refuses publish txn dir without Reality instance and hints --recover"
    else
      bad "merge-nodes.sh publish txn dir check failed (rc=$mp1_rc err=$(cat "$d/mp1.err"))"
    fi

    mkdir -p "$d/ptomb-999"
    set +e
    PATH="$d/fakebin:$PATH" \
    LOCK_FILE="$d/l1.lock" LOCK2_FILE="$d/l2.lock" \
    PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/ptomb-*" \
    TOKEN_FILE="$d/token" SUB_ROOT="$d/mn-pub-out" PROXYCTL_BIN="$d/bin/proxyctl" \
    bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mp2.out" 2>"$d/mp2.err"
    local mp2_rc=$?
    set -e
    if [[ "$mp2_rc" -eq 1 ]] && grep -q 'proxyctl node publish --recover' "$d/mp2.err" && [[ ! -e "$d/mn-pub-out/abcdefghijklmnop/clash.yaml" ]]; then
      ok "merge-nodes.sh refuses publish tombstone without Reality instance and hints --recover"
    else
      bad "merge-nodes.sh publish tombstone check failed (rc=$mp2_rc err=$(cat "$d/mp2.err"))"
    fi

    # 4. merge-nodes.sh downloading replacement binary: show fail -> aborts without replacing binary or creating OUT
    local mn_bin="$d/mn-proxyctl"
    printf '#!/usr/bin/env bash\necho v0.0.1\n' > "$mn_bin"
    chmod +x "$mn_bin"
    local mn_orig_sha
    mn_orig_sha="$(sha256sum "$mn_bin" | awk '{print $1}')"
    set +e
    PATH="$d/fakebin:$PATH" \
    LOCK_FILE="$d/l1.lock" LOCK2_FILE="$d/l2.lock" REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
    REALITY_UNIT_FILE="$d/unit" REALITY_CONFIG_DIR="$d/cfgdir" REALITY_STATE_DIR="$d/state" REALITY_BIN_DIR="$d/bin" \
    REALITY_TXN_DIR="$d/txn" REALITY_TOMB_GLOB="$d/tomb-*" \
    HY2_UNIT_FILE="$d/hy2-unit" HY2_CONFIG_DIR="$d/hy2-cfgdir" HY2_STATE_DIR="$d/hy2-state" HY2_BIN_DIR="$d/hy2-bin" \
    HY2_TXN_DIR="$d/hy2-txn" HY2_TOMB_GLOB="$d/hy2-tomb-*" \
    PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
    INSTALL_JSON="$d/install.json" NODES_CONF="$d/nodes.conf" \
    TOKEN_FILE="$d/token" SUB_ROOT="$d/mn-compat-out" PROXYCTL_BIN="$mn_bin" \
    STUB_SHOW_MODE="fail" SHOW_LOG="$d/mn-show.log" \
    bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mc1.out" 2>"$d/mc1.err"
    local mc1_rc=$?
    set -e
    if [[ "$mc1_rc" -ne 0 && "$(sha256sum "$mn_bin" | awk '{print $1}')" == "$mn_orig_sha" && ! -e "$d/mn-compat-out/abcdefghijklmnop" ]] && grep -qx 'node service show' "$d/mn-show.log"; then
      ok "merge-nodes.sh aborts binary replacement when Reality show fails without creating output dir"
    else
      bad "merge-nodes.sh show failure check failed (rc=$mc1_rc err=$(cat "$d/mc1.err"))"
    fi

    # 5. merge-nodes.sh: center role deleted during show -> aborts without replacing binary or creating OUT
    cp "$d/install.json" "$d/install.json.bak"
    set +e
    PATH="$d/fakebin:$PATH" \
    LOCK_FILE="$d/l1.lock" LOCK2_FILE="$d/l2.lock" REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
    REALITY_UNIT_FILE="$d/unit" REALITY_CONFIG_DIR="$d/cfgdir" REALITY_STATE_DIR="$d/state" REALITY_BIN_DIR="$d/bin" \
    REALITY_TXN_DIR="$d/txn" REALITY_TOMB_GLOB="$d/tomb-*" \
    HY2_UNIT_FILE="$d/hy2-unit" HY2_CONFIG_DIR="$d/hy2-cfgdir" HY2_STATE_DIR="$d/hy2-state" HY2_BIN_DIR="$d/hy2-bin" \
    HY2_TXN_DIR="$d/hy2-txn" HY2_TOMB_GLOB="$d/hy2-tomb-*" \
    PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
    INSTALL_JSON="$d/install.json" NODES_CONF="$d/nodes.conf" \
    TOKEN_FILE="$d/token" SUB_ROOT="$d/mn-compat-out" PROXYCTL_BIN="$mn_bin" \
    STUB_SHOW_MODE="ok" SHOW_DELETE_FILE="$d/install.json" \
    bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mc_role.out" 2>"$d/mc_role.err"
    local mcr_rc=$?
    set -e
    mv "$d/install.json.bak" "$d/install.json"
    if [[ "$mcr_rc" -ne 0 && "$(sha256sum "$mn_bin" | awk '{print $1}')" == "$mn_orig_sha" && ! -e "$d/mn-compat-out/abcdefghijklmnop" ]]; then
      ok "merge-nodes.sh aborts when subscription-center role changes during Reality show"
    else
      bad "merge-nodes.sh role change during show failed (rc=$mcr_rc err=$(cat "$d/mc_role.err"))"
    fi

    # 6. merge-nodes.sh downloading replacement binary: show timeout -> kills child and keeps old binary
    set +e
    PATH="$d/fakebin:$PATH" \
    LOCK_FILE="$d/l1.lock" LOCK2_FILE="$d/l2.lock" REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
    REALITY_UNIT_FILE="$d/unit" REALITY_CONFIG_DIR="$d/cfgdir" REALITY_STATE_DIR="$d/state" REALITY_BIN_DIR="$d/bin" \
    REALITY_TXN_DIR="$d/txn" REALITY_TOMB_GLOB="$d/tomb-*" \
    HY2_UNIT_FILE="$d/hy2-unit" HY2_CONFIG_DIR="$d/hy2-cfgdir" HY2_STATE_DIR="$d/hy2-state" HY2_BIN_DIR="$d/hy2-bin" \
    HY2_TXN_DIR="$d/hy2-txn" HY2_TOMB_GLOB="$d/hy2-tomb-*" \
    PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
    INSTALL_JSON="$d/install.json" NODES_CONF="$d/nodes.conf" \
    TOKEN_FILE="$d/token" SUB_ROOT="$d/mn-compat-out" PROXYCTL_BIN="$mn_bin" \
    STUB_SHOW_MODE="hang" SHOW_TIMEOUT=1 \
    bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mc2.out" 2>"$d/mc2.err"
    local mc2_rc=$?
    set -e
    if [[ "$mc2_rc" -ne 0 && "$(sha256sum "$mn_bin" | awk '{print $1}')" == "$mn_orig_sha" ]]; then
      ok "merge-nodes.sh kills timed-out Reality show without replacing binary"
    else
      bad "merge-nodes.sh show timeout check failed (rc=$mc2_rc err=$(cat "$d/mc2.err"))"
    fi

    # 7. merge-nodes.sh downloading replacement binary: show passes -> replaces binary and merges
    : > "$d/mn-show.log"
    set +e
    PATH="$d/fakebin:$PATH" \
    LOCK_FILE="$d/l1.lock" LOCK2_FILE="$d/l2.lock" REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
    REALITY_UNIT_FILE="$d/unit" REALITY_CONFIG_DIR="$d/cfgdir" REALITY_STATE_DIR="$d/state" REALITY_BIN_DIR="$d/bin" \
    REALITY_TXN_DIR="$d/txn" REALITY_TOMB_GLOB="$d/tomb-*" \
    HY2_UNIT_FILE="$d/hy2-unit" HY2_CONFIG_DIR="$d/hy2-cfgdir" HY2_STATE_DIR="$d/hy2-state" HY2_BIN_DIR="$d/hy2-bin" \
    HY2_TXN_DIR="$d/hy2-txn" HY2_TOMB_GLOB="$d/hy2-tomb-*" \
    PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
    INSTALL_JSON="$d/install.json" NODES_CONF="$d/nodes.conf" \
    TOKEN_FILE="$d/token" SUB_ROOT="$d/mn-compat-out" PROXYCTL_BIN="$mn_bin" \
    STUB_SHOW_MODE="ok" SHOW_LOG="$d/mn-show.log" \
    bash "$REPO_ROOT/merge-nodes.sh" "$d/nodes.conf" >"$d/mc3.out" 2>"$d/mc3.err"
    local mc3_rc=$?
    set -e
    if [[ "$mc3_rc" -eq 0 && "$(sha256sum "$mn_bin" | awk '{print $1}')" == "$cand_sha" && -f "$d/mn-compat-out/abcdefghijklmnop/clash.yaml" ]] && grep -qx 'node service show' "$d/mn-show.log"; then
      ok "merge-nodes.sh passes Reality show gate, replaces binary, and completes merge"
    else
      bad "merge-nodes.sh show pass check failed (rc=$mc3_rc err=$(cat "$d/mc3.err"))"
    fi
  fi

  # 8. Fingerprint distinguishes symlink target trailing newline
  local fdir="$d/fp-symlink"
  mkdir -p "$fdir/state"
  ln -s "target" "$fdir/state/link"
  local fp1 fp2
  fp1="$(REALITY_STATE_DIR="$fdir/state" REALITY_CONFIG_DIR="$fdir/no1" REALITY_UNIT_FILE="$fdir/no2" REALITY_BIN_DIR="$fdir/no3" bash -c "source '$GUARD_HARNESS'; snapshot_reality_assets")"
  ln -sfn $'target\n' "$fdir/state/link"
  fp2="$(REALITY_STATE_DIR="$fdir/state" REALITY_CONFIG_DIR="$fdir/no1" REALITY_UNIT_FILE="$fdir/no2" REALITY_BIN_DIR="$fdir/no3" bash -c "source '$GUARD_HARNESS'; snapshot_reality_assets")"
  if [[ "$fp1" != "$fp2" ]]; then
    ok "snapshot_reality_assets distinguishes symlink targets differing only by trailing newline"
  else
    bad "snapshot_reality_assets collapsed symlink target trailing newline"
  fi

  # 9. Under set -m (job control), SIGTERM kills and reaps the forked setsid show child
  local jfifo="$d/jobctl.fifo" jpidf="$d/jobctl.pid"
  mkfifo "$jfifo"
  set +e
  STUB_SHOW_MODE=hang SHOW_TIMEOUT=30 SHOW_PID_FILE="$jpidf" SHOW_READY_FIFO="$jfifo" \
  bash -c "set -m; source '$GUARD_HARNESS'; run_reality_show_check '$cand_src'" >"$d/jc.out" 2>"$d/jc.err" &
  local wrap_pid=$!
  read -r _ < "$jfifo"
  kill -TERM "$wrap_pid" 2>/dev/null || true
  wait "$wrap_pid"
  local jc_rc=$?
  set -e
  local show_pid
  show_pid="$(cat "$jpidf" 2>/dev/null || true)"
  if [[ "$jc_rc" -ne 0 ]] && ! kill -0 "$show_pid" 2>/dev/null; then
    ok "run_reality_show_check kills forked setsid child even under set -m job control"
  else
    kill -KILL "$show_pid" 2>/dev/null || true
    bad "run_reality_show_check leaked child pid=$show_pid under set -m (rc=$jc_rc)"
  fi
}

test_install_and_merge_reality_compat_gate

test_pure_center_legacy_singbox_and_archive_guards() {
  local d="$TEST_DIR/pure-center-guards"
  mkdir -p "$d"

  # 1. Legacy sing-box config present -> require_no_legacy_singbox fails with cleanup hint
  local leg_conf="$d/sing-box.json" leg_unit="$d/sing-box.service"
  printf '{}\n' > "$leg_conf"
  local out rc=0
  set +e
  out="$(LEGACY_SINGBOX_CONF="$leg_conf" LEGACY_SINGBOX_UNIT="$leg_unit" bash -c "source '$GUARD_HARNESS'; require_no_legacy_singbox" 2>&1)"
  rc=$?
  set -e
  if [[ "$rc" -eq 1 && "$out" == *"systemctl disable --now sing-box"* ]]; then
    ok "require_no_legacy_singbox rejects legacy config and prints cleanup command"
  else
    bad "require_no_legacy_singbox failed to reject legacy config (rc=$rc out=$out)"
  fi

  # 2. Legacy sing-box unit present -> rejected
  rm -f "$leg_conf"
  printf '[Unit]\n' > "$leg_unit"
  set +e
  out="$(LEGACY_SINGBOX_CONF="$leg_conf" LEGACY_SINGBOX_UNIT="$leg_unit" bash -c "source '$GUARD_HARNESS'; require_no_legacy_singbox" 2>&1)"
  rc=$?
  set -e
  if [[ "$rc" -eq 1 ]]; then
    ok "require_no_legacy_singbox rejects legacy systemd unit"
  else
    bad "require_no_legacy_singbox failed to reject legacy unit (rc=$rc)"
  fi

  # 3. Real proxyctl restore --dry-run rejects legacy v0.7.0 archive with exit code 3
  if command -v go >/dev/null 2>&1; then
    local real_bin="$d/proxyctl-real"
    (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.11.0" -o "$real_bin" ./cmd/proxyctl)
    set +e
    out="$("$real_bin" restore --dry-run "$REPO_ROOT/internal/backup/testdata/v0.7.0-backup.tar.gz" 2>&1)"
    rc=$?
    set -e
    if [[ "$rc" -eq 3 && "$out" == *"etc/sing-box/config.json"* ]]; then
      ok "real proxyctl restore --dry-run rejects legacy v0.7.0 archive with exit 3"
    else
      bad "real proxyctl restore --dry-run on legacy archive got rc=$rc out=$out (want exit 3)"
    fi
  fi
}

test_install_health_probe_signal_cancel() {
  local d="$TEST_DIR/health-probe-cancel"
  mkdir -p "$d/bin"
  local probe_snippet="$d/probe.sh"
  local marker="$d/after_loop"
  local curl_calls="$d/curl.calls"
  local started="$d/curl.started"
  local tmp_record="$d/tmp_path"
  local caddy_file="$d/Caddyfile"
  local custom_caddy="$d/custom-Caddyfile"
  local svc_calls="$d/systemctl.calls"
  local validate_entered_fifo="$d/validate.entered.fifo"
  local validate_release_fifo="$d/validate.release.fifo"

  mkfifo "$validate_entered_fifo" "$validate_release_fifo"
  exec 3<>"$validate_entered_fifo" 4<>"$validate_release_fifo"
  printf 'new-unverified-caddyfile\n' > "$caddy_file"
  printf 'previous-good-caddyfile\n' > "${caddy_file}.previous.20261203"
  printf 'untouched-custom-file\n' > "$custom_caddy"

  cat > "$d/bin/caddy" <<EOF
#!/usr/bin/env bash
printf 'entered\n' > "$validate_entered_fifo"
read -r _ < "$validate_release_fifo"
exit 0
EOF
  cat > "$d/bin/systemctl" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$svc_calls"
exit 0
EOF
  cat > "$d/bin/curl" <<EOF
#!/usr/bin/env bash
printf 'call\n' >> "$curl_calls"
out_file=""
prev=""
for a in "\$@"; do
  if [[ "\$prev" == "-o" ]]; then
    out_file="\$a"
  fi
  prev="\$a"
done
printf '%s\n' "\$out_file" > "$tmp_record"
: > "$started"
/bin/sleep 0.3
printf '503'
EOF
  cat > "$d/bin/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
  chmod +x "$d/bin/"*

  {
    printf '#!/usr/bin/env bash\n'
    printf 'set -euo pipefail\n'
    printf 'DOMAIN="example.com"\n'
    printf 'TS="20261203"\n'
    printf 'log_error() { :; }\n'
    printf 'log_warn() { :; }\n'
    awk '
      /^# Check external & local access via built-in \/.well-known\/proxyctl-health/ { active=1 }
      active { print }
      active && /^trap - EXIT INT TERM$/ { exit }
    ' "$REPO_ROOT/install-proxy.sh" | sed "s|/etc/caddy/Caddyfile|${caddy_file}|g"
    printf 'touch %q\n' "$marker"
  } > "$probe_snippet"
  chmod +x "$probe_snippet"

  if ! grep -Fq 'health_body_tmp="$(mktemp' "$probe_snippet"; then
    bad "failed to extract install-proxy.sh health probe snippet"
    return
  fi

  set -m
  CADDYFILE_PATH="$custom_caddy" PATH="$d/bin:$PATH" bash "$probe_snippet" >/dev/null 2>&1 3>&- 4>&- &
  local pid=$!
  set +m
  local waited=0
  while [[ ! -f "$started" && "$waited" -lt 50 ]]; do
    sleep 0.05
    waited=$((waited + 1))
  done
  if [[ ! -f "$started" ]]; then
    kill -9 "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    exec 3>&- 4>&-
    bad "extracted health probe did not invoke curl"
    return
  fi

  kill -TERM "$pid"
  # Deterministically wait until rollback_caddy_after_probe is blocked inside
  # caddy validate (fds 3/4 opened read-write so open/write can never hang even
  # if the stub exits early), deliver SIGINT (must succeed without || true),
  # then release caddy validate to prove mid-rollback SIGINT is ignored.
  local entered=""
  if ! read -r -t 5 entered <&3 || [[ "$entered" != "entered" ]]; then
    kill -9 "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    exec 3>&- 4>&-
    bad "rollback_caddy_after_probe did not enter caddy validate after SIGTERM"
    return
  fi
  local sigint_rc=0
  kill -INT "$pid" || sigint_rc=$?
  printf 'go\n' >&4

  local rc=0
  wait "$pid" || rc=$?
  exec 3>&- 4>&-

  local calls=0
  [[ -f "$curl_calls" ]] && calls="$(wc -l < "$curl_calls" | tr -d '[:space:]')"
  local recorded_tmp=""
  [[ -f "$tmp_record" ]] && recorded_tmp="$(cat "$tmp_record")"

  if [[ "$sigint_rc" -eq 0 && "$rc" -eq 143 && "$calls" -eq 1 && ! -e "$marker" && -n "$recorded_tmp" && ! -e "$recorded_tmp" ]] \
     && [[ "$(cat "$caddy_file")" == "previous-good-caddyfile" ]] \
     && [[ "$(cat "$custom_caddy")" == "untouched-custom-file" ]] \
     && grep -qx 'restart caddy' "$svc_calls" \
     && ! grep -qx 'stop caddy' "$svc_calls"; then
    ok "install health probe exits 143 on SIGTERM (+deterministic mid-rollback SIGINT), restores previous Caddyfile idempotently, ignores CADDYFILE_PATH, and cleans temp file"
  else
    bad "install health probe SIGTERM failed (sigint_rc=$sigint_rc rc=$rc calls=$calls marker=$(test -e "$marker" && echo yes || echo no) tmp_exists=$(test -n "$recorded_tmp" && test -e "$recorded_tmp" && echo yes || echo no) caddy=$(cat "$caddy_file" 2>/dev/null) custom=$(cat "$custom_caddy" 2>/dev/null) svc=$(cat "$svc_calls" 2>/dev/null))"
  fi
}

test_hy2_shell_guards_and_compat_gate() {
  local d="$TEST_DIR/hy2-guards"
  mkdir -p "$d/hy2-state" "$d/hy2-cfg" "$d/hy2-bin" "$d/bin"

  # 1. install-proxy.sh reject_if_incompatible_host rejects pending HY2_TXN_DIR
  mkdir -p "$d/hy2-txn"
  if HY2_TXN_DIR="$d/hy2-txn" HY2_TOMB_GLOB="$d/hy2-tomb-*" \
     REALITY_TXN_DIR="$d/no-rtxn" REALITY_TOMB_GLOB="$d/no-rtomb-*" \
     PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
     REALITY_UNIT_FILE="$d/no-ru" REALITY_CONFIG_DIR="$d/no-rc" REALITY_STATE_DIR="$d/no-rs" REALITY_BIN_DIR="$d/no-rb" \
     HY2_UNIT_FILE="$d/no-hu" HY2_CONFIG_DIR="$d/no-hc" HY2_STATE_DIR="$d/no-hs" HY2_BIN_DIR="$d/no-hb" \
     INSTALL_JSON="$d/no-ij" TOKEN_FILE="$d/no-tok" NODES_CONF="$d/no-nc" \
     bash -c "source '$GUARD_HARNESS'; reject_if_incompatible_host" >/dev/null 2>&1; then
    bad "install-proxy.sh reject_if_incompatible_host must reject pending HY2_TXN_DIR"
  else
    ok "install-proxy.sh reject_if_incompatible_host rejects pending HY2_TXN_DIR"
  fi
  rmdir "$d/hy2-txn"

  # 2. install-proxy.sh reject_if_incompatible_host rejects inconsistent Hy2 assets
  printf '[Unit]\n' > "$d/hy2.service"
  if HY2_TXN_DIR="$d/no-htxn" HY2_TOMB_GLOB="$d/no-htomb-*" \
     REALITY_TXN_DIR="$d/no-rtxn" REALITY_TOMB_GLOB="$d/no-rtomb-*" \
     PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
     REALITY_UNIT_FILE="$d/no-ru" REALITY_CONFIG_DIR="$d/no-rc" REALITY_STATE_DIR="$d/no-rs" REALITY_BIN_DIR="$d/no-rb" \
     HY2_UNIT_FILE="$d/hy2.service" HY2_CONFIG_DIR="$d/no-hc" HY2_STATE_DIR="$d/no-hs" HY2_BIN_DIR="$d/no-hb" \
     INSTALL_JSON="$d/no-ij" TOKEN_FILE="$d/no-tok" NODES_CONF="$d/no-nc" \
     bash -c "source '$GUARD_HARNESS'; reject_if_incompatible_host" >/dev/null 2>&1; then
    bad "install-proxy.sh reject_if_incompatible_host must reject inconsistent Hy2 assets"
  else
    ok "install-proxy.sh reject_if_incompatible_host rejects inconsistent Hy2 assets"
  fi

  # 3. install-proxy.sh compat_check_reality_candidate runs show --type hysteria2
  local cand="$d/bin/cand-proxyctl"
  cat > "$cand" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$HY2_SHOW_LOG"
if [[ "${HY2_SHOW_MODE:-ok}" == "fail" ]]; then
  exit 2
fi
if [[ -n "${HY2_MUTATE_FILE:-}" ]]; then
  printf 'mutated\n' >> "$HY2_MUTATE_FILE"
fi
exit 0
EOF
  chmod +x "$cand"
  printf 'abcdefghijklmnop\n' > "$d/token"
  printf '# schema-version: 2\n' > "$d/nodes.conf"
  mkdir -p "$d/subroot"
  printf '{"mode":"center","domain":"sub.example.com","subscription_root":"%s","token_file":"%s"}\n' "$d/subroot" "$d/token" > "$d/install.json"

  # 3a. fail (simulating old binary returning exit 2 on --type hysteria2)
  : > "$d/hy2-show.log"
  if REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
     REALITY_UNIT_FILE="$d/no-ru" REALITY_CONFIG_DIR="$d/no-rc" REALITY_STATE_DIR="$d/no-rs" REALITY_BIN_DIR="$d/no-rb" \
     REALITY_TXN_DIR="$d/no-rtxn" REALITY_TOMB_GLOB="$d/no-rtomb-*" \
     HY2_UNIT_FILE="$d/hy2.service" HY2_CONFIG_DIR="$d/no-hc" HY2_STATE_DIR="$d/no-hs" HY2_BIN_DIR="$d/no-hb" \
     HY2_TXN_DIR="$d/no-htxn" HY2_TOMB_GLOB="$d/no-htomb-*" \
     INSTALL_JSON="$d/install.json" TOKEN_FILE="$d/token" NODES_CONF="$d/nodes.conf" \
     HY2_SHOW_LOG="$d/hy2-show.log" HY2_SHOW_MODE="fail" \
     bash -c "source '$GUARD_HARNESS'; compat_check_reality_candidate '$cand' center" >/dev/null 2>&1; then
    bad "compat_check_reality_candidate must fail when show --type hysteria2 exits non-zero"
  elif grep -qx 'node service show --type hysteria2' "$d/hy2-show.log"; then
    ok "compat_check_reality_candidate invokes show --type hysteria2 and aborts on failure"
  else
    bad "compat_check_reality_candidate did not invoke show --type hysteria2 (log=$(cat "$d/hy2-show.log"))"
  fi

  # 3b. asset mutation during show --type hysteria2 -> aborts
  : > "$d/hy2-show.log"
  if REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
     REALITY_UNIT_FILE="$d/no-ru" REALITY_CONFIG_DIR="$d/no-rc" REALITY_STATE_DIR="$d/no-rs" REALITY_BIN_DIR="$d/no-rb" \
     REALITY_TXN_DIR="$d/no-rtxn" REALITY_TOMB_GLOB="$d/no-rtomb-*" \
     HY2_UNIT_FILE="$d/hy2.service" HY2_CONFIG_DIR="$d/no-hc" HY2_STATE_DIR="$d/no-hs" HY2_BIN_DIR="$d/no-hb" \
     HY2_TXN_DIR="$d/no-htxn" HY2_TOMB_GLOB="$d/no-htomb-*" \
     INSTALL_JSON="$d/install.json" TOKEN_FILE="$d/token" NODES_CONF="$d/nodes.conf" \
     HY2_SHOW_LOG="$d/hy2-show.log" HY2_SHOW_MODE="ok" HY2_MUTATE_FILE="$d/hy2.service" \
     bash -c "source '$GUARD_HARNESS'; compat_check_reality_candidate '$cand' center" >/dev/null 2>&1; then
    bad "compat_check_reality_candidate must abort when Hy2 assets change during show"
  else
    ok "compat_check_reality_candidate aborts when Hy2 assets change during show"
  fi

  # 3c. pass -> candidate actually acquires L4 during show --type hysteria2 and parent releases L4 afterwards
  : > "$d/hy2-show.log"
  local cand_l4="$d/bin/cand-l4"
  cat > "$cand_l4" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$HY2_SHOW_LOG"
# Verify L4 was handed off (unlocked and no inherited lock fd blocking flock -n)
flock -n "$HY2_LOCK_FILE" true || exit 91
if [[ -n "${HY2_DELETE_FILES:-}" ]]; then
  for f in $HY2_DELETE_FILES; do
    rm -f "$f"
  done
fi
exit 0
EOF
  chmod +x "$cand_l4"
  if REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
     REALITY_UNIT_FILE="$d/no-ru" REALITY_CONFIG_DIR="$d/no-rc" REALITY_STATE_DIR="$d/no-rs" REALITY_BIN_DIR="$d/no-rb" \
     REALITY_TXN_DIR="$d/no-rtxn" REALITY_TOMB_GLOB="$d/no-rtomb-*" \
     HY2_UNIT_FILE="$d/hy2.service" HY2_CONFIG_DIR="$d/no-hc" HY2_STATE_DIR="$d/no-hs" HY2_BIN_DIR="$d/no-hb" \
     HY2_TXN_DIR="$d/no-htxn" HY2_TOMB_GLOB="$d/no-htomb-*" \
     INSTALL_JSON="$d/install.json" TOKEN_FILE="$d/token" NODES_CONF="$d/nodes.conf" \
     HY2_SHOW_LOG="$d/hy2-show.log" \
     bash -c "source '$GUARD_HARNESS'; compat_check_reality_candidate '$cand_l4' center && release_reality_lock" >/dev/null 2>&1 \
     && grep -qx 'node service show --type hysteria2' "$d/hy2-show.log" \
     && flock -n "$d/l4.lock" true; then
    ok "compat_check_reality_candidate hands off L4 to candidate child during show --type hysteria2 and releases L4"
  else
    bad "compat_check_reality_candidate Hy2 L4 handoff case failed"
  fi

  # 3d. P1-7: mode=install aborts specifically on center role transition (yes -> no)
  # Use a valid 0600 keep-identity Hy2 fixture so downstream reject_if_incompatible_host
  # would pass on role=no, ensuring only the role-change check rejects it.
  local mdir="$d/hy2-m644"
  mkdir -p "$mdir/state"
  chmod 0700 "$mdir/state"
  printf '{"schema":1,"password":"pw","obfs_password":"obfs"}\n' > "$mdir/state/secrets.json"
  chmod 0600 "$mdir/state/secrets.json"
  printf '{"schema":1,"name":"hy1","server":"1.2.3.4","listen_port":8443,"sni":"hy.example.com","selfcheck_port":18443}\n' > "$mdir/state/instance.json"
  chmod 0600 "$mdir/state/instance.json"
  local uid gid
  uid="$(id -u)"
  gid="$(id -g)"
  cat > "$mdir/state/manifest.json" <<EOF
{
  "schema": 1,
  "state": "uninstalled",
  "entries": [
    {"path": "$mdir/state", "mode": 448, "uid": $uid, "gid": $gid},
    {"path": "$mdir/state/secrets.json", "mode": 384, "uid": $uid, "gid": $gid, "schema": 1},
    {"path": "$mdir/state/instance.json", "mode": 384, "uid": $uid, "gid": $gid, "schema": 1}
  ]
}
EOF
  chmod 0600 "$mdir/state/manifest.json"

  cp "$d/install.json" "$d/install.json.bak"
  cp "$d/token" "$d/token.bak"
  cp "$d/nodes.conf" "$d/nodes.conf.bak"
  local rc_3d=0
  set +e
  REALITY_LOCK_FILE="$d/l3.lock" HY2_LOCK_FILE="$d/l4.lock" \
  REALITY_UNIT_FILE="$d/no-ru" REALITY_CONFIG_DIR="$d/no-rc" REALITY_STATE_DIR="$d/no-rs" REALITY_BIN_DIR="$d/no-rb" \
  REALITY_TXN_DIR="$d/no-rtxn" REALITY_TOMB_GLOB="$d/no-rtomb-*" \
  HY2_UNIT_FILE="$mdir/no-u" HY2_CONFIG_DIR="$mdir/no-c" HY2_STATE_DIR="$mdir/state" HY2_BIN_DIR="$mdir/no-b" \
  HY2_TXN_DIR="$d/no-htxn" HY2_TOMB_GLOB="$d/no-htomb-*" \
  PUBLISH_TXN_DIR="$d/no-pub" PUBLISH_TOMB_GLOB="$d/no-ptomb-*" \
  INSTALL_JSON="$d/install.json" TOKEN_FILE="$d/token" NODES_CONF="$d/nodes.conf" \
  HY2_SHOW_LOG="$d/hy2-show.log" HY2_DELETE_FILES="$d/install.json $d/token $d/nodes.conf" \
  bash -c "source '$GUARD_HARNESS'; compat_check_reality_candidate '$cand_l4' install" >"$d/r3d.out" 2>"$d/r3d.err"
  rc_3d=$?
  set -e
  mv "$d/install.json.bak" "$d/install.json"
  mv "$d/token.bak" "$d/token"
  mv "$d/nodes.conf.bak" "$d/nodes.conf"
  if [[ "$rc_3d" -ne 0 ]] && grep -q 'subscription-center role changed' "$d/r3d.err"; then
    ok "compat_check_reality_candidate (mode=install) aborts when center role transitions yes -> no during show"
  else
    bad "compat_check_reality_candidate (mode=install) role-change check failed (rc=$rc_3d err=$(cat "$d/r3d.err"))"
  fi

  # 4. P1-5c: check_hy2_cohost_guard accepts valid 0600 manifest and rejects 0644 on the same fixture
  if ! HY2_UNIT_FILE="$mdir/no-u" HY2_CONFIG_DIR="$mdir/no-c" HY2_STATE_DIR="$mdir/state" HY2_BIN_DIR="$mdir/no-b" \
     bash -c "source '$GUARD_HARNESS'; check_hy2_cohost_guard" >/dev/null 2>&1; then
    bad "check_hy2_cohost_guard must accept valid 0600 keep-identity fixture"
  else
    chmod 0644 "$mdir/state/manifest.json"
    if HY2_UNIT_FILE="$mdir/no-u" HY2_CONFIG_DIR="$mdir/no-c" HY2_STATE_DIR="$mdir/state" HY2_BIN_DIR="$mdir/no-b" \
       bash -c "source '$GUARD_HARNESS'; check_hy2_cohost_guard" >/dev/null 2>&1; then
      bad "check_hy2_cohost_guard must reject manifest.json with mode 0644"
    else
      ok "check_hy2_cohost_guard accepts valid 0600 manifest and rejects mode 0644"
    fi
  fi

  # 5. P1-9c: bootstrap-node.sh --upgrade with Hy2 assets hands off L4 and kills timed-out show --type hysteria2 process group
  local bdir="$d/boot-hy2"
  mkdir -p "$bdir/fakebin" "$bdir/bin" "$bdir/hy2-state" "$bdir/dl" "$bdir/prev"
  printf 'ID=debian\nVERSION_ID="12"\n' > "$bdir/os-release"
  cat > "$bdir/fakebin/id" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "-u" ]]; then echo 0; else exec /usr/bin/id "$@"; fi
EOF
  cat > "$bdir/fakebin/uname" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "-m" ]]; then echo x86_64; else exec /usr/bin/uname "$@"; fi
EOF
  local child_pid_file="$bdir/hung-child.pid"
  cat > "$bdir/dl/proxyctl-linux-amd64" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  version) echo "v0.12.0"; exit 0 ;;
  node)
    if [[ "\${2:-}" == "service" && "\${3:-}" == "--help" ]]; then exit 0; fi
    if [[ "\${2:-}" == "service" && "\${3:-}" == "show" && "\${4:-}" == "--type" && "\${5:-}" == "hysteria2" ]]; then
      flock -n "$bdir/l4.lock" true || exit 91
      if [[ "\${BOOT_HY2_MODE:-ok}" == "hang" ]]; then
        sleep 30 &
        echo \$! > "$child_pid_file"
        wait
      fi
      exit 0
    fi
    ;;
esac
exit 0
EOF
  chmod +x "$bdir/fakebin/id" "$bdir/fakebin/uname" "$bdir/dl/proxyctl-linux-amd64"
  local dl_sha
  dl_sha="$(sha256sum "$bdir/dl/proxyctl-linux-amd64" | awk '{print $1}')"
  printf '%s  proxyctl-linux-amd64\n' "$dl_sha" > "$bdir/dl/checksums.txt"
  cat > "$bdir/fakebin/curl" <<EOF
#!/usr/bin/env bash
out="" url="" prev=""
for a in "\$@"; do
  if [[ "\$prev" == "-o" ]]; then out="\$a"; fi
  case "\$a" in http://*|https://*) url="\$a" ;; esac
  prev="\$a"
done
case "\$url" in
  *proxyctl-linux-amd64) cp "$bdir/dl/proxyctl-linux-amd64" "\$out" ;;
  *checksums.txt) cp "$bdir/dl/checksums.txt" "\$out" ;;
  *) exit 22 ;;
esac
EOF
  chmod +x "$bdir/fakebin/curl"
  cat > "$bdir/bin/proxyctl" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "version" ]]; then echo "v0.10.2"; exit 0; fi
exit 0
EOF
  chmod 0755 "$bdir/bin/proxyctl"
  sha256sum "$bdir/bin/proxyctl" | awk '{print $1}' > "$bdir/bin/proxyctl.sha256"
  local old_boot_sha
  old_boot_sha="$(sha256sum "$bdir/bin/proxyctl" | awk '{print $1}')"
  printf 'hy2-asset\n' > "$bdir/hy2-state/marker"

  # 5a. hang -> timeout kills entire process group (including background sleep) and keeps old binary
  if PATH="$bdir/fakebin:$PATH" \
     LOCK_FILE="$bdir/l1.lock" REALITY_LOCK_FILE="$bdir/l3.lock" HY2_LOCK_FILE="$bdir/l4.lock" \
     REALITY_STATE_DIR="$bdir/no-rs" REALITY_CONFIG_DIR="$bdir/no-rc" REALITY_UNIT_FILE="$bdir/no-ru" REALITY_BIN_DIR="$bdir/no-rb" \
     REALITY_TXN_DIR="$bdir/no-rtxn" REALITY_TOMB_GLOB="$bdir/no-rtomb-*" \
     HY2_STATE_DIR="$bdir/hy2-state" HY2_CONFIG_DIR="$bdir/no-hc" HY2_UNIT_FILE="$bdir/no-hu" HY2_BIN_DIR="$bdir/no-hb" \
     HY2_TXN_DIR="$bdir/no-htxn" HY2_TOMB_GLOB="$bdir/no-htomb-*" \
     INSTALL_JSON="$bdir/no-ij" TOKEN_FILE="$bdir/no-tok" NODES_CONF="$bdir/no-nc" \
     OS_RELEASE_FILE="$bdir/os-release" PROXYCTL_BIN="$bdir/bin/proxyctl" PREVIOUS_DIR="$bdir/prev" \
     SHOW_TIMEOUT=1 BOOT_HY2_MODE=hang \
     bash "$REPO_ROOT/bootstrap-node.sh" --upgrade >/dev/null 2>&1; then
    bad "bootstrap-node.sh --upgrade must fail on timed-out Hy2 show"
  else
    local leaked=0 spawned=0
    if [[ -f "$child_pid_file" ]]; then
      spawned=1
      local cpid
      cpid="$(cat "$child_pid_file")"
      sleep 0.1
      if kill -0 "$cpid" 2>/dev/null; then
        kill -9 "$cpid" 2>/dev/null || true
        leaked=1
      fi
    fi
    if [[ "$spawned" -eq 1 && "$leaked" -eq 0 && "$(sha256sum "$bdir/bin/proxyctl" | awk '{print $1}')" == "$old_boot_sha" ]]; then
      ok "bootstrap-node.sh --upgrade kills timed-out Hy2 show process group and preserves old binary"
    else
      bad "bootstrap-node.sh --upgrade Hy2 timeout cleanup failed (spawned=$spawned leaked=$leaked)"
    fi
  fi

  # 5b. ok -> candidate acquires L4 during show --type hysteria2 and upgrade succeeds
  if PATH="$bdir/fakebin:$PATH" \
     LOCK_FILE="$bdir/l1.lock" REALITY_LOCK_FILE="$bdir/l3.lock" HY2_LOCK_FILE="$bdir/l4.lock" \
     REALITY_STATE_DIR="$bdir/no-rs" REALITY_CONFIG_DIR="$bdir/no-rc" REALITY_UNIT_FILE="$bdir/no-ru" REALITY_BIN_DIR="$bdir/no-rb" \
     REALITY_TXN_DIR="$bdir/no-rtxn" REALITY_TOMB_GLOB="$bdir/no-rtomb-*" \
     HY2_STATE_DIR="$bdir/hy2-state" HY2_CONFIG_DIR="$bdir/no-hc" HY2_UNIT_FILE="$bdir/no-hu" HY2_BIN_DIR="$bdir/no-hb" \
     HY2_TXN_DIR="$bdir/no-htxn" HY2_TOMB_GLOB="$bdir/no-htomb-*" \
     INSTALL_JSON="$bdir/no-ij" TOKEN_FILE="$bdir/no-tok" NODES_CONF="$bdir/no-nc" \
     OS_RELEASE_FILE="$bdir/os-release" PROXYCTL_BIN="$bdir/bin/proxyctl" PREVIOUS_DIR="$bdir/prev" \
     SHOW_TIMEOUT=5 BOOT_HY2_MODE=ok \
     bash "$REPO_ROOT/bootstrap-node.sh" --upgrade >/dev/null 2>&1 \
     && [[ "$(sha256sum "$bdir/bin/proxyctl" | awk '{print $1}')" == "$dl_sha" ]] \
     && flock -n "$bdir/l4.lock" true; then
    ok "bootstrap-node.sh --upgrade hands off L4 to show --type hysteria2 and upgrades cleanly"
  else
    bad "bootstrap-node.sh --upgrade Hy2 L4 handoff pass case failed"
  fi
}

# ---------------------------------------------------------------------------
# Shared shell function sync guard (AS3, 12 groups)
# ---------------------------------------------------------------------------

extract_fn_body_from() {
  local file="$1" name="$2"
  [[ -f "$file" ]] || return 1
  awk -v name="$name" '
    BEGIN { found=0; active=0; closed=0; n=0 }
    $0 ~ "^" name "\\(\\)[[:space:]]*\\{$" { if (++found > 1) exit 2; active=1; next }
    active { if ($0 == "}") { active=0; closed=1; next }; print; n++ }
    END { if (found != 1 || active != 0 || closed != 1 || n == 0) exit 1 }
  ' "$file"
}

assert_same_fn_body() {
  local file_a="$1" fn_a="$2" file_b="$3" fn_b="$4" body_a body_b
  body_a="$(extract_fn_body_from "$file_a" "$fn_a")" || return 1
  body_b="$(extract_fn_body_from "$file_b" "$fn_b")" || return 1
  [[ "$body_a" == "$body_b" ]]
}

verify_shared_shell_functions() {
  local i="$1" b="$2" m="$3" fn
  for fn in sha256_file sha256_stdin reality_roots hy2_roots all_instance_roots hy2_assets_absent; do
    assert_same_fn_body "$i" "$fn" "$b" "$fn" && assert_same_fn_body "$i" "$fn" "$m" "$fn" || return 1
  done
  assert_same_fn_body "$i" reality_assets_absent "$b" instance_assets_absent &&
    assert_same_fn_body "$i" reality_assets_absent "$m" reality_assets_absent || return 1
  assert_same_fn_body "$i" snapshot_reality_assets "$b" snapshot_assets &&
    assert_same_fn_body "$i" snapshot_reality_assets "$m" snapshot_reality_assets || return 1
  assert_same_fn_body "$i" detect_subscription_center_role "$m" detect_subscription_center_role || return 1
  for fn in bg_arm bg_disarm wait_bg; do
    assert_same_fn_body "$b" "$fn" "$m" "$fn" || return 1
  done
}

test_shared_shell_functions_stay_in_sync() {
  local i="$REPO_ROOT/install-proxy.sh" b="$REPO_ROOT/bootstrap-node.sh" m="$REPO_ROOT/merge-nodes.sh"
  local mut="$TEST_DIR/sync:mut"
  mkdir -p "$mut"

  if verify_shared_shell_functions "$i" "$b" "$m"; then
    ok "all 12 shared shell function groups match across scripts"
  else
    bad "shared shell function groups drifted in repository scripts"
  fi

  awk '/^sha256_file\(\)[[:space:]]*\{$/{f=1} f&&/sha256sum/{sub(/sha256sum/,"sha256sum  ");f=0} {print}' "$m" > "$mut/merge.sh"
  if ! verify_shared_shell_functions "$i" "$b" "$mut/merge.sh"; then
    ok "shared function sync guard fails on body drift"
  else
    bad "shared function sync guard missed body drift"
  fi

  awk '/^snapshot_assets\(\)[[:space:]]*\{$/{s=1;next} s&&/^\}$/{s=0;next} !s{print}' "$b" > "$mut/bootstrap.sh"
  if ! verify_shared_shell_functions "$i" "$mut/bootstrap.sh" "$m"; then
    ok "shared function sync guard fails on missing function"
  else
    bad "shared function sync guard missed missing function"
  fi

  awk '/^detect_subscription_center_role\(\)[[:space:]]*\{$/{print;getline;print;exit} {print}' "$i" > "$mut/install.sh"
  if ! verify_shared_shell_functions "$mut/install.sh" "$b" "$m"; then
    ok "shared function sync guard fails on truncated function"
  else
    bad "shared function sync guard missed truncated function"
  fi
}

test_pure_center_legacy_singbox_and_archive_guards
test_install_health_probe_signal_cancel
test_hy2_shell_guards_and_compat_gate
test_shared_shell_functions_stay_in_sync

echo
echo "shared guard tests: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
