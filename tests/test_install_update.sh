#!/usr/bin/env bash
# SC2016: the harness is assembled from single-quoted source lines on purpose.
# SC2317/SC2329: the stubs are invoked indirectly, by the production functions.
# Which of the two a given shellcheck reports depends on its version (0.9
# says SC2317, 0.11 says SC2329), so both are listed.
# Subshell-scope checks (SC2030/SC2031) stay on: this suite depends on them.
# shellcheck disable=SC2016,SC2317,SC2329
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf "$TEST_DIR"' EXIT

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

HARNESS="$TEST_DIR/harness.sh"
{
  printf '%s\n' '#!/usr/bin/env bash'
  printf '%s\n' 'log() { echo "[INFO] $1"; }'
  printf '%s\n' 'log_warn() { echo "[WARN] $1" >&2; }'
  printf '%s\n' 'log_error() { echo "[ERROR] $1" >&2; }'
  printf '%s\n' 'die() { log_error "$1"; exit 1; }'
  printf '%s\n' 'UPDATE_TMP_FILES=()'
  printf '%s\n' 'UPDATE_SESSION_DIR=""'
  printf '%s\n' 'PROBE_TIMEOUT="${PROBE_TIMEOUT:-10}"'
  printf '%s\n' 'L3_WAIT="${L3_WAIT:-5}"'
  printf '%s\n' 'SHOW_TIMEOUT="${SHOW_TIMEOUT:-5}"'
  printf '%s\n' 'RESTORE_TIMEOUT="${RESTORE_TIMEOUT:-30}"'
  printf '%s\n' 'ACTIVE_BG_PGID=""'
  printf '%s\n' 'ACTIVE_PGID_FILE=""'
  printf '%s\n' 'SIGNAL_SEEN=0'
  printf '%s\n' 'REALITY_BASELINE_SNAPSHOT=""'
  printf '%s\n' 'L4_WAIT="${L4_WAIT:-5}"'
  printf '%s\n' 'readonly PURE_CENTER_MIN_VERSION="v0.11.0"'
  printf '%s\n' 'LEGACY_SINGBOX_CONF="${LEGACY_SINGBOX_CONF:-/etc/sing-box/config.json}"'
  printf '%s\n' 'LEGACY_SINGBOX_UNIT="${LEGACY_SINGBOX_UNIT:-/etc/systemd/system/sing-box.service}"'
  printf '%s\n' 'CADDYFILE_PATH="${CADDYFILE_PATH:-/etc/caddy/Caddyfile}"'
  printf '%s\n' 'installer_preflight() { :; }'
  for fn in sha256_file sha256_stdin usage fetch_url latest_proxyctl_tag run_proxyctl_health \
            version_ge_semver require_no_legacy_singbox install_json_is_pure_center \
            caddyfile_has_health_route require_pure_center_migrated health_json_only_uninitialized_warn trim nodes_conf_is_sectioned nodes_conf_has_enabled_nodes \
            acquire_installer_lock reap_active_bg acquire_reality_lock release_reality_lock \
            require_no_publish_txn require_no_pending_reality_txn \
            detect_subscription_center_role require_subscription_center_role \
            reality_roots hy2_roots all_instance_roots reality_assets_absent hy2_assets_absent snapshot_reality_assets \
            run_service_show_check run_reality_show_check run_hy2_show_check compat_check_reality_candidate \
            proxyctl_supports_config_snapshot probe_proxyctl_fd_handoff sync_path replace_file_atomic \
            session_meta_get write_session_meta set_session_status \
            create_update_session latest_update_session verify_staged_binary_pair \
            restore_binary_pair restore_config_snapshot prune_successful_sessions \
            update_signal_cleanup cmd_update cmd_rollback main; do
    extract_function "$fn"
  done
} > "$HARNESS"

for required in cmd_update cmd_rollback main replace_file_atomic verify_staged_binary_pair; do
  grep -q "^${required}()" "$HARNESS" || {
    echo "production function $required is missing from the harness" >&2
    exit 1
  }
done

PASSED=0
FAILED=0

fail() {
  echo "  FAIL: $1" >&2
}

# run_case isolates one scenario. A case that aborts part way through - a
# missing directory, an unexpected non-zero command - is reported as a
# failure rather than ending the whole run quietly.
run_case() {
  local name="$1" rc
  set +e
  ( set -euo pipefail; "$name" )
  rc=$?
  set -e
  if [[ "$rc" -eq 0 ]]; then
    echo "$name PASSED"
    PASSED=$((PASSED + 1))
  else
    echo "$name FAILED (exit $rc)" >&2
    FAILED=$((FAILED + 1))
  fi
}

# make_fake_proxyctl writes a stand-in binary whose behaviour the tests steer
# through environment variables, and which records what it was asked to do.
make_fake_proxyctl() {
  local path="$1" version="$2" label="$3"
  mkdir -p "$(dirname "$path")"
  cat > "$path" <<FAKEHEAD
#!/usr/bin/env bash
SELF_LABEL='$label'
SELF_VERSION='$version'
FAKEHEAD
  cat >> "$path" <<'FAKE'
note() { [[ -n "${FAKE_LOG:-}" ]] && printf '%s %s\n' "$SELF_LABEL" "$*" >> "$FAKE_LOG"; return 0; }
caps() {
  if [[ "$SELF_LABEL" == old ]]; then
    printf '%s\n' "${FAKE_CAPS:-full}"
  else
    printf '%s\n' "${FAKE_NEW_CAPS:-full}"
  fi
}
case "${1:-}" in
  version) printf '%s\n' "$SELF_VERSION"; exit 0 ;;
  backup)
    if [[ "${2:-}" == "--help" ]]; then
      [[ "$(caps)" == full ]] && exit 0
      printf 'usage: proxyctl <command> [args]\n' >&2
      exit 2
    fi
    [[ "$(caps)" == full ]] || { note "backup-on-incapable-binary"; exit 2; }
    out=""
    while [[ $# -gt 0 ]]; do
      case "$1" in --out) out="$2"; shift 2 ;; *) shift ;; esac
    done
    note "backup --out $out"
    [[ "${FAKE_BACKUP:-ok}" == ok ]] || exit 1
    printf 'fake-archive\n' > "$out"
    exit 0
    ;;
  restore)
    if [[ "${2:-}" == "--help" ]]; then
      if [[ "$(caps)" == full ]]; then
        printf 'usage: proxyctl restore <archive-path> [--dry-run] [--no-restart]\n'
        exit 0
      fi
      printf 'usage: proxyctl <command> [args]\n' >&2
      exit 2
    fi
    [[ "$(caps)" == full ]] || { note "restore-on-incapable-binary"; exit 2; }
    if [[ "${2:-}" == "--dry-run" ]]; then
      note "restore-dry-run ${3:-}"
      dry_mode="${FAKE_DRY_RUN_RESTORE:-ok}"
      if [[ "$SELF_LABEL" == new && -n "${FAKE_NEW_DRY_RUN_RESTORE:-}" ]]; then
        dry_mode="$FAKE_NEW_DRY_RUN_RESTORE"
      fi
      if [[ "$dry_mode" == "hang" ]]; then
        sleep 30
        exit 0
      fi
      [[ "$dry_mode" == ok ]] || exit 3
      exit 0
    fi
    note "restore ${2:-}"
    if [[ -n "${FAKE_RESTORE_MUTATE:-}" ]]; then
      printf 'mutated-during-restore\n' >> "$FAKE_RESTORE_MUTATE"
    fi
    [[ "${FAKE_RESTORE:-ok}" == ok ]] || exit 4
    exit 0
    ;;
  node)
    if [[ "${2:-}" == "service" && "${3:-}" == "show" ]]; then
      note "node service show${4:+ $4}"
      if [[ -n "${FAKE_SHOW_MUTATE:-}" ]]; then
        printf 'mutated-during-show\n' >> "$FAKE_SHOW_MUTATE"
      fi
      show_mode="${FAKE_SHOW:-ok}"
      if [[ "$SELF_LABEL" == new && -n "${FAKE_NEW_SHOW:-}" ]]; then
        show_mode="$FAKE_NEW_SHOW"
      fi
      if [[ "$show_mode" == "hang" ]]; then
        sleep 30 &
        wait $!
        exit 0
      fi
      [[ "$show_mode" == ok ]] || exit 1
      exit 0
    fi
    ;;
  health)
    note "health"
    if [[ -n "${FAKE_HEALTH_DELAY:-}" ]]; then
      sleep "$FAKE_HEALTH_DELAY"
    fi
    if [[ -n "${FAKE_HEALTH_JSON+x}" ]]; then
      printf '%s\n' "$FAKE_HEALTH_JSON"
      exit "${FAKE_HEALTH_RC:-0}"
    fi
    [[ "${FAKE_HEALTH:-ok}" == ok ]] || exit 1
    exit 0
    ;;
esac
exit 2
FAKE
  chmod 0755 "$path"
}

# new_case prepares an isolated installation layout and exports the paths the
# production functions read.
new_case() {
  local name="$1"
  CASE_DIR="$TEST_DIR/$name"
  mkdir -p "$CASE_DIR/bin" "$CASE_DIR/state" "$CASE_DIR/subroot" "$CASE_DIR/etc"
  PROXYCTL_BIN="$CASE_DIR/bin/proxyctl"
  UPDATES_DIR="$CASE_DIR/state/updates"
  BACKUPS_DIR="$CASE_DIR/state/backups"
  FAKE_LOG="$CASE_DIR/actions.log"
  LOCK_FILE="$CASE_DIR/l1.lock"
  LOCK2_FILE="$CASE_DIR/l2.lock"
  REALITY_LOCK_FILE="$CASE_DIR/l3.lock"
  HY2_LOCK_FILE="$CASE_DIR/l4.lock"
  REALITY_STATE_DIR="$CASE_DIR/reality-state"
  REALITY_CONFIG_DIR="$CASE_DIR/reality-config"
  REALITY_UNIT_FILE="$CASE_DIR/reality.service"
  REALITY_BIN_DIR="$CASE_DIR/reality-bin"
  REALITY_TXN_DIR="$CASE_DIR/reality-txn"
  REALITY_TOMB_GLOB="$CASE_DIR/reality-tomb-*"
  HY2_STATE_DIR="$CASE_DIR/hy2-state"
  HY2_CONFIG_DIR="$CASE_DIR/hy2-config"
  HY2_UNIT_FILE="$CASE_DIR/hy2.service"
  HY2_BIN_DIR="$CASE_DIR/hy2-bin"
  HY2_TXN_DIR="$CASE_DIR/hy2-txn"
  HY2_TOMB_GLOB="$CASE_DIR/hy2-tomb-*"
  PUBLISH_TXN_DIR="$CASE_DIR/publish-txn"
  PUBLISH_TOMB_GLOB="$CASE_DIR/publish-tomb-*"
  INSTALL_JSON="$CASE_DIR/etc/install.json"
  CADDYFILE_PATH="$CASE_DIR/etc/Caddyfile"
  LEGACY_SINGBOX_CONF="$CASE_DIR/legacy/sing-box-config.json"
  LEGACY_SINGBOX_UNIT="$CASE_DIR/legacy/sing-box.service"
  TOKEN_FILE="$CASE_DIR/state/token"
  NODES_CONF="$CASE_DIR/etc/nodes.conf"
  SUB_ROOT="$CASE_DIR/subroot"
  printf 'abcdefghijklmnop\n' > "$TOKEN_FILE"
  printf '# schema-version: 2\n' > "$NODES_CONF"
  printf '{"mode":"center","domain":"sub.example.com","caddy_config":"%s","subscription_root":"%s","token_file":"%s"}\n' "$CADDYFILE_PATH" "$SUB_ROOT" "$TOKEN_FILE" > "$INSTALL_JSON"
  printf 'sub.example.com {\n  handle /.well-known/proxyctl-health {\n    respond "ok" 200\n  }\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  DOWNLOAD_TIMEOUT=5
  HEALTH_TIMEOUT=5
  PROXYCTL_REPOSITORY="example/repo"
  export PROXYCTL_BIN UPDATES_DIR BACKUPS_DIR FAKE_LOG DOWNLOAD_TIMEOUT HEALTH_TIMEOUT PROXYCTL_REPOSITORY
  export LOCK_FILE LOCK2_FILE REALITY_LOCK_FILE HY2_LOCK_FILE REALITY_STATE_DIR REALITY_CONFIG_DIR REALITY_UNIT_FILE REALITY_BIN_DIR REALITY_TXN_DIR REALITY_TOMB_GLOB HY2_STATE_DIR HY2_CONFIG_DIR HY2_UNIT_FILE HY2_BIN_DIR HY2_TXN_DIR HY2_TOMB_GLOB PUBLISH_TXN_DIR PUBLISH_TOMB_GLOB INSTALL_JSON CADDYFILE_PATH LEGACY_SINGBOX_CONF LEGACY_SINGBOX_UNIT TOKEN_FILE NODES_CONF SUB_ROOT
  mkdir -p "$BACKUPS_DIR"
  : > "$FAKE_LOG"

  make_fake_proxyctl "$PROXYCTL_BIN" "v0.11.0" old
  OLD_BINARY_TEXT="$(cat "$PROXYCTL_BIN")"
  printf '%s\n' "$(sha256_file_test "$PROXYCTL_BIN")" > "${PROXYCTL_BIN}.sha256"
  chmod 0644 "${PROXYCTL_BIN}.sha256"
  OLD_SIDECAR_TEXT="$(cat "${PROXYCTL_BIN}.sha256")"
}

sha256_file_test() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# write_new_release stages what a download of the next version would produce.
write_new_release() {
  NEW_BINARY="$CASE_DIR/release/proxyctl-linux"
  mkdir -p "$(dirname "$NEW_BINARY")"
  make_fake_proxyctl "$NEW_BINARY" "${FAKE_NEW_VERSION:-v0.11.1}" new
  NEW_SHA="$(sha256_file_test "$NEW_BINARY")"
  export NEW_BINARY NEW_SHA
}

# stub_downloader emits the staged release, or a corrupted copy when the test
# asks for one.
stub_downloader() {
  cat <<'STUB'
latest_proxyctl_tag() { printf '%s\n' "${FAKE_TAG:-v0.11.1}"; }
fetch_url() {
  local url="$1" dest="$2"
  case "${FAKE_DOWNLOAD:-ok}" in
    timeout) sleep "${FAKE_DOWNLOAD_DELAY:-5}"; return 1 ;;
    fail) return 1 ;;
  esac
  if [[ "$url" == *checksums.txt ]]; then
    printf '%s  proxyctl-linux-%s\n' "${FAKE_CHECKSUM:-$NEW_SHA}" "$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/;s/arm64/arm64/')" > "$dest"
  else
    cat "$NEW_BINARY" > "$dest"
  fi
  return 0
}
STUB
}

# run_update drives cmd_update in a subshell so die() keeps its exit semantics.
run_update() {
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    eval "$(stub_downloader)"
    cmd_update "$@"
  ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
  UPDATE_STATUS=$?
  set -e
}

run_rollback() {
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    eval "$(stub_downloader)"
    cmd_rollback "$@"
  ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
  ROLLBACK_STATUS=$?
  set -e
}

session_dir_of() {
  [[ -d "$UPDATES_DIR" ]] || return 0
  find "$UPDATES_DIR" -mindepth 1 -maxdepth 1 -type d | sort | tail -1
}

meta_value() {
  awk -v k="$2" 'index($0, k "=") == 1 { sub(/^[^=]*=/, ""); print; exit }' "$1"
}

mode_of() {
  if stat -f '%Lp' "$1" >/dev/null 2>&1; then
    stat -f '%Lp' "$1"
  else
    stat -c '%a' "$1"
  fi
}

# --- update: download and verification ------------------------------------

test_install_update_checksum_mismatch() {
  local status=0
  new_case checksum-mismatch
  write_new_release
  FAKE_CHECKSUM="$(printf 'a%.0s' {1..64})"
  export FAKE_CHECKSUM
  run_update
  unset FAKE_CHECKSUM

  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "a checksum mismatch was accepted"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the live binary was replaced"; status=1; }
  [[ "$(cat "${PROXYCTL_BIN}.sha256")" == "$OLD_SIDECAR_TEXT" ]] || { fail "the live sidecar was replaced"; status=1; }
  grep -q "Checksum mismatch" "$CASE_DIR/stderr" || { fail "no checksum error reported"; status=1; }
  [[ -z "$(find /tmp -maxdepth 1 -name 'proxyctl-update.*' -newer "$CASE_DIR/actions.log" 2>/dev/null)" ]] || { fail "download temporaries were left behind"; status=1; }
  return "$status"
}

test_install_update_download_timeout() {
  local status=0
  new_case download-timeout
  write_new_release
  FAKE_DOWNLOAD=timeout FAKE_DOWNLOAD_DELAY=0 run_update

  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "a failed download was treated as success"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the live binary was replaced"; status=1; }
  [[ -x "$PROXYCTL_BIN" ]] || { fail "the live binary is no longer executable"; status=1; }
  grep -q "Download failed" "$CASE_DIR/stderr" || { fail "no download error reported"; status=1; }
  return "$status"
}

test_install_update_sidecar_replaced_atomically() {
  local status=0
  new_case sidecar-atomic
  write_new_release
  run_update

  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  [[ "$(cat "${PROXYCTL_BIN}.sha256")" == "$NEW_SHA" ]] || { fail "the sidecar does not hold the new checksum"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "the binary is not the downloaded one"; status=1; }
  [[ "$(mode_of "$PROXYCTL_BIN")" == "755" ]] || { fail "binary mode is $(mode_of "$PROXYCTL_BIN"), want 755"; status=1; }
  [[ "$(mode_of "${PROXYCTL_BIN}.sha256")" == "644" ]] || { fail "sidecar mode is $(mode_of "${PROXYCTL_BIN}.sha256"), want 644"; status=1; }
  [[ -z "$(find "$CASE_DIR/bin" -name '.proxyctl-replace.*')" ]] || { fail "replacement temporaries were left behind"; status=1; }
  return "$status"
}

# --- update: sessions ------------------------------------------------------

test_install_update_success_retains_latest_rollback_session() {
  local status=0
  new_case retain-session
  write_new_release
  run_update

  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  local session
  session="$(session_dir_of)"
  [[ -n "$session" ]] || { fail "no session was kept"; status=1; }
  [[ -f "$session/proxyctl.previous" ]] || { fail "the previous binary was not kept"; status=1; }
  [[ -f "$session/proxyctl.previous.sha256" ]] || { fail "the previous sidecar was not kept"; status=1; }
  [[ "$(meta_value "$session/session.meta" status)" == "success" ]] || { fail "session status is $(meta_value "$session/session.meta" status)"; status=1; }
  [[ "$(cat "$session/proxyctl.previous")" == "$OLD_BINARY_TEXT" ]] || { fail "the staged copy is not the previous binary"; status=1; }
  return "$status"
}

test_install_update_next_success_prunes_previous_session() {
  local status=0
  new_case prune-session
  write_new_release
  run_update
  local first
  first="$(session_dir_of)"
  [[ -n "$first" ]] || { fail "the first upgrade kept no session"; status=1; }

  # A second successful upgrade makes the first one the older success.
  run_update
  local second
  second="$(session_dir_of)"

  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the second upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  [[ "$second" != "$first" ]] || { fail "the second upgrade reused the first session"; status=1; }
  [[ ! -d "$first" ]] || { fail "the older successful session survived"; status=1; }
  [[ -d "$second" ]] || { fail "the newest session was pruned"; status=1; }
  return "$status"
}

test_install_update_session_permissions_and_atomic_metadata() {
  local status=0
  new_case session-permissions
  write_new_release

  # Fail the very first live replacement: the session, its metadata and the
  # staged pair must already be complete at that point.
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    eval "$(stub_downloader)"
    replace_file_atomic() { return 1; }
    cmd_update
  ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
  UPDATE_STATUS=$?
  set -e

  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "a failed replacement was reported as success"; status=1; }
  local session
  session="$(session_dir_of)"
  [[ -n "$session" ]] || { fail "no session directory was created"; status=1; }
  [[ -f "$session/session.meta" ]] || { fail "metadata was not written before the replacement"; status=1; }
  [[ "$(mode_of "$session")" == "700" ]] || { fail "session mode is $(mode_of "$session"), want 700"; status=1; }
  local f
  for f in session.meta proxyctl.previous proxyctl.previous.sha256 config-snapshot.tar.gz; do
    [[ -f "$session/$f" ]] || { fail "$f is missing from the session"; status=1; continue; }
    [[ "$(mode_of "$session/$f")" == "600" ]] || { fail "$f mode is $(mode_of "$session/$f"), want 600"; status=1; }
  done
  [[ -z "$(find "$session" -name '.session.meta.*')" ]] || { fail "metadata temporaries were left behind"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the live binary was replaced anyway"; status=1; }
  return "$status"
}

# --- update: rollback on a failed health check ----------------------------

test_install_update_healthcheck_failure_rolls_back_binary_sidecar_and_config() {
  local status=0
  new_case health-failure
  write_new_release
  FAKE_HEALTH=fail run_update

  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "a failed health check was reported as success"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the previous binary was not restored"; status=1; }
  [[ "$(cat "${PROXYCTL_BIN}.sha256")" == "$OLD_SIDECAR_TEXT" ]] || { fail "the previous sidecar was not restored"; status=1; }
  [[ "$(mode_of "$PROXYCTL_BIN")" == "755" ]] || { fail "the restored binary mode is $(mode_of "$PROXYCTL_BIN")"; status=1; }
  [[ "$(mode_of "${PROXYCTL_BIN}.sha256")" == "644" ]] || { fail "the restored sidecar mode is $(mode_of "${PROXYCTL_BIN}.sha256")"; status=1; }
  grep -q "^new restore " "$FAKE_LOG" || { fail "the configuration was not restored by the new binary"; status=1; }
  grep -q "^old restore " "$FAKE_LOG" && { fail "the configuration was restored by the old binary, so the binary was put back too early"; status=1; }

  # The configuration rollback must run after the failed health check and
  # while the new binary is still live.
  local restore_line health_line
  health_line="$(grep -n "^new health$" "$FAKE_LOG" | head -1 | cut -d: -f1)"
  restore_line="$(grep -n "^new restore " "$FAKE_LOG" | head -1 | cut -d: -f1)"
  [[ -n "$health_line" && -n "$restore_line" && "$restore_line" -gt "$health_line" ]] || {
    fail "the configuration restore did not follow the failed health check"
    status=1
  }
  local session
  session="$(session_dir_of)"
  [[ "$(meta_value "$session/session.meta" status)" == "rolled_back" ]] || { fail "session status is $(meta_value "$session/session.meta" status)"; status=1; }
  return "$status"
}

test_install_update_staged_binary_checksum_mismatch_blocks_rollback() {
  local status=0
  new_case staged-corrupt

  # Corrupt the staged copy between staging and the rollback attempt.
  write_new_release
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    eval "$(stub_downloader)"
    run_proxyctl_health() {
      local session
      session="$(find "$UPDATES_DIR" -mindepth 1 -maxdepth 1 -type d | sort | tail -1)"
      printf 'tampered\n' >> "$session/proxyctl.previous"
      return 1
    }
    cmd_update
  ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
  UPDATE_STATUS=$?
  set -e

  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "the upgrade reported success"; status=1; }
  grep -q "manual attention" "$CASE_DIR/stderr" || { fail "no manual-intervention message"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "a corrupted copy was written over the live binary"; status=1; }
  local session
  session="$(session_dir_of)"
  [[ -d "$session" ]] || { fail "the session was removed after a failed rollback"; status=1; }
  [[ "$(meta_value "$session/session.meta" status)" == "rollback_failed" ]] || { fail "session status is $(meta_value "$session/session.meta" status)"; status=1; }
  return "$status"
}

test_install_update_old_binary_without_backup_restore_degrades_safely() {
  local status=0
  new_case no-backup-capability
  write_new_release
  FAKE_CAPS=nobackup run_update

  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the binary-only upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  grep -q "binary-only upgrade" "$CASE_DIR/stderr" || { fail "the degraded mode was not announced"; status=1; }
  grep -q "on-incapable-binary" "$FAKE_LOG" && { fail "a subcommand the old binary lacks was invoked"; status=1; }
  local session
  session="$(session_dir_of)"
  [[ -f "$session/proxyctl.previous" ]] || { fail "no binary rollback copy was staged"; status=1; }
  [[ ! -f "$session/config-snapshot.tar.gz" ]] || { fail "a configuration snapshot appeared without support for one"; status=1; }
  [[ -z "$(meta_value "$session/session.meta" config_snapshot)" ]] || { fail "the metadata claims a snapshot"; status=1; }
  return "$status"
}

test_install_update_interrupt_preserves_staged_binary() {
  local status=0
  new_case interrupt
  write_new_release

  local marker="$CASE_DIR/downloading"
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    eval "$(stub_downloader)"
    fetch_url() {
      printf 'started\n' > "$marker"
      # Waiting on a background job lets the trap run the moment the signal
      # arrives, the way an interrupted download behaves.
      sleep 30 &
      wait $!
      return 1
    }
    cmd_update
  ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr" &
  local pid=$!

  local waited=0
  while [[ ! -f "$marker" && "$waited" -lt 100 ]]; do
    sleep 0.1
    waited=$((waited + 1))
  done
  kill -TERM "$pid" 2>/dev/null
  wait "$pid"
  UPDATE_STATUS=$?
  set -e

  [[ "$UPDATE_STATUS" -eq 130 ]] || { fail "the interrupted upgrade exited $UPDATE_STATUS, want 130"; status=1; }
  grep -q "Interrupted" "$CASE_DIR/stderr" || { fail "the interruption was not reported"; status=1; }
  [[ -z "$(find /tmp -maxdepth 1 -name 'proxyctl-update.*' -newer "$CASE_DIR/downloading" 2>/dev/null)" ]] || { fail "download temporaries survived the signal"; status=1; }
  local session
  session="$(session_dir_of)"
  [[ -n "$session" && -d "$session" ]] || { fail "the session was removed on the signal"; status=1; }
  [[ -f "$session/proxyctl.previous" ]] || { fail "the staged binary was removed on the signal"; status=1; }
  [[ -f "$session/session.meta" ]] || { fail "the session metadata was removed on the signal"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the live binary changed before the download finished"; status=1; }
  return "$status"
}

# --- rollback --------------------------------------------------------------

test_install_rollback_no_snapshot_errors() {
  local status=0
  new_case rollback-empty
  run_rollback

  [[ "$ROLLBACK_STATUS" -ne 0 ]] || { fail "an empty rollback reported success"; status=1; }
  grep -q "no update session" "$CASE_DIR/stderr" || { fail "no explanation was given"; status=1; }

  run_rollback --to does-not-exist
  [[ "$ROLLBACK_STATUS" -ne 0 ]] || { fail "an unknown --to target reported success"; status=1; }
  grep -q "No update session or backup archive" "$CASE_DIR/stderr" || { fail "no explanation for the unknown target"; status=1; }
  return "$status"
}

test_install_rollback_config_only_reports_binary_unchanged() {
  local status=0
  new_case rollback-config-only
  printf 'archive\n' > "$BACKUPS_DIR/backup-20260909T100000Z.tar.gz"
  run_rollback --to backup-20260909T100000Z.tar.gz

  [[ "$ROLLBACK_STATUS" -eq 0 ]] || { fail "the configuration rollback failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  grep -q "^old restore .*backup-20260909T100000Z.tar.gz$" "$FAKE_LOG" || { fail "restore was not called with the archive"; status=1; }
  grep -q "binary was not changed" "$CASE_DIR/stdout" || { fail "the unchanged binary was not reported"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the binary was changed"; status=1; }
  return "$status"
}

test_install_rollback_restores_session_binary_and_config() {
  local status=0
  new_case rollback-session
  write_new_release
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  : > "$FAKE_LOG"

  run_rollback
  [[ "$ROLLBACK_STATUS" -eq 0 ]] || { fail "the rollback failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the previous binary was not restored"; status=1; }
  [[ "$(cat "${PROXYCTL_BIN}.sha256")" == "$OLD_SIDECAR_TEXT" ]] || { fail "the previous sidecar was not restored"; status=1; }
  grep -q " restore " "$FAKE_LOG" || { fail "the session snapshot was not restored"; status=1; }
  return "$status"
}

# --- dispatch --------------------------------------------------------------

test_install_update_dispatches_before_domain_validation() {
  local status=0
  new_case dispatch-update
  local out
  out="$(
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    cmd_install() { echo "cmd_install $*"; }
    cmd_update() { echo "cmd_update $*"; }
    cmd_rollback() { echo "cmd_rollback $*"; }
    main update
  )"
  [[ "$out" == "cmd_update " || "$out" == "cmd_update" ]] || { fail "update dispatched to '$out'"; status=1; }

  # The installation path keeps its existing syntax.
  out="$(
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    cmd_install() { echo "cmd_install $*"; }
    cmd_update() { echo "cmd_update $*"; }
    cmd_rollback() { echo "cmd_rollback $*"; }
    main sub.example.com admin@example.com
  )"
  [[ "$out" == "cmd_install sub.example.com admin@example.com" ]] || { fail "install dispatched to '$out'"; status=1; }

  out="$(
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    cmd_install() { echo "cmd_install $*"; }
    cmd_update() { echo "cmd_update $*"; }
    cmd_rollback() { echo "cmd_rollback $*"; }
    main install --domain sub.example.com
  )"
  [[ "$out" == "cmd_install --domain sub.example.com" ]] || { fail "explicit install dispatched to '$out'"; status=1; }
  return "$status"
}

test_install_rollback_dispatches_to_cmd_rollback() {
  local status=0
  new_case dispatch-rollback
  local out
  out="$(
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    cmd_install() { echo "cmd_install $*"; }
    cmd_update() { echo "cmd_update $*"; }
    cmd_rollback() { echo "cmd_rollback $*"; }
    main rollback --to session-1
  )"
  [[ "$out" == "cmd_rollback --to session-1" ]] || { fail "rollback dispatched to '$out'"; status=1; }

  # An invalid --to must not fall through into the installation body.
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    cmd_install() { echo "cmd_install $*"; }
    main rollback --to
  ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
  local rc=$?
  set -e
  [[ "$rc" -ne 0 ]] || { fail "a missing --to value was accepted"; status=1; }
  grep -q "Missing value for --to" "$CASE_DIR/stderr" || { fail "no message for the missing --to value"; status=1; }
  grep -q "cmd_install" "$CASE_DIR/stdout" && { fail "a bad rollback fell through to the installer"; status=1; }
  return "$status"
}

# --- retention of failed and interrupted sessions -------------------------

test_install_update_success_keeps_failed_sessions() {
  local status=0
  new_case keep-failed
  write_new_release

  # A session left behind by an earlier failure, and one left mid-flight.
  local failed="$UPDATES_DIR/20260101T000000Z"
  local stalled="$UPDATES_DIR/20260102T000000Z"
  mkdir -p "$failed" "$stalled"
  printf 'schema_version=1\nstatus=failed\n' > "$failed/session.meta"
  printf 'schema_version=1\nstatus=in_progress\n' > "$stalled/session.meta"

  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  [[ -d "$failed" ]] || { fail "a failed session was pruned by a later success"; status=1; }
  [[ -d "$stalled" ]] || { fail "an interrupted session was pruned by a later success"; status=1; }
  return "$status"
}

test_install_rollback_ignores_incomplete_sessions() {
  local status=0
  new_case incomplete-session
  write_new_release
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "the upgrade failed: $(cat "$CASE_DIR/stderr")"; status=1; }

  # A later upgrade that died before writing its metadata must not become the
  # target of a bare rollback.
  local incomplete="$UPDATES_DIR/29991231T235959Z"
  mkdir -p "$incomplete"
  printf 'half\n' > "$incomplete/proxyctl.previous"

  : > "$FAKE_LOG"
  run_rollback
  [[ "$ROLLBACK_STATUS" -eq 0 ]] || { fail "the rollback failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "the rollback did not use the last complete session"; status=1; }
  return "$status"
}

test_install_update_production_paths_carry_timeouts() {
  local status=0
  # The stubs replace these two functions in every scenario, so assert on the
  # production source that the bounded forms are still there.
  local src
  src="$(awk '/^fetch_url\(\)/,/^}/' "$REPO_ROOT/install-proxy.sh")"
  [[ "$src" == *'--max-time'* ]] || { fail "fetch_url lost its download timeout"; status=1; }
  src="$(awk '/^run_proxyctl_health\(\)/,/^}/' "$REPO_ROOT/install-proxy.sh")"
  [[ "$src" == *'timeout '* ]] || { fail "run_proxyctl_health lost its timeout wrapper"; status=1; }
  [[ "$src" == *'health --json'* ]] || { fail "run_proxyctl_health no longer runs health --json"; status=1; }
  return "$status"
}

test_install_help_works_without_root() {
  local status=0
  new_case help-without-root
  local out rc
  set +e
  out="$(bash "$REPO_ROOT/install-proxy.sh" --help 2>&1)"
  rc=$?
  set -e
  [[ "$rc" -eq 0 ]] || { fail "--help exited $rc for a non-root caller"; status=1; }
  [[ "$out" == *"install-proxy.sh update"* ]] || { fail "--help does not document the subcommands: $out"; status=1; }
  [[ "$out" != *"run as root"* ]] || { fail "--help demanded root"; status=1; }

  set +e
  out="$(bash "$REPO_ROOT/install-proxy.sh" --domain 2>&1)"
  rc=$?
  set -e
  [[ "$rc" -ne 0 ]] || { fail "a missing --domain value was accepted"; status=1; }
  [[ "$out" == *"Missing value for --domain"* ]] || { fail "argument errors no longer reach a non-root caller: $out"; status=1; }
  return "$status"
}

# --- Task 4 (v0.11 M1): guards, show gate, strict 5-step rollback, mid-write
#     cancel/timeout, and real v0.10.2 <-> new proxyctl bidirectional handoff -

test_update_and_rollback_publish_txn_and_pure_node_guards() {
  local status=0
  new_case preflight-guards
  write_new_release

  # Helper that runs cmd_update/cmd_rollback with real publish txn + role checks
  run_with_real_guards() {
    local sub="$1"
    shift
    set +e
    (
      set -euo pipefail
      # shellcheck source=/dev/null
      source "$HARNESS"
      eval "$(stub_downloader)"
      installer_preflight() {
        acquire_installer_lock
        require_no_publish_txn
        require_subscription_center_role || exit 1
      }
      "$sub" "$@"
    ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
    GUARD_RC=$?
    set -e
  }

  # 1. Publish txn dir (no Reality instance) -> update & rollback both exit 1 with --recover hint
  mkdir -p "$PUBLISH_TXN_DIR"
  run_with_real_guards cmd_update
  if [[ "$GUARD_RC" -ne 1 ]] || ! grep -q "proxyctl node publish --recover" "$CASE_DIR/stderr"; then fail "update did not refuse publish txn dir (rc=$GUARD_RC)"; status=1; fi
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "update mutated binary under publish txn dir"; status=1; }

  run_with_real_guards cmd_rollback
  if [[ "$GUARD_RC" -ne 1 ]] || ! grep -q "proxyctl node publish --recover" "$CASE_DIR/stderr"; then fail "rollback did not refuse publish txn dir (rc=$GUARD_RC)"; status=1; fi
  rmdir "$PUBLISH_TXN_DIR"

  # 2. Publish tombstone (no Reality instance) -> update & rollback both exit 1 with --recover hint
  mkdir -p "$CASE_DIR/publish-tomb-123"
  run_with_real_guards cmd_update
  if [[ "$GUARD_RC" -ne 1 ]] || ! grep -q "proxyctl node publish --recover" "$CASE_DIR/stderr"; then fail "update did not refuse publish tombstone (rc=$GUARD_RC)"; status=1; fi
  run_with_real_guards cmd_rollback
  if [[ "$GUARD_RC" -ne 1 ]] || ! grep -q "proxyctl node publish --recover" "$CASE_DIR/stderr"; then fail "rollback did not refuse publish tombstone (rc=$GUARD_RC)"; status=1; fi
  rmdir "$CASE_DIR/publish-tomb-123"

  # 3. Pure node host (StatusNo: no install.json, token, nodes.conf) -> update & rollback exit 1
  rm -f "$INSTALL_JSON" "$TOKEN_FILE" "$NODES_CONF"
  run_with_real_guards cmd_update
  if [[ "$GUARD_RC" -ne 1 ]] || ! grep -q "role=no" "$CASE_DIR/stderr"; then fail "update did not refuse pure node host (rc=$GUARD_RC err=$(cat "$CASE_DIR/stderr"))"; status=1; fi
  run_with_real_guards cmd_rollback
  if [[ "$GUARD_RC" -ne 1 ]] || ! grep -q "role=no" "$CASE_DIR/stderr"; then fail "rollback did not refuse pure node host (rc=$GUARD_RC err=$(cat "$CASE_DIR/stderr"))"; status=1; fi
  return "$status"
}

test_update_reality_show_gate_and_auto_rollback_exit5() {
  local status=0
  new_case update-reality-gate
  write_new_release
  mkdir -p "$REALITY_STATE_DIR"
  printf '{"schema":1}\n' > "$REALITY_STATE_DIR/instance.json"

  # 1. show fails -> aborts without replacing binary
  FAKE_NEW_SHOW=fail run_update
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "update succeeded despite show failure"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary replaced despite show failure"; status=1; }
  grep -q "^new node service show$" "$FAKE_LOG" || { fail "candidate show was not invoked without --type"; status=1; }

  # 2. show times out -> aborts without replacing binary
  : > "$FAKE_LOG"
  FAKE_NEW_SHOW=hang SHOW_TIMEOUT=1 run_update
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "update succeeded despite show timeout"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary replaced despite show timeout"; status=1; }

  # 3. asset mutated during show -> aborts without replacing binary
  : > "$FAKE_LOG"
  FAKE_SHOW_MUTATE="$REALITY_STATE_DIR/instance.json" run_update
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "update succeeded despite Reality asset mutation during show"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary replaced despite asset mutation"; status=1; }

  # 4. health check fails AND restore returns non-zero -> exit 5, live binary NOT reverted, session kept
  : > "$FAKE_LOG"
  FAKE_HEALTH=fail FAKE_RESTORE=fail run_update
  [[ "$UPDATE_STATUS" -eq 5 ]] || { fail "auto-rollback restore failure exited $UPDATE_STATUS, want 5"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "live binary was reverted despite restore failure"; status=1; }
  local session
  session="$(session_dir_of)"
  [[ "$(meta_value "$session/session.meta" status)" == "rollback_failed" ]] || { fail "session status=$(meta_value "$session/session.meta" status), want rollback_failed"; status=1; }
  return "$status"
}

test_rollback_strict_five_step_enforcement() {
  local status=0
  new_case rollback-5step
  write_new_release
  mkdir -p "$REALITY_STATE_DIR"
  printf '{"schema":1}\n' > "$REALITY_STATE_DIR/instance.json"

  # Perform a clean upgrade first so we have a valid session.
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "setup upgrade failed: $(cat "$CASE_DIR/stderr")"; return 1; }
  local session
  session="$(session_dir_of)"

  # 1. Step 2: symlink staged binary -> exit 1 WITHOUT running show or restore
  local real_prev="$CASE_DIR/moved-prev"
  mv "$session/proxyctl.previous" "$real_prev"
  ln -s "$real_prev" "$session/proxyctl.previous"
  : > "$FAKE_LOG"
  run_rollback
  [[ "$ROLLBACK_STATUS" -eq 1 ]] || { fail "symlink staged binary exited $ROLLBACK_STATUS, want 1"; status=1; }
  grep -q "node service show" "$FAKE_LOG" && { fail "show ran even though Step 2 staged pair was a symlink"; status=1; }
  grep -q "restore" "$FAKE_LOG" && { fail "restore ran even though Step 2 staged pair was a symlink"; status=1; }
  rm -f "$session/proxyctl.previous"
  mv "$real_prev" "$session/proxyctl.previous"

  # 2. Step 3: rollback target show fails -> exit 1, neither restore nor binary replacement runs
  : > "$FAKE_LOG"
  FAKE_SHOW=fail run_rollback
  [[ "$ROLLBACK_STATUS" -ne 0 ]] || { fail "rollback succeeded despite target show failure"; status=1; }
  grep -q "^old node service show$" "$FAKE_LOG" || { fail "rollback target show was not invoked without --type"; status=1; }
  grep -q "restore" "$FAKE_LOG" && { fail "restore ran despite Step 3 show failure"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "live binary changed despite Step 3 show failure"; status=1; }

  # 3. Step 4: missing config_snapshot= key in session.meta -> exit 1, binary untouched
  cp "$session/session.meta" "$CASE_DIR/session.meta.bak"
  grep -v '^config_snapshot=' "$CASE_DIR/session.meta.bak" > "$session/session.meta"
  : > "$FAKE_LOG"
  run_rollback
  [[ "$ROLLBACK_STATUS" -eq 1 ]] || { fail "missing config_snapshot key exited $ROLLBACK_STATUS, want 1"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "live binary changed with missing config_snapshot key"; status=1; }
  cp "$CASE_DIR/session.meta.bak" "$session/session.meta"

  # 4. Step 4: declared snapshot is a symlink -> exit 1, binary untouched
  mv "$session/config-snapshot.tar.gz" "$CASE_DIR/real-snap.tar.gz"
  ln -s "$CASE_DIR/real-snap.tar.gz" "$session/config-snapshot.tar.gz"
  run_rollback
  [[ "$ROLLBACK_STATUS" -eq 1 ]] || { fail "symlink snapshot exited $ROLLBACK_STATUS, want 1"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "live binary changed with symlink snapshot"; status=1; }
  rm -f "$session/config-snapshot.tar.gz"
  mv "$CASE_DIR/real-snap.tar.gz" "$session/config-snapshot.tar.gz"

  # 5. Step 4: restore returns non-zero -> abort, live binary untouched
  : > "$FAKE_LOG"
  FAKE_RESTORE=fail run_rollback
  [[ "$ROLLBACK_STATUS" -ne 0 ]] || { fail "rollback succeeded despite restore failure"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "live binary changed despite restore failure"; status=1; }

  # 6. Step 5: Reality asset mutated during restore -> refuses to replace binary
  : > "$FAKE_LOG"
  FAKE_RESTORE_MUTATE="$REALITY_STATE_DIR/instance.json" run_rollback
  [[ "$ROLLBACK_STATUS" -ne 0 ]] || { fail "rollback succeeded despite asset mutation during restore"; status=1; }
  [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "live binary changed despite asset mutation during restore"; status=1; }

  # 7. Step 4 explicit empty config_snapshot= -> warns, skips restore, replaces binary
  sed 's/^config_snapshot=.*/config_snapshot=/' "$CASE_DIR/session.meta.bak" > "$session/session.meta"
  : > "$FAKE_LOG"
  run_rollback
  [[ "$ROLLBACK_STATUS" -eq 0 ]] || { fail "explicit empty config_snapshot rollback failed: $(cat "$CASE_DIR/stderr")"; status=1; }
  grep -q "skipping configuration restore" "$CASE_DIR/stderr" || { fail "no warning for explicit empty config_snapshot"; status=1; }
  grep -q "restore" "$FAKE_LOG" && { fail "restore ran on explicit empty config_snapshot"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "binary was not restored on explicit empty config_snapshot"; status=1; }
  return "$status"
}

test_rollback_signal_between_renames_keeps_matching_pair() {
  local status=0
  new_case rollback-sig-between-mv
  write_new_release
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "setup upgrade failed"; return 1; }
  local session
  session="$(session_dir_of)"
  sed -i 's/^config_snapshot=.*/config_snapshot=/' "$session/session.meta"

  mkdir -p "$CASE_DIR/fakebin"
  cat > "$CASE_DIR/fakebin/mv" <<'EOF'
#!/usr/bin/env bash
command -p mv "$@"
if [[ "${!#}" == "$PROXYCTL_BIN" && -n "${SIG_TARGET_PID:-}" ]]; then
  kill -TERM "$SIG_TARGET_PID" 2>/dev/null || true
fi
EOF
  chmod +x "$CASE_DIR/fakebin/mv"

  set +e
  PATH="$CASE_DIR/fakebin:$PATH" bash -c '
    set -euo pipefail
    export SIG_TARGET_PID="$$"
    # shellcheck source=/dev/null
    source "$1"
    cmd_rollback
  ' _ "$HARNESS" > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
  local rc=$?
  set -e

  [[ "$rc" -eq 0 ]] || { fail "rollback interrupted between renames exited $rc, want 0"; status=1; }
  local got_bin_sha got_side_rec
  got_bin_sha="$(sha256_file_test "$PROXYCTL_BIN")"
  got_side_rec="$(tr -d '[:space:]' < "${PROXYCTL_BIN}.sha256")"
  [[ "$got_bin_sha" == "$got_side_rec" && "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || {
    fail "binary and sidecar mismatched after signal between renames (bin=$got_bin_sha side=$got_side_rec)"
    status=1
  }
  return "$status"
}

test_auto_rollback_mid_write_restore_cancel_and_timeout() {
  local status=0
  local mode
  for mode in term timeout; do
    new_case "midwrite-$mode"

    local target_a="$CASE_DIR/target-a.conf"
    local target_b="$CASE_DIR/target-b.conf"
    local preimage_dir="$CASE_DIR/state/restore-snapshots/20260101T000000Z"
    local ready_fifo="$CASE_DIR/restore-wrote-first.fifo"
    local child_pid_file="$CASE_DIR/restore-grandchild.pid"
    printf 'ORIG_A_COMPLETE\n' > "$target_a"
    printf 'ORIG_B_COMPLETE\n' > "$target_b"
    mkfifo "$ready_fifo"

    # Build a new binary whose restore genuinely acquires L2 & L3, writes
    # target_a atomically, saves a preimage, spawns a grandchild sleeper,
    # signals ready_fifo, then hangs.
    NEW_BINARY="$CASE_DIR/release/proxyctl-linux"
    mkdir -p "$(dirname "$NEW_BINARY")"
    cat > "$NEW_BINARY" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  version) echo "v0.11.0"; exit 0 ;;
  health) exit 1 ;;
  restore)
    if [[ "\${2:-}" == "--help" ]]; then
      echo "usage: proxyctl restore <archive-path> [--dry-run] [--no-restart] [--l1-fd N]"
      exit 0
    fi
    if [[ "\${2:-}" == "--dry-run" ]]; then
      exit 0
    fi
    exec 11>"$LOCK2_FILE"; flock 11
    exec 12>"$REALITY_LOCK_FILE"; flock 12
    mkdir -p "$preimage_dir"
    cp "$target_a" "$preimage_dir/target-a.conf"
    tmp="\$(mktemp "$CASE_DIR/.a.tmp.XXXXXX")"
    printf 'ARCHIVED_A_COMPLETE\n' > "\$tmp"
    mv -f "\$tmp" "$target_a"
    sleep 30 &
    printf '%s\n' "\$!" > "$child_pid_file"
    echo wrote_first > "$ready_fifo"
    wait
    exit 0
    ;;
esac
exit 1
EOF
    chmod 0755 "$NEW_BINARY"
    NEW_SHA="$(sha256_file_test "$NEW_BINARY")"
    export NEW_BINARY NEW_SHA

    local rt_val=30
    [[ "$mode" == "timeout" ]] && rt_val=1

    set +e
    RESTORE_TIMEOUT="$rt_val" bash -c '
      set -euo pipefail
      set -m
      # shellcheck source=/dev/null
      source "$1"
      eval "$2"
      installer_preflight() { acquire_installer_lock; }
      cmd_update
    ' _ "$HARNESS" "$(stub_downloader)" > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr" &
    local upd_pid=$!

    read -r _ < "$ready_fifo"
    if [[ "$mode" == "term" ]]; then
      kill -TERM "$upd_pid" 2>/dev/null || true
    fi
    wait "$upd_pid"
    local rc=$?
    set -e

    local gpid
    gpid="$(cat "$child_pid_file" 2>/dev/null || true)"
    if [[ -n "$gpid" ]] && kill -0 "$gpid" 2>/dev/null; then
      kill -KILL "$gpid" 2>/dev/null || true
      fail "[$mode] restore grandchild pid $gpid survived"
      status=1
    fi
    local lf
    for lf in "$LOCK_FILE" "$LOCK2_FILE" "$REALITY_LOCK_FILE"; do
      if ! ( exec 6>"$lf"; flock -n 6 ); then
        fail "[$mode] lock $lf still held after mid-write $mode"
        status=1
      fi
    done
    [[ "$(sha256_file_test "$PROXYCTL_BIN")" == "$NEW_SHA" ]] || { fail "[$mode] live binary changed"; status=1; }
    [[ "$(cat "${PROXYCTL_BIN}.sha256")" == "$NEW_SHA" ]] || { fail "[$mode] live sidecar changed"; status=1; }
    [[ "$rc" -eq 5 ]] || { fail "[$mode] mid-write exited $rc, want 5"; status=1; }
    local session
    session="$(session_dir_of)"
    [[ -d "$session" && "$(meta_value "$session/session.meta" status)" == "rollback_failed" ]] || { fail "[$mode] session not preserved as rollback_failed"; status=1; }
    [[ -f "$preimage_dir/target-a.conf" ]] || { fail "[$mode] restore-snapshots preimage was lost"; status=1; }
    [[ "$(cat "$target_a")" == "ARCHIVED_A_COMPLETE" ]] || { fail "[$mode] target_a corrupted"; status=1; }
    [[ "$(cat "$target_b")" == "ORIG_B_COMPLETE" ]] || { fail "[$mode] target_b corrupted"; status=1; }
  done
  return "$status"
}

test_real_v0102_bidirectional_handoff() {
  if ! command -v go >/dev/null 2>&1 || [[ "$(uname -s)" != "Linux" ]] || ! [[ -w /run/lock ]]; then
    return 0
  fi
  if ! command -v git >/dev/null 2>&1 || ! git -C "$REPO_ROOT" rev-parse -q --verify v0.10.2 >/dev/null 2>&1; then
    return 0
  fi

  local status=0
  new_case real-v0102-handoff
  # This scenario specifically tests legacy (pre-pure-center) bidirectional
  # handoff with v0.10.2, so omit "mode":"center" here; pure-center rollback
  # rejection of v0.10.2 is tested separately below.
  printf '{"domain":"sub.example.com","subscription_root":"%s","token_file":"%s"}\n' "$SUB_ROOT" "$TOKEN_FILE" > "$INSTALL_JSON"
  local new_real="$CASE_DIR/proxyctl-new"
  local old_src="$CASE_DIR/v0102-src"
  local old_real="$CASE_DIR/proxyctl-v0102"
  mkdir -p "$old_src"
  (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.11.0" -o "$new_real" ./cmd/proxyctl)
  git -C "$REPO_ROOT" archive v0.10.2 | tar -x -C "$old_src"
  (cd "$old_src" && go build -ldflags="-X main.Version=v0.10.2" -o "$old_real" ./cmd/proxyctl)

  local new_real_sha old_real_sha
  new_real_sha="$(sha256_file_test "$new_real")"
  old_real_sha="$(sha256_file_test "$old_real")"

  # Path A: live = real new, rollback target = real v0.10.2 (explicit empty
  # config_snapshot= to avoid touching host /etc, plus real L1 flock + real
  # restore --l1-fd=9 probe & invocation on invalid archive returning exit 3
  # without self-deadlock).
  cp "$new_real" "$PROXYCTL_BIN"
  chmod 0755 "$PROXYCTL_BIN"
  printf '%s\n' "$new_real_sha" > "${PROXYCTL_BIN}.sha256"
  LOCK_FILE="/run/lock/singbox-sub-manager.lock"
  REALITY_LOCK_FILE="/run/lock/proxyctl-reality.lock"
  export LOCK_FILE REALITY_LOCK_FILE

  local sess_a="$UPDATES_DIR/20261202T000001Z"
  mkdir -p "$sess_a"
  cp "$old_real" "$sess_a/proxyctl.previous"
  printf '%s\n' "$old_real_sha" > "$sess_a/proxyctl.previous.sha256"
  chmod 0600 "$sess_a/proxyctl.previous" "$sess_a/proxyctl.previous.sha256"
  local side_sha
  side_sha="$(sha256_file_test "$sess_a/proxyctl.previous.sha256")"
  cat > "$sess_a/session.meta" <<META
schema_version=1
created_at=2026-12-02T00:00:01Z
from_version=v0.10.2
to_version=v0.11.0
previous_binary=proxyctl.previous
previous_binary_sha256=$old_real_sha
previous_sidecar=proxyctl.previous.sha256
previous_sidecar_sha256=$side_sha
config_snapshot=
status=success
META
  chmod 0600 "$sess_a/session.meta"

  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    installer_preflight() {
      acquire_installer_lock
      require_no_publish_txn
      require_subscription_center_role || exit 1
    }
    cmd_rollback --to 20261202T000001Z
  ) > "$CASE_DIR/path_a.out" 2> "$CASE_DIR/path_a.err"
  local pa_rc=$?
  set -e
  if [[ "$pa_rc" -ne 0 || "$(sha256_file_test "$PROXYCTL_BIN")" != "$old_real_sha" ]]; then
    fail "Path A rollback (real new -> real v0.10.2) failed (rc=$pa_rc err=$(cat "$CASE_DIR/path_a.err"))"
    status=1
  fi

  # Path B: live = real v0.10.2, rollback with a real archive that v0.10.2
  # rejects (invalid archive -> exit 3, or legacy guard refusal -> non-zero);
  # confirm v0.10.2 runs via legacy fd-closed path (no self-deadlock) and
  # rollback aborts WITHOUT replacing the live v0.10.2 binary!
  local sess_b="$UPDATES_DIR/20261202T000002Z"
  mkdir -p "$sess_b"
  cp "$new_real" "$sess_b/proxyctl.previous"
  printf '%s\n' "$new_real_sha" > "$sess_b/proxyctl.previous.sha256"
  chmod 0600 "$sess_b/proxyctl.previous" "$sess_b/proxyctl.previous.sha256"
  printf 'not-a-valid-tar\n' > "$sess_b/config-snapshot.tar.gz"
  chmod 0600 "$sess_b/config-snapshot.tar.gz"
  local new_side_sha
  new_side_sha="$(sha256_file_test "$sess_b/proxyctl.previous.sha256")"
  cat > "$sess_b/session.meta" <<META
schema_version=1
created_at=2026-12-02T00:00:02Z
from_version=v0.11.0
to_version=v0.10.2
previous_binary=proxyctl.previous
previous_binary_sha256=$new_real_sha
previous_sidecar=proxyctl.previous.sha256
previous_sidecar_sha256=$new_side_sha
config_snapshot=config-snapshot.tar.gz
status=success
META
  chmod 0600 "$sess_b/session.meta"

  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    installer_preflight() {
      acquire_installer_lock
      require_no_publish_txn
      require_subscription_center_role || exit 1
    }
    cmd_rollback --to 20261202T000002Z
  ) > "$CASE_DIR/path_b.out" 2> "$CASE_DIR/path_b.err"
  local pb_rc=$?
  set -e
  if [[ "$pb_rc" -eq 0 || "$(sha256_file_test "$PROXYCTL_BIN")" != "$old_real_sha" ]]; then
    fail "Path B rollback (real v0.10.2 restore refusal) failed (rc=$pb_rc err=$(cat "$CASE_DIR/path_b.err"))"
    status=1
  fi

  # Optional throwaway-container real-FS tests (opt-in via PROXYCTL_REAL_FS_TESTS=1,
  # matching test_bootstrap_upgrade.sh): exercises real pure-center v0.11.0 ->
  # v0.11.1 update success, 8443 cohost rollback (pure-center + v0.10.2 refusal),
  # AND real mid-write restore cancel/timeout on real /etc paths.
  if [[ "${PROXYCTL_REAL_FS_TESTS:-0}" == "1" && "$(id -u)" -eq 0 ]]; then
    local new_real_111="$CASE_DIR/proxyctl-new-111"
    (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.11.1" -o "$new_real_111" ./cmd/proxyctl)
    local new_real_111_sha
    new_real_111_sha="$(sha256_file_test "$new_real_111")"

    rm -f /etc/sing-box/config.json /etc/systemd/system/sing-box.service
    mkdir -p /etc/singbox-sub-manager /etc/caddy /var/lib/singbox-sub-manager/restore-snapshots /var/www/proxy-sub/abcdefghijklmnop /run/lock
    printf 'abcdefghijklmnop\n' > /var/lib/singbox-sub-manager/token
    printf 'Node1|1.2.3.4|443|pass|obfs|example.com\n' > /etc/singbox-sub-manager/nodes.conf
    printf 'PASSWORD=p\nOBFS_PASSWORD=o\n' > /etc/singbox-sub-manager/config.env
    printf '{"mode":"center","domain":"sub.example.com","caddy_config":"/etc/caddy/Caddyfile","subscription_root":"/var/www/proxy-sub","token_file":"/var/lib/singbox-sub-manager/token"}\n' > /etc/singbox-sub-manager/install.json
    printf 'sub.example.com {\n  handle /.well-known/proxyctl-health {\n    respond "ok" 200\n  }\n  root * /var/www/proxy-sub\n  file_server\n}\n' > /etc/caddy/Caddyfile
    chmod 0600 /var/lib/singbox-sub-manager/token /etc/singbox-sub-manager/nodes.conf /etc/singbox-sub-manager/config.env
    chmod 0644 /etc/singbox-sub-manager/install.json /etc/caddy/Caddyfile

    # 1. Real v0.11.0 -> real v0.11.1 pure-center update success (real backup +
    #    real restore --dry-run + real health --json emitting valid JSON checks)
    local u_case="$CASE_DIR/real-upd"
    mkdir -p "$u_case/bin" "$u_case/updates"
    cp "$new_real" "$u_case/bin/proxyctl"
    chmod 0755 "$u_case/bin/proxyctl"
    printf '%s\n' "$new_real_sha" > "$u_case/bin/proxyctl.sha256"
    NEW_BINARY="$new_real_111"
    NEW_SHA="$new_real_111_sha"
    export NEW_BINARY NEW_SHA
    set +e
    PROXYCTL_BIN="$u_case/bin/proxyctl" \
    UPDATES_DIR="$u_case/updates" \
    INSTALL_JSON="/etc/singbox-sub-manager/install.json" \
    CADDYFILE_PATH="/etc/caddy/Caddyfile" \
    LEGACY_SINGBOX_CONF="/etc/sing-box/config.json" \
    LEGACY_SINGBOX_UNIT="/etc/systemd/system/sing-box.service" \
    TOKEN_FILE="/var/lib/singbox-sub-manager/token" \
    NODES_CONF="/etc/singbox-sub-manager/nodes.conf" \
    bash -c '
      set -euo pipefail
      # shellcheck source=/dev/null
      source "$1"
      eval "$2"
      run_proxyctl_health() {
        local hout="" hrc=0
        hout="$(timeout "$HEALTH_TIMEOUT" "$1" health --json 7>&- 8>&- 9>&- 2>/dev/null)" || hrc=$?
        # 0/1/2 are valid health verdicts; 3 (error/lock), 124/137 (timeout) must fail.
        [[ "$hrc" -eq 0 || "$hrc" -eq 1 || "$hrc" -eq 2 ]] || return 1
        python3 -c "import json, sys; d = json.loads(sys.argv[1]); cs = {c[\"id\"]: c[\"status\"] for c in d.get(\"checks\", [])}; assert cs.get(\"subscription.token\") == \"pass\" and \"https.caddy\" in cs and \"service.singbox\" not in cs, cs" "$hout"
      }
      installer_preflight() {
        acquire_installer_lock
        require_no_publish_txn
        require_subscription_center_role || exit 1
      }
      cmd_update
    ' _ "$HARNESS" "$(stub_downloader)" > "$u_case/out" 2> "$u_case/err"
    local u_rc=$?
    set -e
    if [[ "$u_rc" -ne 0 || "$(sha256_file_test "$u_case/bin/proxyctl")" != "$new_real_111_sha" ]]; then
      fail "real pure-center v0.11.0 -> v0.11.1 update failed (rc=$u_rc err=$(cat "$u_case/err"))"
      status=1
    fi

    # 2. Real Path A & Path B with valid 8443 keep-identity Reality instance and
    #    real valid pure-center backup archives.
    rm -rf /var/lib/proxyctl-reality /etc/proxyctl-reality /etc/systemd/system/proxyctl-reality.service /usr/local/lib/proxyctl-reality
    python3 - <<'PY'
import json, os
uid, gid = os.getuid(), os.getgid()
sdir = "/var/lib/proxyctl-reality"
os.makedirs(sdir, mode=0o700, exist_ok=True)
os.chmod(sdir, 0o700)
sec = os.path.join(sdir, "secrets.json")
inst = os.path.join(sdir, "instance.json")
man = os.path.join(sdir, "manifest.json")
with open(sec, "w") as f:
    json.dump({"schema": 1, "uuid": "11111111-1111-4111-8111-111111111111", "private_key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "short_id": "01234567"}, f)
os.chmod(sec, 0o600)
with open(inst, "w") as f:
    json.dump({"schema": 1, "name": "cohost-node", "server": "1.2.3.4", "listen_port": 8443, "sni": "example.com", "selfcheck_port": 18443}, f)
os.chmod(inst, 0o600)
entries = [
    {"path": sdir, "mode": 0o700, "uid": uid, "gid": gid},
    {"path": sec, "mode": 0o600, "uid": uid, "gid": gid, "schema": 1},
    {"path": inst, "mode": 0o600, "uid": uid, "gid": gid, "schema": 1},
]
with open(man, "w") as f:
    json.dump({"schema": 1, "state": "uninstalled", "singbox_current": "1.11.0", "entries": entries}, f)
os.chmod(man, 0o600)
PY
    local ab_case="$CASE_DIR/real-ab-cohost"
    mkdir -p "$ab_case/bin" "$ab_case/updates/20261202T100001Z" "$ab_case/updates/20261202T100002Z" "$ab_case/fakebin"
    cat > "$ab_case/fakebin/systemctl" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "is-active" ]]; then echo "active"; fi
exit 0
EOF
    printf '#!/usr/bin/env bash\nexit 0\n' > "$ab_case/fakebin/caddy"
    printf '#!/usr/bin/env bash\nexit 0\n' > "$ab_case/fakebin/sing-box"
    chmod +x "$ab_case/fakebin/systemctl" "$ab_case/fakebin/caddy" "$ab_case/fakebin/sing-box"

    # Bind real TCP 80 and TCP 443 listeners in this throwaway container so
    # real pure-center `proxyctl restore`'s post-restore caddy health recheck passes.
    local listen_fifo="$ab_case/listen.fifo"
    mkfifo "$listen_fifo"
    python3 - "$listen_fifo" <<'PY' &
import socket, sys, time
socks = []
for fam, typ, port in [(socket.AF_INET, socket.SOCK_STREAM, 80),
                       (socket.AF_INET, socket.SOCK_STREAM, 443)]:
    s = socket.socket(fam, typ)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", port))
    s.listen(8)
    socks.append(s)
with open(sys.argv[1], "w") as f:
    f.write("ready\n")
while True:
    time.sleep(10)
PY
    local listener_pid=$!
    read -r _ < "$listen_fifo"

    # Path A: live = real v0.11.1, rollback target = real v0.11.0, real valid pure-center archive
    "$new_real_111" backup --out "$ab_case/updates/20261202T100001Z/config-snapshot.tar.gz" >/dev/null
    chmod 0600 "$ab_case/updates/20261202T100001Z/config-snapshot.tar.gz"
    cp "$new_real" "$ab_case/updates/20261202T100001Z/proxyctl.previous"
    printf '%s\n' "$new_real_sha" > "$ab_case/updates/20261202T100001Z/proxyctl.previous.sha256"
    chmod 0600 "$ab_case/updates/20261202T100001Z/proxyctl.previous" "$ab_case/updates/20261202T100001Z/proxyctl.previous.sha256"
    local old_side_a
    old_side_a="$(sha256_file_test "$ab_case/updates/20261202T100001Z/proxyctl.previous.sha256")"
    cat > "$ab_case/updates/20261202T100001Z/session.meta" <<META
schema_version=1
created_at=2026-12-02T10:00:01Z
from_version=v0.11.0
to_version=v0.11.1
previous_binary=proxyctl.previous
previous_binary_sha256=$new_real_sha
previous_sidecar=proxyctl.previous.sha256
previous_sidecar_sha256=$old_side_a
config_snapshot=config-snapshot.tar.gz
status=success
META
    chmod 0600 "$ab_case/updates/20261202T100001Z/session.meta"

    cp "$new_real_111" "$ab_case/bin/proxyctl"
    chmod 0755 "$ab_case/bin/proxyctl"
    printf '%s\n' "$new_real_111_sha" > "$ab_case/bin/proxyctl.sha256"
    printf 'MODIFIED_BEFORE_PATH_A\n' > /etc/singbox-sub-manager/nodes.conf

    set +e
    PATH="$ab_case/fakebin:$PATH" \
    PROXYCTL_BIN="$ab_case/bin/proxyctl" \
    UPDATES_DIR="$ab_case/updates" \
    INSTALL_JSON="/etc/singbox-sub-manager/install.json" \
    TOKEN_FILE="/var/lib/singbox-sub-manager/token" \
    NODES_CONF="/etc/singbox-sub-manager/nodes.conf" \
    REALITY_STATE_DIR="/var/lib/proxyctl-reality" \
    REALITY_CONFIG_DIR="/etc/proxyctl-reality" \
    REALITY_UNIT_FILE="/etc/systemd/system/proxyctl-reality.service" \
    REALITY_BIN_DIR="/usr/local/lib/proxyctl-reality" \
    REALITY_TXN_DIR="/var/lib/proxyctl-reality-txn" \
    REALITY_TOMB_GLOB="/var/lib/.proxyctl-reality-txn.tomb-*" \
    bash -c '
      set -euo pipefail
      # shellcheck source=/dev/null
      source "$1"
      installer_preflight() {
        acquire_installer_lock
        require_no_publish_txn
        require_subscription_center_role || exit 1
      }
      cmd_rollback --to 20261202T100001Z
    ' _ "$HARNESS" > "$ab_case/pa.out" 2> "$ab_case/pa.err"
    local rpa_rc=$?
    set -e
    if [[ "$rpa_rc" -ne 0 || "$(sha256_file_test "$ab_case/bin/proxyctl")" != "$new_real_sha" || "$(tr -d '[:space:]' < "$ab_case/bin/proxyctl.sha256")" != "$new_real_sha" || "$(cat /etc/singbox-sub-manager/nodes.conf)" != "Node1|1.2.3.4|443|pass|obfs|example.com" ]]; then
      fail "real Path A cohost 8443 rollback failed (rc=$rpa_rc err=$(cat "$ab_case/pa.err"))"
      status=1
    fi

    # Path B: live = real v0.10.2, real valid archive, SAME 8443 Reality instance ->
    # v0.10.2 legacy restore must refuse on Reality guard, abort rollback, keep v0.10.2 & nodes.conf!
    cp "$ab_case/updates/20261202T100001Z/config-snapshot.tar.gz" "$ab_case/updates/20261202T100002Z/config-snapshot.tar.gz"
    chmod 0600 "$ab_case/updates/20261202T100002Z/config-snapshot.tar.gz"
    cp "$new_real" "$ab_case/updates/20261202T100002Z/proxyctl.previous"
    printf '%s\n' "$new_real_sha" > "$ab_case/updates/20261202T100002Z/proxyctl.previous.sha256"
    chmod 0600 "$ab_case/updates/20261202T100002Z/proxyctl.previous" "$ab_case/updates/20261202T100002Z/proxyctl.previous.sha256"
    local new_side_b
    new_side_b="$(sha256_file_test "$ab_case/updates/20261202T100002Z/proxyctl.previous.sha256")"
    cat > "$ab_case/updates/20261202T100002Z/session.meta" <<META
schema_version=1
created_at=2026-12-02T10:00:02Z
from_version=v0.11.0
to_version=v0.10.2
previous_binary=proxyctl.previous
previous_binary_sha256=$new_real_sha
previous_sidecar=proxyctl.previous.sha256
previous_sidecar_sha256=$new_side_b
config_snapshot=config-snapshot.tar.gz
status=success
META
    chmod 0600 "$ab_case/updates/20261202T100002Z/session.meta"
    cp "$old_real" "$ab_case/bin/proxyctl"
    chmod 0755 "$ab_case/bin/proxyctl"
    printf '%s\n' "$old_real_sha" > "$ab_case/bin/proxyctl.sha256"
    printf 'MODIFIED_BEFORE_PATH_B\n' > /etc/singbox-sub-manager/nodes.conf

    set +e
    PATH="$ab_case/fakebin:$PATH" \
    PROXYCTL_BIN="$ab_case/bin/proxyctl" \
    UPDATES_DIR="$ab_case/updates" \
    INSTALL_JSON="/etc/singbox-sub-manager/install.json" \
    TOKEN_FILE="/var/lib/singbox-sub-manager/token" \
    NODES_CONF="/etc/singbox-sub-manager/nodes.conf" \
    REALITY_STATE_DIR="/var/lib/proxyctl-reality" \
    REALITY_CONFIG_DIR="/etc/proxyctl-reality" \
    REALITY_UNIT_FILE="/etc/systemd/system/proxyctl-reality.service" \
    REALITY_BIN_DIR="/usr/local/lib/proxyctl-reality" \
    REALITY_TXN_DIR="/var/lib/proxyctl-reality-txn" \
    REALITY_TOMB_GLOB="/var/lib/.proxyctl-reality-txn.tomb-*" \
    bash -c '
      set -euo pipefail
      # shellcheck source=/dev/null
      source "$1"
      installer_preflight() {
        acquire_installer_lock
        require_no_publish_txn
        require_subscription_center_role || exit 1
      }
      cmd_rollback --to 20261202T100002Z
    ' _ "$HARNESS" > "$ab_case/pb.out" 2> "$ab_case/pb.err"
    local rpb_rc=$?
    set -e
    if [[ "$rpb_rc" -eq 0 || "$(sha256_file_test "$ab_case/bin/proxyctl")" != "$old_real_sha" || "$(tr -d '[:space:]' < "$ab_case/bin/proxyctl.sha256")" != "$old_real_sha" || "$(cat /etc/singbox-sub-manager/nodes.conf)" != "MODIFIED_BEFORE_PATH_B" ]] \
       || ! grep -q "Restoring the configuration from the session snapshot failed" "$ab_case/pb.err" \
       || ! grep -qi "reality" "$ab_case/pb.err"; then
      fail "real Path B cohost 8443 legacy refusal failed (rc=$rpb_rc err=$(cat "$ab_case/pb.err"))"
      status=1
    fi

    # Clean up listener & Reality fixture and restore baseline nodes.conf for mid-write tests
    kill -KILL "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
    rm -rf /var/lib/proxyctl-reality
    printf 'Node1|1.2.3.4|443|pass|obfs|example.com\n' > /etc/singbox-sub-manager/nodes.conf

    # 3. Real pure-center mid-write restore cancel (SIGTERM) AND timeout
    cp /etc/singbox-sub-manager/nodes.conf "$CASE_DIR/exp_nodes.conf"
    cp /etc/singbox-sub-manager/config.env "$CASE_DIR/exp_config.env"
    cp /etc/singbox-sub-manager/install.json "$CASE_DIR/exp_install.json"
    cp /etc/caddy/Caddyfile "$CASE_DIR/exp_Caddyfile"
    local bin_kind="new" m_mode
    for m_mode in term timeout; do
        local start_bin="$new_real" start_sha="$new_real_sha"
        local target_bin="$new_real_111" target_sha="$new_real_111_sha"
        local r_case="$CASE_DIR/real-midwrite-${bin_kind}-${m_mode}"
        mkdir -p "$r_case/bin" "$r_case/updates" "$r_case/fakebin"
        rm -rf /var/lib/singbox-sub-manager/restore-snapshots/*
        local rfifo="$r_case/wrote.fifo" rpidf="$r_case/svc.pid" rsleepf="$r_case/sleep.pid"
        mkfifo "$rfifo"

        # Fake systemctl that blocks AFTER real proxyctl restore has written
        # all target files and saved the restore-snapshots preimage.
        cat > "$r_case/fakebin/systemctl" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$\$" > "$rpidf"
sleep 30 &
printf '%s\n' "\$!" > "$rsleepf"
echo wrote > "$rfifo"
wait \$!
exit 0
EOF
        chmod +x "$r_case/fakebin/systemctl"

        cp "$start_bin" "$r_case/bin/proxyctl"
        chmod 0755 "$r_case/bin/proxyctl"
        printf '%s\n' "$start_sha" > "$r_case/bin/proxyctl.sha256"
        NEW_BINARY="$target_bin"
        NEW_SHA="$target_sha"
        export NEW_BINARY NEW_SHA

        local rt_sec=30
        [[ "$m_mode" == "timeout" ]] && rt_sec=1

        set +e
        PATH="$r_case/fakebin:$PATH" \
        PROXYCTL_BIN="$r_case/bin/proxyctl" \
        UPDATES_DIR="$r_case/updates" \
        INSTALL_JSON="/etc/singbox-sub-manager/install.json" \
        CADDYFILE_PATH="/etc/caddy/Caddyfile" \
        LEGACY_SINGBOX_CONF="/etc/sing-box/config.json" \
        LEGACY_SINGBOX_UNIT="/etc/systemd/system/sing-box.service" \
        TOKEN_FILE="/var/lib/singbox-sub-manager/token" \
        NODES_CONF="/etc/singbox-sub-manager/nodes.conf" \
        RESTORE_TIMEOUT="$rt_sec" \
        bash -c '
          set -euo pipefail
          # shellcheck source=/dev/null
          source "$1"
          eval "$2"
          run_proxyctl_health() { return 1; }
          installer_preflight() {
            acquire_installer_lock
            require_no_publish_txn
            require_subscription_center_role || exit 1
          }
          cmd_update
        ' _ "$HARNESS" "$(stub_downloader)" > "$r_case/out" 2> "$r_case/err" &
        local mpid=$!

        if ! timeout 15 head -n 1 "$rfifo" >/dev/null 2>&1; then
          kill -KILL "$mpid" 2>/dev/null || true
          wait "$mpid" 2>/dev/null || true
          fail "real-${bin_kind}-${m_mode} timed out waiting for restore handshake (err=$(cat "$r_case/err"))"
          status=1
          continue
        fi
        if [[ "$m_mode" == "term" ]]; then
          kill -TERM "$mpid" 2>/dev/null || true
        fi
        wait "$mpid"
        local mrc=$?
        set -e

        # (1) Entire process tree dead & reaped (proxyctl, systemctl, AND sleep grandchild)
        local spid slpid
        spid="$(cat "$rpidf" 2>/dev/null || true)"
        slpid="$(cat "$rsleepf" 2>/dev/null || true)"
        if [[ -n "$spid" ]] && kill -0 "$spid" 2>/dev/null; then
          kill -KILL "$spid" 2>/dev/null || true
          fail "real-${bin_kind}-${m_mode} systemctl child survived"
          status=1
        fi
        if [[ -n "$slpid" ]] && kill -0 "$slpid" 2>/dev/null; then
          kill -KILL "$slpid" 2>/dev/null || true
          fail "real-${bin_kind}-${m_mode} sleep grandchild survived"
          status=1
        fi
        if pgrep -f "$r_case/bin/proxyctl restore" >/dev/null 2>&1; then
          fail "real-${bin_kind}-${m_mode} proxyctl restore process survived"
          status=1
        fi
        # (2) L1, L2, L3 locks released
        local lf
        for lf in /run/lock/singbox-sub-manager.lock /run/lock/singbox-sub-manager-monitor.lock /run/lock/proxyctl-reality.lock; do
          if ! ( exec 6>"$lf"; flock -n 6 ); then
            fail "real-${bin_kind}-${m_mode} lock $lf still held"
            status=1
          fi
        done
        # (3) Live binary AND sidecar unchanged (distinct from start_sha!)
        [[ "$(sha256_file_test "$r_case/bin/proxyctl")" == "$target_sha" ]] || { fail "real-${bin_kind}-${m_mode} live binary reverted"; status=1; }
        [[ "$(tr -d '[:space:]' < "$r_case/bin/proxyctl.sha256")" == "$target_sha" ]] || { fail "real-${bin_kind}-${m_mode} live sidecar reverted"; status=1; }
        # (4) Exit 5, session status=rollback_failed, restore-snapshots preimage preserved
        [[ "$mrc" -eq 5 ]] || { fail "real-${bin_kind}-${m_mode} exited $mrc, want 5"; status=1; }
        local rsess
        rsess="$(find "$r_case/updates" -mindepth 1 -maxdepth 1 -type d | sort | tail -1)"
        [[ -n "$rsess" && "$(meta_value "$rsess/session.meta" status)" == "rollback_failed" ]] || { fail "real-${bin_kind}-${m_mode} session status not rollback_failed"; status=1; }
        local pre_dir
        pre_dir="$(find /var/lib/singbox-sub-manager/restore-snapshots -mindepth 1 -maxdepth 1 -type d | head -1)"
        [[ -n "$pre_dir" && -f "$pre_dir/snapshot.json" ]] || { fail "real-${bin_kind}-${m_mode} restore-snapshots preimage missing"; status=1; }
        # (5) All restored target files match exact untruncated full bytes (cmp -s)
        cmp -s /etc/singbox-sub-manager/nodes.conf "$CASE_DIR/exp_nodes.conf" || { fail "real-${bin_kind}-${m_mode} nodes.conf byte mismatch"; status=1; }
        cmp -s /etc/singbox-sub-manager/config.env "$CASE_DIR/exp_config.env" || { fail "real-${bin_kind}-${m_mode} config.env byte mismatch"; status=1; }
        cmp -s /etc/singbox-sub-manager/install.json "$CASE_DIR/exp_install.json" || { fail "real-${bin_kind}-${m_mode} install.json byte mismatch"; status=1; }
        cmp -s /etc/caddy/Caddyfile "$CASE_DIR/exp_Caddyfile" || { fail "real-${bin_kind}-${m_mode} Caddyfile byte mismatch"; status=1; }
      done
  fi
  return "$status"
}

# --- Milestone 2 (v0.12): pure center update/rollback gates & empty-center E2E

test_install_update_health_gate_pure_center_json() {
  local status=0

  run_prod_health_update() {
    local name="$1" h_rc="$2" h_json="$3" h_delay="${4:-}"
    new_case "$name"
    write_new_release
    FAKE_HEALTH_RC="$h_rc"
    FAKE_HEALTH_JSON="$h_json"
    FAKE_HEALTH_DELAY="$h_delay"
    HEALTH_TIMEOUT=2
    export FAKE_HEALTH_RC FAKE_HEALTH_JSON FAKE_HEALTH_DELAY HEALTH_TIMEOUT
    set +e
    (
      set -euo pipefail
      # shellcheck source=/dev/null
      source "$HARNESS"
      eval "$(stub_downloader)"
      # Use production run_proxyctl_health directly (do NOT stub it).
      cmd_update
    ) > "$CASE_DIR/stdout" 2> "$CASE_DIR/stderr"
    UPDATE_STATUS=$?
    set -e
  }

  local ok_json='{"status":"healthy","checks":[{"id":"service.caddy","status":"pass"},{"id":"https.caddy","status":"pass"}]}'
  local empty_warn_json='{"status":"degraded","checks":[{"id":"service.caddy","status":"pass"},{"id":"https.caddy","status":"pass"},{"id":"subscription.clash","status":"warn","code":"uninitialized_subscription"},{"id":"subscription.sr","status":"warn","code":"uninitialized_subscription"},{"id":"http.subscription","status":"warn","code":"uninitialized_subscription"}]}'
  local mixed_warn_json='{"status":"degraded","checks":[{"id":"service.caddy","status":"pass"},{"id":"subscription.clash","status":"warn","code":"uninitialized_subscription"},{"id":"tls.expiry","status":"warn"}]}'
  local empty_checks_json='{"status":"degraded","checks":[]}'

  # 1. Exit 0 passes
  run_prod_health_update "m2-health-exit0" 0 "$ok_json"
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "exit 0 health gate failed: $(cat "$CASE_DIR/stderr")"; status=1; }

  # 2. Exit 2 with ONLY uninitialized_subscription warns passes
  run_prod_health_update "m2-health-empty-center-warn" 2 "$empty_warn_json"
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "pure uninitialized_subscription warn should pass update: $(cat "$CASE_DIR/stderr")"; status=1; }

  # 3. Exit 2 with mixed other warn triggers auto-rollback
  run_prod_health_update "m2-health-mixed-warn" 2 "$mixed_warn_json"
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "mixed warn must trigger auto-rollback"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "mixed warn did not roll back binary"; status=1; }

  # 4. Exit 2 with empty output triggers auto-rollback
  run_prod_health_update "m2-health-empty-out" 2 ""
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "empty JSON output on exit 2 must trigger auto-rollback"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "empty JSON output did not roll back binary"; status=1; }

  # 5. Exit 2 with invalid JSON triggers auto-rollback
  run_prod_health_update "m2-health-bad-json" 2 "{not-valid-json"
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "invalid JSON on exit 2 must trigger auto-rollback"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "invalid JSON did not roll back binary"; status=1; }

  # 6. Exit 2 with empty checks array triggers auto-rollback
  run_prod_health_update "m2-health-empty-checks" 2 "$empty_checks_json"
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "empty checks array on exit 2 must trigger auto-rollback"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "empty checks array did not roll back binary"; status=1; }

  # 7. Health timeout triggers auto-rollback
  run_prod_health_update "m2-health-timeout" 0 "$ok_json" 5
  [[ "$UPDATE_STATUS" -ne 0 ]] || { fail "health check timeout must trigger auto-rollback"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "health timeout did not roll back binary"; status=1; }

  return "$status"
}

test_install_update_rejects_unmigrated_center_and_bad_snapshot_dry_run() {
  local status=0

  # 1. Missing mode=center
  new_case m2-unmigrated-mode
  write_new_release
  printf '{"domain":"sub.example.com","subscription_root":"%s","token_file":"%s"}\n' "$SUB_ROOT" "$TOKEN_FILE" > "$INSTALL_JSON"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "missing mode=center should reject update with exit 1 (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on unmigrated mode"; status=1; }

  # 2. Missing /.well-known/proxyctl-health in Caddyfile
  new_case m2-unmigrated-caddy
  write_new_release
  printf 'sub.example.com {\n  file_server\n}\n' > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "Caddyfile without health route should reject update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on missing health route"; status=1; }

  # 2b. Caddyfile with /.well-known/proxyctl-health ONLY in a comment -> rejected
  new_case m2-comment-only-health-route
  write_new_release
  printf 'sub.example.com {\n  # handle /.well-known/proxyctl-health {\n  #   respond "ok" 200\n  # }\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "Caddyfile with comment-only health route should reject update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on comment-only health route"; status=1; }

  # 2c. Caddyfile with non-route header directive containing health path -> rejected
  new_case m2-header-only-health-path
  write_new_release
  printf 'sub.example.com {\n  header X-Example /.well-known/proxyctl-health\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "Caddyfile with non-route header directive should reject update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on non-route header directive"; status=1; }

  # 2d. Caddyfile with multi-line quoted response body containing handle line -> rejected
  new_case m2-multiline-quoted-fake-route
  write_new_release
  printf 'sub.example.com {\n  respond /elsewhere "line1\nhandle /.well-known/proxyctl-health {\n" 200\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "Caddyfile with multi-line quoted fake route should reject update (got $UPDATE_STATUS)"; status=1; }

  # 2e. Caddyfile with quoted respond health route -> accepted
  new_case m2-quoted-respond-health-route
  write_new_release
  printf 'sub.example.com {\n  respond "/.well-known/proxyctl-health" "ok" 200\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "Caddyfile with quoted respond health route should pass update (got $UPDATE_STATUS err=$(cat "$CASE_DIR/stderr"))"; status=1; }

  # 2f. Caddyfile with multi-path named matcher @health -> accepted
  new_case m2-multipath-named-matcher
  write_new_release
  printf 'sub.example.com {\n  @health path /ready /.well-known/proxyctl-health\n  respond @health "ok" 200\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "Caddyfile with multi-path @health matcher should pass update (got $UPDATE_STATUS err=$(cat "$CASE_DIR/stderr"))"; status=1; }

  # 2g. Mid-token backtick does not open a quote: real route after bare`word accepted, backtick body rejected
  new_case m2-midtoken-backtick-real-route
  write_new_release
  printf 'sub.example.com {\n  respond /elsewhere bare`word 200\n  handle /.well-known/proxyctl-health {\n    respond "ok" 200\n  }\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 0 ]] || { fail "Caddyfile with mid-token backtick before real health route should pass update (got $UPDATE_STATUS)"; status=1; }

  new_case m2-midtoken-backtick-fake-route
  write_new_release
  printf 'sub.example.com {\n  respond /elsewhere bare`word `\nhandle /.well-known/proxyctl-health {\n` 200\n  root * %s\n  file_server\n}\n' "$SUB_ROOT" > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "Caddyfile with mid-token backtick + backtick multiline fake route should reject update (got $UPDATE_STATUS)"; status=1; }

  new_case m2-adjacent-quote-backtick-fake-route
  write_new_release
  printf 'sub.example.com {\n  header X-Test "foo"`\nhandle /.well-known/proxyctl-health {\n`\n  respond "site"\n}\n' > "$CADDYFILE_PATH"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "Caddyfile with adjacent closed quote + backtick multiline fake route should reject update (got $UPDATE_STATUS)"; status=1; }

  # 3. Residual legacy /etc/sing-box/config.json or sing-box.service
  new_case m2-legacy-singbox-conf
  write_new_release
  mkdir -p "$(dirname "$LEGACY_SINGBOX_CONF")"
  printf '{}\n' > "$LEGACY_SINGBOX_CONF"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "legacy sing-box config should reject update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$CASE_DIR/stderr")" == *"systemctl disable --now sing-box"* ]] || { fail "missing migration cleanup hint"; status=1; }

  new_case m2-legacy-singbox-unit
  write_new_release
  mkdir -p "$(dirname "$LEGACY_SINGBOX_UNIT")"
  printf '[Unit]\n' > "$LEGACY_SINGBOX_UNIT"
  run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "legacy sing-box unit should reject update (got $UPDATE_STATUS)"; status=1; }

  # 4. Snapshot fails restore --dry-run (old binary) -> abort before touching live binary
  new_case m2-bad-snapshot-dry-run
  write_new_release
  FAKE_DRY_RUN_RESTORE=fail run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "failed snapshot --dry-run must abort update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified after failed snapshot --dry-run"; status=1; }
  grep -q '^old restore-dry-run ' "$FAKE_LOG" || { fail "update did not run restore --dry-run on pre-upgrade snapshot"; status=1; }

  # 4b. Candidate binary fails restore --dry-run even when old binary passes -> abort before replacing live binary
  new_case m2-cand-bad-snapshot-dry-run
  write_new_release
  FAKE_DRY_RUN_RESTORE=ok FAKE_NEW_DRY_RUN_RESTORE=fail run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "candidate failed snapshot --dry-run must abort update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified after candidate failed snapshot --dry-run"; status=1; }
  grep -q '^new restore-dry-run ' "$FAKE_LOG" || { fail "update did not run candidate restore --dry-run on pre-upgrade snapshot"; status=1; }

  # 5. Snapshot restore --dry-run timeout -> abort before touching live binary
  new_case m2-timeout-snapshot-dry-run
  write_new_release
  PROBE_TIMEOUT=1 FAKE_DRY_RUN_RESTORE=hang run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "timed-out snapshot --dry-run must abort update (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified after timed-out snapshot --dry-run"; status=1; }

  return "$status"
}

test_install_update_and_rollback_reject_pre_pure_center_binary() {
  local status=0

  # 1. update rejects target_tag < v0.11.0 (v0.10.2 and v0.10.9)
  local old_ver
  for old_ver in v0.10.2 v0.10.9; do
    new_case "m2-update-reject-old-tag-$old_ver"
    FAKE_NEW_VERSION="$old_ver" write_new_release
    FAKE_TAG="$old_ver" run_update
    [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "update to $old_ver on pure center must fail (got $UPDATE_STATUS)"; status=1; }
    [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on rejected old tag $old_ver"; status=1; }
  done

  # 2. update rejects target_tag=v0.11.1 whose downloaded binary actually reports v0.10.9
  new_case m2-update-reject-spoofed-cand-ver
  FAKE_NEW_VERSION="v0.10.9" write_new_release
  FAKE_TAG="v0.11.1" run_update
  [[ "$UPDATE_STATUS" -eq 1 ]] || { fail "update with v0.10.9 candidate binary must fail even when tag=v0.11.1 (got $UPDATE_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on spoofed candidate binary version"; status=1; }

  # 3. rollback on pure center rejects staged v0.10.9 binary (via from_version) without running show or restore
  new_case m2-rollback-reject-v0109
  local old_v0109="$CASE_DIR/v0109-bin"
  make_fake_proxyctl "$old_v0109" "v0.10.9" old
  local old_sha side_sha sess="$UPDATES_DIR/20261203T000001Z"
  old_sha="$(sha256_file_test "$old_v0109")"
  mkdir -p "$sess"
  cp "$old_v0109" "$sess/proxyctl.previous"
  printf '%s\n' "$old_sha" > "$sess/proxyctl.previous.sha256"
  chmod 0600 "$sess/proxyctl.previous" "$sess/proxyctl.previous.sha256"
  side_sha="$(sha256_file_test "$sess/proxyctl.previous.sha256")"
  printf 'fake-archive\n' > "$sess/config-snapshot.tar.gz"
  cat > "$sess/session.meta" <<META
schema_version=1
created_at=2026-12-03T00:00:01Z
from_version=v0.10.9
to_version=v0.11.0
previous_binary=proxyctl.previous
previous_binary_sha256=$old_sha
previous_sidecar=proxyctl.previous.sha256
previous_sidecar_sha256=$side_sha
config_snapshot=config-snapshot.tar.gz
status=success
META
  chmod 0600 "$sess/session.meta"

  : > "$FAKE_LOG"
  run_rollback --to 20261203T000001Z
  [[ "$ROLLBACK_STATUS" -eq 1 ]] || { fail "pure center rollback to v0.10.9 must fail (got $ROLLBACK_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on rejected v0.10.9 rollback"; status=1; }
  ! grep -q 'node service show' "$FAKE_LOG" || { fail "show must not run when rollback version < v0.11.0"; status=1; }
  ! grep -q 'restore ' "$FAKE_LOG" || { fail "restore must not run when rollback version < v0.11.0"; status=1; }

  # 3b. PURE_CENTER_MIN_VERSION=v0.10.0 in env must NOT lower the readonly floor
  grep -qx 'readonly PURE_CENTER_MIN_VERSION="v0.11.0"' "$REPO_ROOT/install-proxy.sh" || { fail "install-proxy.sh must declare readonly PURE_CENTER_MIN_VERSION=\"v0.11.0\""; status=1; }
  : > "$FAKE_LOG"
  PURE_CENTER_MIN_VERSION="v0.10.0" run_rollback --to 20261203T000001Z
  [[ "$ROLLBACK_STATUS" -eq 1 ]] || { fail "PURE_CENTER_MIN_VERSION env override must not allow v0.10.9 rollback (got $ROLLBACK_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified when PURE_CENTER_MIN_VERSION env override attempted"; status=1; }

  # 4. rollback rejects cand_tmp version v0.10.9 even when session.meta from_version=unknown
  local sess2="$UPDATES_DIR/20261203T000002Z"
  mkdir -p "$sess2"
  cp "$old_v0109" "$sess2/proxyctl.previous"
  printf '%s\n' "$old_sha" > "$sess2/proxyctl.previous.sha256"
  chmod 0600 "$sess2/proxyctl.previous" "$sess2/proxyctl.previous.sha256"
  printf 'fake-archive\n' > "$sess2/config-snapshot.tar.gz"
  cat > "$sess2/session.meta" <<META
schema_version=1
created_at=2026-12-03T00:00:02Z
from_version=unknown
to_version=v0.11.0
previous_binary=proxyctl.previous
previous_binary_sha256=$old_sha
previous_sidecar=proxyctl.previous.sha256
previous_sidecar_sha256=$side_sha
config_snapshot=config-snapshot.tar.gz
status=success
META
  chmod 0600 "$sess2/session.meta"

  : > "$FAKE_LOG"
  run_rollback --to 20261203T000002Z
  [[ "$ROLLBACK_STATUS" -eq 1 ]] || { fail "rollback with from_version=unknown and v0.10.9 cand_tmp must fail (got $ROLLBACK_STATUS)"; status=1; }
  [[ "$(cat "$PROXYCTL_BIN")" == "$OLD_BINARY_TEXT" ]] || { fail "live binary modified on unknown-from_version v0.10.9 rollback"; status=1; }
  ! grep -q 'node service show' "$FAKE_LOG" || { fail "show must not run when cand_tmp version < v0.11.0"; status=1; }
  ! grep -q 'restore ' "$FAKE_LOG" || { fail "restore must not run when cand_tmp version < v0.11.0"; status=1; }

  return "$status"
}

test_end_to_end_empty_center_lifecycle() {
  local status=0
  new_case m2-empty-center-e2e

  # Always verify offline empty-center update gate in unprivileged mode.
  write_new_release
  local empty_warn_json
  # shellcheck disable=SC2089
  empty_warn_json='{"status":"degraded","checks":[{"id":"service.caddy","status":"pass"},{"id":"port.tcp443","status":"pass"},{"id":"port.tcp80","status":"pass"},{"id":"https.caddy","status":"pass"},{"id":"subscription.token","status":"pass"},{"id":"subscription.clash","status":"warn","code":"uninitialized_subscription"},{"id":"subscription.sr","status":"warn","code":"uninitialized_subscription"},{"id":"http.subscription","status":"warn","code":"uninitialized_subscription"}]}'
  FAKE_HEALTH_RC=2
  FAKE_HEALTH_JSON="$empty_warn_json"
  HEALTH_TIMEOUT=5
  # shellcheck disable=SC2090
  export FAKE_HEALTH_RC FAKE_HEALTH_JSON HEALTH_TIMEOUT
  set +e
  (
    set -euo pipefail
    # shellcheck source=/dev/null
    source "$HARNESS"
    eval "$(stub_downloader)"
    cmd_update
  ) > "$CASE_DIR/e2e_update.out" 2> "$CASE_DIR/e2e_update.err"
  local rc=$?
  set -e
  [[ "$rc" -eq 0 ]] || { fail "empty center update failed: $(cat "$CASE_DIR/e2e_update.err")"; status=1; }

  # Default CI (unprivileged) real proxyctl node add + merge + subscription artifact check.
  if command -v go >/dev/null 2>&1; then
    local real_bin="$CASE_DIR/proxyctl-real"
    (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.11.0" -o "$real_bin" ./cmd/proxyctl)
    "$real_bin" node add --nodes "$NODES_CONF" --name first-node --type hysteria2 --server 1.2.3.4 --port 443 --password pw1 --obfs-password obfs1 --sni example.com >/dev/null
    local tok_val out_dir
    tok_val="$(tr -d '[:space:]' < "$TOKEN_FILE")"
    out_dir="$SUB_ROOT/$tok_val"
    mkdir -p "$out_dir"
    "$real_bin" merge --nodes "$NODES_CONF" --output "$out_dir" >/dev/null
    [[ -s "$out_dir/clash.yaml" && -s "$out_dir/sr.txt" ]] || { fail "first node merge did not produce clash.yaml and sr.txt"; status=1; }
    set +e
    (
      set -euo pipefail
      # shellcheck source=/dev/null
      source "$HARNESS"
      nodes_conf_has_enabled_nodes "$NODES_CONF"
    )
    rc=$?
    set -e
    [[ "$rc" -eq 0 ]] || { fail "nodes_conf_has_enabled_nodes should return 0 after first node added"; status=1; }
  fi

  # Real-FS throwaway-container §8.2 loop:
  #   real install-proxy.sh --domain sub.example.com
  #   -> real proxyctl health --json (exit 2, only uninitialized_subscription warns)
  #   -> real cmd_update (v0.11.0 -> v0.11.1 with real backup + candidate dry-run + real health gate)
  #   -> real proxyctl node add --publish
  #   -> real proxyctl health --json (exit 0, all checks pass)
  if [[ "${PROXYCTL_REAL_FS_TESTS:-0}" == "1" && "$(id -u)" -eq 0 ]] && command -v go >/dev/null 2>&1; then
    local e2e="$CASE_DIR/real-e2e"
    mkdir -p "$e2e/bin" "$e2e/rel" "$e2e/certs" "$e2e/updates"

    local bin_120="$e2e/rel/proxyctl-120" bin_121="$e2e/rel/proxyctl-121"
    (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.11.0" -o "$bin_120" ./cmd/proxyctl)
    (cd "$REPO_ROOT" && go build -ldflags="-X main.Version=v0.11.1" -o "$bin_121" ./cmd/proxyctl)
    local sha_120 sha_121 arch_name asset_name
    sha_120="$(sha256_file_test "$bin_120")"
    sha_121="$(sha256_file_test "$bin_121")"
    case "$(uname -m)" in
      x86_64|amd64) arch_name="amd64" ;;
      aarch64|arm64) arch_name="arm64" ;;
      *) arch_name="amd64" ;;
    esac
    asset_name="proxyctl-linux-${arch_name}"
    printf '%s  %s\n' "$sha_120" "$asset_name" > "$e2e/rel/checksums-120.txt"

    # Self-signed TLS certificate for sub.example.com (valid 90 days so tls.cert passes)
    openssl req -x509 -newkey rsa:2048 -nodes \
      -keyout "$e2e/certs/key.pem" -out "$e2e/certs/cert.pem" \
      -days 90 -subj "/CN=sub.example.com" \
      -addext "subjectAltName=DNS:sub.example.com" >/dev/null 2>&1

    local hosts_backup="$e2e/hosts.bak"
    cp /etc/hosts "$hosts_backup"
    if ! grep -qE '[[:space:]]sub\.example\.com([[:space:]]|$)' /etc/hosts; then
      printf '127.0.0.1 sub.example.com\n' >> /etc/hosts
    fi

    # Clean real-FS state before fresh install
    if ! id -u caddy >/dev/null 2>&1; then
      useradd -r -M -s /usr/sbin/nologin caddy
    fi
    rm -rf /etc/singbox-sub-manager /var/lib/singbox-sub-manager /var/www/proxy-sub /etc/caddy/Caddyfile /etc/sing-box/config.json /etc/systemd/system/sing-box.service /usr/local/bin/proxyctl /usr/local/bin/proxyctl.sha256
    mkdir -p /etc/caddy /etc/systemd/system /etc/sysctl.d /run/lock

    # Local HTTPS (443) + HTTP (80) server started when install-proxy.sh enables caddy
    cat > "$e2e/caddy_server.py" <<'PY'
import http.server, os, socket, ssl, sys, threading

cert_file, key_file, sub_root, ready_file = sys.argv[1:5]

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        pass
    def do_GET(self):
        if self.path == "/.well-known/proxyctl-health":
            body = b"ok"
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        rel = self.path.lstrip("/")
        target = os.path.normpath(os.path.join(sub_root, rel))
        if not target.startswith(os.path.normpath(sub_root) + os.sep) or not os.path.isfile(target):
            self.send_response(404)
            self.end_headers()
            return
        with open(target, "rb") as f:
            data = f.read()
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

s80 = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
s80.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s80.bind(("127.0.0.1", 80))
s80.listen(5)

def accept80():
    while True:
        try:
            conn, _ = s80.accept()
            conn.close()
        except OSError:
            break

t80 = threading.Thread(target=accept80, daemon=True)
t80.start()

httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 443), Handler)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(certfile=cert_file, keyfile=key_file)
httpd.socket = ctx.wrap_socket(httpd.socket, server_side=True)
with open(ready_file, "w") as f:
    f.write("ready\n")
httpd.serve_forever()
PY

    local real_curl
    real_curl="$(command -v curl)"

    cat > "$e2e/bin/apt-get" <<'SH'
#!/usr/bin/env bash
exit 0
SH
    cat > "$e2e/bin/ufw" <<'SH'
#!/usr/bin/env bash
exit 0
SH
    cat > "$e2e/bin/sysctl" <<'SH'
#!/usr/bin/env bash
exit 0
SH
    cat > "$e2e/bin/caddy" <<'SH'
#!/usr/bin/env bash
exit 0
SH
    cat > "$e2e/bin/gpg" <<'SH'
#!/usr/bin/env bash
out=""
prev=""
for a in "$@"; do
  if [[ "$a" == "--show-keys" ]]; then
    printf 'fpr:::::::::2F5C3BE9886ACD2913299EFBABA1F9B8875A6661:\n'
    exit 0
  fi
  if [[ "$prev" == "--output" ]]; then
    out="$a"
  fi
  prev="$a"
done
if [[ -n "$out" ]]; then
  printf 'dummy-keyring\n' > "$out"
fi
exit 0
SH
    cat > "$e2e/bin/systemctl" <<SH
#!/usr/bin/env bash
case "\${1:-} \${2:-} \${3:-}" in
  "is-active --quiet caddy")
    [[ -f "$e2e/caddy.pid" ]] && kill -0 "\$(cat "$e2e/caddy.pid")" 2>/dev/null
    exit \$?
    ;;
  "is-active caddy"*)
    if [[ -f "$e2e/caddy.pid" ]] && kill -0 "\$(cat "$e2e/caddy.pid")" 2>/dev/null; then
      printf 'active\n'
      exit 0
    fi
    printf 'inactive\n'
    exit 3
    ;;
  "enable --now caddy")
    if [[ ! -f "$e2e/caddy.pid" ]]; then
      python3 "$e2e/caddy_server.py" "$e2e/certs/cert.pem" "$e2e/certs/key.pem" "/var/www/proxy-sub" "$e2e/caddy.ready" >/dev/null 2>&1 7>&- 8>&- 9>&- &
      printf '%s\n' "\$!" > "$e2e/caddy.pid"
      for _ in \$(seq 1 50); do
        [[ -f "$e2e/caddy.ready" ]] && break
        sleep 0.05
      done
    fi
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
SH
    cat > "$e2e/bin/curl" <<SH
#!/usr/bin/env bash
out=""
url=""
prev=""
for a in "\$@"; do
  if [[ "\$prev" == "-o" ]]; then
    out="\$a"
  fi
  case "\$a" in
    http://*|https://*) url="\$a" ;;
  esac
  prev="\$a"
done
case "\$url" in
  *releases/download/v0.11.0/$asset_name)
    cp "$bin_120" "\$out"
    exit 0
    ;;
  *releases/download/v0.11.0/checksums.txt)
    cp "$e2e/rel/checksums-120.txt" "\$out"
    exit 0
    ;;
  *caddy/stable/gpg.key*)
    printf 'dummy-key\n' > "\$out"
    exit 0
    ;;
  *caddy/stable/debian.deb.txt*)
    printf 'deb [signed-by=/usr/share/keyrings/caddy-stable-archive-keyring.gpg] https://dl.cloudsmith.io/public/caddy/stable/deb/debian any-version main\n' > "\$out"
    exit 0
    ;;
esac
exec "$real_curl" "\$@"
SH
    chmod +x "$e2e/bin/"*

    # Step 1: Real install-proxy.sh --domain sub.example.com (unset new_case path overrides)
    set +e
    env -u PROXYCTL_BIN -u UPDATES_DIR -u BACKUPS_DIR -u LOCK_FILE -u LOCK2_FILE \
      -u REALITY_LOCK_FILE -u HY2_LOCK_FILE -u REALITY_STATE_DIR -u REALITY_CONFIG_DIR -u REALITY_UNIT_FILE \
      -u REALITY_BIN_DIR -u REALITY_TXN_DIR -u REALITY_TOMB_GLOB \
      -u HY2_STATE_DIR -u HY2_CONFIG_DIR -u HY2_UNIT_FILE -u HY2_BIN_DIR -u HY2_TXN_DIR -u HY2_TOMB_GLOB \
      -u PUBLISH_TXN_DIR \
      -u PUBLISH_TOMB_GLOB -u INSTALL_JSON -u CADDYFILE_PATH -u LEGACY_SINGBOX_CONF \
      -u LEGACY_SINGBOX_UNIT -u TOKEN_FILE -u NODES_CONF -u SUB_ROOT -u PROXYCTL_REPOSITORY \
      PROXYCTL_VERSION="v0.11.0" PATH="$e2e/bin:$PATH" SSL_CERT_FILE="$e2e/certs/cert.pem" \
      bash "$REPO_ROOT/install-proxy.sh" --domain sub.example.com > "$e2e/install.out" 2> "$e2e/install.err"
    local inst_rc=$?
    set -e
    if [[ "$inst_rc" -ne 0 ]]; then
      fail "real install-proxy.sh --domain sub.example.com failed (rc=$inst_rc err=$(cat "$e2e/install.err"))"
      status=1
    fi

    # Step 2: Real proxyctl health --json on empty center -> exit 2 + only uninitialized_subscription warns
    local h1_out="" h1_rc=0
    if [[ "$status" -eq 0 ]]; then
      set +e
      h1_out="$(PATH="$e2e/bin:$PATH" SSL_CERT_FILE="$e2e/certs/cert.pem" /usr/local/bin/proxyctl health --json 2>"$e2e/h1.err")"
      h1_rc=$?
      set -e
      if [[ "$h1_rc" -ne 2 ]] || ! python3 -c '
import json, sys
d = json.loads(sys.argv[1])
cs = {c["id"]: c for c in d.get("checks", [])}
for req in ("service.caddy", "port.tcp443", "port.tcp80", "https.caddy", "subscription.token"):
    assert cs.get(req, {}).get("status") == "pass", (req, cs.get(req))
for w in ("subscription.clash", "subscription.sr", "http.subscription"):
    assert cs.get(w, {}).get("status") == "warn" and cs.get(w, {}).get("code") == "uninitialized_subscription", (w, cs.get(w))
' "$h1_out"; then
        fail "real empty-center health --json unexpected (rc=$h1_rc out=$h1_out err=$(cat "$e2e/h1.err"))"
        status=1
      fi
    fi

    # Step 3: Real cmd_update (v0.11.0 -> v0.11.1) using production run_proxyctl_health on empty center
    if [[ "$status" -eq 0 ]]; then
      NEW_BINARY="$bin_121"
      NEW_SHA="$sha_121"
      export NEW_BINARY NEW_SHA
      set +e
      PATH="$e2e/bin:$PATH" \
      SSL_CERT_FILE="$e2e/certs/cert.pem" \
      LOCK_FILE="/run/lock/singbox-sub-manager.lock" \
      LOCK2_FILE="/run/lock/singbox-sub-manager-recovery.lock" \
      PROXYCTL_BIN="/usr/local/bin/proxyctl" \
      UPDATES_DIR="$e2e/updates" \
      INSTALL_JSON="/etc/singbox-sub-manager/install.json" \
      CADDYFILE_PATH="/etc/caddy/Caddyfile" \
      LEGACY_SINGBOX_CONF="/etc/sing-box/config.json" \
      LEGACY_SINGBOX_UNIT="/etc/systemd/system/sing-box.service" \
      TOKEN_FILE="/var/lib/singbox-sub-manager/token" \
      NODES_CONF="/etc/singbox-sub-manager/nodes.conf" \
      HEALTH_TIMEOUT=10 \
      bash -c '
        set -euo pipefail
        # shellcheck source=/dev/null
        source "$1"
        eval "$2"
        installer_preflight() {
          acquire_installer_lock
          require_no_publish_txn
          require_subscription_center_role || exit 1
        }
        cmd_update
      ' _ "$HARNESS" "$(stub_downloader)" > "$e2e/upd.out" 2> "$e2e/upd.err"
      local upd_rc=$?
      set -e
      if [[ "$upd_rc" -ne 0 || "$(/usr/local/bin/proxyctl version)" != "v0.11.1" ]]; then
        fail "real empty-center cmd_update v0.11.0->v0.11.1 failed (rc=$upd_rc ver=$(/usr/local/bin/proxyctl version 2>&1) err=$(cat "$e2e/upd.err"))"
        status=1
      fi
    fi

    # Step 4: Real proxyctl node add --publish (first publish)
    if [[ "$status" -eq 0 ]]; then
      set +e
      SSL_CERT_FILE="$e2e/certs/cert.pem" /usr/local/bin/proxyctl node add \
        --name first-node --type hysteria2 --server 1.2.3.4 --port 443 \
        --password pw1 --obfs-password obfs1 --sni example.com \
        --publish > "$e2e/add.out" 2> "$e2e/add.err"
      local add_rc=$?
      set -e
      if [[ "$add_rc" -ne 0 ]]; then
        fail "real proxyctl node add --publish failed (rc=$add_rc err=$(cat "$e2e/add.err"))"
        status=1
      fi
    fi

    # Step 5: Real proxyctl health --json after first publish -> exit 0, all checks pass
    if [[ "$status" -eq 0 ]]; then
      local h2_out="" h2_rc=0
      set +e
      h2_out="$(PATH="$e2e/bin:$PATH" SSL_CERT_FILE="$e2e/certs/cert.pem" /usr/local/bin/proxyctl health --json 2>"$e2e/h2.err")"
      h2_rc=$?
      set -e
      if [[ "$h2_rc" -ne 0 ]] || ! python3 -c '
import json, sys
d = json.loads(sys.argv[1])
assert d.get("status") == "healthy", d
cs = {c["id"]: c for c in d.get("checks", [])}
for req in ("service.caddy", "port.tcp443", "port.tcp80", "https.caddy", "subscription.token", "subscription.clash", "subscription.sr", "http.subscription"):
    assert cs.get(req, {}).get("status") == "pass", (req, cs.get(req))
' "$h2_out"; then
        fail "real post-publish health --json unexpected (rc=$h2_rc out=$h2_out err=$(cat "$e2e/h2.err"))"
        status=1
      fi
    fi

    # Cleanup background server and /etc/hosts
    if [[ -f "$e2e/caddy.pid" ]]; then
      kill "$(cat "$e2e/caddy.pid")" 2>/dev/null || true
      wait "$(cat "$e2e/caddy.pid")" 2>/dev/null || true
    fi
    cp "$hosts_backup" /etc/hosts
  fi

  return "$status"
}

run_case test_install_update_checksum_mismatch
run_case test_install_update_download_timeout
run_case test_install_update_sidecar_replaced_atomically
run_case test_install_update_success_retains_latest_rollback_session
run_case test_install_update_next_success_prunes_previous_session
run_case test_install_update_session_permissions_and_atomic_metadata
run_case test_install_update_healthcheck_failure_rolls_back_binary_sidecar_and_config
run_case test_install_update_staged_binary_checksum_mismatch_blocks_rollback
run_case test_install_update_old_binary_without_backup_restore_degrades_safely
run_case test_install_update_interrupt_preserves_staged_binary
run_case test_install_rollback_no_snapshot_errors
run_case test_install_rollback_config_only_reports_binary_unchanged
run_case test_install_rollback_restores_session_binary_and_config
run_case test_install_update_dispatches_before_domain_validation
run_case test_install_rollback_dispatches_to_cmd_rollback
run_case test_install_update_success_keeps_failed_sessions
run_case test_install_rollback_ignores_incomplete_sessions
run_case test_install_update_production_paths_carry_timeouts
run_case test_install_help_works_without_root
run_case test_update_and_rollback_publish_txn_and_pure_node_guards
run_case test_update_reality_show_gate_and_auto_rollback_exit5
run_case test_rollback_strict_five_step_enforcement
run_case test_rollback_signal_between_renames_keeps_matching_pair
run_case test_auto_rollback_mid_write_restore_cancel_and_timeout
run_case test_real_v0102_bidirectional_handoff
run_case test_install_update_health_gate_pure_center_json
run_case test_install_update_rejects_unmigrated_center_and_bad_snapshot_dry_run
run_case test_install_update_and_rollback_reject_pre_pure_center_binary
run_case test_end_to_end_empty_center_lifecycle

if [[ "$FAILED" -ne 0 ]]; then
  echo "$FAILED scenario(s) failed" >&2
  exit 1
fi
echo "All $PASSED update/rollback scenarios passed"
