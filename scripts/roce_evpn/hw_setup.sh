#!/usr/bin/env bash
# Setup / teardown 4x Mellanox ConnectX-4 Lx hardware RoCEv2 endpoints (RDMA-A/B/C/D)
# over Legacy SR-IOV + 25G DAC physical loopback + PF1 (enable_roce=false) -> zcbr/zctap.
#
# HOST SAFETY: NEVER switch PF0/PF1 to switchdev mode on Linux 7.0 + DOCA OFED 26.01.
set -euo pipefail

PF0="enp1s0f0np0"
PF1="enp1s0f1np1"
PF0_DEV="/sys/class/net/${PF0}/device"
PF1_PCI="pci/0000:01:00.1"
TAP_USER="${SUDO_USER:-${USER:-root}}"

# 4 endpoints matching EVE-NG RoCEv2 SONiC EVPN-VXLAN Fabric V2
# Index: 0=RDMA-A, 1=RDMA-B, 2=RDMA-C, 3=RDMA-D
NAMES=("roce-a" "roce-b" "roce-c" "roce-d")
VLANS=(101 102 103 104)
MACS=("02:81:00:00:01:01" "02:81:00:00:01:02" "02:81:00:00:01:03" "02:81:00:00:01:04")
IPS=("10.45.100.2/24" "10.45.200.2/24" "10.45.100.3/24" "10.45.200.3/24")
GWS=("10.45.100.1" "10.45.200.1" "10.45.100.1" "10.45.200.1")

[[ $EUID == 0 ]] || { echo "Run with sudo" >&2; exit 1; }

ensure_pf1_roce_off() {
    local val
    val=$(devlink dev param show "${PF1_PCI}" name enable_roce | awk '/cmode .* value / {print $NF; exit}')
    if [[ "${val}" != "false" ]]; then
        echo "[hw] Disabling hardware RoCE on PF1 (${PF1_PCI}) so UDP 4791 reaches Linux TAPs..."
        devlink dev param set "${PF1_PCI}" name enable_roce value false cmode driverinit
        devlink dev reload "${PF1_PCI}"
        sleep 1
    fi
    ip link set "${PF0}" mtu 4500 up
    bridge link set dev "${PF0}" hwmode vepa
    ip link set "${PF1}" mtu 4500 up promisc on
}

cleanup_all() {
    echo "[hw] Cleaning up existing namespaces, TAPs, bridges, and VLAN subinterfaces..."
    for ns in zc-h0 zc-h1 "${NAMES[@]}"; do
        if [[ -e "/run/netns/${ns}" ]]; then
            ip netns pids "${ns}" | xargs -r kill -9 2>/dev/null || true
            ip netns del "${ns}" || true
        fi
    done
    for vlan in "${VLANS[@]}"; do
        ip link del "zctap${vlan}" 2>/dev/null || true
        ip link del "zcbr${vlan}" 2>/dev/null || true
        ip link del "${PF1}.${vlan}" 2>/dev/null || true
    done
    for dev in zctap-s1-0 zctap-s1-1 zctap-s2-0 zctap-s2-1 zctap-l1-0 zctap-l1-1 zctap-l2-0 zctap-l2-1 zcbr-s1l1 zcbr-s1l2 zcbr-s2l1 zcbr-s2l2; do
        ip link del "${dev}" 2>/dev/null || true
    done
    if [[ -e "${PF0_DEV}/sriov_numvfs" ]] && [[ $(<"${PF0_DEV}/sriov_numvfs") != "0" ]]; then
        echo 0 > "${PF0_DEV}/sriov_numvfs"
        udevadm settle
    fi
}

cmd_up() {
    ensure_pf1_roce_off

    # Verify physical 25G DAC carrier on both PFs
    if [[ $(<"/sys/class/net/${PF0}/carrier") != "1" || $(<"/sys/class/net/${PF1}/carrier") != "1" ]]; then
        echo "ERROR: Both ${PF0} and ${PF1} must have physical 25G DAC carrier=1" >&2
        exit 1
    fi

    cleanup_all

    echo "[hw] Creating 4 Legacy SR-IOV VFs on ${PF0}..."
    echo 4 > "${PF0_DEV}/sriov_numvfs"
    udevadm settle
    sleep 1

    for i in 0 1 2 3; do
        local ns="${NAMES[$i]}"
        local vlan="${VLANS[$i]}"
        local mac="${MACS[$i]}"
        local ipaddr="${IPS[$i]}"
        local gw="${GWS[$i]}"
        local vf_if=""

        # Wait briefly for VF netdev to appear
        for _ in $(seq 1 20); do
            if [[ -d "${PF0_DEV}/virtfn${i}/net" ]]; then
                vf_if=$(ls "${PF0_DEV}/virtfn${i}/net" | head -n1)
                [[ -n "${vf_if}" ]] && break
            fi
            sleep 0.2
        done
        [[ -n "${vf_if}" ]] || { echo "ERROR: VF ${i} netdev did not appear" >&2; exit 1; }

        echo "[hw] VF${i} (${vf_if}) -> ns=${ns} vlan=${vlan} mac=${mac} ip=${ipaddr}"

        # Hardware VLAN isolation on PF0 so VFs CANNOT shortcut locally inside NIC
        ip link set "${PF0}" vf "${i}" mac "${mac}" vlan "${vlan}" spoofchk off state enable

        # Move VF into isolated netns
        ip netns add "${ns}"
        ip link set "${vf_if}" netns "${ns}"
        ip -n "${ns}" link set lo up
        ip -n "${ns}" link set "${vf_if}" address "${mac}" mtu 4500 up
        ip -n "${ns}" addr add "${ipaddr}" dev "${vf_if}"
        ip -n "${ns}" route add default via "${gw}" dev "${vf_if}"
        # Ensure clean ARP / neighbor behavior
        ip netns exec "${ns}" sysctl -q -w net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0

        # PF1.<vlan> -> zcbr<vlan> -> zctap<vlan> (MTU 4500 + vnet_hdr supports both PatchPanel & vhost-net!)
        ip link add link "${PF1}" name "${PF1}.${vlan}" type vlan id "${vlan}"
        ip link set "${PF1}.${vlan}" mtu 4500 promisc on up

        ip link add "zcbr${vlan}" type bridge stp_state 0 mcast_snooping 0
        ip link set "zcbr${vlan}" mtu 4500 up
        ip link set "${PF1}.${vlan}" master "zcbr${vlan}"

        ip tuntap add dev "zctap${vlan}" mode tap user "${TAP_USER}" vnet_hdr
        ip link set "zctap${vlan}" mtu 4500 txqueuelen 4096 master "zcbr${vlan}" up
    done

    # Also prepare 4 isolated Spine-Leaf kernel bridges (zcbr-* / zctap-* -> ignored by NetworkManager)
    setfacl -m "u:${TAP_USER}:rw" /dev/vhost-net 2>/dev/null || true
    for link in "zcbr-s1l1:zctap-s1-0:zctap-l1-0" "zcbr-s1l2:zctap-s1-1:zctap-l2-0" \
                "zcbr-s2l1:zctap-s2-0:zctap-l1-1" "zcbr-s2l2:zctap-s2-1:zctap-l2-1"; do
        IFS=: read -r br t1 t2 <<< "${link}"
        ip link del "${t1}" 2>/dev/null || true
        ip link del "${t2}" 2>/dev/null || true
        ip link del "${br}" 2>/dev/null || true
        ip link add "${br}" type bridge stp_state 0 mcast_snooping 0
        ip link set "${br}" mtu 4500 up
        for t in "${t1}" "${t2}"; do
            ip tuntap add dev "${t}" mode tap user "${TAP_USER}" vnet_hdr
            ip link set "${t}" mtu 4500 txqueuelen 4096 master "${br}" up
        done
    done

    sleep 1
    cmd_status
}

cmd_status() {
    echo "=== PF1 enable_roce ==="
    devlink dev param show "${PF1_PCI}" name enable_roce | grep -E "name|value"
    echo "=== PF0 VFs ==="
    ip -d link show dev "${PF0}" | grep -E "vf |${PF0}"
    echo "=== Endpoints (netns + mlx5 HCA + RoCEv2 IPv4 GID) ==="
    for i in 0 1 2 3; do
        local ns="${NAMES[$i]}"
        local vlan="${VLANS[$i]}"
        local ip_only="${IPS[$i]%/*}"
        local hca="missing"
        local gid="missing"
        if [[ -d "${PF0_DEV}/virtfn${i}/infiniband" ]]; then
            hca=$(ls "${PF0_DEV}/virtfn${i}/infiniband" | head -n1)
            gid=$(ip netns exec "${ns}" ibv_devinfo -v -d "${hca}" 2>/dev/null | \
                awk -v ip="::ffff:${ip_only}," 'NF>=3 && $(NF-2)==ip && /RoCE v2/ {split($0,a,/[][]/); print a[2]+0; exit}' || true)
            [[ -z "${gid}" ]] && gid="none"
        fi
        printf "  %-6s  vf=%d  vlan=%d  tap=zctap%-3d  ip=%-14s  hca=%-6s  rocev2_gid=%s\n" \
            "${ns}" "${i}" "${vlan}" "${vlan}" "${IPS[$i]}" "${hca}" "${gid}"
    done
}

cmd_down() {
    cleanup_all
    echo "[hw] Teardown complete."
}

case "${1:-}" in
    up) cmd_up ;;
    status) cmd_status ;;
    down) cmd_down ;;
    *) echo "Usage: $0 {up|status|down}" >&2; exit 2 ;;
esac
