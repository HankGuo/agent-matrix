#!/bin/sh
# End-to-end container simulation test for Issue #1 (setup.sh -> install-scheduler.sh -> cron-daemon.sh).
# Simulates a minimal container with NO crontab / systemctl / launchctl in PATH.
set -eu

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMPDIR="$(mktemp -d)"
cleanup() {
  if [ -x "$TMPDIR/inst/cron-daemon.sh" ]; then
    /bin/sh "$TMPDIR/inst/cron-daemon.sh" stop >/dev/null 2>&1 || true
  fi
  rm -rf "$TMPDIR"
}
trap cleanup EXIT INT TERM

INST="$TMPDIR/inst"
BIN="$TMPDIR/bin"
mkdir -p "$INST" "$BIN"

# Build a restricted container PATH with basic POSIX tools ONLY — no crontab/systemctl/launchctl
for tool in sh cat chmod mv rm mkdir rmdir kill sleep dirname pwd sed grep printf uname tr wc ps awk nohup; do
  p="$(command -v "$tool" 2>/dev/null || true)"
  [ -n "$p" ] && ln -sf "$p" "$BIN/$tool"
done

# Sanity check: schedulers MUST be absent from restricted PATH
if PATH="$BIN" command -v crontab >/dev/null 2>&1 || \
   PATH="$BIN" command -v systemctl >/dev/null 2>&1 || \
   PATH="$BIN" command -v launchctl >/dev/null 2>&1; then
  echo "FAIL: restricted PATH unexpectedly contains a system scheduler" >&2
  exit 1
fi

# Extract real install-scheduler.sh directly from setup.sh
awk '
  /^cat > "\$DIR\/\.install-scheduler\.sh\.tmp" <<'\''EOSCHED'\''$/ { cap=1; next }
  /^EOSCHED$/ { if (cap) exit }
  cap { print }
' "$REPO_ROOT/setup.sh" > "$INST/install-scheduler.sh"
chmod +x "$INST/install-scheduler.sh"

if [ ! -s "$INST/install-scheduler.sh" ]; then
  echo "FAIL: failed to extract install-scheduler.sh from setup.sh" >&2
  exit 1
fi

# Minimal instance config + stub heartbeat/task-runner scripts
cat > "$INST/config" <<'EOF'
AM_URL='http://127.0.0.1:26817'
AM_HB_TOKEN='amh_test_only'
AM_INSTANCE=''
AM_RUN_TASK='true'
EOF

cat > "$INST/heartbeat.sh" <<'EOF'
#!/bin/sh
DIR="$(cd "$(dirname "$0")" && pwd)"
printf 'hb\n' >> "$DIR/hb.log"
EOF
cat > "$INST/task-runner.sh" <<'EOF'
#!/bin/sh
DIR="$(cd "$(dirname "$0")" && pwd)"
printf 'tr\n' >> "$DIR/tr.log"
EOF
chmod +x "$INST/heartbeat.sh" "$INST/task-runner.sh"
printf '1\n' > "$INST/poll-interval"

# 1) Run install-scheduler.sh under container PATH (no crontab/systemctl/launchctl)
SCHED_OUT="$(PATH="$BIN" /bin/sh "$INST/install-scheduler.sh" 15 2>"$TMPDIR/sched.err")"
if [ "$SCHED_OUT" != "manual" ]; then
  echo "FAIL: expected sched=manual, got '$SCHED_OUT'" >&2
  cat "$TMPDIR/sched.err" >&2
  exit 1
fi

grep -F "cron-daemon.sh" "$TMPDIR/sched.err" >/dev/null || {
  echo "FAIL: stderr missing cron-daemon.sh instructions" >&2
  cat "$TMPDIR/sched.err" >&2
  exit 1
}
grep -F "nohup sh" "$TMPDIR/sched.err" >/dev/null || {
  echo "FAIL: stderr missing nohup start command" >&2
  cat "$TMPDIR/sched.err" >&2
  exit 1
}

if [ ! -x "$INST/cron-daemon.sh" ]; then
  echo "FAIL: cron-daemon.sh was not generated or not executable" >&2
  exit 1
fi

# Verify generated script is valid POSIX sh and contains zero LLM references
/bin/sh -n "$INST/cron-daemon.sh"
if grep -E '(openclaw|hermes|claude|openai)' "$INST/cron-daemon.sh" >/dev/null 2>&1; then
  echo "FAIL: cron-daemon.sh must not invoke any LLM CLI" >&2
  exit 1
fi

# 2) Initial status must report stopped (non-zero)
if PATH="$BIN" /bin/sh "$INST/cron-daemon.sh" status >/dev/null 2>&1; then
  echo "FAIL: status should fail before start" >&2
  exit 1
fi

# 3) Start daemon in background using container PATH (default subcommand = start)
PATH="$BIN" nohup /bin/sh "$INST/cron-daemon.sh" >"$TMPDIR/daemon.out" 2>"$TMPDIR/daemon.err" &
i=0
while [ "$i" -lt 30 ] && [ ! -s "$INST/cron-daemon.pid" ]; do
  sleep 0.1
  i=$((i + 1))
done

if [ ! -s "$INST/cron-daemon.pid" ]; then
  echo "FAIL: cron-daemon.pid was not created" >&2
  cat "$TMPDIR/daemon.err" >&2 || true
  exit 1
fi
DAEMON_PID="$(cat "$INST/cron-daemon.pid")"

STATUS_OUT="$(PATH="$BIN" /bin/sh "$INST/cron-daemon.sh" status)"
printf '%s' "$STATUS_OUT" | grep -F "running (pid $DAEMON_PID, interval 1s)" >/dev/null || {
  echo "FAIL: unexpected status output: $STATUS_OUT" >&2
  exit 1
}

# Wait briefly and verify both heartbeat.sh and task-runner.sh loops ticked
i=0
while [ "$i" -lt 30 ]; do
  if [ -s "$INST/hb.log" ] && [ -s "$INST/tr.log" ]; then
    break
  fi
  sleep 0.1
  i=$((i + 1))
done
if [ ! -s "$INST/hb.log" ] || [ ! -s "$INST/tr.log" ]; then
  echo "FAIL: child loops did not execute heartbeat.sh and task-runner.sh" >&2
  exit 1
fi

# 4) Verify PID dedup blocks a second start
if PATH="$BIN" /bin/sh "$INST/cron-daemon.sh" start >"$TMPDIR/dup.out" 2>"$TMPDIR/dup.err"; then
  echo "FAIL: duplicate start unexpectedly succeeded" >&2
  exit 1
fi
grep -F "already running" "$TMPDIR/dup.err" >/dev/null || {
  echo "FAIL: duplicate start error did not report already running: $(cat "$TMPDIR/dup.err")" >&2
  exit 1
}
if [ "$(cat "$INST/cron-daemon.pid")" != "$DAEMON_PID" ]; then
  echo "FAIL: duplicate start overwrote cron-daemon.pid" >&2
  exit 1
fi

# 5) Verify dynamic poll-interval reading
printf '30\n' > "$INST/poll-interval"
STATUS_OUT2="$(PATH="$BIN" /bin/sh "$INST/cron-daemon.sh" status)"
printf '%s' "$STATUS_OUT2" | grep -F "interval 30s" >/dev/null || {
  echo "FAIL: status did not pick up updated poll-interval: $STATUS_OUT2" >&2
  exit 1
}

# Wait slightly so loops enter sleep (captures child + grandchild PIDs)
sleep 1.2
DESCENDANTS="$(ps -eo pid=,ppid= | awk -v root="$DAEMON_PID" '
  { p[$1]=$2; all[++n]=$1 }
  END {
    seen[root]=1
    changed=1
    while (changed) {
      changed=0
      for (i=1; i<=n; i++) {
        pid=all[i]
        if (!(pid in seen) && (p[pid] in seen)) {
          seen[pid]=1
          changed=1
        }
      }
    }
    for (pid in seen) {
      if (pid != root) print pid
    }
  }
')"

if [ -z "$DESCENDANTS" ]; then
  echo "FAIL: expected child loop processes under daemon pid $DAEMON_PID" >&2
  exit 1
fi

# 6) Stop daemon cleanly and assert zero orphan processes remain
STOP_OUT="$(PATH="$BIN" /bin/sh "$INST/cron-daemon.sh" stop)"
printf '%s' "$STOP_OUT" | grep -F "stopped" >/dev/null || {
  echo "FAIL: unexpected stop output: $STOP_OUT" >&2
  exit 1
}

if [ -e "$INST/cron-daemon.pid" ]; then
  echo "FAIL: cron-daemon.pid still exists after stop" >&2
  exit 1
fi
if kill -0 "$DAEMON_PID" 2>/dev/null; then
  echo "FAIL: daemon pid $DAEMON_PID is still alive after stop" >&2
  exit 1
fi

# Brief settle window then confirm zero orphan descendants remain
sleep 0.2
for cpid in $DESCENDANTS; do
  if kill -0 "$cpid" 2>/dev/null; then
    echo "FAIL: orphan child process $cpid still alive after stop" >&2
    ps -p "$cpid" -o pid=,ppid=,command= >&2 || true
    exit 1
  fi
done

if PATH="$BIN" /bin/sh "$INST/cron-daemon.sh" status >/dev/null 2>&1; then
  echo "FAIL: status should report stopped after stop" >&2
  exit 1
fi

echo "PASS: container cron-daemon.sh generation, PID dedup, dynamic interval, and clean orphan-free stop verified"
