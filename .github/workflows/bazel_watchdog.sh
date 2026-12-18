#!/usr/bin/env bash
# Diagnostics for https://github.com/bazel-contrib/rules_img/issues/935.
#
# On macOS runners the Bazel client sometimes stops relaying output mid-build,
# the server finishes the command as INTERRUPTED shortly after, and the client
# never exits, so the step hangs until the job timeout.
#
#   bazel_watchdog.sh run -- <command...>
#       Runs the command. On macOS a watchdog polls both ends of the Bazel
#       client's TCP connection to its server (recording them in conn.log).
#       A healthy client drains its receive queue within milliseconds and both
#       ends stay ESTABLISHED; when bytes stay queued, or the server's end goes
#       away while the client's is still ESTABLISHED, for a grace period -- the
#       #935 signature -- the watchdog captures diagnostics (plus a running
#       lo0 packet capture of that connection, if sudo is passwordless) (client stacks via `sample`, fds,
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
# How far back capture() reads the unified log.
log_window="30m"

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

# Prints the server's command port for an output base, or nothing.
server_port() {
  sed -E 's/.*:([0-9]+)$/\1/' "$1/server/command_port" 2>/dev/null
}

# Prints the netstat lines of both ends of every connection to the server of
# an output base (not the listening socket).
connection_lines() {
  local port
  port="$(server_port "$1")"
  [[ -n "${port}" ]] || return 0
  netstat -an -p tcp 2>/dev/null |
    awk -v s=".${port}" '
      function ends(x, suf) { return substr(x, length(x) - length(suf) + 1) == suf }
      $1 ~ /^tcp/ && $6 != "LISTEN" && (ends($4, s) || ends($5, s))'
}

# For every client connection to the server of an output base, prints
#   <client Recv-Q> <state of the server's end, or MISSING>
connection_status() {
  local port
  port="$(server_port "$1")"
  [[ -n "${port}" ]] || return 0
  netstat -an -p tcp 2>/dev/null |
    awk -v s=".${port}" '
      function ends(x, suf) { return substr(x, length(x) - length(suf) + 1) == suf }
      $1 ~ /^tcp/ && ends($5, s) && $6 == "ESTABLISHED" { client[$4] = $2 }
      $1 ~ /^tcp/ && ends($4, s) && $6 != "LISTEN" { server[$5] = $6 }
      END {
        for (c in client) print client[c], ((c in server) ? server[c] : "MISSING")
      }'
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
    # Network buffer (mbuf) exhaustion and TCP drop/retransmit counters.
    netstat -m >"${d}/netstat-m.txt"
    netstat -I lo0 -n -d >"${d}/netstat-lo0.txt"
    netstat -s -p tcp >"${d}/netstat-s-tcp.txt"
    sysctl kern.ipc >"${d}/sysctl-kern-ipc.txt"
    systemextensionsctl list >"${d}/system-extensions.txt"
    {
      sudo -n pfctl -s info
      echo "--- rules"
      sudo -n pfctl -s rules
      echo "--- loopback states"
      sudo -n pfctl -s states | grep -E '::1|127\.0\.0\.1' | head -200
    } >"${d}/pf.txt"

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
        lsof -nP -p "${server_pid}" >"${d}/lsof-server-${server_pid}.txt"
        connection_lines "${ob}" >"${d}/connection-${i}.txt"
        kill -QUIT "${server_pid}"
        sleep 2
      fi
      copy_server_logs "${ob}" "${d}/server-${i}"
    done

    /usr/bin/log show --last "${log_window}" --style compact \
      --predicate 'process == "kernel" AND (eventMessage CONTAINS[c] "memorystatus" OR eventMessage CONTAINS[c] "jetsam" OR eventMessage CONTAINS[c] "swap")' \
      >"${d}/kernel-memory.log"
    # Anything that could tear down a localhost TCP flow: network policy
    # (necp), content filters (cfil), flow tracking, pf, and the runner's
    # provisioning agents.
    /usr/bin/log show --last "${log_window}" --style compact \
      --predicate '(process == "kernel" AND (eventMessage CONTAINS[c] "necp" OR eventMessage CONTAINS[c] "cfil" OR eventMessage CONTAINS[c] "flow" OR eventMessage CONTAINS[c] "tcp" OR eventMessage CONTAINS[c] "pf")) OR process CONTAINS[c] "provjobd" OR process CONTAINS[c] "hosted-compute" OR process CONTAINS[c] "anka"' \
      >"${d}/kernel-network.log"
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
    echo
  done
  for f in "${d}"/connection-*.txt; do
    [[ -e "${f}" ]] || continue
    echo "--- client/server connection (${f##*/})"
    cat "${f}"
  done
  if [[ -e "${diag_dir}/conn.log" ]]; then
    echo "--- connection timeline (last 40 polls)"
    tail -n 120 "${diag_dir}/conn.log"
  fi
  echo "--- kernel memory events"
  tail -n 20 "${d}/kernel-memory.log"
  echo "--- network log lines: $(wc -l <"${d}/kernel-network.log")"
  tail -n 40 "${d}/kernel-network.log"
  echo "full diagnostics: ${d}"
  echo "::endgroup::"
}

# Packet capture of the client/server connection on lo0, as a small ring
# buffer in $diag_dir (needs passwordless sudo, as on GitHub's runners). Shows
# whether segments are dropped, ACKs go missing, and who sends the FIN/RST
# that never reaches the client.
lo0_capture_port=""
lo0_capture_pid=""
start_lo0_capture() {
  local port="$1"
  if [[ -z "${port}" || "${port}" == "${lo0_capture_port}" ]]; then
    return 0
  fi
  stop_lo0_capture
  sudo -n true 2>/dev/null || return 0
  sudo -n tcpdump -i lo0 -n -U -s 160 -C 5 -W 4 -w "${diag_dir}/lo0-${port}.pcap" "tcp port ${port}" \
    </dev/null >>"${diag_dir}/tcpdump.log" 2>&1 &
  lo0_capture_pid=$!
  lo0_capture_port="${port}"
}

stop_lo0_capture() {
  if [[ -n "${lo0_capture_pid}" ]]; then
    sudo -n pkill -INT -f "tcpdump -i lo0 -n -U" 2>/dev/null
    wait "${lo0_capture_pid}" 2>/dev/null
    lo0_capture_pid=""
    lo0_capture_port=""
  fi
  return 0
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

  local ob recvq halfopen status_lines stuck_since="" killed=0 now
  while kill -0 "${cmd_pid}" 2>/dev/null; do
    sleep "${poll}" &
    wait $! 2>/dev/null
    ob="$(server_output_bases "${workspace}" | head -1)"
    if [[ -z "${ob}" ]]; then
      ob="$(server_output_bases "${workspace_real}" | head -1)"
    fi
    status_lines=""
    if [[ -n "${ob}" ]]; then
      remember_output_base "${ob}"
      {
        echo "$(date -u +%H:%M:%S) load: $(sysctl -n vm.loadavg) memorystatus_level: $(sysctl -n kern.memorystatus_level)"
        netstat -m 2>/dev/null | sed -n '1p;$p'
        netstat -I lo0 -n -d 2>/dev/null | sed -n '2p'
        connection_lines "${ob}"
      } >>"${diag_dir}/conn.log"
      status_lines="$(connection_status "${ob}")"
      start_lo0_capture "$(server_port "${ob}")"
    fi
    # Wedged: the client hasn't read queued server output, or its server end
    # of the connection is gone while the client end is still ESTABLISHED.
    recvq="$(awk '$1 > 0 { print $1 }' <<<"${status_lines}" | sort -n | tail -1)"
    halfopen="$(awk '$2 != "ESTABLISHED" { print $2 }' <<<"${status_lines}" | head -1)"
    if [[ -z "${recvq}" && -z "${halfopen}" ]]; then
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
      if [[ -n "${recvq}" ]]; then
        wedge_msg="client has not read server output for $((now - stuck_since))s (${recvq} bytes queued)"
      else
        wedge_msg="server end of the client connection is ${halfopen} for $((now - stuck_since))s, client end still ESTABLISHED"
      fi
      wedge_dir="$(capture wedged "${wedge_msg}" "${cmd_pid}" $(descendants "${cmd_pid}") $$)"
      kill -KILL $(descendants "${cmd_pid}") "${cmd_pid}" 2>/dev/null
      echo "::error::Wedged Bazel client: ${wedge_msg}; killed it (see https://github.com/bazel-contrib/rules_img/issues/935)"
      report "${wedge_dir}"
      killed=1
      break
    fi
  done

  wait "${cmd_pid}"
  local status=$?
  stop_lo0_capture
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
  # A run step killed by its timeout leaves its packet capture running.
  sudo -n pkill -INT -f "tcpdump -i lo0 -n -U" 2>/dev/null
  # The stall may be up to the step timeout ago.
  log_window="2h"
  local clients servers
  clients="$(bazel_clients | tr '\n' ' ')"
  servers="$(server_output_bases | tr '\n' ' ')"
  if [[ -n "${clients// /}" || -n "${servers// /}" ]]; then
    report "$(capture collect "still alive after the step: clients [${clients}] servers [${servers}]")"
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
