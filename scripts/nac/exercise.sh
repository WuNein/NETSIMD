#!/bin/bash
# Run once on an isolated, freshly configured lab after config.py.
set -euo pipefail
cd "$(dirname "$0")"
sid=$(python3 -c 'from extra import sid; print(sid)')
python3 extra.py
if [[ ${1:-setup} != repeat ]]; then python3 assisted.py setup; fi
bash hosts.sh auth
sleep 3
for t in 1 2; do
    docker exec "$sid-auth$t" ping -c 2 -W 2 10.1.60.2
done
wait_event() {
    for attempt in {1..45}; do
        if docker logs "$sid-$1" 2>&1 | grep -F "$2"; then return 0; fi
        sleep 1
    done
    docker logs "$sid-$1"
    return 1
}
bash hosts.sh pc market incorrect
wait_event market CTRL-EVENT-EAP-FAILURE
python3 assisted.py deny
docker stop "$sid-market" "$sid-auth1"
# Clear hostapd's failed-session quiet timer before testing valid credentials.
bash hosts.sh auth 1
sleep 2
for u in market procure finance hr; do bash hosts.sh pc "$u"; done
for u in market procure finance hr; do wait_event "$u" CTRL-EVENT-EAP-SUCCESS; done
python3 assisted.py admit
python3 assisted.py revoke
sleep 2
python3 accounting.py
