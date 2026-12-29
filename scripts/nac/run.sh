#!/bin/bash
# Disposable end-to-end exercise using only S6730H-V2 switches.
set -euo pipefail
cd "$(dirname "$0")"
case "${1:-native}" in
    native) exec bash native.sh ;;
    assisted) ;;
    *) echo 'Usage: bash run.sh [native|assisted]' >&2; exit 2 ;;
esac
docker build --network host -t netsim-nac .
sh test-radius.sh
python3 lab.py
trap 'bash hosts.sh clean' EXIT
bash hosts.sh radius
python3 login.py
python3 config.py
sleep 40
python3 verify.py
bash exercise.sh
