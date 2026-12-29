#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
[[ ! -f lab.json && ! -f known_hosts ]] || { echo "Check lab.json and known_hosts"; exit 1; }
docker image inspect netsim-netconf >/dev/null 2>&1 || docker build --network host -t netsim-netconf ..
sid=$(PYTHONPATH=.. python3 -c 'from lab import create; create("huaweis5700","GE0/0/1")')
cleanup() {
    curl --noproxy '*' -fsS -XDELETE "http://127.0.0.1:18080/api/v1/sandboxes/$sid" && unlink lab.json
    if [[ -f known_hosts ]]; then unlink known_hosts; fi
}
trap cleanup EXIT
docker exec "netsim-$sid-terminal01" sh -ec 'ip addr replace 10.1.60.2/24 dev eth0; ip route replace 10.1.0.6/32 via 10.1.60.1'
python3 ../../nac/login.py AGG1
python3 ../console.py
for i in {1..60}; do
    if docker exec "netsim-$sid-terminal01" ping -c1 -W1 10.1.0.6 >/dev/null; then break; fi
    sleep 1
done
export SSH_PASSWORD=Huawei@123
terminal5700() {
    docker run --rm -i --network "container:netsim-$sid-terminal01" --user "$(id -u):$(id -g)" \
        -e SSH_PASSWORD -e NETCONF_PROFILE=s5700 -e PYTHONPATH=/lab -v "$PWD/..:/lab" \
        -v /etc/localtime:/etc/localtime:ro netsim-netconf "$@"
}
terminal5700 pin.py
terminal5700 s5700/check.py
terminal5700 automation.py "${1:-once}"
