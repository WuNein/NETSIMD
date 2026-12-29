#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NETSIM_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
BIN="${NETSIM_BIN:-$NETSIM_ROOT/bin/netsimd}"
LISTEN="${NETSIM_LISTEN:-0.0.0.0:18080}"
TUNNEL_IP="${NETSIM_TUNNEL_IP:-127.0.0.1}"
WORKERS="${NETSIM_WORKERS:-}"
WARM="${NETSIM_WARM:-}"
LOG_FILE="${NETSIM_LOG:-/tmp/netsimd.log}"

if curl --noproxy '*' -sf http://127.0.0.1:18080/health >/dev/null 2>&1; then
  echo "[ensure_daemon] netsimd already running on 127.0.0.1:18080"
else
  echo "[ensure_daemon] starting netsimd (listen=${LISTEN}, tunnel_ip=${TUNNEL_IP})..."
  ARGS=(--listen "$LISTEN" --tunnel-ip "$TUNNEL_IP")
  [[ -n "$WORKERS" ]] && ARGS+=(--workers "$WORKERS")
  [[ -n "$WARM" ]] && ARGS+=(--warm "$WARM")
  nohup "$BIN" "${ARGS[@]}" >"$LOG_FILE" 2>&1 </dev/null &
  disown || true

  for _ in $(seq 1 30); do
    if curl --noproxy '*' -sf http://127.0.0.1:18080/health >/dev/null 2>&1; then
      break
    fi
    sleep 0.3
  done
  curl --noproxy '*' -sf http://127.0.0.1:18080/health >/dev/null
  echo "[ensure_daemon] netsimd started (log: $LOG_FILE)"
fi

curl --noproxy '*' -s http://127.0.0.1:18080/api/v1/workers | python3 -c "
import json, sys
for w in json.load(sys.stdin).get('workers', []):
    st = 'ONLINE' if w.get('online') else 'OFFLINE'
    print(f\"  - {w['name']:10} [{st}] host={w.get('hostname','?')} ip={w.get('tunnel_ip','?')} cpu={w.get('cpu_cores',0)} ram_avail={w.get('ram_avail_mb',0)}MB ready_tpls={len(w.get('ready_templates',[]))}\")
"
