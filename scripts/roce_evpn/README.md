# RoCEv2 SONiC EVPN-VXLAN Fabric V2（Mellanox 硬件卸载版）

基于 EVE-NG 社区经典实验 [RoCEv2 SONiC EVPN-VXLAN Fabric V2](https://labhub.eve-ng.top/labs/rocev2-sonic-evpn-vxlan-fabric-v2) 1:1 复刻，并在本机平台上从软件 Soft-RoCE（RXE）升级为 **4 端点全硬件 Mellanox ConnectX-4 Lx（`mlx5_ib`）RoCEv2 硬件卸载**，全程经 25G DAC 物理回环 + `netsimd` 虚拟链路线速穿过 4 台真实 **SONiC-VS 202511** 交换机。

## 拓扑与地址规划

| 角色 | 节点 | AS / VTEP | 互联接口 / 终端 |
|---|---|---|---|
| Spine | `Spine1` | AS `65000` / `10.45.255.1/32` | `Ethernet0` (`10.45.0.1/30` ↔ `Leaf1:Ethernet0`), `Ethernet4` (`10.45.0.5/30` ↔ `Leaf2:Ethernet0`) |
| Spine | `Spine2` | AS `65000` / `10.45.255.2/32` | `Ethernet0` (`10.45.0.9/30` ↔ `Leaf1:Ethernet4`), `Ethernet4` (`10.45.0.13/30` ↔ `Leaf2:Ethernet4`) |
| Leaf | `Leaf1` | AS `65101` / `10.45.255.11/32` / RMAC `02:45:ff:00:00:11` | `Ethernet8` → `RDMA-A` (VLAN 100 / L2VNI `10100`), `Ethernet12` → `RDMA-B` (VLAN 200 / L2VNI `10200`) |
| Leaf | `Leaf2` | AS `65102` / `10.45.255.12/32` / RMAC `02:45:ff:00:00:12` | `Ethernet8` → `RDMA-C` (VLAN 100 / L2VNI `10100`), `Ethernet12` → `RDMA-D` (VLAN 200 / L2VNI `10200`) |
| 硬件终端 | `RDMA-A` | `roce-a` / `mlx5_2` (GID 3) / VF0 (VLAN 101 → `zctap101`) | `10.45.100.2/24`, GW `10.45.100.1` (`02:00:00:45:ff:01`) |
| 硬件终端 | `RDMA-B` | `roce-b` / `mlx5_3` (GID 3) / VF1 (VLAN 102 → `zctap102`) | `10.45.200.2/24`, GW `10.45.200.1` (`02:00:00:45:ff:01`) |
| 硬件终端 | `RDMA-C` | `roce-c` / `mlx5_4` (GID 3) / VF2 (VLAN 103 → `zctap103`) | `10.45.100.3/24`, GW `10.45.100.1` (`02:00:00:45:ff:01`) |
| 硬件终端 | `RDMA-D` | `roce-d` / `mlx5_5` (GID 3) / VF3 (VLAN 104 → `zctap104`) | `10.45.200.3/24`, GW `10.45.200.1` (`02:00:00:45:ff:01`) |

- **Underlay**：eBGP + 2-Way ECMP + 单跳 BFD（`300ms × 3`，在 SONiC `bgp` 容器中启用 `/usr/lib/frr/bfdd`）。
- **Overlay**：EVPN Type-2（MAC+IP）/ Type-3（IMET）/ Type-5（IP Prefix），L2VNI `10100`/`10200`，租户 VRF `VrfRoce` + L3VNI `10900`（EVPN Symmetric IRB），分布式 Anycast GW MAC `02:00:00:45:ff:01`。

## 关键工程排障与硬件要点

1. **PF0 必须开启 `hwmode VEPA`（IEEE 802.1Qbg，全程零 Switchdev）**：
   - ConnectX-4 Lx Legacy SR-IOV 默认 `hwmode VEB`。当跨机架同 VLAN（L2VNI `10100`：`RDMA-A → RDMA-C`）直接以目标 VF2 MAC (`02:81:00:00:01:03`) 发包时，PF0 内部 VEB 查到本地 VF2 属于不同硬件 VLAN (`101 != 103`) 会直接丢弃而不送上联 25G DAC。
   - 执行 `sudo bridge link set dev enp1s0f0np0 hwmode vepa` 后，所有 VF 帧（含同卡 VF 互访）全部强制经 25G DAC → PF1 (`enable_roce=false`) → `zctap101..104` → SONiC-VS EVPN-VXLAN 转发。
2. **清除 SONiC-VS 默认 `RM_SET_SRC`**：
   - SONiC-VS 202511 预装 `ip protocol bgp route-map RM_SET_SRC`（绑定 mock `Loopback0 10.1.0.1`）。修改 `Loopback0` 后必须先 `no ip protocol bgp route-map RM_SET_SRC`，否则 Zebra 安装 BGP 路由会被内核以 `B>r (rmapsrc 10.1.0.1)` 拒绝。
3. **Anycast GW 直接配置在 `br100`/`br200` 上**：
   - 将 `02:00:00:45:ff:01` 与 `10.45.100.1/24` / `10.45.200.1/24` 直接设在 `br100`/`br200`（而非无 `master br100` 本地 FDB 的 `macvlan`），同时消除未知单播泛洪重复包 (`DUP!`) 并触发 FRR Zebra 原生 EVPN RT2 MAC+IP `/32` 学习与真正 Symmetric IRB（`ttl=62`）。

## 实测结果（2026-12-20，全硬件 `mlx5_ib` + 真实 SONiC-VS 202511）

### 演进对比：从默认 `e1000` (`69 Mbps`) → 零拷贝 `vhost-net` + `virtio-net-pci` (`7.84 Gbps` 零重传！)

通过在 `netsimd` 中新增原生 `nic_model: "virtio-net-pci"` 与 `vhost_taps` 内核 `vhost-net` 零拷贝支持（`rx_queue_size=1024`, `MTU 4500`, `IB MTU 4096`），并在 4 台 SONiC-VS 内 `docker pause syncd` 绕过用户态 `AF_PACKET` 抄包、直接在内核 `eth1..4` 运行 FRR eBGP + BFD + EVPN-VXLAN，全网消除所有用户态逐包拷贝，性能跃升 **80×–157×**：

| 测试路径 | 模式 1：默认 `e1000` + `syncd` (`MTU 1500`) | 模式 2：热调优 Jumbo + 硬件 Pacing `300M` | **模式 3：零拷贝 `vhost-net` + `virtio-net-pci` (`MTU 4500`, `seq_err=+0`)** | 最终提速 |
|---|---|---|---|---|
| **Path 1**：`RDMA-A → RDMA-B`（同机架 Local IRB） | `113 / 77 Mbps`, `242.6 µs` | `380 / 240 Mbps` | **`7.52 Gbps peak / 6.20 Gbps avg`**, **`29.3 µs min / 34.1 µs avg`** | **80× 带宽 / 7.1× 时延** |
| **Path 2**：`RDMA-A → RDMA-C`（跨机架 **L2VNI `10100`**） | `69.4 / 39.8 Mbps`, `587.8 µs` | `330 / 190 Mbps` | **`7.84 Gbps peak / 6.25 Gbps avg`** (`-q 2`), **`54.9 µs min / 62.5 µs avg`** | **157× 带宽 / 9.4× 时延** |
| **Path 3**：`RDMA-A → RDMA-D`（跨机架 **L3VNI `10900`** IRB） | `69.6 / 44.0 Mbps`, `606.8 µs` | `280 / 220 Mbps` | **`6.68 Gbps peak` (`-q 4`) / `5.79 / 5.05 Gbps` (`-q 2`)**, **`59.0 µs min / 68.3 µs avg`** | **115× 带宽 / 8.9× 时延** |

- **双 Spine 链路实抓 PCAP**：
  - 零拷贝高速实抓 `captures/vhost-s1l1.pcap`（`4,000` 帧）与 `captures/vhost-s2l1.pcap`（`4,000` 帧），实证 **4,220 B Jumbo VXLAN (`UDP 4789`, `vni 10900`, RMAC `02:45:ff:00:00:11 > 02:45:ff:00:00:12`) 封装 4,128 B 硬件 RoCEv2 (`UDP 4791`)**，Mellanox 硬件计数 `hw_rx_wr=+8000`、`seq_err=+0`。
  - 原版 `e1000` 模式抓包见 `captures/spine1-leaf1.pcap`（2,076 帧）与 `captures/spine2-leaf1.pcap`（1,288 帧）。
- **故障演练与零短路隔离证明**：
  1. 断开 `Spine1 ↔ Leaf1`：BFD 秒级检出 `10.45.0.1 down`，路由无缝切至 `Spine2`（`0.67 ms`, 0% 丢包），跨机架硬件 RoCEv2 持续通过。
  2. 再断开 `Spine2 ↔ Leaf1`：跨机架 L2VNI (`A → C`) 与 L3VNI (`A → D`) 100% 不通（排除任何网卡内部捷径），同机架 `A → B` 保持 0% 丢包。
  3. 恢复双 Spine 链路：双 BFD `up`、2-Way ECMP 与硬件 RoCEv2 自动恢复（外网网卡 `enp4s0` 全程零触碰）。

## 一键复现

```bash
# 1. 配置 4 个 Mellanox Legacy SR-IOV + VEPA 硬件端点
sudo bash netsim/scripts/roce_evpn/hw_setup.sh up

# 2. 启动 4x SONiC-VS + 4x tap_bridge 沙盒并下发 Underlay/Overlay 配置
python3 netsim/scripts/roce_evpn/lab.py up

# 3. 运行三路径硬件 RoCEv2 验证与故障切换演练
python3 netsim/scripts/roce_evpn/lab.py verify
python3 netsim/scripts/roce_evpn/lab.py failover

# 4. 清理
python3 netsim/scripts/roce_evpn/lab.py down
sudo bash netsim/scripts/roce_evpn/hw_setup.sh down
```
