#!/bin/sh
# Dynamic AR2220 Full resource.cfg generator for TinyCore Linux 3.0.21
# Layout (17 NICs):
#   Slot 0 (mainboard):        GE0/0/0..2       (3x L3 GE, mod_id=1, port_id=0..2)
#   Slot 1 (slotinfo[0]=9):    4GEW-T GE1/0/0..3 (4x L3 GE, mod_id=3, port_id=0..3)
#   Slot 2 (slotinfo[1]=6):    1GEC   GE2/0/0   (1x L3 GE, mod_id=4, port_id=0)
#   Slot 4 (slotinfo[3]=4):    8FE1GE Eth4/0/0..7 + GE4/0/0 (9x L2 switchports, mod_id=5, port_id=0..8)
set -e

# Wait up to 10s for all PCI Ethernet controllers (class 0x0200*) to register in /sys/class/net
expected=0
for c in /sys/bus/pci/devices/*/class; do
    [ -f "$c" ] || continue
    case "$(cat "$c" 2>/dev/null)" in
        0x0200*) expected=$((expected + 1)) ;;
    esac
done

tries=0
while [ "$tries" -lt 40 ]; do
    found=0
    for d in /sys/class/net/*/device; do
        [ -e "$d" ] && found=$((found + 1))
    done
    [ "$found" -ge "$expected" ] && [ "$found" -gt 0 ] && break
    tries=$((tries + 1))
    usleep 250000 2>/dev/null || sleep 1
done

# Sort NICs deterministically by PCI bus:slot.func
tmp_list="/tmp/ar-nics-sorted.$$"
: > "$tmp_list"
for d in /sys/class/net/*/device; do
    [ -e "$d" ] || continue
    nic=$(echo "$d" | sed 's|^/sys/class/net/||; s|/device$||')
    real=$(readlink -f "$d" 2>/dev/null || echo "$d")
    pci=$(basename "$real")
    case "$pci" in
        virtio*) pci=$(basename "$(dirname "$real")") ;;
    esac
    mac=$(cat "/sys/class/net/$nic/address" 2>/dev/null || echo "52:54:00:00:00:01")
    printf '%s %s %s\n' "$pci" "$nic" "$mac" >> "$tmp_list"
done
sort "$tmp_list" > "${tmp_list}.s"
mv "${tmp_list}.s" "$tmp_list"

nics=""
nic_count=0
sys_mac="52-54-00-00-00-01"
while read -r pci nic mac; do
    [ -n "$nic" ] || continue
    if [ "$nic_count" -eq 0 ] && [ -n "$mac" ]; then
        sys_mac=$(echo "$mac" | tr ':' '-')
    fi
    if [ "$nic_count" -lt 27 ]; then
        nics="$nics $nic"
        nic_count=$((nic_count + 1))
    fi
done < "$tmp_list"
nics=$(echo "$nics" | sed 's/^ //')

# Build resource.cfg
rc="resource.cfg.new"
{
    printf '{Begin}\n\n{Total Resource}\n'
    printf 'total_core_num = 4\n'
    printf 'cap_total_size = 0x10000000\n'
    printf 'lctl_total_size = 0x20000000\n\n'
    printf 'system_mac = %s\n' "$sys_mac"
    printf 'device_type = 3\n\n'

    # Slot 0: GE0/0/0..2 (mainboard L3)
    idx=0
    for p in 0 1 2; do
        printf 'interface[%d] = socket[local:127.0.0.1:%d dest:127.0.0.1:%d role:client protocol:udp][port_phy card_id:0 panel_port:0 port_name:GigabitEthernet cpu_port:%d encap_flag:5 engine_type:1 port_type:1 mod_id:1 port_id:%d phy_id:1]\n' \
            "$idx" "$((10000 + idx))" "$((20000 + idx))" "$idx" "$p"
        idx=$((idx + 1))
    done

    slots=""
    mod=3

    # Slot 1 (slotinfo[0]=9, 4GEW-T): GE1/0/0..3 (4x L3 GE)
    if [ "$nic_count" -gt "$idx" ]; then
        slots="$slots 0:9"
        for p in 0 1 2 3; do
            printf 'interface[%d] = socket[local:127.0.0.1:%d dest:127.0.0.1:%d role:client protocol:udp][port_phy card_id:0 panel_port:0 port_name:GigabitEthernet cpu_port:%d encap_flag:0 engine_type:0 port_type:1 mod_id:%d port_id:%d phy_id:1]\n' \
                "$idx" "$((10000 + idx))" "$((20000 + idx))" "$idx" "$mod" "$p"
            idx=$((idx + 1))
        done
        mod=$((mod + 1))
    fi

    # Slot 2 (slotinfo[1]=6, 1GEC): GE2/0/0 (1x L3 GE)
    if [ "$nic_count" -gt "$idx" ]; then
        slots="$slots 1:6"
        printf 'interface[%d] = socket[local:127.0.0.1:%d dest:127.0.0.1:%d role:client protocol:udp][port_phy card_id:0 panel_port:0 port_name:GigabitEthernet cpu_port:%d encap_flag:0 engine_type:0 port_type:1 mod_id:%d port_id:0 phy_id:1]\n' \
            "$idx" "$((10000 + idx))" "$((20000 + idx))" "$idx" "$mod"
        idx=$((idx + 1))
        mod=$((mod + 1))
    fi

    # Slot 4 (slotinfo[3]=4, 8FE1GE): Ethernet4/0/0..7 (port_id=0..7) + GE4/0/0 (port_id=8)
    if [ "$nic_count" -gt "$idx" ]; then
        slots="$slots 3:4"
        for p in 0 1 2 3 4 5 6 7; do
            printf 'interface[%d] = socket[local:127.0.0.1:%d dest:127.0.0.1:%d role:client protocol:udp][port_phy card_id:0 panel_port:0 port_name:Ethernet cpu_port:%d encap_flag:0 engine_type:0 port_type:0 mod_id:%d port_id:%d phy_id:1]\n' \
                "$idx" "$((10000 + idx))" "$((20000 + idx))" "$idx" "$mod" "$p"
            idx=$((idx + 1))
        done
        printf 'interface[%d] = socket[local:127.0.0.1:%d dest:127.0.0.1:%d role:client protocol:udp][port_phy card_id:0 panel_port:0 port_name:GigabitEthernet cpu_port:%d encap_flag:0 engine_type:0 port_type:1 mod_id:%d port_id:8 phy_id:1]\n' \
            "$idx" "$((10000 + idx))" "$((20000 + idx))" "$idx" "$mod"
        idx=$((idx + 1))
        mod=$((mod + 1))
    fi

    printf '\n'
    for s in $slots; do
        sidx=$(echo "$s" | cut -d: -f1)
        bid=$(echo "$s" | cut -d: -f2)
        printf 'slotinfo[%d] = %d\n' "$sidx" "$bid"
    done

    printf '\n{CAP Resource}\n'
    printf 'cap_core_mask = 0xE\n'
    printf 'cap_mem_size = 0x10000000\n\n'
    printf '{LCTL Resource}\n'
    printf 'lctl_core_mask = 0x1\n'
    printf 'lctl_mem_size = 0x20000000\n'
    printf 'lctl_inf_mask = 0x3\n\n'
    printf '{End}\n'
} > "$rc"

mv "$rc" resource.cfg
printf '%s\n' "$nics" > /run/ar-nics
printf '%s\n' "$nics" > /run/ar-bridge.args
cp "$tmp_list" /run/ar-port-map.txt
rm -f "$tmp_list"
echo "Configured $nic_count NICs ($idx VRP ports, slots:$slots)."
