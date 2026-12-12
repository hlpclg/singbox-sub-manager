#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2030,SC2031,SC2329
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf "$TEST_DIR"' EXIT

sha256_file_test() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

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
  printf '%s\n' 'PROBE_TIMEOUT="${PROBE_TIMEOUT:-10}"'
  printf '%s\n' 'L3_WAIT="${L3_WAIT:-5}"'
  printf '%s\n' 'L4_WAIT="${L4_WAIT:-5}"'
  printf '%s\n' 'SHOW_TIMEOUT="${SHOW_TIMEOUT:-5}"'
  printf '%s\n' 'ACTIVE_BG_PGID=""'
  printf '%s\n' 'ACTIVE_PGID_FILE=""'
  printf '%s\n' 'SIGNAL_SEEN=0'
  printf '%s\n' 'REALITY_BASELINE_SNAPSHOT=""'
  printf '%s\n' "REALITY_LOCK_FILE=\"\${REALITY_LOCK_FILE:-$TEST_DIR/l3.lock}\""
  printf '%s\n' "HY2_LOCK_FILE=\"\${HY2_LOCK_FILE:-$TEST_DIR/l4.lock}\""
  printf '%s\n' "REALITY_UNIT_FILE=\"\${REALITY_UNIT_FILE:-$TEST_DIR/reality.service}\""
  printf '%s\n' "REALITY_CONFIG_DIR=\"\${REALITY_CONFIG_DIR:-$TEST_DIR/reality-cfg}\""
  printf '%s\n' "REALITY_STATE_DIR=\"\${REALITY_STATE_DIR:-$TEST_DIR/reality-state}\""
  printf '%s\n' "REALITY_BIN_DIR=\"\${REALITY_BIN_DIR:-$TEST_DIR/reality-bin}\""
  printf '%s\n' "REALITY_TXN_DIR=\"\${REALITY_TXN_DIR:-$TEST_DIR/reality-txn}\""
  printf '%s\n' "REALITY_TOMB_GLOB=\"\${REALITY_TOMB_GLOB:-$TEST_DIR/reality-tomb-*}\""
  printf '%s\n' "HY2_UNIT_FILE=\"\${HY2_UNIT_FILE:-$TEST_DIR/hy2.service}\""
  printf '%s\n' "HY2_CONFIG_DIR=\"\${HY2_CONFIG_DIR:-$TEST_DIR/hy2-cfg}\""
  printf '%s\n' "HY2_STATE_DIR=\"\${HY2_STATE_DIR:-$TEST_DIR/hy2-state}\""
  printf '%s\n' "HY2_BIN_DIR=\"\${HY2_BIN_DIR:-$TEST_DIR/hy2-bin}\""
  printf '%s\n' "HY2_TXN_DIR=\"\${HY2_TXN_DIR:-$TEST_DIR/hy2-txn}\""
  printf '%s\n' "HY2_TOMB_GLOB=\"\${HY2_TOMB_GLOB:-$TEST_DIR/hy2-tomb-*}\""
  printf '%s\n' "PUBLISH_TXN_DIR=\"\${PUBLISH_TXN_DIR:-$TEST_DIR/publish-txn}\""
  printf '%s\n' "PUBLISH_TOMB_GLOB=\"\${PUBLISH_TOMB_GLOB:-$TEST_DIR/publish-tomb-*}\""
  printf '%s\n' "INSTALL_JSON=\"\${INSTALL_JSON:-$TEST_DIR/install.json}\""
  printf '%s\n' "TOKEN_FILE=\"\${TOKEN_FILE:-$TEST_DIR/token}\""
  printf '%s\n' 'log() { echo "[INFO] $1"; }'
  printf '%s\n' 'log_warn() { echo "[WARN] $1" >&2; }'
  printf '%s\n' 'log_error() { echo "[ERROR] $1" >&2; }'
  printf '%s\n' 'die() { echo "[FATAL] $1" >&2; exit 1; }'
  for fn in sha256_file sha256_stdin reap_active_bg acquire_reality_lock release_reality_lock \
            require_no_publish_txn require_no_pending_reality_txn \
            detect_subscription_center_role require_subscription_center_role \
            reality_roots hy2_roots all_instance_roots reality_assets_absent hy2_assets_absent snapshot_reality_assets \
            check_reality_cohost_guard check_hy2_cohost_guard reject_if_incompatible_host \
            run_service_show_check run_reality_show_check run_hy2_show_check compat_check_reality_candidate \
            probe_proxyctl_fd_handoff \
            trim nodes_conf_is_sectioned nodes_conf_has_enabled_nodes install_proxyctl run_proxyctl_merge; do
    extract_function "$fn"
  done
} > "$HARNESS"

grep -q '^sha256_file()' "$HARNESS" || { echo "production sha256_file function is missing" >&2; exit 1; }
for removed_fn in write_subscriptions_with_shell yaml_quote contains_control_chars url_encode_component validate_node_fields; do
  if grep -Eq "^${removed_fn}\\(\\)" "$REPO_ROOT/install-proxy.sh"; then
    echo "deprecated shell renderer function still exists in install-proxy.sh: $removed_fn" >&2
    exit 1
  fi
done

# Exercise the production OS check with the same VERSION_ID Ubuntu uses
# for its LTS point releases.
{
  extract_function require_supported_os | sed 's|/etc/os-release|"$OS_RELEASE_FIXTURE"|g'
  printf '%s\n' 'require_supported_os'
} > "$TEST_DIR/os-check.sh"
for version in 22.04 24.04 26.04 25.04; do
  printf 'ID=ubuntu\nVERSION_ID="%s"\n' "$version" > "$TEST_DIR/os-release"
  if OS_RELEASE_FIXTURE="$TEST_DIR/os-release" bash -e "$TEST_DIR/os-check.sh" 2>"$TEST_DIR/os-check.err"; then
    [[ "$version" != 25.04 ]] || { echo "Unsupported Ubuntu $version accepted" >&2; exit 1; }
  elif [[ "$version" != 25.04 ]]; then
    echo "Supported Ubuntu $version rejected" >&2
    cat "$TEST_DIR/os-check.err" >&2
    exit 1
  fi
done

NODES_CONF="$TEST_DIR/nodes.conf"
printf '%s\n' '# managed-by: installer' 'Node1|1.2.3.4|443|pass123|obfs123|example.com' > "$NODES_CONF"

make_proxyctl() {
  local path="$1" version="$2" marker="$3" label="$4"
  mkdir -p "$(dirname "$path")"
# shellcheck disable=SC2016
  cat > "$path" <<EOF
#!/usr/bin/env bash
if [[ "\${1:-}" == version ]]; then
  printf '%s\\n' '$version'
  exit 0
fi
if [[ "\${1:-}" == monitor && "\${2:-}" == --help ]]; then
  exit 0
fi
if [[ "\${1:-}" == merge && "\${2:-}" == --help ]]; then
  printf 'Usage of merge:\\n  -nodes string\\n  -output string\\n' >&2
  exit 2
fi
if [[ "\${1:-}" == merge ]]; then
  printf '%s\\n' '$label' >> '$marker'
  out=''
  while [[ \$# -gt 0 ]]; do
    case "\$1" in --output) out="\$2"; shift 2 ;; *) shift ;; esac
  done
  mkdir -p "\$out"
  printf 'generated-by: %s\\n' '$label' > "\$out/clash.yaml"
  printf '%s\\n' '$label' > "\$out/sr.txt"
  exit 0
fi
printf '%s\\n' '$label' >> '$marker'
exit 1
EOF
  chmod +x "$path"
}

make_evil_proxyctl() {
  local path="$1" marker="$2"
  mkdir -p "$(dirname "$path")"
# shellcheck disable=SC2016
  cat > "$path" <<EOF
#!/usr/bin/env bash
printf 'evil:%s\\n' "\${1:-}" >> '$marker'
if [[ "\${1:-}" == version ]]; then printf 'v0.2.2\\n'; exit 0; fi
if [[ "\${1:-}" == monitor && "\${2:-}" == --help ]]; then exit 1; fi
exit 90
EOF
  chmod +x "$path"
}

run_install_case() {
  local name="$1" setup_fn="$2" verify_fn="$3"
  local case_dir="$TEST_DIR/$name"
  mkdir -p "$case_dir/fixed" "$case_dir/path" "$case_dir/out" "$case_dir/download"
  (
    export PROXYCTL_BIN="$case_dir/fixed/proxyctl"
    export PROXYCTL_REPOSITORY="hlpclg/singbox-sub-manager"
    export PROXYCTL_VERSION="v0.2.2"
    export PROXYCTL_VALIDATED_BIN=""
    export ORIGINAL_PATH="$PATH"
    export PATH="$case_dir/path:$PATH"
    export CASE_DIR="$case_dir"
    export DOWNLOAD_BINARY="$case_dir/download/proxyctl"
    export CURL_MODE="ok"
    export CHECKSUM_MODE="ok"
    "$setup_fn"

    # Invoked indirectly by the sourced production harness after export -f.
    # shellcheck disable=SC2317
    curl() {
      local output="" url=""
      while [[ $# -gt 0 ]]; do
        case "$1" in -o) output="$2"; shift 2 ;; http*) url="$1"; shift ;; *) shift ;; esac
      done
      [[ "$CURL_MODE" == "404" ]] && return 22
      if [[ "$url" == *checksums.txt ]]; then
        local hash
        hash="$(sha256_file_test "$DOWNLOAD_BINARY")"
        [[ "$CHECKSUM_MODE" == "bad" ]] && hash="0000000000000000000000000000000000000000000000000000000000000000"
        printf '%s  proxyctl-linux-amd64\n' "$hash" > "$output"
        printf '%s  proxyctl-linux-arm64\n' "$hash" >> "$output"
      else
        cp "$DOWNLOAD_BINARY" "$output"
      fi
    }
    export -f curl sha256_file_test
    # shellcheck disable=SC1090
    source "$HARNESS"
    INSTALL_STATUS=0
    install_proxyctl 2>"$case_dir/install.err" || INSTALL_STATUS=$?
    cat "$case_dir/install.err" >&2
    export INSTALL_STATUS
    "$verify_fn"
  )
  echo "$name PASSED"
}

setup_valid_download() {
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/good.marker" fixed-download
}
verify_valid_download() {
  [[ "$INSTALL_STATUS" -eq 0 ]]
  [[ -x "$PROXYCTL_BIN" ]]
  [[ -f "${PROXYCTL_BIN}.sha256" ]]
  [[ "$(cat "${PROXYCTL_BIN}.sha256")" == "$(sha256_file_test "$PROXYCTL_BIN")" ]]
  make_evil_proxyctl "$CASE_DIR/path/proxyctl" "$CASE_DIR/evil.marker"
  export PATH="$CASE_DIR/path:$ORIGINAL_PATH"
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  grep -Fxq fixed-download "$CASE_DIR/good.marker"
  [[ ! -e "$CASE_DIR/evil.marker" ]]
  grep -Fq 'generated-by: fixed-download' "$CASE_DIR/out/clash.yaml"
  grep -Fxq 'fixed-download' "$CASE_DIR/out/sr.txt"
}
run_install_case valid-download setup_valid_download verify_valid_download

setup_valid_existing() {
  make_proxyctl "$PROXYCTL_BIN" v0.2.2 "$CASE_DIR/good.marker" fixed-existing
  sha256_file_test "$PROXYCTL_BIN" > "${PROXYCTL_BIN}.sha256"
  CURL_MODE=404
}
verify_valid_existing() {
  [[ "$INSTALL_STATUS" -eq 0 ]]
  [[ "$PROXYCTL_VALIDATED_BIN" == "$PROXYCTL_BIN" ]]
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  grep -Fxq fixed-existing "$CASE_DIR/good.marker"
  grep -Fq 'generated-by: fixed-existing' "$CASE_DIR/out/clash.yaml"
  grep -Fxq 'fixed-existing' "$CASE_DIR/out/sr.txt"
}
run_install_case valid-existing setup_valid_existing verify_valid_existing

setup_bad_sidecar() {
  make_proxyctl "$PROXYCTL_BIN" v0.2.2 "$CASE_DIR/old.marker" old-fixed
  printf '%064d\n' 0 > "${PROXYCTL_BIN}.sha256"
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/new.marker" new-download
}
verify_bad_sidecar() {
  [[ ! -e "$CASE_DIR/old.marker" ]]
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  grep -Fxq new-download "$CASE_DIR/new.marker"
}
run_install_case bad-sidecar-redownloads setup_bad_sidecar verify_bad_sidecar

setup_bad_existing_version() {
  make_proxyctl "$PROXYCTL_BIN" v0.1.0 "$CASE_DIR/old.marker" old-fixed
  sha256_file_test "$PROXYCTL_BIN" > "${PROXYCTL_BIN}.sha256"
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/new.marker" new-download
}
verify_bad_existing_version() {
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  [[ ! -e "$CASE_DIR/old.marker" ]]
  grep -Fxq new-download "$CASE_DIR/new.marker"
}
run_install_case bad-existing-version-redownloads setup_bad_existing_version verify_bad_existing_version

setup_path_binary_ignored() {
  make_evil_proxyctl "$CASE_DIR/path/proxyctl" "$CASE_DIR/evil.marker"
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/good.marker" fixed-download
}
verify_path_binary_ignored() {
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  [[ ! -e "$CASE_DIR/evil.marker" ]]
  grep -Fxq fixed-download "$CASE_DIR/good.marker"
}
run_install_case path-binary-ignored setup_path_binary_ignored verify_path_binary_ignored

SECTIONED_NODES_CONF="$TEST_DIR/sectioned-nodes.conf"
printf '%s\n' '[Node1]' 'TYPE=vless-reality' 'SERVER=1.2.3.4' 'PORT=443' \
  'UUID=12345678-1234-1234-1234-123456789abc' \
  'PUBLIC_KEY=AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8' \
  'SNI=example.com' > "$SECTIONED_NODES_CONF"

assert_merge_refused_without_mutation() {
  local nodes_file="$1"
  local base_name absent_dir existing_dir
  base_name="$(basename "$nodes_file")"
  absent_dir="$CASE_DIR/out-absent-$base_name"
  existing_dir="$CASE_DIR/out-existing-$base_name"
  mkdir -p "$absent_dir" "$existing_dir"
  printf 'keep-clash\n' > "$existing_dir/clash.yaml"
  printf 'keep-sr\n' > "$existing_dir/sr.txt"

  local merge_out rc
  set +e
  merge_out="$(run_proxyctl_merge "$nodes_file" "$absent_dir" 2>&1)"
  rc=$?
  set -e
  [[ "$rc" -eq 1 ]] || { echo "expected exit 1 for $nodes_file (absent), got $rc: $merge_out" >&2; exit 1; }
  [[ ! -e "$absent_dir/clash.yaml" && ! -e "$absent_dir/sr.txt" ]] || { echo "absent subscription files must not be created for $nodes_file" >&2; exit 1; }
  grep -Fq 'Validated proxyctl binary is unavailable' <<<"$merge_out" || { echo "unexpected error for $nodes_file: $merge_out" >&2; exit 1; }
  if grep -Fq 'no service policy groups' <<<"$merge_out"; then
    echo "unexpected shell renderer output for $nodes_file: $merge_out" >&2
    exit 1
  fi
  if grep -Fq 'shell fallback renderer' <<<"$merge_out"; then
    echo "unexpected shell fallback message for $nodes_file: $merge_out" >&2
    exit 1
  fi

  set +e
  merge_out="$(run_proxyctl_merge "$nodes_file" "$existing_dir" 2>&1)"
  rc=$?
  set -e
  [[ "$rc" -eq 1 ]] || { echo "expected exit 1 for $nodes_file (existing), got $rc: $merge_out" >&2; exit 1; }
  [[ "$(cat "$existing_dir/clash.yaml")" == "keep-clash" ]] || { echo "existing clash.yaml was mutated" >&2; exit 1; }
  [[ "$(cat "$existing_dir/sr.txt")" == "keep-sr" ]] || { echo "existing sr.txt was mutated" >&2; exit 1; }
}

setup_wrong_download_version() {
  make_proxyctl "$DOWNLOAD_BINARY" v0.1.0 "$CASE_DIR/wrong.marker" wrong-download
}
verify_no_fallback_base() {
  local expected_err="$1"
  [[ "$INSTALL_STATUS" -ne 0 ]] || { echo "expected install_proxyctl to fail" >&2; exit 1; }
  [[ -z "$PROXYCTL_VALIDATED_BIN" ]]
  if grep -Fq 'using shell renderer' "$CASE_DIR/install.err"; then
    echo "stale shell renderer message in install.err: $(cat "$CASE_DIR/install.err")" >&2
    exit 1
  fi
  grep -Fq "$expected_err" "$CASE_DIR/install.err" || { echo "expected '$expected_err' in install.err, got: $(cat "$CASE_DIR/install.err")" >&2; exit 1; }
  assert_merge_refused_without_mutation "$NODES_CONF"
  assert_merge_refused_without_mutation "$SECTIONED_NODES_CONF"
}
verify_wrong_download_version() {
  verify_no_fallback_base 'version mismatch'
}
run_install_case wrong-download-version setup_wrong_download_version verify_wrong_download_version

setup_checksum_mismatch() {
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/wrong.marker" wrong-checksum
  CHECKSUM_MODE=bad
}
verify_checksum_mismatch() {
  verify_no_fallback_base 'checksum mismatch'
}
run_install_case checksum-mismatch setup_checksum_mismatch verify_checksum_mismatch

setup_http_404() {
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/unreachable.marker" unreachable
  CURL_MODE=404
}
verify_http_404() {
  verify_no_fallback_base 'Failed to download proxyctl or checksums'
}
run_install_case http-404 setup_http_404 verify_http_404

setup_no_monitor_support() {
  make_evil_proxyctl "$DOWNLOAD_BINARY" "$CASE_DIR/nomon.marker"
}
verify_no_monitor_support() {
  verify_no_fallback_base 'does not support monitor'
}
run_install_case no-monitor-support setup_no_monitor_support verify_no_monitor_support

setup_download_failure_with_evil_path() {
  make_evil_proxyctl "$CASE_DIR/path/proxyctl" "$CASE_DIR/evil.marker"
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/unreachable.marker" unreachable
  CURL_MODE=404
}
verify_download_failure_with_evil_path() {
  verify_no_fallback_base 'Failed to download proxyctl or checksums'
  [[ ! -e "$CASE_DIR/evil.marker" ]]
}
run_install_case download-failure-ignores-path setup_download_failure_with_evil_path verify_download_failure_with_evil_path

setup_validated_bin_vanished() {
  make_proxyctl "$PROXYCTL_BIN" v0.2.2 "$CASE_DIR/good.marker" fixed-existing
  sha256_file_test "$PROXYCTL_BIN" > "${PROXYCTL_BIN}.sha256"
  CURL_MODE=404
}
verify_validated_bin_vanished() {
  [[ "$INSTALL_STATUS" -eq 0 ]]
  [[ "$PROXYCTL_VALIDATED_BIN" == "$PROXYCTL_BIN" ]]
  rm -f "$PROXYCTL_BIN"
  assert_merge_refused_without_mutation "$NODES_CONF"
  assert_merge_refused_without_mutation "$SECTIONED_NODES_CONF"
}
run_install_case validated-bin-vanished setup_validated_bin_vanished verify_validated_bin_vanished

setup_validated_bin_not_executable() {
  make_proxyctl "$PROXYCTL_BIN" v0.2.2 "$CASE_DIR/good.marker" fixed-existing
  sha256_file_test "$PROXYCTL_BIN" > "${PROXYCTL_BIN}.sha256"
  CURL_MODE=404
}
verify_validated_bin_not_executable() {
  [[ "$INSTALL_STATUS" -eq 0 ]]
  [[ "$PROXYCTL_VALIDATED_BIN" == "$PROXYCTL_BIN" ]]
  chmod 0644 "$PROXYCTL_BIN"
  assert_merge_refused_without_mutation "$NODES_CONF"
  assert_merge_refused_without_mutation "$SECTIONED_NODES_CONF"
}
run_install_case validated-bin-not-executable setup_validated_bin_not_executable verify_validated_bin_not_executable

setup_bare_proxyctl_bin_existing() {
  mkdir -p "$CASE_DIR/work"
  make_proxyctl "$CASE_DIR/work/proxyctl" v0.2.2 "$CASE_DIR/good.marker" fixed-bare-existing
  sha256_file_test "$CASE_DIR/work/proxyctl" > "$CASE_DIR/work/proxyctl.sha256"
  make_proxyctl "$CASE_DIR/path/proxyctl" v0.2.2 "$CASE_DIR/evil.marker" evil-path
  cd "$CASE_DIR/work" || exit 1
  PROXYCTL_BIN="proxyctl"
  CURL_MODE=404
}
verify_bare_proxyctl_bin_existing() {
  [[ "$INSTALL_STATUS" -eq 0 ]]
  [[ "$PROXYCTL_VALIDATED_BIN" == "./proxyctl" ]]
  [[ ! -e "$CASE_DIR/evil.marker" ]]
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  [[ ! -e "$CASE_DIR/evil.marker" ]]
  grep -Fxq fixed-bare-existing "$CASE_DIR/good.marker"
  grep -Fq 'generated-by: fixed-bare-existing' "$CASE_DIR/out/clash.yaml"
  grep -Fxq 'fixed-bare-existing' "$CASE_DIR/out/sr.txt"
}
run_install_case bare-proxyctl-bin-existing-ignores-path setup_bare_proxyctl_bin_existing verify_bare_proxyctl_bin_existing

setup_bare_proxyctl_bin_download() {
  mkdir -p "$CASE_DIR/work"
  make_proxyctl "$DOWNLOAD_BINARY" v0.2.2 "$CASE_DIR/good.marker" fixed-bare-download
  make_proxyctl "$CASE_DIR/path/proxyctl" v0.2.2 "$CASE_DIR/evil.marker" evil-path
  cd "$CASE_DIR/work" || exit 1
  PROXYCTL_BIN="proxyctl"
}
verify_bare_proxyctl_bin_download() {
  [[ "$INSTALL_STATUS" -eq 0 ]]
  [[ "$PROXYCTL_VALIDATED_BIN" == "./proxyctl" ]]
  [[ -x "./proxyctl" && -f "./proxyctl.sha256" ]]
  [[ "$(cat "./proxyctl.sha256")" == "$(sha256_file_test "./proxyctl")" ]]
  [[ ! -e "$CASE_DIR/evil.marker" ]]
  run_proxyctl_merge "$NODES_CONF" "$CASE_DIR/out"
  [[ ! -e "$CASE_DIR/evil.marker" ]]
  grep -Fxq fixed-bare-download "$CASE_DIR/good.marker"
  grep -Fq 'generated-by: fixed-bare-download' "$CASE_DIR/out/clash.yaml"
  grep -Fxq 'fixed-bare-download' "$CASE_DIR/out/sr.txt"
}
run_install_case bare-proxyctl-bin-download-ignores-path setup_bare_proxyctl_bin_download verify_bare_proxyctl_bin_download

# run_proxyctl_merge rejects a bare (pathless) PROXYCTL_VALIDATED_BIN even if ./proxyctl and PATH/proxyctl exist.
(
  bare_case="$TEST_DIR/bare-validated-bin-rejected"
  mkdir -p "$bare_case/work" "$bare_case/path"
  make_proxyctl "$bare_case/work/proxyctl" v0.2.2 "$bare_case/good.marker" local-bare
  make_proxyctl "$bare_case/path/proxyctl" v0.2.2 "$bare_case/evil.marker" evil-path
  export CASE_DIR="$bare_case"
  export PATH="$bare_case/path:$PATH"
  export PROXYCTL_BIN="proxyctl"
  export PROXYCTL_VERSION="v0.2.2"
  export PROXYCTL_VALIDATED_BIN="proxyctl"
  cd "$bare_case/work" || exit 1
  # shellcheck disable=SC1090
  source "$HARNESS"
  assert_merge_refused_without_mutation "$NODES_CONF"
  assert_merge_refused_without_mutation "$SECTIONED_NODES_CONF"
  [[ ! -e "$bare_case/evil.marker" ]] || { echo "evil PATH binary was executed for bare PROXYCTL_VALIDATED_BIN" >&2; exit 1; }
  [[ ! -e "$bare_case/good.marker" ]] || { echo "unvalidated bare local binary was executed" >&2; exit 1; }
)
echo "run_proxyctl_merge-rejects-bare-validated-bin PASSED"

# Execute merge-nodes.sh as a separate process with only an evil PATH proxyctl.
merge_dir="$TEST_DIR/merge-nodes-isolation"
mkdir -p "$merge_dir/bin" "$merge_dir/out"
printf '%s\n' 'Node1|1.2.3.4|443|pass123|obfs123|example.com' > "$merge_dir/nodes.conf"
printf '%s\n' 'abcdefghijklmnop' > "$merge_dir/token"
make_evil_proxyctl "$merge_dir/bin/proxyctl" "$merge_dir/evil.marker"
cat > "$merge_dir/bin/id" <<'EOF'
#!/usr/bin/env bash
[[ "${1:-}" == "-u" ]] && { echo 0; exit 0; }
exec /usr/bin/id "$@"
EOF
cat > "$merge_dir/bin/curl" <<'EOF'
#!/usr/bin/env bash
exit 22
EOF
chmod +x "$merge_dir/bin/id" "$merge_dir/bin/curl"
set +e
PATH="$merge_dir/bin:$PATH" PROXYCTL_BIN="$merge_dir/fixed-proxyctl" TOKEN_FILE="$merge_dir/token" SUB_ROOT="$merge_dir/out" \
  bash "$REPO_ROOT/merge-nodes.sh" "$merge_dir/nodes.conf" >"$merge_dir/stdout" 2>"$merge_dir/stderr"
merge_status=$?
set -e
[[ "$merge_status" -ne 0 ]]
[[ ! -e "$merge_dir/evil.marker" ]]
grep -Fq '无法下载或校验 proxyctl' "$merge_dir/stderr" || {
  echo "unexpected merge-nodes.sh error:" >&2
  sed 's/^/  /' "$merge_dir/stderr" >&2
  exit 1
}
echo "merge-nodes-path-isolation PASSED"

# nodes_conf_is_sectioned: five input shapes.
(
  export PROXYCTL_BIN="$TEST_DIR/unused-proxyctl"
  export PROXYCTL_VERSION="v0.9.0"
  export PROXYCTL_VALIDATED_BIN=""
  # shellcheck disable=SC1090
  source "$HARNESS"

  legacy_file="$TEST_DIR/is-sectioned/legacy.conf"
  sectioned_file="$TEST_DIR/is-sectioned/sectioned.conf"
  comments_file="$TEST_DIR/is-sectioned/comments.conf"
  empty_file="$TEST_DIR/is-sectioned/empty.conf"
  missing_file="$TEST_DIR/is-sectioned/does-not-exist.conf"
  unreadable_file="$TEST_DIR/is-sectioned/unreadable.conf"
  mkdir -p "$TEST_DIR/is-sectioned"
  printf '%s\n' 'Node1|1.2.3.4|443|pass|obfs|example.com' > "$legacy_file"
  printf '%s\n' '[Node1]' 'TYPE=hysteria2' > "$sectioned_file"
  printf '%s\n' '# just a comment' '' > "$comments_file"
  : > "$empty_file"
  printf '%s\n' '[Node1]' 'TYPE=hysteria2' > "$unreadable_file"
  chmod 000 "$unreadable_file"

  nodes_conf_is_sectioned "$legacy_file" && { echo "legacy misdetected as sectioned" >&2; exit 1; }
  nodes_conf_is_sectioned "$sectioned_file" || { echo "sectioned not detected" >&2; exit 1; }
  nodes_conf_is_sectioned "$comments_file" && { echo "comments-only misdetected as sectioned" >&2; exit 1; }
  nodes_conf_is_sectioned "$empty_file" && { echo "empty file misdetected as sectioned" >&2; exit 1; }
  nodes_conf_is_sectioned "$missing_file" && { echo "missing file misdetected as sectioned" >&2; exit 1; }
  if [[ ! -r "$unreadable_file" ]]; then
    nodes_conf_is_sectioned "$unreadable_file" && { echo "unreadable file misdetected as sectioned" >&2; exit 1; }
  else
    echo "note: running as a user that can read a chmod 000 file (likely root); skipping unreadable-file sub-case" >&2
  fi
  chmod 644 "$unreadable_file"
  exit 0
)
echo "nodes_conf_is_sectioned-detection PASSED"

# empty center skips merge; enabled nodes (legacy & sectioned) trigger merge.
(
  export PROXYCTL_BIN="$TEST_DIR/unused-proxyctl-2"
  export PROXYCTL_VERSION="v0.9.0"
  export PROXYCTL_VALIDATED_BIN=""
  empty_dir="$TEST_DIR/empty-center"
  mkdir -p "$empty_dir"
  printf '%s\n' '# schema-version: 2' '' > "$empty_dir/nodes.conf"
  # shellcheck disable=SC1090
  source "$HARNESS"
  ! nodes_conf_has_enabled_nodes "$empty_dir/nodes.conf" || { echo "empty center should not have enabled nodes" >&2; exit 1; }
  nodes_conf_has_enabled_nodes "$NODES_CONF" || { echo "legacy nodes.conf should have enabled nodes" >&2; exit 1; }
  nodes_conf_has_enabled_nodes "$SECTIONED_NODES_CONF" || { echo "sectioned nodes.conf should have enabled nodes" >&2; exit 1; }
)
echo "empty-center-and-enabled-nodes PASSED"

# run_proxyctl_merge refuses to run without a validated proxyctl for both legacy and sectioned nodes.conf.
(
  export PROXYCTL_BIN="$TEST_DIR/unused-proxyctl-2"
  export PROXYCTL_VERSION="v0.9.0"
  export PROXYCTL_VALIDATED_BIN=""
  reject_dir="$TEST_DIR/sectioned-reject"
  mkdir -p "$reject_dir/out"
  printf '%s\n' '[Node1]' 'TYPE=vless-reality' 'SERVER=1.2.3.4' 'PORT=443' \
    'UUID=12345678-1234-1234-1234-123456789abc' \
    'PUBLIC_KEY=AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8' \
    'SNI=example.com' > "$reject_dir/nodes.conf"
  # shellcheck disable=SC1090
  source "$HARNESS"
  for target_conf in "$NODES_CONF" "$reject_dir/nodes.conf"; do
    set +e
    reject_output="$(run_proxyctl_merge "$target_conf" "$reject_dir/out" 2>&1)"
    reject_status=$?
    set -e
    [[ "$reject_status" -eq 1 ]] || { echo "expected run_proxyctl_merge to fail with exit 1 for $target_conf" >&2; exit 1; }
    [[ ! -e "$reject_dir/out/clash.yaml" && ! -e "$reject_dir/out/sr.txt" ]] || { echo "subscription files must not be written when rejecting" >&2; exit 1; }
    grep -Fq 'Validated proxyctl binary is unavailable' <<<"$reject_output" || { echo "unexpected rejection message: $reject_output" >&2; exit 1; }
  done
)
echo "run_proxyctl_merge-refuses-without-validated-bin PASSED"

echo "All proxyctl scenarios passed"
