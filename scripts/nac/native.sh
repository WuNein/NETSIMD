#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
export NAC_AGG_WORKER=local
docker build --network host -t netsim-nac .
python3 lab.py
if [[ ${NAC_KEEP:-0} != 1 ]]; then
    trap 'bash hosts.sh clean' EXIT
fi
bash hosts.sh radius
python3 login.py
python3 config.py
sleep 40
python3 -c 'from ready import ready; ready("AGG1", fresh=True); ready("AGG2", fresh=True)'
sid=$(python3 -c 'import json;print(json.load(open("lab.json"))["sandbox_id"])')
octet=99
for u in market procure finance hr; do
    bash hosts.sh pc "$u"
    docker exec "netsim-$sid-$u" ip addr replace "192.0.2.$octet/24" dev eth0
    ((octet+=1))
done
bash hosts.sh trigger
# Exercise data-triggered identity requests as well as supplicant EAPOL-Start.
for u in market procure finance hr; do
    docker exec "netsim-$sid-$u" sh -c 'ping -c1 -W1 192.0.2.254 || true'
done
sleep 75
python3 check_native.py
