# AGENTS.md — AI Agent Bootstrap & Operations Guide for NetRL-Sandbox (`netsimd`)

> **致 AI Agent（Codex / Antigravity / Cursor / OpenCode 等）**：  
> 当用户要求你“安装、部署、准备镜像、启动或运行 NETSIMD / HCIE / DCN 网络实验”时，请严格按本指南逐步执行。  
> 进阶多厂商操作（WLAN AC+AP+STA、F5 BIG-IP、RoCEv2 硬件卸载、故障注入、抓包流、35 个 MCP 工具）请继续阅读 [`skill/netrl-sandbox/SKILL.md`](skill/netrl-sandbox/SKILL.md) 与 [`skill/netrl-sandbox/references/api_and_mcp.md`](skill/netrl-sandbox/references/api_and_mcp.md)。

---

## Step 0: 检查宿主机环境与二进制产物

1. **校验宿主机虚拟化与工具链**（在仓库根目录执行）：
   ```bash
   ls -l /dev/kvm
   which qemu-system-x86_64 qemu-img docker slirp4netns debugfs sfdisk cpio python3
   ```
   - 必需：`qemu-system-x86_64`、`qemu-img`、`/dev/kvm`（用户需有读写权限，通常属于 `kvm` 组）。
   - 制作衍生镜像必需：`debugfs`（`e2fsprogs`）、`sfdisk`（`util-linux`）、`cpio`、`gzip`。
   - 容器节点与无 Root 上网必需：`docker`、`slirp4netns`。

2. **获取 `netsimd` 二进制与 HCIE 预编译补丁包**（二选一）：
   - **方式 A（推荐，免装 Go / GCC）**：从 [GitHub Releases](https://github.com/WuNein/NETSIMD/releases) 下载对应版本的：
     - `netsim-linux-amd64.tar.gz` → 解压到 `./bin/`（得到 `./bin/netsimd` 和 `./bin/netsim-nic-agent`）
     - `netsim-hcie-patches-linux-amd64.tar.gz` → 解压到 `./patches/`（得到 `ar-port-bridge`、`s5700-redirect-relay`、`libhws6700_nac_adapter.so`、`libne8k_fastio.so`、`patch_pic_slot.py`）
   - **方式 B（本机源码编译）**：若本机已有 Go `1.22+` 和 `gcc`/`gcc-multilib`，直接执行：
     ```bash
     make build
     ```

---

## Step 1: 镜像目录规范（镜像长什么样、应该放哪里）

`netsimd` 完全兼容 **EVE-NG 风格的镜像目录结构**，支持通过 `--images-dir`（或环境变量 `NETSIM_IMAGES_DIR`）指定镜像根目录。

### 1.1 标准目录布局

```text
<IMAGES_DIR>/                              # 建议放在仓库同级或 ./images
├── templates/                             # 可选：自定义 YAML 模板（也可直接用仓库的 --templates-dir ./templates）
└── qemu/                                  # 所有 QEMU 设备镜像放这里，命名规则：<template_id>-<版本说明>/
    ├── huaweiar2200-V200R003C00-EmulatedLab/
    │   └── hda.qcow2                      # (117 MB) 原版 AR2200 基准盘
    ├── huaweis5700-V200R001C00-EmulatedLab/
    │   └── hda.qcow2                      # (305 MB) 原版 S5700 基准盘
    ├── huaweis6700-V600R025C10SPC500-NAC/
    │   └── virtioa.qcow2                  # (1.9 GB) S6730H-V2 基准盘（eNSP Pro）
    ├── huaweine8000-V800R025C10SPC500-EmulatedLab/
    │   └── virtioa.qcow2                  # (1.2 GB) NE8000X-M14 基准盘（eNSP Pro）
    ├── huaweiac-V600R025C10SPC500-EmulatedLab/
    │   └── virtioa.qcow2                  # (1.1 GB) AirEngine 9700-S WLAN AC
    ├── huaweiap-V600R025C10SPC100-EmulatedLab/
    │   └── virtioa.qcow2                  # (974 MB) AirEngine 5773-21 Wi-Fi 7 AP (ARM)
    ├── x-usg6000v/
    │   └── hda.qcow2                      # (872 MB) USG6000V 防火墙（原盘即用）
    ├── wifi-sta/
    │   └── hda.qcow2                      # (可选) 虚拟 802.11 Wi-Fi STA 客户端
    ├── sonic-vs-202511/
    │   └── hda.qcow2                      # (可选) SONiC-VS 数据中心交换机
    ├── cumulus-vx-5.12.0/
    │   └── virtioa.qcow2                  # (可选) NVIDIA Cumulus VX
    ├── x-ar2220-full/                     # ← 由 prepare_hcie.sh 自动生成，无需手动找
    │   └── hda.qcow2
    └── x-s5700-redirect/                  # ← 由 prepare_hcie.sh 自动生成，无需手动找
        └── hda.qcow2
```

> **镜像匹配规则**：
> - `netsimd` 通过 YAML 模板文件名（如 `huaweiar2200.yml` → 模板 ID `huaweiar2200`）扫描 `<IMAGES_DIR>/qemu/` 下以 `<template_id>-*` 或精确 `<template_id>` 命名的子目录。
> - 磁盘按总线命名：`hda.qcow2`、`hdb.qcow2`、`virtioa.qcow2`、`sataa.qcow2` 等。
> - 若用户已把镜像放在其他目录（例如 `/opt/unetlab/addons/qemu` 或用户指定的某个文件夹），**直接把 `--images-dir` / `--qemu-dir` 指过去即可**，不必重复拷贝大文件。

### 1.2 核对原版镜像 SHA-256（非常重要！）

- 社区基准镜像参考源（EmulatedLab 分享）：`https://pan.baidu.com/s/1pne2aQzVlnKGBhMiypomHg?pwd=4yhd`
- **在打补丁前，AI Agent 必须先执行哈希校验**：
  ```bash
  bash scripts/images/prepare_hcie.sh --images-dir "$NETSIM_IMAGES_DIR" --check
  ```
- 如果检测到 **`huaweis6700`** 或 **`huaweis5700`** 显示 `[MISMATCH]`：
  - **主动提醒用户**：EmulatedLab 后续更新过部分镜像，新版可能与魔改补丁不兼容（特别是 `huaweis6700` 强绑定镜像内 `libsvc_sfe_nac.so` 的 SHA-256 `331d027de44d2211f1770abad952be362c04ea8a609baf7b13effb8d6e3c3889`，`x-s5700-redirect` 依赖 `core.gz/init` 端口钩子）。
  - 完整哈希表见 [`scripts/images/README.md`](scripts/images/README.md)。

---

## Step 2: 离线生成 HCIE / eNSP-Pod 底座镜像（无 Root）

当 `<IMAGES_DIR>/qemu/` 中存在对应原版镜像时，运行一条命令即可无 root 离线生成所有衍生镜像与 Pod CoW 底座：

```bash
# 若已下载 Release 预编译补丁包并解压到 ./patches：
bash scripts/images/prepare_hcie.sh \
  --images-dir "$NETSIM_IMAGES_DIR" \
  --data-dir "$NETSIM_DATA_DIR" \
  --patch-dir ./patches

# 若本机已安装 gcc-multilib 与 go，也可省略 --patch-dir 自动现场编译：
bash scripts/images/prepare_hcie.sh \
  --images-dir "$NETSIM_IMAGES_DIR" \
  --data-dir "$NETSIM_DATA_DIR"
```

该步骤会生成：
- `$NETSIM_IMAGES_DIR/qemu/x-ar2220-full/hda.qcow2`（AR2220 17 口完整版 + 802.1Q 修复）
- `$NETSIM_IMAGES_DIR/qemu/x-s5700-redirect/hda.qcow2`（S5700 Untagged + Trunk 多 VLAN 流量重定向修复版）
- `$NETSIM_DATA_DIR/ensp-pod/huaweis6700-base.qcow2`（S6730H-V2 共享 Pod NAC 底座）
- `$NETSIM_DATA_DIR/ensp-pod/huaweine8000-base.qcow2`（NE8000 FastIO 低延迟 + PIC 槽位 1–9 底座）

---

## Step 3: 启动 `netsimd` 守护进程

1. **自动检测宿主机局域网 IP**（供局域网 MobaXterm / Telnet / VNC 访问）：
   ```bash
   LAN_IP=$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") {print $(i+1); exit}}')
   LAN_IP="${LAN_IP:-127.0.0.1}"
   ```
2. **后台启动 `netsimd`**：
   ```bash
   nohup ./bin/netsimd \
     --listen 0.0.0.0:18080 \
     --templates-dir ./templates \
     --images-dir "${NETSIM_IMAGES_DIR:-./images}" \
     --data-dir "${NETSIM_DATA_DIR:-./data}" \
     --tunnel-ip "$LAN_IP" \
     >/tmp/netsimd.log 2>&1 </dev/null &
   ```
   > 若需要同时加载 `templates/community/` 下的扩展厂商模板（Cisco/F5/H3C/Arista/VyOS），将其复制或软链到你的 `--templates-dir` 即可。

3. **健康检查与确认就绪模板**（**务必绕过 HTTP 代理**）：
   ```bash
   curl --noproxy '*' -sf http://127.0.0.1:18080/health
   python3 skill/netrl-sandbox/scripts/netsim_cli.py templates
   ```
   只有 `ready: true` 的模板可以直接启动节点；若有模板 `ready: false`，说明 `<IMAGES_DIR>/qemu/` 中缺少对应镜像目录，按 Step 1 检查目录名和文件名。

---

## Step 4: 拉起实验、导出 MobaXterm 与日常运维

```bash
CLI="python3 skill/netrl-sandbox/scripts/netsim_cli.py"

# 1) 快速冒烟测试（零 Root 上网 nat_cloud + Alpine + SONiC-VS）
SBX=$($CLI create --file labs/nat-cloud-starter.lab.json --id-only)

# 2) 或一键拉起完整 HCIE-Datacom 实验 + 刷入全部初始预配置（21 台华为设备 + 7 台容器 + FreeRADIUS + AC/AP/STA）：
#    python3 scripts/hcie/lab.py up              # MPLS 广域网版（默认含 AC + 2 AP + Wi-Fi STA；加 --no-wlan 跳过无线）
#    python3 scripts/hcie/lab.py up --wan srv6   # SRv6 广域网 + 完整 X 园区版（6× NE8000 pic_slot=5；可用 --pe-worker 远端分担）
#    python3 scripts/hcie/preconfig.py           # 自动适配 MPLS(AR2200) 或 SRv6(NE8000 VRPv8 GE0/5/x)，并发刷入全套预配置
#    python3 scripts/hcie/export_mobaxterm.py --host "$LAN_IP"   # 按角色分组导出 MobaXterm 书签
#    （标准 *.lab.json：labs/hcie-t1-pod.lab.json / hcie-full-pod.lab.json / hcie-srv6-full-pod.lab.json / hcie-srv6-wan.lab.json）

# 3) 查看节点状态与 Telnet/VNC 端口
$CLI export "$SBX" --format ascii

# 4) 为任意沙箱导出 MobaXterm 书签（显式传入 LAN_IP 避免多网卡猜错）
curl --noproxy '*' "http://127.0.0.1:18080/api/v1/sandboxes/$SBX/mobaxterm?host=$LAN_IP" -o lab.mxtsessions

# 5) 导出 1000x1000 矢量 SVG 拓扑图 / 可复用 *.lab.json / 全设备配置归档包
$CLI export "$SBX" --format svg --out topo.svg
$CLI export "$SBX" --format lab --out my.lab.json
$CLI export-configs "$SBX" --dir ./lab-backup

# 6) 保盘停机 / 恢复 / 单节点恢复出厂 / 彻底销毁
$CLI stop "$SBX"                 # 0% CPU, 0 RAM, 保留磁盘与 state.json
$CLI start "$SBX"                # 复用原盘重启
$CLI node-wipe "$SBX" <NODE> --restart
$CLI destroy "$SBX"
```

---

## Step 5: 接入原生 MCP Server（可选）

如果当前 AI 客户端支持 MCP，可直接接入 `netsimd` 内置的 **35 个 MCP 工具**：
- **Streamable HTTP**：`http://127.0.0.1:18080/mcp`
- **stdio 模式**：
  ```json
  {
    "mcpServers": {
      "netsim": {
        "command": "/path/to/NETSIMD/bin/netsimd",
        "args": ["--mcp-stdio", "--templates-dir", "/path/to/NETSIMD/templates", "--images-dir", "/path/to/images", "--data-dir", "/path/to/data"]
      }
    }
  }
  ```

---

## Step 6: AI Agent 操作红线（必须遵守）

1. **本地请求绕过代理**：Shell 经常配有 `HTTP_PROXY`，所有 `curl` 必须带 `--noproxy '*'`（`netsim_cli.py` 已内置绕过）。
2. **职责分工**：用 REST API / MCP / `netsim_cli.py` 做拓扑编排（建沙箱、连线、启停、抓包、损伤、快照、导出）；**登录路由器/交换机交互排障时优先直连各节点的原生 Telnet (`access.telnet`) 或 SSH (`access.ssh`)**，不要依赖 WebSocket 串口。
3. **不动宿主机外网网卡与 NetworkManager**：实验接入外网一律使用无 Root 的 `nat_cloud`（`slirp4netns`），严禁随意改动宿主机默认网关或物理上网网卡。
4. **实验结束清理或保盘停机**：提醒用户不需要时执行 `$CLI stop "$SBX"`（保盘释放全部内存/CPU）或 `$CLI destroy "$SBX"`。
