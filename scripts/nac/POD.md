# S6730H-V2 共享 Pod 实验

同一沙盒的本地 huaweis6700 节点共享一个 QEMU 来宾。VRP 和 sfed 按设备独立运行。测量内存时使用 `python3 pod_memory.py --interval 3`，对每个 pod_id 只计一次 PSS。容器、守护进程和其他镜像还要另留内存。

早期六台实验曾测到约 15.1 GiB 峰值 PSS，稳定后约 13.9 GiB。该轮手工回收过来宾大页。另一轮设置 `NETSIM_S6700_POD_MAX_MB=13312`，出现过 ACC12 启动失败。这些历史数据仅供参考。当前版本使用来宾 zram，实际用量需要在目标拓扑重测。该变量由启动 netsimd 的进程读取，单位 MiB。

## 两台交换机的准入和网关测试

在 NET 工作区根目录、已启动新版 netsimd 的情况下运行。

```bash
bash netsim/scripts/nac/gateway.sh
```

脚本会新建临时目录及独立沙盒。market 经 ACC12 的上下联 EAPOL 透传到 AGG1 的 Eth-Trunk2，RAD 给出 market 地址池名。脚本核对客户端 EAP 成功、VRP 用户和 RADIUS 计费，应从 11 到 15 之间读到一个动态 VLAN。AGG 的 Eth-Trunk2 配置 `port hybrid tagged vlan 11 to 15`。脚本在授权 VLAN 的 Vlanif 上开启本地 DHCP，终端从 10.1.VID.0/24 获取地址，然后测试网关 10.1.VID.254 并检查 Eth-Trunk2 的动态 ARP。测试不使用静态 ARP，不修改 ACC 的 PVID。此测试不涉及 DHCP 中继、核心 VRF 或跨网段路由。

在配置下发前，若某台交换机等待 210 秒仍无控制台，脚本会核对本次沙盒 ID 和版本，只重建该空白节点与原来的链路，最多重试两次。冷启动偶见 sfed 和 hpp_hsd 失败，重试也可能失败。

默认自动清理。设置 `NAC_KEEP=1` 可保留现场。到输出的临时目录用同一个 NETSIM_URL 执行 `bash hosts.sh clean` 清理。六台交换机的全量会话检查见 [README](README.md)。

## 适配范围

仅在共享 Pod 基础镜像中为匹配的 V600R025C10SPC500 NAC 服务库离线烘焙新版适配器（`netsimd` 主程序不包含任何内嵌 `.so` 二进制）。原镜像和独立 QEMU 不变。修改 C 代码后在 `netsim` 目录执行离线编译与基础镜像烘焙，再用新基础盘启动新 Pod：

```bash
bash scripts/images/s6700/build.sh
python3 scripts/images/ensppod/build_pod_base.py huaweis6700
```

SFE 先核对准入表、源 MAC、入端口或聚合口和 VLAN 许可，再为符合条件的无标签帧补充内部 802.1Q 标签。已带标签的帧和 EAPOL 保持原路径。排查时依次查看 `display access-user user-id <ID>`、`display mac-address`、`display vlan <VID>`、`display arp interface Vlanif<VID>`，并核对终端邻居表。

## 2026-12-16 实测

[最终版记录](evidence/pod-gateway.txt)中，market 的动态 VLAN 为 12，DHCP 地址为 10.1.12.208，网关 10.1.12.254 收发 5/5。AGG 的 Eth-Trunk2 保留 hybrid tagged 11 到 15，ACC 上下联只配置 802.1X 透传。两台交换机共用的 Pod 在测试后采样 PSS 为 4733 MiB。

本轮遇到 ACC 冷启动失败，测试中重建两次才启动。据此把回归脚本的重试上限调整为两次，未完整重跑自动超时流程。此轮验证范围为 market 的单成员静态 Eth-Trunk，未覆盖双链路 LACP、MAC 认证用户的数据转发或完整 HCIE 拓扑。
