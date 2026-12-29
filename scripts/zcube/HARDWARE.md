# ZCube 缩比实验 · 虚拟交换机与硬件 RoCEv2

目标是让外部程序可以改接线、下发交换机配置、发起 RDMA 负载，再用抓包和计数器判断实际路径。优化策略和评分由调用方维护。H0 到 H3 代表四个双口计算端点，可先用 CPU 内存运行 verbs。实验不需要购买 GPU，也无法据此测量 GPU 计算时间或 GPUDirect 性能。

## 当前能运行什么

| 实验 | 转发路径 | 状态 |
| --- | --- | --- |
| [八台 QEMU](README.md#soft-roce) | Debian RXE → Linux 路由节点 → Linux 路由节点 → Debian RXE | 已验证四条组间链路，见 [抓包计数](live-result.json) |
| 虚拟交换机 | RXE → SONiC-VS 或 Cumulus VX → RXE | 已验证跨两种 NOS 的 RXE 与 eBGP 互通 |
| 硬件端点 (2 VF 最小闭环) | mlx5 VF0 (VLAN 101) → PF0 → 25G DAC → PF1 (`enable_roce=false`) → Cumulus VX ↔ SONiC-VS → PF1 → 25G DAC → PF0 → mlx5 VF1 (VLAN 102) | **已实测贯通**（`ib_send_lat` 302.5 µs avg，`ib_write_bw` 127.7 Mbps peak，UDP 4791 抓包与拔线隔离均通过） |
| 完整 4 交换机 8 VF 硬件 ZCube | 4× 双轨硬件 VF 节点 (`netns`) + 4× SONiC/Cumulus (BGP Unnumbered 热拔插) | 下一步基于 2 VF 闭环直接扩展 |
| [流级回放](FLOWS.md) | 纯数学流体模型，无虚拟机和报文 | 可选（优先使用真实镜像 + 硬件仿真） |

## 25G DAC 双口硬件 RoCEv2 贯通实测（2026-12-15 已验证，全程零 Switchdev）

> **安全红线**：在本机 Linux 7.0 + DOCA OFED 26.01 (`mlx5_core`) 环境下，**禁止将 PF 切换到 `switchdev` + `tc mirred`**（会引发宿主机内核崩溃及 kdump OOM 死机）。必须保持 `PF0` 为 **Legacy SR-IOV**，靠“每 VF 独立硬件 VLAN + 25G DAC 物理回环 + `PF1` 关闭 `enable_roce`”强制流量穿过虚拟交换机。

### 关键硬件与仿真器配置要点

1. **关闭 `PF1` 硬件 RoCE 分流（关键！）**：`PF1`（`0000:01:00.1`）默认 `enable_roce=true`，会直接把从 25G DAC 进来的 UDP 4791 帧截胡进 `rx_vport_rdma_unicast_packets`，导致报文进不了 Linux VLAN 子接口和 TAP。仅对 `PF1` 关闭硬件 RoCE 即可将其变为纯 25G L2 透传口（`PF0` 与所有 VF 保持 100% 硬件 RoCEv2）：
   ```bash
   sudo devlink dev param set pci/0000:01:00.1 name enable_roce value false cmode driverinit
   sudo devlink dev reload pci/0000:01:00.1
   ```
2. **每 VF 强制独立硬件 VLAN**：在 `PF0`（Legacy 模式）下执行 `ip link set enp1s0f0np0 vf 0 mac 02:81:00:00:01:01 vlan 101 spoofchk off state enable` 和 `vf 1 ... vlan 102`，确保 PF0 内部无法短路，报文必须经 25G DAC 送达 `PF1.101` / `PF1.102` → `zcbr101` / `zcbr102` → `zctap101` / `zctap102`。
3. **`netsimd` 多 TAP 与短帧修复（已合入 `internal/dataplane/endpoints.go`）**：
   - `NewTapBridgePort` 改为先 `syscall.Open("/dev/net/tun")` + `TUNSETIFF` + `SetNonblock` 再封装 `os.File`，彻底解决第 2+ 个 TAP 在 Go netpoller 下阻塞收包的问题。
   - `TapBridgePort.readLoop` 对 VLAN 剥离后 `< 60 B`（如 56 B ARP）帧自动补零至 60 B，确保 SONiC-VS（QEMU `e1000`）正常接收。
4. **NetworkManager 隔离**：`/etc/NetworkManager/conf.d/99-unmanaged-mlx.conf` 已永久忽略 `enp1s0f*`、`zctap*`、`zcbr*`。

### 实测数据（Cumulus VX 5.12 AS 65001 ↔ SONiC-VS 202511 AS 65100 eBGP）

- **端到端 Ping** (`zc-h0 10.101.0.2 → zc-h1 10.102.0.2`)：`ttl=62`（精确经过 2 跳 L3 路由），RTT `0.945–1.06 ms`。
- **硬件 `ibv_rc_pingpong`** (`-s 4096 -n 500 -m 1024`)：`58.62 Mbit/sec`（`1118 µs/iter`），`zctap101` 实抓双向 `UDP 4791` 报文。
- **硬件 `ib_send_lat`** (`-s 64 -n 500 -m 1024 -F`)：单向硬件 RDMA 时延 **`222.90 µs min / 302.46 µs avg / 455.37 µs P99`**。
- **硬件 `ib_write_bw`** (`-s 4096 -t 8 -n 2000 -m 1024`)：**`127.7 Mbps peak / 76.9 Mbps avg`**，`mlx5_3` 硬件计数 `rx_write_requests=2074`，`SW_A ↔ SW_B` 实转 `119,460 包 (127.4 MB)`；突发 `tx_depth=128 × 64 KiB` 可真实触发虚拟交换机队列丢包与硬件 `packet_seq_err` / `out_of_sequence` 重传。
- **拔线隔离与热重连验证**：`DELETE /api/v1/sandboxes/{id}/links/{link_id}` 断开 `Cumulus ↔ SONiC` 后立刻 `Destination Net Unreachable`（排除网卡内部短路）；`POST /links` 热重插后 eBGP 自动重收敛，硬件 `ibv_rc_pingpong` 立刻恢复。

## 单口无缆硬件基线（已验证）

本机 ConnectX-4 Lx 固件 14.32.1912，PF0 为 legacy 模式，无载波。两个 VF 设置 state enable，分别位于 zc-vf0、zc-vf1，地址为 10.81.250.1/30 和 10.81.250.2/30。网络命名空间隔离 IP 路由，RDMA 子系统仍为 shared。脚本按 PCI 设备和 IPv4 地址查找 mlx5 设备与 RoCEv2 GID。

首次实测 RC pingpong 4096 B × 1000 轮为 4.82 µs/轮，ib_send_lat 64 B × 5000 平均 1.00 µs、P99 1.19 µs，ib_write_bw 65536 B × 10000 平均 50.28 Gbit/s。删除并重建 VF 后复测写带宽 50.57 Gbit/s。流量在网卡内部转发，未经过 DAC、netsimd 或虚拟交换机，不能作为物理线速。

在本目录运行 [single_pf.sh](single_pf.sh)，依赖 iproute2、ibverbs-providers、ibverbs-utils、perftest 和 ping。仅用于本机专用空闲 PF0，保持无缆，接入外部网络前先清理。状态不会在重启后自动恢复。

```bash
sudo bash single_pf.sh up    # 仅在尚未创建时执行
sudo bash single_pf.sh test  # 已运行的环境从此处复测
sudo bash single_pf.sh down  # 结束实验，删除两个命名空间并将 PF0 VF 数恢复为零
```

## 单卡双口接线假设

本机 ConnectX-4 Lx 的两个端口用一根 25G DAC 对接。计划在 PF0（enp1s0f0np0）创建 8 个 VF，每个端点分配两个 VF。PF1（enp1s0f1np1）接收带标签帧，每个 VLAN 子接口各用一个独立 Linux bridge 和 TAP。表中编号仅供实验规划，未占用这些资源。

| 端点 | A 侧 VF / VLAN / 交换机 | B 侧 VF / VLAN / 交换机 |
| --- | --- | --- |
| H0 | 0 / 101 / A0 | 1 / 102 / B0 |
| H1 | 2 / 103 / A1 | 3 / 104 / B0 |
| H2 | 4 / 105 / A0 | 5 / 106 / B1 |
| H3 | 6 / 107 / A1 | 7 / 108 / B1 |

A0、A1 各连 B0 和 B1。四条组间链路留在 netsimd 内部。沿用 [mini.json](mini.json) 的逻辑接线和 IPv4 地址规划，换交换机镜像时需按模板映射实际接口名并配置路由。以 H0 到 H3 为例，预期单向路径如下。

```text
H0 VF0 → PF0 → DAC → PF1.101 → bridge101 → TAP101
       → A0 → B1
       → TAP108 → bridge108 → PF1.108 → DAC → PF0 → H3 VF7
```

两次经过同一根线。所有端点共享物理口和软件转发资源，不能把每条虚拟链路当成独享 25G。需要实测 VF 的 VLAN 处理、PF1 对 UDP 4791 的硬件分流及回程转发。若 PF1 收到帧而 TAP 无包，先查 VLAN、MAC 和网卡分流。不要将不同 VLAN 合入同一无隔离网桥。

## 分阶段验收

1. 接线前后只读检查，记录初始 VF 数、端口状态和管理网归属。双口回环测试需确认两口均有载波且 RDMA 链路可用。保留管理网配置。

   ```bash
   rdma link
   for dev in enp1s0f0np0 enp1s0f1np1; do
     ip -d link show dev "$dev"
     cat /sys/class/net/"$dev"/{carrier,device/sriov_numvfs,device/sriov_totalvfs}
   done
   ```

2. 先用 RXE 验证两台虚拟交换机之间的静态路由。随后仅接入 VF0 和 VF7，分别放在隔离的端点环境。确认端点实际绑定 mlx5 设备和正确的 RoCEv2 GID，检查双向路由、邻居表和 MTU。
3. 运行 ibv_rc_pingpong，记录两端完成情况和物理口计数器增量。在两个 TAP 和 A0–B1 同时核对对应源目 IP 的 UDP 4791。单凭 ping 或 verbs 成功不能排除本地捷径。
4. 在无备用路由时断开沙盒内 A0–B1，重新发起测试应失败。恢复后再次成功才算通过。若仍成功，排查 VF 内部直通或其他路由。
5. 扩展到八个 VF，逐条复测四条组间链路。销毁沙盒后单独核对并恢复本次新增的 VF、VLAN 和网桥。虚拟交换机的队列行为不能用来推断物理 ASIC 的 PFC、ECN 性能。

## 代码入口

- [live.py](live.py) 的 topology 生成接线，config 按链路顺序分配网段，configure 通过 Debian 控制台下发命令，verify 运行 RXE 测试。切换 NOS 还需适配登录流程、接口命名和配置命令。
- [Manager.AddExternal](../../internal/sandbox/manager.go) 将 tap_bridge 注册为单口 ext0 节点。[NewTapBridgePort](../../internal/dataplane/endpoints.go) 打开 TAP 并可挂到已有网桥。两者均不分配 VF，也不负责宿主机 VLAN 生命周期。
- 后续硬件适配需提供 VF 分配与归还、端点隔离、GID 选择和失败回滚。rdma-hardware、mlx5-sriov 目前只是设计名称，不能直接写入启动模板。
