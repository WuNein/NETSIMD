# 自定义镜像与离线改造总览手册

## 核心架构原则：`netsimd` 与镜像改造彻底解耦

`netsimd`（`netsim/internal/`）只负责**纯基础设施编排**：
- 多厂商沙盒生命周期、拓扑热插拔、损伤注入、PCAP 抓包、快照与导出；
- 通用运行时：QEMU（含原生 `nic_model` + `vhost_taps` 零拷贝）、Docker Container、eNSP Pro 共享 Pod 调度；
- **不包含**任何厂商二进制 `.so` 嵌入（零 `//go:embed *.so`）、**不包含** ELF 偏移硬编码、**不在运行期** `docker commit` 改容器镜像或启动单用户 QEMU 改盘。

所有**设备镜像定制、板卡补丁、协议/性能垫片、Pod 底座镜像构建**统一收口在本目录及专项构建目录，离线一次性生成干净的衍生镜像与模板，供 `netsimd` 直接加载。

---

## 全量自定义 / 离线改造镜像清单

| 镜像 / 底座 | 类型 | 改造内容与解决的问题 | 构建入口与详细文档 | 输出产物 |
|---|---|---|---|---|
| **`x-ar2220-full`** | 独立 QEMU (`virtio-net-pci`) | 补齐 AR2220 全部 17 口物理板卡（Slot 0/1/2/4 含 `8FE1GE` L2 交换卡 + `Vlanif`），内置无依赖 i386 `ar-port-bridge`（`PACKET_AUXDATA` 修复 TinyCore 3.0.21 剥离 802.1Q Tag 问题） | [scripts/ar2220/README.md](../ar2220/README.md)<br>`bash netsim/scripts/ar2220/build.sh` | `images/qemu/x-ar2220-full/hda.qcow2`<br>`images/templates/x-ar2220-full.yml` |
| **`x-s5700-redirect`** | 独立 QEMU (`e1000`) | 镜像内 Go UDP 中继（`rewrite.go`），修复 S5700 `V200R001C00` `traffic-redirect ip-nexthop` 转发时不改写源目 MAC/VLAN/TTL 的模拟器缺陷，完整支持 **Untagged + 802.1Q Trunk 单/多 VLAN**（已彻底取代旧版宿主机 `s5700_redirect`） | [scripts/redirect/README.md](../redirect/README.md)<br>`bash netsim/scripts/redirect/guest/build.sh` | `images/qemu/x-s5700-redirect/hda.qcow2`<br>`images/templates/x-s5700-redirect.yml` |
| **`huaweis6700` NAC 底座** | `ensp-pod` CoW 底座 | 离线编译并打入 `libhws6700_nac_adapter.so`（替换 `/opt/ensp-appliance/adapter.so`），修复 S6730H-V2 有线 802.1X/MAC 准入 + RADIUS 动态 VLAN 池 + `Eth-Trunk hybrid tagged` 转发问题 | [s6700/README.md](s6700/README.md)<br>`bash netsim/scripts/images/s6700/build.sh`<br>`python3 netsim/scripts/images/ensppod/build_pod_base.py huaweis6700 --force` | `netsim-data/ensp-pod/huaweis6700-base.qcow2` |
| **`huaweine8000` FastIO + PIC 槽位底座** | `ensp-pod` CoW 底座 | ① 离线将 `libne8k_fastio.so` 写入容器 `/etc/ld.so.preload`（事件驱动 `poll()` 替代 `usleep(5000)`，2 跳时延 `16.5ms → 0.57ms`）；<br>② 离线运行 `patch_pic_slot.py` 预生成 Slot 1–9 补丁库到 `/opt/ensp-appliance/pic-slots/`（如 `GE0/5/0..9`） | [ne8000/README.md](ne8000/README.md)<br>`bash netsim/scripts/images/ne8000/build.sh`<br>`python3 netsim/scripts/images/ensppod/build_pod_base.py huaweine8000 --force` | `netsim-data/ensp-pod/huaweine8000-base.qcow2` |
| **`huaweiwlan`（AC + AP 合一底座）** | `ensp-pod` CoW 底座 | 基于 AirEngine 9700-S AC 底座，离线从 AirEngine 5773-21 AP 盘无 root 复制 `AP_qemu.tar.gz`，让 AC 与多台 AP 共享一台 `5.10.0-ensp` Pod VM，内存减半 | [ensppod/README.md](ensppod/README.md)<br>`python3 netsim/scripts/images/ensppod/build_pod_base.py huaweiwlan --force` | `netsim-data/ensp-pod/huaweiwlan-base.qcow2` |
| **`x-usg6000v`** | 独立 QEMU (`e1000`) | 华为 USG6000V 防火墙独立模板（`GE0/0/0` 管理 + `GE1/0/0..6` 数据口） | [scripts/usg6000v/README.md](../usg6000v/README.md) | `images/qemu/x-usg6000v/`<br>`images/templates/x-usg6000v.yml` |
| **`sonic-vs`（高速 EVPN-VXLAN）** | 独立 QEMU (`e1000` / `virtio-net-pci` + `vhost-net`) | 无需改镜像！通过 `netsimd` 节点参数 `nic_model: "virtio-net-pci"` + `vhost_taps` 即可零拷贝直连内核桥接，配合 Mellanox 硬件 VF 实测跨机架 EVPN-VXLAN `7.84 Gbps`（零重传） | [scripts/roce_evpn/README.md](../roce_evpn/README.md) | 原版 `images/qemu/sonic-vs-202511/` |

---

## 目录结构

```text
netsim/
├── templates/                      # 全部镜像 YAML 模板配置（纳入 Git 版本控制）
│   ├── *.yml                       # 本机常用 21 个镜像模板
│   └── community/*.yml             # 45 个社区扩展 EVE-NG 厂商镜像模板（含 Cisco/F5/H3C/Arista/VyOS 等）
└── scripts/
    ├── images/                     # 离线镜像构建与补丁总入口
    │   ├── README.md               # 本文档（自定义镜像总览）
    │   ├── ensppod/
    │   │   ├── build_pod_base.py   # 无 root 离线构建 NE8000 / S6700 / WLAN Pod 底座镜像
    │   │   └── README.md
    │   ├── ne8000/
    │   │   ├── ne8k_fastio.c       # libpcap 事件驱动低延迟垫片源码
    │   │   ├── patch_pic_slot.py   # NE8000 PIC 槽位 1..9 离线 ELF 补丁工具
    │   │   ├── build.sh
    │   │   └── README.md
    │   └── s6700/
    │       ├── s6700_nac_adapter.c # S6730H-V2 NAC 动态 VLAN 适配器源码
    │       ├── testdata/nac_vlan.c # C 单元测试
    │       ├── build.sh
    │       └── README.md
    ├── ar2220/                     # x-ar2220-full 离线构建（17 口 + 802.1Q 修复）
    ├── redirect/                   # x-s5700-redirect 离线构建（Trunk Multi-VLAN 中继）
    ├── hcl/                        # H3C MSR36 / S5800 HCL AMD 适配与说明
    ├── usg6000v/                   # Huawei USG6000V 独立模板与验证说明
    └── roce_evpn/                  # RoCEv2 SONiC EVPN-VXLAN 硬件卸载实验编排
```

---

## 已验证原版镜像清单与 SHA-256 校验（EmulatedLab 兼容性说明）

> **社区镜像来源参考**：以下基准镜像最初来自 EmulatedLab 社区分享（`https://pan.baidu.com/s/1pne2aQzVlnKGBhMiypomHg?pwd=4yhd`）。  
> **重要兼容性提示**：EmulatedLab 后续对部分镜像做过版本更新，**新版镜像不一定与本仓库的离线补丁完全兼容**，尤其是经过二进制/启动脚本适配的 **`huaweis6700`（NAC 适配器）** 与 **`x-s5700-redirect`（流量重定向中继）**：
> - `huaweis6700` 的 NAC 适配器强依赖镜像内 `/opt/ensp-appliance/libsvc_sfe_nac.so` 的精确版本（SHA-256：`331d027de44d2211f1770abad952be362c04ea8a609baf7b13effb8d6e3c3889`），构建脚本会在版本不匹配时自动中止，防止静默失效。
> - `x-s5700-redirect` 依赖 `/boot/core.gz` 内 `init` 的 `31000+n,32000+n` 端口转发钩子；若上游更新了 `core.gz` 结构，请先检查 `init` 再构建。
> - 使用前建议先运行 `bash scripts/images/prepare_hcie.sh --check` 核对原版 `qcow2` 的 SHA-256。

| 模板 / 基准目录 | 磁盘文件 | 大小 | 已验证 SHA-256 | 兼容性敏感度 |
|---|---|---|---|---|
| `huaweis6700-V600R025C10SPC500-NAC` | `virtioa.qcow2` | 1.9G | `0557c93a3324a793fde70e7ade784762fd17defbaa94fcae7b2e753094404e26` | **高**（强绑定 `libsvc_sfe_nac.so` SHA-256） |
| `huaweis5700-V200R001C00-EmulatedLab` | `hda.qcow2` | 305M | `daeb2360880cd2e291201fbb161577ea9b66d4f13a57344ff661bb1eff5695f7` | **高**（`x-s5700-redirect` 依赖 `core.gz/init` 端口钩子） |
| `huaweiar2200-V200R003C00-EmulatedLab` | `hda.qcow2` | 117M | `11ae10cbdd84ee931d3dbb55b96d37fa7672643e66c2d95d948632ad1dade70f` | 中（`x-ar2220-full` 替换 `/dev/upload/ar-*`） |
| `huaweine8000-V800R025C10SPC500-EmulatedLab` | `virtioa.qcow2` | 1.2G | `cd22c19ed5b9e09d678011c8ccefeb0fb5b70f9cd83e11c39befaf9c08fa15dd` | 中（PIC 槽位补丁按符号自动定位，FastIO 通过 `ld.so.preload` 注入） |
| `huaweiac-V600R025C10SPC500-EmulatedLab` | `virtioa.qcow2` | 1.1G | `e626620719b9d0f474b08c61bd64274b0e56a55d84cd1367370bc45731221637` | 低 |
| `huaweiap-V600R025C10SPC100-EmulatedLab` | `virtioa.qcow2` | 974M | `cc18dce0d6a8921cb6e86e02f82ab03f83d8258a64fba85ec4718dc506becafd` | 低 |
| `x-usg6000v` | `hda.qcow2` | 872M | `2703f584fd94b687f502c4fe4a68b21defd09276ba3b3eb83624d559a5b651ff` | 低（原盘直接运行，无需打补丁） |

---

## 一键校验与构建 HCIE 全套底座镜像

1. 将自备的原版镜像放到 `./images/qemu/`（与上表目录名对应），先校验哈希：

```bash
bash scripts/images/prepare_hcie.sh --images-dir ./images --data-dir ./data --check
```

2. 一键构建全部可用衍生镜像（`x-ar2220-full`、`x-s5700-redirect`、`huaweis6700-base.qcow2`、`huaweine8000-base.qcow2`）。若已从 GitHub Release 下载预编译补丁包 `netsim-hcie-patches-linux-amd64.tar.gz` 并解压到 `./patches`，加上 `--patch-dir ./patches` 可**免安装 Go / GCC**：

```bash
bash scripts/images/prepare_hcie.sh --images-dir ./images --data-dir ./data [--patch-dir ./patches]
```

> 所有离线构建脚本均支持 **无 root 运行**，不会改动原版 `images/qemu/` 底盘，仅生成独立或 CoW 衍生镜像。
