#!/bin/bash
set -eu
cd "$(dirname "$0")"
sid=$(python3 -c 'import json;print(json.load(open("lab.json"))["sandbox_id"])')
prefix=netsim-$sid
mac() { docker exec "$prefix-$1" cat /sys/class/net/eth0/address | tr -d :; }
case "$1" in
auth)
 case "${2:-both}" in 1|2) targets=("$2");; both) targets=(1 2);; *) exit 1;; esac
 for t in "${targets[@]}"; do
  docker run --rm -d --name "$sid-auth$t" --network "container:$prefix-AUTH$t" --cap-add NET_ADMIN -v "$PWD/auth.sh:/auth.sh:ro" netsim-nac /auth.sh "$t"
 done
 ;;
trigger)
 for host in MAC1 MAC2 AP1 AP2; do
  addr=$(mac "$host")
  echo "$host $addr"
  docker exec "$prefix-$host" sh -c "ip addr replace 192.0.2.$((16#${addr:8:2}+10))/24 dev eth0; ping -c 1 -W 1 192.0.2.254 || true"
 done
 ;;
radius)
 docker exec "$prefix-RAD" ip addr replace 10.1.60.2/24 dev eth0
 docker run --rm -d --name "$sid-radius" --network "container:$prefix-RAD" -v "$PWD/radius.sh:/radius.sh:ro" netsim-nac /radius.sh "$(mac MAC1):procure" "$(mac MAC2):hr"
 ;;
pc)
 case "$2" in market|procure|hr|finance|Direct) ;; *) exit 1;; esac
 docker run --rm -d --name "$sid-$2" --network "container:$prefix-$2" --cap-add NET_ADMIN netsim-nac -c "cat >/tmp/wired <<END
ap_scan=0
network={
 key_mgmt=IEEE8021X
 eap=MD5
 identity=\"${2/Direct/market}\"
 password=\"${3:-Huawei@123}\"
 eapol_flags=0
}
END
exec wpa_supplicant -Dwired -ieth0 -c/tmp/wired"
 ;;
clean)
 for n in market procure finance hr Direct auth1 auth2 radius; do
  docker rm -f "$sid-$n" 2>/dev/null || true
 done
 curl --noproxy '*' -fsS -XDELETE "${NETSIM_URL:-http://127.0.0.1:18080}/api/v1/sandboxes/$sid" && rm lab.json
 ;;
esac
