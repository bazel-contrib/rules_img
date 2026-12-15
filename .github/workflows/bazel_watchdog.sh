#!/usr/bin/env bash
# Diagnostics for https://github.com/bazel-contrib/rules_img/issues/935.
#
# On macOS runners the Bazel client sometimes stops relaying output mid-build,
# the server finishes the command as INTERRUPTED shortly after, and the client
# never exits, so the step hangs until the job timeout.
#
#   bazel_watchdog.sh run -- <command...>
#       Runs the command. On macOS a watchdog polls the receive queue of the
#       Bazel client's socket to its server. A client drains it within
#       milliseconds; when bytes stay queued for a grace period, the client has
#       stopped relaying output -- the #935 signature -- and the watchdog dumps
#       diagnostics (client stacks via `sample`, fds,
#       process states, JVM thread dump, logs) and kills the command, so the
#       job fails promptly instead of hanging until the job timeout. The
#       command keeps the step's stdout, stderr and process group, so the
#       wrapper doesn't change how the client is wired up. Elsewhere the
#       command is exec'd unchanged.
#
#   bazel_watchdog.sh collect
#       Dumps diagnostics for any Bazel processes that are still alive and
#       copies every server's java.log and jvm.out into the diagnostics
#       directory. Meant for an `if: always()` step, which also runs after a
#       step timeout or cancellation.
#
# Environment:
#   BAZEL_WATCHDOG_DIR    diagnostics directory
#                         (default: $RUNNER_TEMP/bazel-watchdog)
#   BAZEL_WATCHDOG_GRACE  seconds server output may stay unread before the
#                         client is considered wedged (default: 60)
#   BAZEL_WATCHDOG_POLL   poll interval in seconds (default: 5)

set -u

diag_dir="${BAZEL_WATCHDOG_DIR:-${RUNNER_TEMP:-/tmp}/bazel-watchdog}"
grace="${BAZEL_WATCHDOG_GRACE:-60}"
poll="${BAZEL_WATCHDOG_POLL:-5}"

log() {
  echo "[bazel-watchdog $(date -u +%H:%M:%S)] $*"
}

# Prints the output base of every running Bazel server, one per line. With an
# argument, only servers for that workspace directory.
server_output_bases() {
  local workspace="${1:-}"
  ps -axww -o command= 2>/dev/null |
    grep -e '--output_base=' |
    grep -v -e grep -e bazel_watchdog |
    while IFS= read -r line; do
      if [[ -n "${workspace}" && "${line}" != *"--workspace_directory=${workspace} "* &&
        "${line}" != *"--workspace_directory=${workspace}" ]]; then
        continue
      fi
      sed -E 's/.*--output_base=([^ ]+).*/\1/' <<<"${line}"
    done |
    sort -u
}

# Prints all descendants of a pid, depth first.
descendants() {
  local child
  for child in $(pgrep -P "$1" 2>/dev/null); do
    echo "${child}"
    descendants "${child}"
  done
}

# Prints the pids of all Bazel client processes (not the JVM servers).
bazel_clients() {
  ps -axww -o pid=,comm= 2>/dev/null | while read -r pid comm; do
    case "$(basename -- "${comm}")" in
      bazel | bazel-* | bazelisk) echo "${pid}" ;;
    esac
  done
}

# Prints the largest receive queue (bytes the client hasn't read yet) of any
# client connection to the server of an output base, or nothing.
client_recv_queue() {
  local port
  port="$(sed -E 's/.*:([0-9]+)$/\1/' "$1/server/command_port" 2>/dev/null)"
  [[ -n "${port}" ]] || return 0
  netstat -an -p tcp 2>/dev/null |
    awk -v suffix=".${port}" '$6 == "ESTABLISHED" && substr($5, length($5) - length(suffix) + 1) == suffix { print $2 }' |
    sort -n | tail -1
}

remember_output_base() {
  mkdir -p "${diag_dir}"
  touch "${diag_dir}/output_bases.txt"
  grep -qxF "$1" "${diag_dir}/output_bases.txt" || echo "$1" >>"${diag_dir}/output_bases.txt"
}

# Copies the server logs of an output base into a directory.
copy_server_logs() {
  local ob="$1" dest="$2"
  mkdir -p "${dest}"
  echo "${ob}" >"${dest}/output_base.txt"
  [[ -e "${ob}/java.log" ]] && cp -L "${ob}/java.log" "${dest}/java.log" 2>/dev/null
  [[ -e "${ob}/server/jvm.out" ]] && cp "${ob}/server/jvm.out" "${dest}/jvm.out" 2>/dev/null
  [[ -e "${ob}/command.log" ]] && cp "${ob}/command.log" "${dest}/command.log" 2>/dev/null
  return 0
}

# Prints the pids of the GitHub Actions runner processes.
runner_pids() {
  pgrep -f 'Runner\.(Worker|Listener)' 2>/dev/null
}

# Captures process, memory and Bazel state into a new subdirectory of
# $diag_dir and prints that directory. It writes nothing to stdout or stderr
# itself: if the step's output pipe is not being drained, printing would block
# the watchdog just like the client.
#   capture <label> <reason> [pid...]
# The pids are sampled in addition to all Bazel clients and the runner.
capture() {
  local label="$1" reason="$2"
  shift 2
  local d
  d="${diag_dir}/$(date -u +%Y%m%dT%H%M%SZ)-${label}"
  mkdir -p "${d}"
  {
    {
      date -u
      echo "reason: ${reason}"
      uptime
      sysctl vm.swapusage kern.memorystatus_level
    } >"${d}/summary.txt"
    ps -axww -o pid,ppid,pgid,stat,lstart,time,rss,vsz,wchan,command >"${d}/ps.txt"
    vm_stat >"${d}/vm_stat.txt"
    df -h >"${d}/df.txt"
    # Every pipe endpoint on the machine, to find out who holds the other end
    # of the client's stdout and stderr and how full those pipes are.
    lsof -nP 2>/dev/null | awk 'NR == 1 || $5 == "PIPE"' >"${d}/pipes.txt"
    netstat -an -p tcp >"${d}/netstat.txt"

    local pids pid
    pids="$(
      {
        for pid in "$@"; do echo "${pid}"; done
        bazel_clients
        runner_pids
      } | sort -un
    )"
    for pid in ${pids}; do
      kill -0 "${pid}" 2>/dev/null || continue
      lsof -nP -p "${pid}" >"${d}/lsof-${pid}.txt"
      sample "${pid}" 3 -mayDie -file "${d}/sample-${pid}.txt" >/dev/null
    done

    local ob i=0 server_pid
    for ob in $(server_output_bases); do
      remember_output_base "${ob}"
      i=$((i + 1))
      # Ask the JVM for a thread dump; it goes to server/jvm.out.
      server_pid="$(cat "${ob}/server/server.pid.txt" 2>/dev/null)"
      if [[ -n "${server_pid}" ]] && kill -0 "${server_pid}" 2>/dev/null; then
        kill -QUIT "${server_pid}"
        sleep 2
      fi
      copy_server_logs "${ob}" "${d}/server-${i}"
    done

    log show --last 30m --style compact \
      --predicate 'process == "kernel" AND (eventMessage CONTAINS[c] "memorystatus" OR eventMessage CONTAINS[c] "jetsam" OR eventMessage CONTAINS[c] "swap")' \
      >"${d}/kernel-memory.log"
  } </dev/null >>"${d}/capture-errors.txt" 2>&1
  echo "${d}"
}

# Prints the interesting parts of a capture directory to the step log.
report() {
  local d="$1" f pid
  echo "::group::bazel-watchdog: $(basename "${d}")"
  cat "${d}/summary.txt"
  echo "--- bazel and runner processes (STAT: R running, S sleeping, U uninterruptible wait, T stopped)"
  head -1 "${d}/ps.txt"
  grep -E 'bazel|java|A-server|Runner\.' "${d}/ps.txt" | grep -v -e grep -e bazel_watchdog
  echo "--- free disk"
  cat "${d}/df.txt"
  for f in "${d}"/lsof-*.txt; do
    [[ -e "${f}" ]] || continue
    pid="${f##*/lsof-}"
    pid="${pid%.txt}"
    echo "--- stdio of ${pid}"
    awk '$4 ~ /^[012][urw]$/' "${f}"
    echo "--- call graph of ${pid}"
    sed -n '/^Call graph:/,/^Total number in stack/p' "${d}/sample-${pid}.txt" 2>/dev/null | head -120
  done
  for f in "${d}"/server-*/java.log; do
    [[ -e "${f}" ]] || continue
    echo "--- java.log tail (${f})"
    tail -n 60 "${f}"
  done
  echo "--- kernel memory events (last 30m)"
  tail -n 20 "${d}/kernel-memory.log"
  echo "full diagnostics: ${d}"
  echo "::endgroup::"
}

cmd_run() {
  if [[ "${1:-}" == "--" ]]; then
    shift
  fi
  if [[ $# -eq 0 ]]; then
    echo "usage: $0 run -- <command...>" >&2
    exit 2
  fi
  if [[ "$(uname -s)" != "Darwin" ]]; then
    exec "$@"
  fi

  mkdir -p "${diag_dir}"
  local workspace="${PWD}" workspace_real
  workspace_real="$(pwd -P)"
  log "running: $*"
  "$@" &
  local cmd_pid=$!
  trap 'kill -INT "${cmd_pid}" 2>/dev/null' INT
  trap 'kill -TERM "${cmd_pid}" 2>/dev/null' TERM

  local ob recvq stuck_since="" killed=0 now
  while kill -0 "${cmd_pid}" 2>/dev/null; do
    sleep "${poll}" &
    wait $! 2>/dev/null
    ob="$(server_output_bases "${workspace}" | head -1)"
    if [[ -z "${ob}" ]]; then
      ob="$(server_output_bases "${workspace_real}" | head -1)"
    fi
    recvq=""
    if [[ -n "${ob}" ]]; then
      remember_output_base "${ob}"
      recvq="$(client_recv_queue "${ob}")"
    fi
    if [[ -z "${recvq}" || "${recvq}" -eq 0 ]]; then
      stuck_since=""
      continue
    fi
    now="$(date +%s)"
    if [[ -z "${stuck_since}" ]]; then
      stuck_since="${now}"
      continue
    fi
    if [[ $((now - stuck_since)) -ge "${grace}" ]]; then
      # Capture and kill before printing anything: a wedged client may be
      # blocked on the step's output pipe, and so would we be.
      local wedge_dir wedge_msg
      wedge_msg="client has not read server output for $((now - stuck_since))s (${recvq} bytes queued)"
      wedge_dir="$(capture wedged "${wedge_msg}" "${cmd_pid}" $(descendants "${cmd_pid}") $$)"
      kill -KILL $(descendants "${cmd_pid}") "${cmd_pid}" 2>/dev/null
      echo "::error::The Bazel client stopped reading server output (${recvq} bytes unread for $((now - stuck_since))s); killed it (see https://github.com/bazel-contrib/rules_img/issues/935)"
      report "${wedge_dir}"
      killed=1
      break
    fi
  done

  wait "${cmd_pid}"
  local status=$?
  log "command exited with status ${status}"
  if [[ "${killed}" -eq 1 ]]; then
    exit 1
  fi
  exit "${status}"
}

cmd_collect() {
  if [[ "$(uname -s)" != "Darwin" ]]; then
    exit 0
  fi
  mkdir -p "${diag_dir}"
  local clients
  clients="$(bazel_clients | tr '\n' ' ')"
  if [[ -n "${clients// /}" ]]; then
    report "$(capture collect "Bazel processes still alive after the step: ${clients}")"
  fi
  # Collect the logs of every output base, including servers that already
  # exited (for example after their idle timeout).
  local ob i=0
  {
    cat "${diag_dir}/output_bases.txt" 2>/dev/null
    server_output_bases
    ls -d "/private/var/tmp/_bazel_${USER:-runner}"/*/ 2>/dev/null | sed 's:/$::'
  } | sort -u | while IFS= read -r ob; do
    [[ -e "${ob}/java.log" ]] || continue
    i=$((i + 1))
    copy_server_logs "${ob}" "${diag_dir}/final/server-${i}"
  done
  exit 0
}

case "${1:-}" in
  run)
    shift
    cmd_run "$@"
    ;;
  collect)
    cmd_collect
    ;;
  *)
    echo "usage: $0 run -- <command...> | collect" >&2
    exit 2
    ;;
esac
