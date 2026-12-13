#!/usr/bin/env bash
# scripts/package-archive.sh: build dist/proxy-installer.tar.gz strictly from
# a positive allowlist of Git HEAD committed files, with ./ root layout.
set -euo pipefail

DIST_DIR="dist"
OUTPUT_NAME="proxy-installer.tar.gz"
OUTPUT_PATH="${DIST_DIR}/${OUTPUT_NAME}"
TMP_PREFIX=".${OUTPUT_NAME}.tmp."
ARCHIVE_TIMEOUT="${PACKAGE_ARCHIVE_TIMEOUT:-300}"

REPO_ROOT=""
COMMIT_SHA=""
TMP_LIST=""
TMP_ARCHIVE=""
CHILD_PID=""
WATCHDOG_PID=""
PUBLISHED=0
CLEANED_UP=0
ALLOWED_FILES=()

die() {
  echo "ERROR: $*" >&2
  exit 1
}

stop_watchdog() {
  if [[ -n "$WATCHDOG_PID" ]]; then
    kill -TERM "$WATCHDOG_PID" 2>/dev/null || true
    wait "$WATCHDOG_PID" 2>/dev/null || true
    WATCHDOG_PID=""
  fi
}

cleanup() {
  trap - EXIT
  trap '' INT TERM
  if [[ "$CLEANED_UP" -eq 1 ]]; then
    return 0
  fi
  CLEANED_UP=1
  stop_watchdog
  if [[ -n "$CHILD_PID" ]]; then
    kill -TERM "$CHILD_PID" 2>/dev/null || true
    if kill -0 "$CHILD_PID" 2>/dev/null; then
      kill -KILL "$CHILD_PID" 2>/dev/null || true
    fi
    wait "$CHILD_PID" 2>/dev/null || true
    CHILD_PID=""
  fi
  if [[ -n "$TMP_LIST" && -f "$TMP_LIST" && ! -L "$TMP_LIST" ]]; then
    rm -f -- "$TMP_LIST"
  fi
  if [[ -n "$TMP_ARCHIVE" && -f "$TMP_ARCHIVE" && ! -L "$TMP_ARCHIVE" ]]; then
    rm -f -- "$TMP_ARCHIVE"
  fi
  if [[ "$PUBLISHED" -ne 1 && -d "$DIST_DIR" && ! -L "$DIST_DIR" && -f "$OUTPUT_PATH" && ! -L "$OUTPUT_PATH" ]]; then
    rm -f -- "$OUTPUT_PATH"
  fi
}

verify_git_root() {
  local inside top top_real

  if [[ -n "${GIT_DIR:-}" || -n "${GIT_WORK_TREE:-}" ]]; then
    die "GIT_DIR and GIT_WORK_TREE must not be set when packaging."
  fi
  command -v git >/dev/null 2>&1 || die "git is required to package committed HEAD sources."

  REPO_ROOT="$(pwd -P)"
  inside="$(git rev-parse --is-inside-work-tree 2>/dev/null || true)"
  [[ "$inside" == "true" ]] || die "Not inside a Git work tree: ${REPO_ROOT}"

  top="$(git rev-parse --show-toplevel 2>/dev/null || true)"
  [[ -n "$top" && -d "$top" ]] || die "Cannot determine Git repository top-level directory."
  top_real="$(cd "$top" && pwd -P)"
  [[ "$top_real" == "$REPO_ROOT" ]] || die "Must run from the Git repository root (${top_real}), not ${REPO_ROOT}."

  COMMIT_SHA="$(git rev-parse --verify --quiet 'HEAD^{commit}' 2>/dev/null || true)"
  [[ "$COMMIT_SHA" =~ ^[0-9a-fA-F]{40,64}$ ]] \
    || die "Git HEAD does not resolve to a valid commit."
}

verify_dist_safe() {
  local create_dir="${1:-0}" dist_real

  if [[ -L "$DIST_DIR" ]]; then
    die "Refusing to use symlinked output directory: ${DIST_DIR}"
  fi
  if [[ -e "$DIST_DIR" && ! -d "$DIST_DIR" ]]; then
    die "Output path exists and is not a directory: ${DIST_DIR}"
  fi
  if [[ ! -e "$DIST_DIR" ]]; then
    if [[ "$create_dir" -eq 1 ]]; then
      mkdir -m 0755 "$DIST_DIR"
    else
      return 0
    fi
  fi
  if [[ -L "$DIST_DIR" || ! -d "$DIST_DIR" ]]; then
    die "Output directory is not a real directory: ${DIST_DIR}"
  fi
  dist_real="$(cd "$DIST_DIR" && pwd -P)"
  [[ "$dist_real" == "${REPO_ROOT}/${DIST_DIR}" ]] \
    || die "Output directory resolves outside repository root: ${dist_real}"

  if [[ -L "$OUTPUT_PATH" ]]; then
    die "Refusing to overwrite symlinked output archive: ${OUTPUT_PATH}"
  fi
  if [[ -e "$OUTPUT_PATH" && ! -f "$OUTPUT_PATH" ]]; then
    die "Output archive path exists and is not a regular file: ${OUTPUT_PATH}"
  fi
}

clean_output() {
  verify_git_root
  verify_dist_safe 0
  if [[ ! -d "$DIST_DIR" ]]; then
    return 0
  fi
  # Remove only our declared output artifact; never delete unrelated files in dist/.
  if [[ -f "$OUTPUT_PATH" && ! -L "$OUTPUT_PATH" ]]; then
    rm -f -- "$OUTPUT_PATH"
  fi
}

is_allowed_head_path() {
  local path="$1"

  case "$path" in
    ""|/*|*/|*//*)
      return 1
      ;;
  esac

  # 1. Exact allowed root files (official scripts, build files, docs, license, ignore).
  case "$path" in
    .gitignore|AGENTS.md|LICENSE|Makefile|README.md|SECURITY.md|\
    bootstrap-node.sh|go.mod|go.sum|install-proxy.sh|merge-nodes.sh)
      return 0
      ;;
  esac

  # 2. Exact 13 checked-in compatibility testdata fixtures (including mock secrets.json).
  case "$path" in
    internal/backup/testdata/v0.7.0-backup.tar.gz|\
    internal/realitynode/testdata/probe/reality.service|\
    internal/realitynode/testdata/probe/server_config.golden.json|\
    internal/realitynode/testdata/v0.10/installed/etc/proxyctl-reality/config.json|\
    internal/realitynode/testdata/v0.10/installed/etc/systemd/system/proxyctl-reality.service|\
    internal/realitynode/testdata/v0.10/installed/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box|\
    internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/instance.json|\
    internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/manifest.json|\
    internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/secrets.json|\
    internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/instance.json|\
    internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/manifest.json|\
    internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/secrets.json|\
    internal/transaction/testdata/schema1/journal.json)
      return 0
      ;;
  esac

  # 3. Positive allowlist of source/doc/CI/example/script/test extensions only.
  # Reject hidden segments (/.) and pathspec wildcard metacharacters (* ? [ ]).
  case "$path" in
    */.*|*[*?\[]*|*\]*)
      return 1
      ;;
  esac

  case "$path" in
    .github/workflows/*/*)
      return 1
      ;;
    .github/workflows/*.yml|.github/workflows/*.yaml)
      return 0
      ;;
    cmd/*.go|internal/*.go)
      return 0
      ;;
    docs/*.md)
      return 0
      ;;
    examples/*.example)
      return 0
      ;;
    scripts/*.sh)
      return 0
      ;;
    tests/*.sh|tests/*.go)
      return 0
      ;;
  esac

  return 1
}

collect_allowed_files() {
  local path req found
  local required=(Makefile go.mod install-proxy.sh merge-nodes.sh bootstrap-node.sh LICENSE)

  TMP_LIST="$(mktemp "${TMPDIR:-/tmp}/package-archive-list.XXXXXX")"
  git ls-tree -r -z --name-only "$COMMIT_SHA" > "$TMP_LIST" \
    || die "git ls-tree failed for commit ${COMMIT_SHA}."

  ALLOWED_FILES=()
  while IFS= read -r -d '' path; do
    if is_allowed_head_path "$path"; then
      ALLOWED_FILES+=("$path")
    fi
  done < "$TMP_LIST"

  rm -f -- "$TMP_LIST"
  TMP_LIST=""

  [[ "${#ALLOWED_FILES[@]}" -gt 0 ]] || die "No allowlisted files found in commit ${COMMIT_SHA}."

  for req in "${required[@]}"; do
    found=0
    for path in "${ALLOWED_FILES[@]}"; do
      if [[ "$path" == "$req" ]]; then
        found=1
        break
      fi
    done
    [[ "$found" -eq 1 ]] || die "Required repository file missing from commit ${COMMIT_SHA}: ${req}"
  done
}

build_archive() {
  local rc=0

  [[ "$ARCHIVE_TIMEOUT" =~ ^[1-9][0-9]*$ ]] \
    || die "Invalid PACKAGE_ARCHIVE_TIMEOUT: ${ARCHIVE_TIMEOUT}"

  trap cleanup EXIT
  trap 'trap "" INT TERM; cleanup; exit 130' INT
  trap 'trap "" INT TERM; cleanup; exit 143' TERM

  verify_git_root
  verify_dist_safe 1
  collect_allowed_files

  # Remove only our declared output artifact before staging; keep unrelated files untouched.
  if [[ -f "$OUTPUT_PATH" && ! -L "$OUTPUT_PATH" ]]; then
    rm -f -- "$OUTPUT_PATH"
  fi

  TMP_ARCHIVE="$(mktemp "${DIST_DIR}/${TMP_PREFIX}XXXXXX")"

  # Single git child process using literal pathspecs and built-in tar.gz compression
  # against the pinned commit SHA (no separate gzip subshell to orphan on SIGTERM).
  git --literal-pathspecs archive --format=tar.gz --prefix=./ -o "$TMP_ARCHIVE" "$COMMIT_SHA" -- "${ALLOWED_FILES[@]}" &
  CHILD_PID=$!

  (
    sleep_pid=""
    trap '[[ -n "$sleep_pid" ]] && kill -TERM "$sleep_pid" 2>/dev/null || true; exit 0' TERM INT
    sleep "$ARCHIVE_TIMEOUT" &
    sleep_pid=$!
    wait "$sleep_pid" 2>/dev/null || exit 0
    kill -TERM "$CHILD_PID" 2>/dev/null || true
    sleep 1 2>/dev/null || true
    kill -KILL "$CHILD_PID" 2>/dev/null || true
  ) >/dev/null 2>&1 &
  WATCHDOG_PID=$!

  wait "$CHILD_PID" || rc=$?
  CHILD_PID=""
  stop_watchdog
  [[ "$rc" -eq 0 ]] || die "git archive failed or timed out for commit ${COMMIT_SHA}."

  [[ -s "$TMP_ARCHIVE" ]] || die "Generated archive is empty."
  tar -tzf "$TMP_ARCHIVE" >/dev/null || die "Generated archive failed tar verification."

  # Re-check dist and output before atomic publish.
  verify_dist_safe 1
  mv -f -- "$TMP_ARCHIVE" "$OUTPUT_PATH"
  TMP_ARCHIVE=""
  PUBLISHED=1
}

main() {
  case "${1:-}" in
    --clean-output)
      [[ $# -eq 1 ]] || die "Usage: $0 [--clean-output]"
      clean_output
      ;;
    "")
      build_archive
      ;;
    *)
      die "Usage: $0 [--clean-output]"
      ;;
  esac
}

main "$@"
