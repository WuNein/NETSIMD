#!/bin/sh
set -eu
cd "$(dirname "$0")"
id=$(docker run --rm -d --network none -v "$PWD/radius.sh:/radius.sh:ro" netsim-nac /radius.sh 525400010800:procure)
trap 'docker rm -f "$id" >/dev/null' EXIT
sleep 1
test_user() {
    out=$(docker exec "$id" radtest "$1" "$2" 127.0.0.1 0 testing123 0 127.0.0.1 || true)
    if [ "$3" = reject ]; then
        echo "$out" | grep 'Received Access-Reject'
    else
        echo "$out" | grep 'Received Access-Accept'
        echo "$out" | grep -F "Tunnel-Private-Group-Id:0 = \"$3\""
    fi
}
for u in market procure finance hr; do test_user "$u" Huawei@123 "$u"; done
test_user 525400010800 525400010800 procure
test_user hr wrong reject
test_user unknown Huawei@123 reject
for status in Start Stop; do
    printf 'User-Name = "market"\nAcct-Session-Id = "lab-01"\nNAS-IP-Address = 127.0.0.1\nAcct-Status-Type = %s\n' "$status" |
        docker exec -i "$id" radclient -x 127.0.0.1:1813 acct testing123 | grep 'Received Accounting-Response'
done
