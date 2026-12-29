---
name: netrl-sandbox
description: >-
  Orchestrate fast-boot multi-vendor network simulation sandboxes (Huawei AR2200/S5700/S6730H-V2/NE8000/USG6000V,
  AirEngine9700-S AC, AirEngine5773-21 Wi-Fi 7 AP, virtual 802.11 WiFi-STA, F5 BIG-IP LTM VE,
  NVIDIA Cumulus VX 5.12, SONiC-VS 202511, Cisco vIOS/CSR1000v, H3C MSR36/S5800 HCL, Arista, VyOS, and Alpine
  Linux verification containers) across the local Ryzen 9 host and remote 10.0.0.20 (125GB RAM)
  worker via netsimd REST API and MCP. Use when building network topologies, hot-wiring virtual
  links or cross-host/physical bridges, configuring routers/switches/load-balancers/WLAN AC+AP+STA
  over direct Telnet/SSH, capturing live packets/PCAPs, running MPLS/SRv6/BFD/Wi-Fi RSSI & roaming/
  F5 LTM HA/DCN EVPN & RoCEv2 experiments, exporting JSON/XML/EVE-NG .unl topologies, or performing
  fast RL checkpoint/reset loops. Covers HCIE wired NAC (准入认证), 802.1X, MAC authentication,
  RADIUS VLAN pools and accounting on S6730H-V2.
---

# NetRL-Sandbox Skill

Operate the Go-based fast-boot network simulation sandbox (`netsimd`) spanning:
- **Local (`local`, e.g. `10.0.0.10`)**: Primary KVM host (optional Mellanox ConnectX-4 Lx SR-IOV NIC for hardware RoCEv2) — best for `AR2200`, `S5700`, `alpine-host`, `rdma-host` (Debian 13 RoCEv2 + IB `ibsim`/`OpenSM`), `cumulus-vx` (5.12.0), `sonic-vs` (202511), `AirEngine9700-S` AC + `AirEngine5773-21` AP + `wifi-sta`, up to 4× `NE8000` in 1 `ensp-pod` (~9GB, ~7s Pod snapshot restore), and low-latency BFD/DCN tests.
- **Remote (`worker1`, e.g. `10.0.0.20:18080`)**: Optional high-RAM remote compute worker hosting additional EVE-NG vendor templates (`huaweine8000`, `huaweice6800`, `huaweis6700`, `bigip`, `vios`, `viosl2`, `csr1000vng`, `h3cvsr1k`, `veos`, `vyos`, `mikrotik`, etc.) running via `netsim-worker.service`.

## Quick Start Workflow

### 1. Ensure the Cluster Daemon Is Running
Always verify/start the local `netsimd` coordinator first:
```bash
bash .agents/skills/netrl-sandbox/scripts/ensure_daemon.sh
```
This checks `http://127.0.0.1:18080/health`, starts `netsimd` with optional `--workers worker1=http://10.0.0.20:18080` and a 0%-CPU frozen warm pool if not running, and prints live cluster capacity.

### 2. Inspect Capacity, Templates & Golden Snapshots
Use the zero-dependency helper [netsim_cli.py](./scripts/netsim_cli.py) (automatically bypasses `HTTP_PROXY` for localhost/LAN):
```bash
CLI="python3 .agents/skills/netrl-sandbox/scripts/netsim_cli.py"
$CLI workers                  # CPU, free RAM, ready templates on local + worker1
$CLI pool                     # Golden snapshots & warm pool slots on local
$CLI pool --remote            # Golden snapshots & warm pool slots on worker1
$CLI [--remote] templates     # List available templates & interfaces
```
If a template has no baked Golden Snapshot yet (causing slow cold boot), pre-bake N unique-MAC slots once:
```bash
$CLI bake huaweiar2200 --slots 2             # Bake locally (single-VM Golden Snapshot, 0.3s restore)
$CLI bake vios --slots 2 --remote            # Bake on 10.0.0.20
$CLI pod-snapshots                           # List baked ensp-pod Golden Pod Snapshots (local + worker1)
$CLI pod-bake --template huaweine8000 --count 4 --pic-slot 5 --worker local     # Bake 4-NE8000 Pod (~6s restore!)
$CLI pod-bake --template huaweine8000 --count 6 --pic-slot 5 --worker worker1  # Bake 6-NE8000 Pod on worker1
```

### 3. Create Sandbox, Hot-Wire Links & Run Commands
Nodes with `worker=auto` automatically schedule lightweight/container nodes (`alpine-host`, `huaweiar2200`, `huaweis5700`) onto `local` and RAM-heavy (`huaweine8000`, `csr1000vng`) or remote-only (`vios`, `h3cvsr1k`, `veos`) templates onto `worker1`. Cross-host links automatically establish an L2-over-UDP tunnel!

```bash
# Create sandbox & add nodes (supports custom port count, CPU/RAM overrides, rootless CPUQuota, vCPU pinning, and idle auto-pause!)
SBX=$($CLI create my-lab --idle-pause 120 --id-only)
$CLI add-node "$SBX" R1 huaweiar2200 --worker auto --ports 12 --cpu-pin 0-1
$CLI add-node "$SBX" NE1 huaweine8000 --worker auto --driver auto --wait-ready   # auto -> elastic shared ensp-pod (~1.7GB/node!)
$CLI add-node "$SBX" R2 vios          --worker auto
$CLI add-node "$SBX" H1 alpine-host   --worker local --ports 6

# Hot-wire interfaces live (zero VM restart, triggers real NIC carrier Up/Down)
$CLI connect "$SBX" H1:eth0 R1:GE0/0/1 --id l-h1-r1
$CLI connect "$SBX" R1:GE0/0/0 R2:0    --id l-r1-r2

# Optional: bridge to host physical bridge or external remote sandbox
$CLI add-ext "$SBX" ext1 tap_bridge --tap ns_tap0 --bridge br0
$CLI add-ext "$SBX" peer1 remote_udp --listen 0.0.0.0:50001 --peer 10.x.x.x:50001

# Device CLI interaction (DEFAULT CONVENTION):
# Prefer connecting directly to each node's raw passthrough Telnet (`access.telnet`) or SSH (`access.ssh`)
# port from `$CLI export "$SBX" --format json` (default password: `Huawei@123`) using standard telnet/ssh/
# paramiko/netmiko/TCP socket — zero regex/WS wrapping, universal across all vendors!
# (For Alpine Linux containers, `docker exec` or `$CLI exec` is fine; HTTP `exec`/`push-config` are optional helpers.)
$CLI export "$SBX" --format json   # Read each node's `access.telnet` (e.g. 127.0.0.1:33429) & `access.ssh`
```

### 4. Real-Time Topology Rendering, Packet Capture & RL Reset
```bash
# Structured & visual topology export (json | xml | unl | dot | mermaid | svg | ascii)
$CLI export "$SBX" --format mermaid              # Paste directly into Markdown / AI chat
$CLI export "$SBX" --format svg --out topo.svg   # Zero-dependency dark-mode vector diagram
$CLI export "$SBX" --format ascii                # Compact terminal summary
$CLI export "$SBX" --format json
$CLI export "$SBX" --format unl --out lab.unl
$CLI mobaxterm "$SBX" --host 10.0.0.10 --out lab.mxtsessions  # MobaXterm sessions (Consolas 10 + Cisco colors, Telnet + Docker SSH)
$CLI watch  "$SBX" --interval 1.0                # Live refreshing terminal dashboard (nodes + links + PPS)

# Packet capture: JSON summary for agents OR standard Wireshark .pcap
$CLI capture "$SBX" l-r1-r2 --ms 3000
$CLI capture "$SBX" l-r1-r2 --ms 5000 --pcap /tmp/link.pcap
# Live Wireshark streaming:
# curl --noproxy '*' -s "http://127.0.0.1:18080/api/v1/sandboxes/$SBX/links/l-r1-r2/capture/stream" | wireshark -k -i -

# Link chaos / fault injection
$CLI impair "$SBX" l-r1-r2 --delay-ms 20 --loss-pct 5
$CLI impair "$SBX" l-r1-r2 --flap-ms 1000

# RL Episode checkpoint & fast rollback (~0.3-1.5s) + 0%-CPU pause
$CLI checkpoint "$SBX" t0
$CLI reset "$SBX" t0
$CLI pause "$SBX"
$CLI resume "$SBX"

# Always clean up when finished
$CLI destroy "$SBX"
```

### 5. Huawei WLAN Lab (AC + AP + Virtual 802.11 Wi-Fi STA)
Full 802.11 wireless simulation works natively over `netsimd`'s PatchPanel (16KB jumbo buffer supports `MTU 9000/9600` simulated radio frames, `EtherType 0x8915`):
```bash
# 1. Spawn AirEngine9700-S AC, AirEngine5773-21 Wi-Fi 7 AP, and virtual WiFi-STA (512MB, simwifi.ko)
SBX=$($CLI create wlan-lab --id-only)
$CLI add-node "$SBX" AC1  huaweiac --worker local --driver qemu
$CLI add-node "$SBX" AP1  huaweiap --worker local --driver qemu
$CLI add-node "$SBX" STA1 wifi-sta --worker local --driver qemu

# 2. Wire AC1 <-> AP1 (wired CAPWAP) and AP1 <-> STA1 (simulated 802.11 air medium; multi-AP roaming: bridge AP1:Wlan0/0/1 + AP2:Wlan0/0/1 + STA1:wlan0)
$CLI connect "$SBX" AC1:GE0/0/1    AP1:MultiGE0/0/0 --id lnk_ac_ap
$CLI connect "$SBX" AP1:Wlan0/0/1  STA1:wlan0       --id lnk_ap_sta
$CLI export  "$SBX" --format json  # Grab direct raw Telnet ports for AC1, AP1, STA1
```
- **AC (`huaweiac`, `AirEngine9700-S` V600R025)**: Uses literal `interface GE0/0/1` and **immediate config mode** (no `commit` needed). `capwap source interface vlanif 100` interactively prompts for DTLS PSK, FIT AP username (`admin`), FIT AP password (`Huawei@123`), and offline management VAP PSK; enable `capwap dtls no-auth enable` + `ap auth-mode no-auth` for instant FIT AP onboarding.
- **AP (`huaweiap`, `AirEngine5773-21`)**: Runs ARM QEMU inside `qemu` driver (auto-excluded from `ensp-pod`). `netsimd` deterministically selects a UUID whose `ap_id` (`sha256(UUID)%255+1`) ALWAYS falls in **`1..127`** (matching `simwifinl`'s strict `1..127` limit).
- **Wi-Fi STA (`wifi-sta`)**: Boots in ~4s with `simwifi.ko` creating a real Linux mac80211 `wlan0` plus `iw`, `wpa_supplicant`, `wpa_cli`, `udhcpc` (pass `-s /etc/udhcpc/default.script`), and `tcpdump`:
  - **All APs visible**: `/usr/local/bin/simwifinl setup-ap-signal phy0 fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffe`
  - **Per-AP dBm RSSI (close/far/roaming)**: `/usr/local/bin/simwifinl setup-ap-signal phy0 <64-hex-bitmap-bit-ap_id> <ap_id>/00:00:00:00:00:00/-86` (STA `iw dev wlan0 link` & `scan` report exact `-86 dBm`!)
  - **Out of coverage (no signal)**: `/usr/local/bin/simwifinl setup-ap-signal phy0 0000000000000000000000000000000000000000000000000000000000000000` (0 APs scanned, 100% loss, AC drops STA offline).
  - **Realistic RF interference/loss**: Combine weak dBm RSSI with `$CLI impair "$SBX" lnk_ap_sta --loss-pct 25 --delay-ms 35 --jitter-ms 15`.
  - **Note**: `simwifinl` RSSI attenuation applies on the **STA RX side** (great for STA scan/weak-signal/multi-AP roaming); Huawei's simulated AP does not populate reverse-direction uplink RSSI on AC `display station all` (`RSSI: -`).

### 6. F5 BIG-IP LTM VE (BAM 3.1 Auto-Activation, OOB/In-Band Separation & HA)
The `bigip` template on `worker1` runs **BIG-IP 15.1.10.6 (BAM 3.1 auto-activated Best Bundle VE-3G: LTM/APM/ASM/GTM/AFM)**:
- **Auto-Activation (`uuid` + `first_mac`)**: Pass matching `(uuid, first_mac)` from your F5 BIG-IP VE license mapping in `NodeSpec` (`ethernet: 4`, `fast_boot: false`; subsequent NICs `eth1..eth3` automatically increment MAC `+1/+2/+3`):
  - Slot 0 (`F5-1`): `uuid: "<your-f5-uuid-1>"`, `first_mac: "<your-f5-mac-1>"`
  - Slot 1 (`F5-2`): `uuid: "<your-f5-uuid-2>"`, `first_mac: "<your-f5-mac-2>"`
  - Slot 2 (`F5-3`): `uuid: "<your-f5-uuid-3>"`, `first_mac: "<your-f5-mac-3>"`
  - Slot 3 (`F5-4`): `uuid: "<your-f5-uuid-4>"`, `first_mac: "<your-f5-mac-4>"`
- **Automatic SMBIOS 2.x Fix**: `netsimd` automatically forces `-machine type=pc-i440fx-2.12,...,smbios-entry-point-type=32` and disables `virtio-balloon-pci` for `bigip`, preventing QEMU 8.x SMBIOS 3.0 UUID byte-swap (`Dossier error: 16` / `LICENSE INVALID`). Cold boot reaches `localhost login:` in ~35s and `Active:Standalone` in ~2–2.5 min while `mcpd`/TMM initialize.
- **First-Boot Login (Direct Telnet)**: Login `root` / `default` → `(current) UNIX password: default` → set new password `Huawei@123` (then `tmsh modify auth user admin password Huawei@123` for HTTPS iControl REST / WebUI).
- **Standard OOB + 2-VLAN (`external`/`out` & `internal`/`in`) + HA Architecture**:
  - **NIC Mapping**: `eth0` = `mgmt` (OOB management plane, isolated from TMM data plane), `eth1` = `1.1` (`external`/out VLAN), `eth2` = `1.2` (`internal`/in VLAN), `eth3` = `1.3` (`ha_sync` VLAN for ConfigSync / Network Failover UDP 1026 / Connection Mirroring).
  - **BIG-IP VE `vmw-compat` Rule**: Each VLAN on a BIG-IP VE can hold **only 1 virtual NIC** (`1.1` → `external`, `1.2` → `internal`, `1.3` → `ha_sync`). Connect multiple clients/backends or HA peers onto the same `external` / `internal` / `mgmt` L2 segment using a same-worker `"type": "bridge"` L2 link (or a dedicated L2 switch node).
  - **OOB Plane Verification**: From `Mgmt-PC` on `mgmt` subnet, verify Ping, SSH (`22`), and HTTPS iControl REST (`https://<mgmt-ip>/mgmt/tm/ltm/...` with `admin:Huawei@123`), while confirming strict isolation from In-Band VIPs.
  - **Active-Standby HA**: Configure `cm device` (`configsync-ip`, `unicast-address`, `mirror-ip` on `1.3` `ha_sync`), `cm trust-domain Root add-device`, `cm device-group sync-failover` (`type sync-failover`, `auto-sync enabled`), floating Self-IPs (`traffic-group-1`) on `external` & `internal`, and floating VIP (`traffic-group-1`). Test live failover with `tmsh run sys failover standby` and verify seamless VIP cutover.

### 7. Data Center Fabric Switches (`cumulus-vx` 5.12.0 & `sonic-vs` 202511)
Both open/cloud data center NOS images are installed locally in `$NETSIM_IMAGES_DIR/qemu/` and deliver **~1 ms** end-to-end host latency across the fabric:
- **NVIDIA Cumulus Linux VX 5.12.0 (`cumulus-vx`)**:
  - Interfaces: `eth0` (OOB mgmt VRF), `swp1..swp7` (`virtio-net-pci`, 2 vCPU / 2 GB RAM, ~75s cold boot).
  - First-boot login: `cumulus` / `cumulus` → immediate forced password change to `Huawei@123`.
  - Native **NVUE CLI** (`nv set interface swp1 ip address ...`, `nv set vrf default router bgp ...`, `nv config apply -y`, `nv config save`) + FRR (`vtysh`), supporting BGP Unnumbered, EVPN-VXLAN, MLAG, and RoCEv2 QoS/ECN/PFC configuration.
- **SONiC-VS 202511 (`sonic-vs`)**:
  - Interfaces: `eth0` (OOB mgmt), `Ethernet0`, `Ethernet4`, `Ethernet8`, ... (`e1000`, 2 vCPU / 4 GB RAM, `11s` to `login:` + ~30s for `swss`/`syncd`/`bgp` containers).
  - Default login: `admin` / `YourPaSsWoRd` (change via `echo 'admin:Huawei@123' | sudo chpasswd`).
  - **Gotcha**: Pre-loaded with a mock `AS 65100` BGP config (32 dummy neighbors) and `Loopback0`; run `vtysh -c 'conf t' -c 'no router bgp 65100' ...` before configuring your target AS, and use `sudo config interface startup Ethernet0` + `sudo config interface ip add ...` + `sudo config save -y`.
- **Debian 13 RDMA / RoCEv2 / InfiniBand Lab Host (`rdma-host`)**:
  - **Debian GNU/Linux 13 (Trixie)**, full Kernel `6.12.121+deb13-amd64` (includes `rdma_rxe` + `mlx5_ib`), 2 vCPU / 1 GB RAM, boots to `login:` in **~5.6s** (`root` / `Huawei@123`, predictable `eth0..eth3`).
  - **Rootless RoCEv2 Data Plane**: `modprobe rdma_rxe && rdma link add rxe0 type rxe netdev eth0` → run real **RDMA Verbs over UDP 4791** (`ibv_rc_pingpong -d rxe0 -g 1`, `ib_write_bw -d rxe0 -x 1`, `ib_send_lat -d rxe0 -x 1`) across Cumulus VX + SONiC-VS (~315 µs typical latency) and inspect UDP 4791 frames via `tcpdump`.
  - **InfiniBand Fabric Control-Plane Simulator**: Pre-installed `ibsim` + `opensm` + `infiniband-diags` (`iblinkinfo`, `ibnetdiscover`, `ibtracert`, `ibroute`, `saquery`) with `LD_PRELOAD=/usr/lib/x86_64-linux-gnu/umad2sim/libumad2sim.so`. Supports multi-tier Fat-Tree topologies (`opensm -R ftree,updn,minhop`), live `unlink "S-Leaf1"[1]` link-cut fault injection (note square brackets around port!), SM Trap 128 detection, and automatic Spine failover rerouting.

- **Real Hardware RoCEv2 over 25G DAC + Virtual Switches (`mlx5_ib` → 25G DAC → Cumulus VX ↔ SONiC-VS, VERIFIED)**:
  - **Architecture (100% Legacy SR-IOV, ZERO Switchdev)**:
    1. Keep `PF0` (`enp1s0f0np0`, `pci/0000:01:00.0`) in **Legacy mode** and create VFs (`sriov_numvfs`) with **distinct hardware VLANs per VF** (`ip link set enp1s0f0np0 vf <N> mac ... vlan <101+N> spoofchk off state enable`). Because each VF is on a different VLAN, PF0's hardware E-Switch cannot shortcut traffic locally — every frame exits out the physical 25G DAC cable. Place VF pairs in lightweight host `netns` (`zc-h0`, `zc-h1`, ...).
    2. Disable hardware RoCE steering **on `PF1` (`pci/0000:01:00.1`) ONLY** so PF1 does not hijack incoming UDP 4791 packets into `rx_vport_rdma_unicast_packets`:
       ```bash
       devlink dev param set pci/0000:01:00.1 name enable_roce value false cmode driverinit
       devlink dev reload pci/0000:01:00.1
       ```
    3. Create VLAN subinterfaces `enp1s0f1np1.<vlan>` on `PF1` (`promisc on`), bridge each to its own Linux bridge (`zcbr<vlan>`, `stp_state 0`) and user-owned persistent TAP (`ip tuntap add dev zctap<vlan> mode tap user $USER`), and register each TAP in `netsimd` as `"kind": "tap_bridge"` (with `"bridge_name": ""`). `TapBridgePort` (`internal/dataplane/endpoints.go`) opens raw `/dev/net/tun` + `TUNSETIFF` before Go netpoller registration (safe for multi-TAP/8-VF ZCube) and zero-pads `< 60 B` VLAN-stripped frames to 60 B so QEMU `e1000` (SONiC-VS) accepts ARP.
  - **Verified End-to-End Hardware Measurements** (`H0/VF0/mlx5_2 VLAN 101 ↔ PF0 ↔ 25G DAC ↔ PF1.101 ↔ Cumulus VX AS65001 ↔ SONiC-VS AS65100 ↔ PF1.102 ↔ 25G DAC ↔ PF0 ↔ H1/VF1/mlx5_3 VLAN 102`):
    - ICMP: `ttl=62` (2 L3 router hops), RTT `0.945–1.06 ms`.
    - Hardware `ib_send_lat` (64 B × 500, MTU=1024): **`222.9 µs min / 302.5 µs avg / 455.4 µs P99`**.
    - Hardware `ibv_rc_pingpong` (4 KiB × 500): **`58.6 Mbps`**, bidirectional `UDP 4791` captured on `zctap101`.
    - Hardware `ib_write_bw` (4 KiB × 2000, `tx_depth=8`, MTU=1024): **`127.7 Mbps peak / 76.9 Mbps avg`** (`mlx5_3` `rx_write_requests=2074`; high burst `tx_depth=128 × 64 KiB` realistically triggers virtual switch queue drops + ConnectX-4 Lx `packet_seq_err`/`out_of_sequence` retransmits).
    - **Link-Cut & Live Hot-Rewire Proof**: `DELETE /api/v1/sandboxes/{id}/links/{link_id}` between Cumulus VX and SONiC-VS immediately breaks H0↔H1 (`Destination Net Unreachable`, proving zero NIC-internal shortcut); `POST /links` hot-rewires the link, eBGP reconverges automatically, and hardware `ibv_rc_pingpong` recovers cleanly.
  - **Host Safety Rules (CRITICAL)**:
    - **NEVER switch Mellanox PF to `switchdev` + `tc mirred`** on Linux 7.0 + DOCA OFED 26.01 (causes host kernel panic and kdump OOM deadlock). Always use Legacy SR-IOV + `PF1 enable_roce=false` + 25G DAC loopback.
    - `enp1s0f*`, `zctap*`, `zcbr*` are configured unmanaged in `/etc/NetworkManager/conf.d/99-unmanaged-mlx.conf` so NetworkManager does not run DHCP on lab ports (bring up manually with `ip link set enp1s0f0np0 up && ip link set enp1s0f1np1 up`).
    - Ryzen 9 7945HX `amdgpu` GFXOFF hang workaround (`amdgpu.ppfeaturemask=0xfff73fff`) is permanently configured in `/etc/default/grub.d/99-amdgpu-gfxoff.cfg`.
  - See [netsim/scripts/zcube/HARDWARE.md](../../../../netsim/scripts/zcube/HARDWARE.md) for the full ZCube hardware wiring & acceptance steps (note: user prefers **real NOS images + hardware RoCEv2 verification** over pure-math `flowsim`).

### 8. Huawei HCIE Full Local Lab & Shared `ensp-pod` Memory Optimization

- **S6730H-V2 Shared `ensp-pod` Memory Optimization (`21.6 GiB → ~5.3 GiB` for 6 switches!)**:
  - Built into `internal/runtime/ensppod/{agent.go,pod.go}`:
    1. Automatically enables **16 GiB in-RAM `zstd` `zram`** (`swappiness=100`, `page-cluster=0`) inside the `5.10.0-ensp` Pod kernel — VRPv8 S6700 cold anonymous memory compresses **`8.6–8.9 : 1`** at pure RAM speed with zero disk I/O.
    2. Patches eNSP Pro `utils.setup_huge_page` to **`nr_hugepages=0` + `nr_overcommit_hugepages=1200`** (on-demand 2 MiB HugePages), eliminating **~2.4 GiB** of idle pre-locked HugePages for 6 switches.
    3. Sets local `switchPod` (`huaweis6700` / `x-s6730-fast`) virtual guest RAM to **6.5 GiB** (`6656 MiB`, override via `NETSIM_S6700_POD_MAX_MB`) so VRPv8 `MemReli` stays safely under its `85%` overload threshold (preventing `0x801f2e` `GE1/0/1..10` subcard rejections), while `reclaim_switch_memory()` + `virtio-balloon free-page-reporting` holds **6× NAC S6730H-V2** steady-state Host PSS to **`~5.1–5.3 GiB` (`~870–900 MiB/switch`)**.
- **Unified `huaweiwlan` Shared AC + AP `ensp-pod` (`~5.5 GiB → ~4.09 GiB` for 1 AC + 2 APs!)**:
  - Built into `internal/runtime/ensppod/{manager.go,pod.go,agent.go}` & `internal/sandbox/manager.go`:
    - `huaweiac` (`AirEngine9700-S`) and `huaweiap` (`AirEngine5773-21`) with `driver: "ensp-pod"` automatically share ONE `huaweiwlan` Pod VM (`4.5 GiB` virtual RAM / `6 vCPUs`, override via `NETSIM_WLAN_POD_MAX_MB`), rootlessly staging `AP_qemu.tar.gz` into `huaweiwlan-base.qcow2` once (`root=/dev/vda1` avoids `LABEL=ENSP_SW` collision with the read-only AP disk).
    - Runs AC (`d*_VPNF_TOR`) + multiple ARM Fit APs (`vpnf -t ap`, `MultiGE0/0/0` + `Wlan0/0/1`) inside one `zstd zram` + on-demand HugePages VM (`~4.09 GiB` Host PSS for 1 AC + 2 APs; AC boots in ~42s, APs in ~20–27s).
    - Never injects `libne8k_fastio.so` into AC/Switch containers (NE8000-only) and always creates container `eth0` to match eNSP `guest_start.py`.
- **Full 31-Node Local HCIE-Datacom Lab (`netsim/scripts/hcie/`)**:
  - Orchestrates the entire HCIE exam topology locally on a 21 GiB host (`~13.7 GiB` total VM PSS, `~4.4–5.0 GiB` free):
    - 6× NAC S6730H-V2 (`X_T1_AGG1/ACC1/ACC2`, `X_T2_AGG1/ACC1/ACC2` in 1 shared `huaweis6700` Pod, `~5.3 GiB`)
    - WLAN: `X_T1_AC1` (`huaweiac`) + `X_T1_AP1` + `X_T2_AP1` (`huaweiap`) in 1 shared `huaweiwlan` Pod (`~4.09 GiB`) + `Terminal05` (`wifi-sta`, `~0.16 GiB`, shared 802.11 bridge, pre-installed `wifi-up`/`wifi-scan`/`wifi-status`/`wifi-down`/`telnet` helpers with `setsid` backgrounding)
    - 1× Redirect Core `X_T1_Core1` (`x-s5700-redirect`, `768 MiB`, supports untagged & 802.1Q Trunk multi-VLAN `traffic-redirect`) + 2× ISP (`ISP1`, `ISP2`, `huaweis5700`, `~0.78 GiB`) + 1× `X_T1_FW1` (`x-usg6000v`, `~0.57 GiB`)
    - 10× AR2200: `3×` full-board `x-ar2220-full` (`X_T1_Export1/2`, `Y_Export1`, `512 MiB` each, native `GE4/0/0 + Vlanif201/202` via `8FE1GE` and `GE2/0/0` via `1GEC`) + `7×` lightweight `huaweiar2200` (`6× PE`: `X/Y/Z_PE1~2` + `Z_Export1`, `288 MiB` each)
    - NAC & Servers (7 containers): `RAD` (`10.1.60.2`, FreeRADIUS secret `Huawei@123`, auto-bootstrapped TLS certs for EAP-PEAP/MSCHAPv2 & EAP-MD5, accounts `hr`/`market`/`procure`/`finance` with `Huawei@123` + `Tunnel-Private-Group-Id` VLAN pool names), `terminal01`/`Terminal02` (`nac-host` w/ `/root/dot1x.conf`), `Server_switch` (`br0`), `Srv_60_99` (auto-starts TCP `3389` responder for FW1 `Guest_Service`), `Srv_60_100`, `Client1`.
  - Read [HCIE handoff](../../../HCIE/README.md) before starting. The 31-node topology has 53 links including the shared RF medium. Check VRP readiness and per-command errors. The gateway probe covers local DHCP only. Regenerate MobaXterm sessions after recreation.
  - Commands: `python3 netsim/scripts/hcie/lab.py up` → `python3 netsim/scripts/hcie/preconfig.py` (configures all 7 containers + FreeRADIUS + 21 Huawei devices) → `python3 netsim/scripts/hcie/export_mobaxterm.py --host 10.0.0.10` (HCIE grouped `.mxtsessions` with Consolas 10 + Cisco syntax; or use generic `$CLI mobaxterm <SBX> --host 10.0.0.10 --out <file>.mxtsessions` for any sandbox) → `python3 netsim/scripts/hcie/lab.py status` / `down`.
- For standalone/split wired NAC testing (`example/准入认证.txt`), also see [S6730H-V2 NAC](./references/s6730_nac.md) (`NAC_POD=1 bash netsim/scripts/nac/native.sh` or `bash netsim/scripts/nac/run.sh`).

### 9. Low-latency standalone AR2200 and S6730H-V2

For local forwarding latency tests, select `x-ar2200-fast` or `x-s6730-fast` with `driver=qemu` and `worker=local`. Check template readiness first. These variants leave stock images, snapshots and NE8000 Pod defaults intact. The AR trades additional idle CPU for lower latency. S6730H-V2 can still show latency spikes. See [measurements and test commands](../../../netsim/scripts/latency/README.md). For the full HCIE NAC exercise use section 8.

### 10. Local image templates and HCIE labs

Keep launch defaults, lab usage and known limits together in each local image YAML under `images/templates/`. Use the description field for lab notes. For worker1, `images/worker1/templates/` contains local copies of resolved worker settings. Check live settings with `$CLI --remote templates` before use. The filename without .yml or .yaml is the template ID. The registry scans `images/qemu/<id>/` and `images/qemu/<id>-<version>/` in directory name order and selects the first matching directory with recognized disks. Use distinct IDs for variants. Check the resolved image_name, disks and ready status with `$CLI templates` after loading templates at daemon startup. Avoid restarting an active lab. A topology JSON references these IDs and defines nodes and links. Device CLI configuration is separate.

#### 镜像 YAML 格式

新增或调整镜像时，每个版本或增强变体使用独立的 `images/templates/<id>.yml`。先核对同类模板和镜像实际要求。以下两份示例取自本地已加载的配置。

`x-usg6000v.yml`

```yaml
---
type: qemu
vendor: huawei_vrp5
name: USG6000V
description: "Huawei USG6000V eNSP lab。V500R005C10SPC300，仅用于隔离实验。首次登录更改密码。GE0/0/0 管理，GE1/0/0 起为业务口。已验证直连双向 ICMP，跨区转发未测。"
icon: huaweisw.svg
cpu: 1
ram: 2048
ethernet: 8
eth_name: [GE0/0/0, GE1/0/0, GE1/0/1, GE1/0/2, GE1/0/3, GE1/0/4, GE1/0/5, GE1/0/6]
eth_format: "GE0/0/{0}"
console: telnet
qemu_arch: x86_64
qemu_version: 2.12.0
qemu_nic: e1000
qemu_options: -machine type=pc,accel=kvm -serial mon:stdio -nographic -no-user-config -nodefaults -rtc base=utc -cpu host -vga std
...
```

`alpine-host.yml`

```yaml
---
type: container
name: AlpineHost
description: "Lightweight Alpine Linux verification host (ping/ip/socat/nc)。轻量连通性测试，使用 exec 控制台运行 ping、ip、socat 和 nc。"
vendor: linux
cpu: 1
ram: 64
ethernet: 4
eth_format: eth{0}
console: exec
docker_image: m.daocloud.io/docker.io/alpine/socat:latest
```

| 字段 | 填写规则 |
|---|---|
| `type`、`name`、`vendor` | 类型用 `qemu` 或 `container`。名称用于显示，厂商标识选择控制台交互规则，例如 `h3c_comware`。 |
| `description`、`icon` | 说明中记录版本、用途、实测范围和已知限制。图标可选。 |
| `cpu`、`ram`、`ethernet` | 分别填写虚拟 CPU 数、内存 MiB、网口数。保留设备要求的固定网口数。 |
| `eth_name`、`eth_format` | 按网卡顺序优先使用明确列出的名称。缺项按格式生成，`{0}` 从 0 开始，`{1}` 从 1 开始。都未指定时使用 eth0、eth1 等。 |
| `console` | 上述 QEMU 示例用 `telnet`，容器用 `exec`。 |
| `qemu_arch`、`qemu_version`、`qemu_nic`、`qemu_options` | 按已验证模板填写架构、版本信息、网卡型号和启动参数。HCL 需要保留 PCnet、CPU 特性和 `-serial null -serial stdio` 的顺序。 |
| `pci_mode` | 需要 PCI 多功能模式时填 `multifunction`，例如 S5800 的 55 个端口。 |
| `docker_image` | 容器的完整镜像引用。注册就绪后仍需确认宿主机能获取该镜像。 |

QEMU 磁盘按总线命名，例如 `hda.qcow2`、`virtioa.qcow2`、`sataa.qcow2`。多盘镜像保留原始顺序。由 netsimd 解析 `id`、`image_dir`、`disks` 和 `ready`。把 `worker`、`driver`、`wait_ready` 和 `pic_slot` 放在拓扑 JSON 的节点中。

修改后检查 YAML 能否解析。模板加载后用 `$CLI templates` 核对实际镜像、磁盘、端口及厂商。新镜像再做冷启动和接口互通测试，分别记录结果。

#### Device selection

- For H3C Comware 7 on local AMD use `msr36_hcl` (MSR36-20, 11 ports) and `s5800_hcl` (S5820V2-54QS-GE, 55 ports). Keep the supplied HCL AMD templates, including the PCnet adapter, second serial console and switch PCI multifunction mode. Use `driver=qemu` and `wait_ready=true` to interrupt first-boot DHCP auto-configuration. See [HCL instructions](../../../../netsim/scripts/hcl/README.md) and start with `$CLI create --file netsim/scripts/hcl/pair.json`. Check STP forwarding before pinging. Serial WAN ports have not been tested.
- NE8000 supports configurable PIC slots. Match each node to the lab diagram or supplied interface configuration when creating it with `ensp-pod`. For example, GE0/3/0 means `pic_slot` 3 in the topology or `--pic-slot 3` on the CLI. Use the same slot in link endpoints and device commands. Select a matching Pod snapshot if available. Slots 1 through 9 are supported, with 5 as the fallback when unspecified. The standalone QEMU YAML lists the stock GE0/7/x ports.
- For USG6000V use `x-usg6000v`, local standalone QEMU, 1 vCPU, 2048 MiB and all eight e1000 NICs. GE0/0/0 is management. GE1/0/0 through GE1/0/6 are data ports. Keep this legacy image isolated. Wait for the login prompt and complete the first-login password change. See [USG6000V lab](../../../../netsim/scripts/usg6000v/README.md) for the scoped ICMP test. Only direct peer connectivity was verified.
- For S5700 interface `traffic-redirect` use `x-s5700-redirect` on local QEMU (`ram: 768`). Host-side `s5700_redirect` has been removed from `netsimd`. Wait for STP forwarding and next-hop ARP before applying `ip-nexthop`. Verified for both **untagged links and 802.1Q Trunk single/multi-VLAN links** (per-VLAN ARP + OSPFv2 LSU/IPv4 prefix learning rewrites `src_mac`, `dst_mac`, target VLAN Tag, and IPv4 TTL inside the guest relay). See [redirect lab](../../../../netsim/scripts/redirect/README.md).
- For full-board Huawei AR2220 with L2 switching (`Vlanif` / `access` / `trunk` / `hybrid`) use `x-ar2220-full` on local QEMU (`virtio-net-pci`, 17 ports: Slot 0 `GE0/0/0~2`, Slot 1 `4GEW-T GE1/0/0~3`, Slot 2 `1GEC GE2/0/0`, Slot 4 `8FE1GE Eth4/0/0~7 + GE4/0/0`). Includes a zero-dependency `PACKET_AUXDATA` `ar-port-bridge` that restores Linux 3.0.21-stripped 802.1Q VLAN tags and pads runt frames; wait ~5–6s after `<Huawei>` for Slot 2/4 boards to register (`~15s` cold boot total). See [AR2220 full build](../../../../netsim/scripts/ar2220/README.md).

From the NET workspace root, after defining CLI as above, start and inspect the two-firewall topology with the following commands.

```bash
SBX=$($CLI create --file netsim/scripts/usg6000v/pair.json --id-only)
$CLI list
```

## Critical Operational Guidelines

1. **Default Interaction Convention (API for Topology, Direct Telnet/SSH for Devices)**:
   - Use **`netsimd` REST API / MCP / `netsim_cli.py`** for topology orchestration & lifecycle only: creating sandboxes (with optional `startup_config` auto-apply), **persistent sandbox & single-node `stop` / `start` / `wipe`** (preserves qcow2 overlays & `state.json` across `netsimd` restarts), one-click `export-configs` (`.tar.gz` bundle of `lab.json` + `configs/<node>.cfg`), fast-booting nodes (`pod-bake` / Golden Snapshots), hot-wiring links, rootless Internet access (`nat_cloud` via `slirp4netns --netns-type=tapfd` with DHCP/DNS/NAT & live `/forwards` WebUI proxy), QEMU graphical display (`vnc: true` → `access.vnc`), fault injection, packet capture, topology export (`format=lab|svg|unl|json`), and checkpoint/reset.
   - For **CLI interaction & troubleshooting on routers/switches**, **prefer connecting directly to each node's native raw-passthrough Telnet (`access.telnet`) or SSH (`access.ssh`)** (unified password: `Huawei@123`) via standard `telnet`/`ssh`/`paramiko`/`netmiko`/TCP socket. Do **NOT** use WebSocket console (`/console/ws`), and avoid hiding real device output/errors behind vendor-specific HTTP `/config` or `/exec` retry wrappers (keep generic commands 100% raw & multi-vendor safe).
2. **Always bypass proxy for localhost / LAN**: `HTTP_PROXY` may be set in the shell. Use `netsim_cli.py` or pass `curl --noproxy '*'`.
3. **BFD & Placement**:
   - For the S6730H-V2 wired NAC lab, use `driver=ensp-pod` for the local NAC image or `driver=qemu` for the split exercise in section 8.
   - **Elastic Shared `ensp-pod` (`--driver auto|ensp-pod`)**: Huawei eNSP Pro appliances (`huaweine8000`, `huaweis6700`, `huaweiac`) can share one elastic `5.10.0-ensp` KVM Pod VM per sandbox and template (with `virtio-balloon free-page-reporting=on` for dynamic scale-up/scale-down). With baked **Golden Pod Snapshots** (`pod-bake`), a 4-node NE8000 Pod restores in **~7–10s** (`boot_source=pod_snapshot`) and still scales dynamically beyond prebaked slots!
   - **Offline-Baked FastIO (`libne8k_fastio.so`) & Image Decoupling**: All custom image modifications (`x-ar2220-full`, `x-s5700-redirect`, `huaweis6700` NAC adapter, `huaweine8000` FastIO + PIC slots 1–9, and `ensp-pod` base overlays) are built **offline** under [scripts/images/README.md](../../../../netsim/scripts/images/README.md) — `netsimd` carries ZERO embedded `.so` binaries, ZERO ELF patching, and ZERO runtime `docker commit`. Stock NE8000 `libsfe.so` opens data ports via `pcap_open_live(..., to_ms=-1)` + `usleep(5000)` (`~16.5 ms` 2-hop transit); baking `libne8k_fastio.so` into `/etc/ld.so.preload` via `build_pod_base.py huaweine8000` switches it to `pcap_set_immediate_mode(1)` + `poll(fd, 50ms)` (**28.7× lower 2-hop latency `16.46 ms → 0.57 ms`**, **9× fewer idle wakeups**, zero CPU pinning).
   - Keep peers needing tight BFD (`3–50ms`) on the **same worker/Pod** (`--worker local` or `--worker worker1`); cross-host VPN RTT is ~5ms, so use `100ms` BFD across hosts.
   - Pass `--driver qemu` only if you explicitly want standalone per-node QEMU Golden Snapshot mode.
4. **Device-Specific Gotchas**:
   - **Huawei NE8000 (`huaweine8000`)**: VRPv8 requires `commit` (and may briefly report `system is busy` right after cold boot — normal device behavior). Runs automatically in `ensp-pod` (~1.7GB/node, auto-injects `libne8k_fastio.so` event-driven I/O for `~0.57 ms` 2-hop latency / `51–178 µs` per hop, and auto-runs `phy_sim_proto_d` + `tc mirred` when wired to non-eNSP peers like AR2200/Cisco/Alpine). Choose the PIC slot to match the lab as described in Section 10. Password defaults to `Huawei@123`. Locally fits up to 4× NE8000 (~9GB; baked `huaweine8000-n4-slot5` restores in ~7–10s); put 6+ NE8000s on `worker1` (101GB free RAM).
   - **Huawei AC / AP / Wi-Fi STA (`huaweiac`, `huaweiap`, `wifi-sta`)**: See Section 5 above (`GE0/0/1` on AC, `MultiGE0/0/0` + `Wlan0/0/1` on AP, `wlan0` on STA, `ap_id` guaranteed `1..127` for per-AP dBm RSSI via `simwifinl`).
   - **Huawei S5700 (`huaweis5700`, `x-s5700-redirect`)**: STP is enabled by default (15s forwarding delay); configure `undo stp enable` for instant L2 forwarding in tests. On `V200R001C00`, avoid running `screen-length 0 temporary` followed by a full `display current-configuration` (can wedge the `con0` serial UART task — use paged `---- More ----` or section-by-section `display current-configuration configuration ...` instead). Also watch for `Unselect` LACP Eth-Trunk members looping VLAN 1 `0x9998` broadcasts with S6730H-V2; `shutdown`/`undo shutdown` (>15s interval) clears it.
   - **F5 BIG-IP LTM VE (`bigip`)**: See Section 6 above. Always pass matching `uuid` + `first_mac` (BAM 3.1); wait ~2–2.5 min on cold boot for `mcpd`/TMM to enter `Active:Standalone`; keep only 1 NIC per VLAN (`vmw-compat`) and use L2 bridges for multi-host `external`/`internal` VLANs.
   - **Cumulus VX 5.12 / SONiC-VS 202511 (`cumulus-vx`, `sonic-vs`)**: See Section 7 above. SONiC-VS ships with mock `AS 65100` AND `ip protocol bgp route-map RM_SET_SRC` (`set src 10.1.0.1`) — always run `no router bgp 65100` + `no ip protocol bgp route-map RM_SET_SRC` BEFORE applying custom Loopback0 VTEP BGP routes (otherwise Zebra rejects routes as `B>r`). `bfdd` exists inside `bgp` container (`/usr/lib/frr/bfdd -d -A 127.0.0.1 -P 0`). For SONiC-VS EVPN-VXLAN data plane, use Linux kernel `vxlan` + `bridge` + `VrfRoce` with Anycast GW MAC/IP directly on `br100`/`br200` (eliminates unknown-unicast DUPs and enables FRR EVPN RT2 MAC+IP Symmetric IRB). For multi-VF Mellanox ConnectX-4 Lx hardware RoCEv2 (`mlx5_ib`) over 25G DAC loopback (Legacy SR-IOV, ZERO `switchdev`), set **`bridge link set dev enp1s0f0np0 hwmode vepa`** (IEEE 802.1Qbg) in addition to distinct per-VF VLANs + `PF1 enable_roce=false`, so cross-rack same-VLAN (L2VNI) VF-to-VF frames exit the 25G DAC instead of being dropped inside PF0's default VEB! For **multi-Gbps zero-copy throughput (`~7.84 Gbps peak / 6.25 Gbps avg, 55–68 µs` cross-rack EVPN-VXLAN with `seq_err=0`)**, `netsimd` supports per-node `nic_model: "virtio-net-pci"` + `vhost_taps` (`vhost=on, rx_queue_size=1024` over `vnet_hdr` `zctap*`/`zcbr*` bridges ignored by NetworkManager) paired with `docker pause syncd` inside SONiC-VS (zero userspace `AF_PACKET` copies, FRR runs directly on kernel `eth1..4`). See [roce_evpn README](../../../../netsim/scripts/roce_evpn/README.md).
   - **Alpine Verification Host (`alpine-host`)**: Uses BusyBox `ip` (use `ip addr show`, not `ip -br addr`). Supports 802.1Q VLAN sub-interfaces (`ip link add link eth0 name eth0.10 type vlan id 10`). Multi-NIC containers (`ethernet: 3+`) can act as transparent L2 switches via Linux `br0` (`stp_state 0`).
5. **Do NOT disturb existing EVE-NG VMs on `10.0.0.20`**: `netsim-worker` coexists read-only with EVE-NG on port `18080`. Always destroy your own sandboxes after experiments.

## References & Examples

- Standard `*.lab.json` topology library with normalized `0..1000` canvas coordinates & `annotations`: [netsim/labs/README.md](../../../../netsim/labs/README.md) (`nat-cloud-starter`, `roce-evpn-v2`, `roce-evpn-vhost`, `hcie-t1-pod`, `hcie-full-pod`, `nac-s6700`, `hcl-pair`, `usg6000v-pair`; export live sandboxes via `?format=lab`, update live coordinates via `PATCH /layout` or `$CLI layout`)
- Master custom image & offline build guide (AR2220, S5700 redirect, S6700 NAC, NE8000 FastIO/PIC, eNSP-Pod bases): [scripts/images/README.md](../../../../netsim/scripts/images/README.md)
- NE8000 internals (how offline PIC slots 1–9 and FastIO `libne8k_fastio.so` work/verified): [ne8000_internals.md](./references/ne8000_internals.md)
- Full REST API, MCP Tools/Resources (`POST /mcp` & `--mcp-stdio`), and vendor profile reference: [api_and_mcp.md](./references/api_and_mcp.md)
- Ready-to-run reference labs in `scripts/`:
  - `roce_evpn/{hw_setup.sh,lab.py,README.md}` (RoCEv2 SONiC EVPN-VXLAN Fabric V2 with 4× real Mellanox `mlx5_ib` hardware offload, L2VNI/L3VNI, Anycast GW, BFD ECMP failover)
  - `e2e_verify.py` (AR2200 + S5700 + Alpine + MCP + Reset)
  - `lab_mpls_ar2200.py` (4× AR2200 MPLS L3VPN + IS-IS + LDP + BGP VPNv4 + MPLS PCAP)
  - `lab_srv6_ne8000.py` (2× NE8000 SRv6 TE Policy + EVPN + SBFD + SRv6 PCAP)
  - `verify_ensp_pod_driver.py` (Elastic shared `ensp-pod` NE8000 + 15ms SBFD + Alpine hybrid bridge + dynamic scale-up/down)
  - `verify_hybrid_cluster.py` (Local Huawei AR2200 <-> Remote 58 Cisco vIOS OSPF + Live PCAP Stream)
