#!/bin/bash
# Two-switch cold boot. Never reuse a retained lab.json or a live console.
set -euo pipefail
cd "$(dirname "$0")"
docker build --network host -t netsim-nac .
work=$(mktemp -d)
cp ./*.py hosts.sh radius.sh "$work/"
cd "$work"
echo "Gateway test directory $work"
export NAC_POD=1
python3 - <<'PY'
import lab
topo = lab.topology()
# Keep AP1 for the MAC exception and MAC1/MAC2 for radius.sh's user list.
keep = {"AGG1", "ACC12", "market", "RAD", "AP1", "MAC1", "MAC2"}
topo["nodes"] = [n for n in topo["nodes"] if n["id"] in keep]
topo["links"] = [l for l in topo["links"] if all(e["node_id"] in keep for e in l["endpoints"])]
lab.create(topo)
PY
if [[ ${NAC_KEEP:-0} != 1 ]]; then
    trap 'bash hosts.sh clean && rm -rf -- "$work"' EXIT
fi
bash hosts.sh radius
# Retry only a failed, still unconfigured switch in this new sandbox.
NEW_GATEWAY_SID=$(python3 -c 'import json;print(json.load(open("lab.json"))["sandbox_id"])') python3 gateway.py boot
python3 config.py AGG1 ACC12 >config.log
python3 gateway.py setup
sleep 25
bash hosts.sh pc market
python3 gateway.py check
