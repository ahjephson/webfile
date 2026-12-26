#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

build_browser_server() {
  # Dependencies are installed by production validation or the CI setup step.
  npm --prefix web run build && go -C backend build -o "$1" ./cmd/webfile
}

stop_local_browsers() {
  local pid
  for pid in "${pids[@]}"; do
    kill -TERM -- "-$pid" 2>/dev/null || true
  done
  wait || true
  exit "$1"
}

run_local_browsers() {
  local shard_count=2
  if (($# == 2)) && [[ "$1" == --shards && "$2" =~ ^[1-9]$ ]]; then
    shard_count="$2"
  elif (($#)); then
    echo 'Usage: validate-browser.sh --local [--shards 1-9]' >&2
    return 1
  fi
  if [[ -n "${WEBFILE_E2E_SHARD:-}" || -n "${WEBFILE_E2E_PORT:-}" || -n "${WEBFILE_E2E_TEST_LIST:-}" ]]; then
    echo 'Use --local without WEBFILE_E2E_SHARD, WEBFILE_E2E_PORT or WEBFILE_E2E_TEST_LIST.' >&2
    return 1
  fi
  local run_dir port_list project index shard test_list i=0 status=0
  local projects=(chromium-touch webkit-ipad) ports=() pids=() labels=()
  mkdir -p "$ROOT/dist/validation"
  run_dir="$(mktemp -d "$ROOT/dist/validation/local.XXXXXX")"
  printf 'Local browser diagnostics: %s\n' "$run_dir"
  printf 'Building one development server for both browser suites.\n'
  if ! build_browser_server "$run_dir/webfile-dev" > "$run_dir/build.log" 2>&1; then
    cat "$run_dir/build.log" >&2
    return 1
  fi
  if ((shard_count > 1)); then
    python3 "$ROOT/scripts/balance-browser-shards.py" "$run_dir" "$shard_count"
  fi
  port_list="$(python3 - "$((shard_count * ${#projects[@]}))" <<'PY'
from contextlib import ExitStack
import socket
import sys

with ExitStack() as stack:
    sockets = [stack.enter_context(socket.socket()) for _ in range(int(sys.argv[1]))]
    for sock in sockets:
        sock.bind(('127.0.0.1', 0))
    print(*(sock.getsockname()[1] for sock in sockets))
PY
)"
  read -r -a ports <<< "$port_list"

  # Give each runner a process group so cancelling validation also stops its
  # server and Playwright workers.
  set +m
  trap 'stop_local_browsers 130' INT
  trap 'stop_local_browsers 143' TERM
  for project in "${projects[@]}"; do
    for ((index=1; index<=shard_count; index++)); do
      labels[i]="$project"
      shard='' test_list=''
      if ((shard_count > 1)); then
        shard="$index/$shard_count"
        labels[i]="$project-shard-$index"
        if [[ -f "$run_dir/$project-$index.list" ]]; then test_list="$run_dir/$project-$index.list"; fi
      fi
      printf 'Running %s on port %s\n' "${labels[i]}" "${ports[i]}"
      WEBFILE_E2E_PORT="${ports[i]}" WEBFILE_E2E_SHARD="$shard" WEBFILE_E2E_TEST_LIST="$test_list" \
        setsid bash "$ROOT/scripts/validate-browser.sh" \
        --prebuilt "$run_dir/webfile-dev" "$project" > "$run_dir/${labels[i]}.log" 2>&1 &
      pids[i]=$!
      i=$((i + 1))
    done
  done
  for i in "${!pids[@]}"; do
    if wait "${pids[i]}"; then
      printf '%s passed.\n' "${labels[i]}"
    else
      status=1
      printf '%s failed. See %s/%s.log\n' "${labels[i]}" "$run_dir" "${labels[i]}" >&2
    fi
    unset 'pids[i]'
  done
  trap - INT TERM
  return "$status"
}

if [[ "${1:-}" == --local ]]; then
  shift
  run_local_browsers "$@"
  exit
fi

binary=''
if [[ "${1:-}" == --prebuilt ]]; then
  binary="${2:?Specify the absolute path to the development server}"
  if [[ "$binary" != /* || ! -f "$binary" || ! -x "$binary" ]]; then
    echo "Invalid development server executable: $binary" >&2
    exit 1
  fi
  shift 2
fi
project="${1:?Specify --local, chromium-touch or webkit-ipad}"
shift
suite_args=("$@")
case "$project" in
  chromium-touch) default_port=8094 ;;
  webkit-ipad) default_port=8095 ;;
  *) echo "Unknown browser project: $project" >&2; exit 1 ;;
esac
port="${WEBFILE_E2E_PORT:-$default_port}"
if [[ ! "$port" =~ ^[0-9]+$ ]] || ((port < 1 || port > 65535)); then
  echo 'WEBFILE_E2E_PORT must be between 1 and 65535.' >&2
  exit 1
fi
work_dir="$ROOT/dist/validation/$project"
if [[ -n "$binary" ]]; then
  work_dir="$(dirname "$binary")/$project"
fi
shard="${WEBFILE_E2E_SHARD:-}"
test_list="${WEBFILE_E2E_TEST_LIST:-}"
shard_args=()
if [[ -n "$shard" ]]; then
  if [[ ! "$shard" =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] ||
     ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
    echo 'WEBFILE_E2E_SHARD must be INDEX/TOTAL with 1 <= INDEX <= TOTAL.' >&2
    exit 1
  fi
  work_dir="$work_dir/shard-${BASH_REMATCH[1]}-of-${BASH_REMATCH[2]}"
  shard_args=("--shard=$shard")
fi
if [[ -n "$test_list" ]]; then
  if [[ -z "$shard" || ! -f "$test_list" ]] || ((${#suite_args[@]})); then
    echo 'Use a browser shard and an existing test list without additional selectors.' >&2
    exit 1
  fi
  shard_args=("--test-list" "$test_list")
fi
mkdir -p "$work_dir"
runtime_dir="$(mktemp -d "/tmp/webfile-$project.XXXXXX")"
webfile_pid=''
stop_server() {
  if [[ -n "$webfile_pid" ]]; then
    kill "$webfile_pid" 2>/dev/null || true
    for attempt in {1..50}; do
      if ! kill -0 "$webfile_pid" 2>/dev/null; then break; fi
      sleep 0.2
    done
    kill -KILL "$webfile_pid" 2>/dev/null || true
    wait "$webfile_pid" 2>/dev/null || true
    webfile_pid=''
  fi
}
cleanup() {
  stop_server
  case "$runtime_dir" in
    /tmp/webfile-*) rm -rf -- "$runtime_dir" ;;
  esac
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

python3 - "$ROOT/webfile.dev.json" "$runtime_dir" "$work_dir/config.json" "$port" <<'PY'
import json, pathlib, sys
config = json.loads(pathlib.Path(sys.argv[1]).read_text())
runtime = pathlib.Path(sys.argv[2])
files = runtime / 'files'
for index in range(8):
    folder = files / f'folder-{index}' / 'nested'
    folder.mkdir(parents=True)
    (folder / 'example.txt').write_text('Browser validation fixture\n')
(files / 'notes.txt').write_text('Browser validation fixture\n')
config['listen'] = '127.0.0.1:' + sys.argv[4]
config['roots'] = [{'name': 'Files', 'path': str(files)}]
config['runtime']['worker_dir'] = str(runtime / 'workers')
config['runtime']['data_dir'] = str(runtime / 'data')
config['thumbnails']['cache_dir'] = str(runtime / 'thumbnails')
config['thumbnails']['cache_socket'] = str(runtime / 'thumb.sock')
pathlib.Path(sys.argv[3]).write_text(json.dumps(config))
PY

if [[ -z "$binary" ]]; then
  binary="$work_dir/webfile-dev"
  build_browser_server "$binary"
fi
export WEBFILE_E2E_BASE_URL="http://127.0.0.1:$port"
export WEBFILE_E2E_FIXTURE_PARENT=/Files
export WEBFILE_DEV_WORKER_STATE_DIR="$runtime_dir/worker-state"
unset WEBFILE_E2E_PREFIX
wait_for_server() {
  local prefix="$1" log_file="$2"
  for attempt in {1..100}; do
    if ! kill -0 "$webfile_pid" 2>/dev/null; then break; fi
    if curl --fail --silent --max-time 1 "$WEBFILE_E2E_BASE_URL$prefix/api/health" >/dev/null; then return; fi
    sleep 0.2
  done
  cat "$log_file"
  return 1
}
"$binary" serve -config "$work_dir/config.json" > "$work_dir/server.log" 2>&1 &
webfile_pid=$!
wait_for_server '' "$work_dir/server.log"
(
  cd web
  if ((${#suite_args[@]})); then
    printf 'Focused browser validation: %s\n' "${suite_args[*]}"
  else
    printf 'Full browser validation: %s\n' "$project"
  fi
  if [[ -n "$shard" ]]; then printf 'Browser shard: %s\n' "$shard"; fi
  if [[ -n "$test_list" ]]; then printf 'Using measured test durations to balance the shard.\n'; fi
  PLAYWRIGHT_JSON_OUTPUT_FILE="$work_dir/results.json" \
    npx playwright test "${suite_args[@]}" "${shard_args[@]}" --project="$project" \
      --output="$work_dir/test-results" \
      --reporter=line,json --global-timeout=900000
)
stop_server
"$binary" serve -config "$work_dir/config.json" \
  --public-url "$WEBFILE_E2E_BASE_URL/tools/webfile" > "$work_dir/server-prefix.log" 2>&1 &
webfile_pid=$!
wait_for_server /tools/webfile "$work_dir/server-prefix.log"
(
  cd web
  WEBFILE_E2E_PREFIX=/tools/webfile PLAYWRIGHT_JSON_OUTPUT_FILE="$work_dir/results-prefix.json" \
    npx playwright test tests/e2e/base-path.spec.ts \
      --project="$project" --output="$work_dir/test-results-prefix" \
      --reporter=line,json --global-timeout=120000
)
