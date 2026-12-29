#!/usr/bin/env bash
# Dedicated, uncabled ConnectX-4 Lx lab port on this host. Never change PF1.
set -euo pipefail
pf=enp1s0f0np0
dev=/sys/class/net/$pf/device
count=$dev/sriov_numvfs
[[ $EUID == 0 ]] || { echo 'Run with sudo' >&2; exit 1; }
exec 9>/run/zcube-single-pf.lock
flock -n 9
check_pair() {
    [[ $(<"$count") == 2 ]]
    for i in 0 1; do
        [[ $(ip netns exec zc-vf$i cat /sys/class/net/enp1s0f0v$i/address) == 02:81:00:00:00:0$i ]]
        [[ $(ip netns exec zc-vf$i readlink -f /sys/class/net/enp1s0f0v$i/device) == "$(readlink -f "$dev/virtfn$i")" ]]
    done
}
case ${1:-} in
up)
    [[ $(<"$count") == 0 && $(<"/sys/class/net/$pf/carrier") == 0 && ! -e /sys/class/net/$pf/master ]]
    [[ -z $(ip -o addr show dev "$pf") && ! -e /run/netns/zc-vf0 && ! -e /run/netns/zc-vf1 ]]
    created=()
    rollback() {
        for ns in "${created[@]}"; do ip netns del "$ns" || true; done
        echo 0 > "$count"
    }
    echo 2 > "$count"
    trap rollback EXIT
    udevadm settle
    for i in 0 1; do
        ns=zc-vf$i
        v=enp1s0f0v$i
        mac=02:81:00:00:00:0$i
        [[ -e $dev/virtfn$i/net/$v ]]
        ip netns add "$ns"
        created+=("$ns")
        ip link set "$pf" vf "$i" mac "$mac" state enable
        ip link set "$v" netns "$ns"
        ip -n "$ns" link set lo up
        ip -n "$ns" link set "$v" address "$mac" up
        ip -n "$ns" addr add "10.81.250.$((i+1))/30" dev "$v"
    done
    check_pair
    trap - EXIT
    ;;
test)
    check_pair
    for i in 0 1; do
        hca[i]=$(basename "$dev/virtfn$i"/infiniband/mlx5_*)
        gid[i]=$(ip netns exec zc-vf$i ibv_devinfo -v -d "${hca[i]}" |
            awk -v ip="::ffff:10.81.250.$((i+1))," 'NF>=3 && $(NF-2)==ip && /RoCE v2/ {split($0,a,/[][]/); print a[2]+0}')
        [[ ${gid[i]} =~ ^[0-9]+$ ]] || { echo "Missing IPv4 RoCEv2 GID on VF$i" >&2; exit 1; }
    done
    ip netns exec zc-vf0 ping -c 2 -W 1 10.81.250.2
    probe() {
        local flag=$1
        shift
        ip netns exec zc-vf1 timeout 15 "$@" -d "${hca[1]}" "$flag" "${gid[1]}" >/dev/null 9>&- &
        local pid=$!
        sleep .5
        ip netns exec zc-vf0 timeout 12 "$@" -d "${hca[0]}" "$flag" "${gid[0]}" 10.81.250.2
        wait "$pid"
    }
    probe -g ibv_rc_pingpong -n 1000 -s 4096
    probe -x ib_send_lat -s 64 -n 5000 -F
    probe -x ib_write_bw -s 65536 -n 10000 --report_gbits -F
    ;;
down)
    check_pair
    for i in 0 1; do [[ -z $(ip netns pids zc-vf$i) ]]; done
    for i in 0 1; do ip netns del zc-vf$i; done
    echo 0 > "$count"
    ;;
*) echo "Usage: $0 up|test|down" >&2; exit 2 ;;
esac
