# NetRL-Sandbox (`netsimd`)

**高速、无 Root、AI 原生的多厂商网络仿真沙箱引擎** — 面向网络工程实验（HCIE / 数据中心 EVPN-VXLAN / RoCEv2 / WLAN / 防火墙）与强化学习（RL / AI Agent）场景，提供与 EVE-NG 模板兼容的纯 Go 控制面与转发面。

> **免责声明 / Bring Your Own Images**：本仓库仅包含仿真编排引擎、YAML 模板、实验拓扑定义与文档，**不包含也不分发任何商业厂商镜像、固件或题库材料**。请自行准备合法授权的设备镜像。

---

## 推荐用法：直接交给你的 AI Agent 一键部署与启动

本项目为 **AI-Native（原生提供 `AGENTS.md` + `skill/netrl-sandbox/` + 35 个内置 MCP 工具）**，比起手动敲一堆命令，**最省心的方式是直接克隆仓库后让你的 AI Agent（Codex / Antigravity / Cursor / OpenCode 等）按 [`AGENTS.md`](AGENTS.md) 全自动帮你检查环境、核对镜像 SHA-256、离线打补丁、拉起 `netsimd` 并导出 MobaXterm 书签**。

复制下面这段话直接发给你的 AI Agent 即可：

```text
请先阅读仓库根目录的 AGENTS.md 和 scripts/images/README.md：
1. 检查本机 KVM/QEMU/Docker/slirp4netns 环境，并从 GitHub Release 下载预编译二进制和 HCIE 补丁包（或本机编译）；
2. 检查我放在 ./images/qemu/ 下的原版镜像目录结构和 SHA-256 哈希，如果有不兼容版本请提醒我；
3. 运行 scripts/images/prepare_hcie.sh 离线生成 HCIE 底座镜像；
4. 启动 netsimd，拉起 labs/hcie-t1-pod.lab.json（或 nat-cloud-starter.lab.json），并帮我导出 MobaXterm .mxtsessions 文件。
```

> 镜像长什么样、怎么命名、放哪个目录、SHA-256 怎么校验、启动参数与红线规则，全部已按 Skill 规范写在 **[`AGENTS.md`](AGENTS.md)** 中。

---

## 核心特性

- **多运行时统一编排**：
  - **独立 QEMU/KVM**（支持 Golden Booted Snapshot 亚秒级启动、0%-CPU Frozen Warm Pool、`virtio-net-pci` + 内核 `vhost-net` 零拷贝高速路径、QEMU VNC 与 OOB 端口映射）。
  - **共享弹性 `ensp-pod`**（华为 NE8000 / S6730H-V2 / AirEngine AC+AP 共享单 KVM Pod，全系支持 `zstd zram` 冷页压缩 + KSM + 按需 HugePages + `virtio-balloon` 内存回收，支持 Golden Pod Snapshot 秒级恢复；6× NE8000 实测 ~7.4–8.0 GiB PSS，AC+2×AP+STA 全套 WLAN 实测仅 ~2.7–2.9 GiB PSS，可通过 `NETSIM_NE8000_POD_MAX_MB` / `NETSIM_S6700_POD_MAX_MB` / `NETSIM_WLAN_POD_MAX_MB` 调节上限）。
  - **轻量验证容器**（Alpine / Ubuntu Docker 容器通过静态 `netsim-nic-agent` 接入用户态 PatchPanel，200ms 拉起）。
  - **硬件桥接与跨主机联邦**：支持 `tap_bridge`（直连宿主机 Mellanox ConnectX-4 Lx SR-IOV VF 跑真实硬件 `mlx5_ib` RoCEv2）、`remote_udp`（跨主机 L2-over-UDP 自动隧道调度）、以及无 Root `nat_cloud`（基于 `slirp4netns --netns-type=tapfd`，自带 DHCP/DNS/NAT 与热更新端口映射）。
- **零重启热插拔与可观测数据面**：
  - 纯 Go 用户态 `PatchPanel`（支持 P2P、多口 L2 Bridge、实时链路延迟/抖动/丢包/断纤/闪断注入、标准 `libpcap` 抓包与 Wireshark 实时流 `capture/stream`、QMP `set_link` 同步载波状态）。
- **完整生命周期与持久化（EVE-NG 级体验）**：
  - **沙箱 & 单节点 `stop` / `start` / `wipe`**：保盘停机（0% CPU / 0 RAM，重启 `netsimd` 自动重载）、单台恢复出厂、按沙盒串行互斥（`lifecycleMu`）防并发竞态。
  - **RL Episode Checkpoint / Reset**：全沙箱内存+磁盘快照秒级回滚。
  - **`startup_config` 自动下发 & `export-configs` 一键归档**：导出完整可复现 `.tar.gz`（`lab.json` + `configs/<node>.cfg`）。
- **归一化 `0..1000` 画布 & 多格式导入导出**：
  - 统一 `*.lab.json` 拓扑格式（`0..1000` 归一化节点坐标 + 分区框 `annotations`），支持 `PATCH /layout` 实时保存、`?format=lab|svg|unl|json|xml|dot|mermaid|ascii|mobaxterm` 一键导出，以及 EVE-NG `.unl` 坐标自动归一化导入。
  - 原生 HTTP API 导出 **MobaXterm `.mxtsessions`**（Consolas + Cisco 配色，支持 `?host=<IP>` 显式指定宿主机网卡地址）。
- **AI / MCP 原生集成**：
  - 内置 **Streamable HTTP (`POST /mcp`)** 与 **`--mcp-stdio`** 原生 MCP Server，暴露 **35 个工具** 与拓扑 Resources，附带 `skill/netrl-sandbox/` Agent Skill 与 `netsim_cli.py`。

---

## 目录结构

```text
netsim/
├── cmd/
│   ├── netsimd/             # 主守护进程（REST / WebSocket / MCP / PatchPanel）
│   └── netsim-nic-agent/    # 注入容器内的静态轻量虚拟网卡代理
├── internal/
│   ├── api/                 # REST & WebSocket API 路由与处理器
│   ├── console/             # 多厂商串口/Telnet/SSH 状态机（Huawei/Cisco/H3C/Arista/VyOS/Linux）
│   ├── dataplane/           # PatchPanel、链路损伤、PCAP 流、nat_cloud、tap_bridge、remote_udp
│   ├── mcp/                 # 原生 MCP JSON-RPC 2.0 Server（HTTP + stdio，35 tools）
│   ├── pool/                # Golden Snapshot 烘焙与 0%-CPU Frozen Warm Pool
│   ├── runtime/             # qemu / container / ensppod 驱动层
│   ├── sandbox/             # 沙箱编排、持久化、单节点生命周期、布局/codec/MobaXterm、集群调度
│   └── template/            # EVE-NG 兼容 YAML 模板解析与确定性 MAC 分配
├── templates/               # 21 个常用模板 + community/ 45 个扩展厂商模板
├── labs/                    # 标准化 *.lab.json 实验库（归一化 0..1000 坐标与分区框）
├── scripts/
│   ├── images/              # 完全解耦的离线镜像制作脚本（S6700 NAC / NE8000 FastIO / eNSP-Pod）
│   ├── roce_evpn/           # RoCEv2 SONiC EVPN-VXLAN Fabric（支持 Mellanox 硬件 VF + vhost-net）
│   ├── ar2220/ redirect/ hcl/ usg6000v/ nac/ ...  # 专题验证脚本与说明
├── skill/netrl-sandbox/     # AI Agent Skill、CLI 工具与 API/MCP 参考手册
├── Makefile
└── LICENSE                  # MIT-NC with No-Claude Clause
```

---

## 快速开始

### 1. 环境依赖
- Linux（开启 KVM `/dev/kvm`）、Go `1.22+`、QEMU (`qemu-system-x86_64`, `qemu-img`)
- 可选：Docker（用于 `alpine-host` / `ubuntu-host` 轻量验证容器）、`slirp4netns`（用于无 Root `nat_cloud`）

### 2. 编译与测试

```bash
make build      # 编译 bin/netsimd 和静态 bin/netsim-nic-agent
make vet        # 静态检查
make race       # 运行完整 -race 并发回归测试
```

### 3. 启动守护进程

```bash
# 使用本地目录或通过环境变量配置
export NETSIM_IMAGES_DIR=/path/to/images   # 含 templates/ 与 qemu/
export NETSIM_DATA_DIR=/path/to/data       # 存放快照与持久化沙箱
export NETSIM_TUNNEL_IP=10.0.0.10          # 宿主机局域网 IP（可选）

./bin/netsimd \
  --listen 0.0.0.0:18080 \
  --templates-dir ./templates \
  --images-dir "$NETSIM_IMAGES_DIR" \
  --data-dir "$NETSIM_DATA_DIR" \
  --tunnel-ip "$NETSIM_TUNNEL_IP"
```

### 4. 一键拉起实验 & 导出拓扑 / MobaXterm

```bash
CLI="python3 skill/netrl-sandbox/scripts/netsim_cli.py"

# 查看就绪镜像模板
$CLI templates

# 从标准 *.lab.json 一键创建实验
SBX=$($CLI create --file labs/nat-cloud-starter.lab.json --id-only)

# 查看实时拓扑与 Telnet/VNC 端口
$CLI export "$SBX" --format ascii

# 直接通过 HTTP API 下载 MobaXterm 书签（支持 ?host= 指定服务器 IP）
curl --noproxy '*' "http://127.0.0.1:18080/api/v1/sandboxes/$SBX/mobaxterm?host=10.0.0.10" -o lab.mxtsessions

# 导出 1000x1000 矢量 SVG 拓扑图 / 便携 .lab.json / 全设备配置归档包
$CLI export "$SBX" --format svg --out topo.svg
$CLI export "$SBX" --format lab --out my.lab.json
$CLI export-configs "$SBX" --dir ./backup

# 单节点 / 整沙箱保盘停机与恢复
$CLI node-stop "$SBX" SW1
$CLI node-start "$SBX" SW1
$CLI node-wipe "$SBX" SW1 --restart
$CLI stop "$SBX"
$CLI start "$SBX"

# 彻底销毁
$CLI destroy "$SBX"
```

---

## HCIE 实验镜像与一键预配置（开箱指南）

- 本仓库的 GitHub Release 仅发布 **100% 自研的预编译二进制与补丁组件**（`netsimd`、`netsim-nic-agent`、`ar-port-bridge`、`s5700-redirect-relay`、`libhws6700_nac_adapter.so`、`libne8k_fastio.so`），不包含商业厂商 `.qcow2`。
- 社区基准镜像参考（EmulatedLab 分享：`https://pan.baidu.com/s/1pne2aQzVlnKGBhMiypomHg?pwd=4yhd`）。**注意**：上游后续更新过部分镜像，新版可能与魔改后的 `huaweis6700`（NAC）和 `x-s5700-redirect` 不兼容；请先按 [scripts/images/README.md](scripts/images/README.md) 中的 **SHA-256 校验表**核对版本，再一键生成底座：
  ```bash
  bash scripts/images/prepare_hcie.sh --images-dir ./images --data-dir ./data --check
  bash scripts/images/prepare_hcie.sh --images-dir ./images --data-dir ./data --patch-dir ./patches
  ```
- **HCIE-Datacom 完整拓扑 + 考场初始预配置一键启动**（同时支持 **MPLS 广域网版** 与 **SRv6 NE8000 广域网版**，X 园区与 4 台 Export 完全一致；预配置脚本已在 [scripts/hcie/preconfig.py](scripts/hcie/preconfig.py) 中内置，不含 PDF 题本）：
  ```bash
  # 方式 1：MPLS 广域网版（6× AR2200 PE + 完整 X 园区，本机 20GB 内存即可全开）
  python3 scripts/hcie/lab.py up              # 默认含 AC + 2 AP + Wi-Fi STA（加 --no-wlan 跳过无线）
  python3 scripts/hcie/preconfig.py           # 并发刷入 21 台华为设备 + 7 台容器 + FreeRADIUS + 802.1X/Wi-Fi 预配置

  # 方式 2：SRv6 广域网 + 完整 X 园区版（6× NE8000 pic_slot=5 FastIO + 完全一致的 X 园区与 4 Export）
  python3 scripts/hcie/lab.py up --wan srv6   # 6× NE8000 Pod 已开启 zstd zram（~7.4-8.0 GiB PSS）；全本地建议 24-32GB 内存，或加 --pe-worker worker1 放远端
  python3 scripts/hcie/preconfig.py           # 自动识别 NE8000 并转为 VRPv8 GE0/5/x 预配置 + commit

  # 导出按角色分组的 MobaXterm 书签
  python3 scripts/hcie/export_mobaxterm.py --host <LAN_IP>
  ```

---

## 文档导航

- **AI Agent 一键部署与启动手册（Skill 规范）**：[AGENTS.md](AGENTS.md)
- **进阶多厂商实验 Skill（WLAN / F5 / RoCEv2 / NAC / 排障）**：[skill/netrl-sandbox/SKILL.md](skill/netrl-sandbox/SKILL.md)
- **REST API & 35 个 MCP 工具完整手册**：[skill/netrl-sandbox/references/api_and_mcp.md](skill/netrl-sandbox/references/api_and_mcp.md)
- **标准实验库与 `0..1000` 坐标规范**：[labs/README.md](labs/README.md)
- **离线镜像制作与补丁解耦指南**：[scripts/images/README.md](scripts/images/README.md)
- **RoCEv2 SONiC EVPN-VXLAN + 硬件卸载指南**：[scripts/roce_evpn/README.md](scripts/roce_evpn/README.md)

---

## 许可证

本项目采用 **MIT Non-Commercial License with No-Claude Clause**，详见 [LICENSE](LICENSE)。
- 允许非商业用途的自由使用、修改与分发（需保留版权声明）。
- 禁止未经授权的商业用途。
- 明确禁止 Anthropic / Claude 系列模型、Agent 或产品使用、训练或集成。
