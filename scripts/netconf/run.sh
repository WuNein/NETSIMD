#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
if [[ ${1:-once} == clean ]]; then
    sid=$(python3 -c 'import json;print(json.load(open("lab.json"))["sandbox_id"])')
    [[ $sid =~ ^sbx-[0-9]+-[0-9]+$ ]]
    curl --noproxy '*' -fsS -XDELETE "http://127.0.0.1:18080/api/v1/sandboxes/$sid"
    unlink lab.json
    if [[ -f known_hosts ]]; then unlink known_hosts; fi
    exit
fi
[[ ! -f lab.json && ! -f known_hosts ]] || { echo "Check existing lab.json / known_hosts"; exit 1; }
docker image inspect netsim-netconf >/dev/null 2>&1 || docker build --network host -t netsim-netconf .
sid=$(python3 lab.py)
echo "$sid"
trap 'bash run.sh clean' EXIT
docker exec "netsim-$sid-terminal01" sh -ec 'ip addr replace 10.1.60.2/24 dev eth0; ip route replace 10.1.0.6/32 via 10.1.60.1'
python3 ../nac/login.py AGG1
python3 console.py
for i in {1..60}; do
    if docker exec "netsim-$sid-terminal01" ping -c1 -W1 10.1.0.6 >/dev/null; then break; fi
    sleep 1
done
bash terminal pin.py
export SSH_PASSWORD=Huawei@123 NETCONF_PASSWORD=Huawei@123
bash terminal automation.py "${1:-once}"
