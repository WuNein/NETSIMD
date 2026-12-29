# NetRL-Sandbox Standard Lab Files (`*.lab.json`)

本目录存放 `netsimd` 统一格式的实验拓扑文件（`*.lab.json`），可直接用于：
- **一键创建实验**：`POST /api/v1/sandboxes` 或 `netsim_cli.py create --file labs/<name>.lab.json`
- **前端画布 & SVG 渲染**：内置归一化 `0..1000` 坐标与分区标注框（`annotations`）
- **EVE-NG `.unl` 互转**：导出/导入自动保留 `left`/`top`/`icon`（超出 `0..1000` 的旧 EVE-NG 坐标自动等比缩放归一化到 `[80..920]`）

---

## 1. 归一化 `0..1000` 画布坐标规范

| 字段 | 范围 / 类型 | 说明 |
|---|---|---|
| `nodes[].ui.x`, `nodes[].ui.y` | `int` (`0..1000`) | 节点中心在归一化逻辑画布上的坐标（建议放在 `50..950` 留白；后端强制 clamp 到 `[0, 1000]`） |
| `nodes[].ui.icon` | `string` (可选) | 前端图标提示：`router`, `switch`, `firewall`, `ac`, `ap`, `host`, `server`, `wifi`, `cloud` |
| `nodes[].ui.group` | `string` (可选) | 逻辑分组标签（如 `spine`, `leaf`, `wan`, `t1`, `t2`） |
| `externals[].ui` | 同 `NodeUI` | `nat_cloud` / `tap_bridge` / `remote_udp` 外部节点坐标 |
| `annotations[]` | 数组 (可选) | 画布区域框（`type: "box"`, 含 `x,y,width,height,color,text`）或文本标注（`type: "text"`），所有坐标均在 `0..1000` |
| `description` | `string` (可选) | 实验简介（同步写入 SVG 标题栏和 EVE-NG `.unl` `<description>`） |
| `nodes[].startup_config` | `string` (可选) | 启动配置引用路径或备注 |

> **前端缩放公式**：若浏览器画布实际尺寸为 `W × H` px，则像素坐标为 `(x / 1000 * W, y / 1000 * H)`，任意分辨率下拓扑比例完全一致。

---

## 2. 拓扑导入 / 导出 / 实时拖拽保存 API

```bash
# 1) 从 *.lab.json 一键启动实验
python3 skill/netrl-sandbox/scripts/netsim_cli.py create --file labs/nat-cloud-starter.lab.json

# 2) 从正在运行或已停止的沙箱导出可复用的 *.lab.json（含 0..1000 坐标与 annotations）
curl --noproxy '*' "http://127.0.0.1:18080/api/v1/sandboxes/<sbx_id>/topology?format=lab" -o my.lab.json

# 3) 导出 1000x1000 矢量 SVG 拓扑图（自动按 ui.x/ui.y 和 annotations 布局）
curl --noproxy '*' "http://127.0.0.1:18080/api/v1/sandboxes/<sbx_id>/topology?format=svg" -o topo.svg

# 4) 导出 / 导入 EVE-NG .unl XML（带 left/top/icon；导入大于 1000 的坐标会自动归一化到 80..920）
curl --noproxy '*' "http://127.0.0.1:18080/api/v1/sandboxes/<sbx_id>/topology?format=unl" -o lab.unl
curl --noproxy '*' -X POST "http://127.0.0.1:18080/api/v1/sandboxes/import?format=unl" --data-binary @lab.unl

# 5) 实时保存拖拽后的节点坐标与分区框（立即落盘到 state.json）
curl --noproxy '*' -X PATCH "http://127.0.0.1:18080/api/v1/sandboxes/<sbx_id>/layout" \
  -H 'Content-Type: application/json' \
  -d '{"nodes":{"SW1":{"x":280,"y":520},"PC1":{"x":720,"y":520}}}'

# 6) 直接通过 HTTP API 下载 MobaXterm 书签（Consolas + Cisco 配色，浏览器打开自动识别宿主机 LAN IP）
curl --noproxy '*' "http://<server-ip>:18080/api/v1/sandboxes/<sbx_id>/mobaxterm?host=<server-ip>" -o lab.mxtsessions
# （支持 ?host=<ip>&remote_host=<worker-ip>&font=Consolas&font_size=10&syntax=cisco&ssh_user=<user>&folder=... 或 ?format=mobaxterm）

# 7) 单节点启停 / 恢复出厂（Wipe）与一键导出整套“拓扑 + 全设备配置”包
python3 skill/netrl-sandbox/scripts/netsim_cli.py node-stop  <sbx_id> SW1
python3 skill/netrl-sandbox/scripts/netsim_cli.py node-start <sbx_id> SW1
python3 skill/netrl-sandbox/scripts/netsim_cli.py node-wipe  <sbx_id> SW1 --restart
python3 skill/netrl-sandbox/scripts/netsim_cli.py export-configs <sbx_id> --dir ./my-lab-backup
# 之后直接用导出的目录一键复现（自动下发 startup_config）：
python3 skill/netrl-sandbox/scripts/netsim_cli.py create --file ./my-lab-backup/lab.json
```

---

## 3. 内置标准实验库

| 文件 | 节点规模 | 说明 |
|---|---|---|
| [`nat-cloud-starter.lab.json`](nat-cloud-starter.lab.json) | 2 节点 + 1 `nat_cloud` | 零 root 权限联网网关（DHCP/DNS/NAT + 端口映射）+ SONiC-VS（开启 VNC）+ Alpine Linux 快速上手模板 |
| [`roce-evpn-v2.lab.json`](roce-evpn-v2.lab.json) | 4 SONiC-VS + 4 `tap_bridge` | RoCEv2 SONiC EVPN-VXLAN Fabric V2（2 Spine + 2 Leaf + 4× Mellanox ConnectX-4 Lx 硬件 VF） |
| [`roce-evpn-vhost.lab.json`](roce-evpn-vhost.lab.json) | 4 SONiC-VS (`virtio-net-pci` + `vhost_taps`) | RoCEv2 零拷贝 `vhost-net` 极速版（实测 7.84 Gbps `mlx5_ib` 硬件卸载，需先执行 `scripts/roce_evpn/hw_setup.sh up`） |
| [`hcie-t1-pod.lab.json`](hcie-t1-pod.lab.json) | 7 节点 / 11 链路 | HCIE 数通园区 T1 精简拓扑（S5700 Core + AirEngine AC + 3× S6730H-V2 + Wi-Fi 7 AP + 有线 802.1X 终端） |
| [`hcie-full-pod.lab.json`](hcie-full-pod.lab.json) | 31 节点 / 52 链路 | HCIE 数通完整拓扑（MPLS WAN 版：6× AR2200 PE + 双出口 AR2220 + USG6000V + S5700 Core + AC/AP + 6× S6730H-V2 + 服务器与 Wi-Fi STA） |
| [`hcie-srv6-full-pod.lab.json`](hcie-srv6-full-pod.lab.json) | 31 节点 / 52 链路 | HCIE 数通 **SRv6 完整拓扑**（X 园区与 4 台 Export 完全一致，6 台 WAN PE 替换为 NE8000X-M14 `ensp-pod` `pic_slot=5` 原生 `GE0/5/0..2, GE0/5/7`） |
| [`hcie-srv6-wan.lab.json`](hcie-srv6-wan.lab.json) | 10 节点 / 16 链路 | HCIE SRv6 独立广域网拓扑（6× NE8000 `pic_slot=5` FastIO + 4× AR2220 Export CE，适合 16–24GB 机器单练 SRv6） |
| [`nac-s6700.lab.json`](nac-s6700.lab.json) | 15 节点 / 14 链路 | HCIE 有线准入认证实验（6× S6730H-V2 + RADIUS + 802.1X / MAC 认证 / VLAN Pool） |
| [`hcl-pair.lab.json`](hcl-pair.lab.json) | 2 节点 / 1 链路 | H3C MSR36 + S5800 Comware v7 双机互联验证 |
| [`usg6000v-pair.lab.json`](usg6000v-pair.lab.json) | 2 节点 / 1 链路 | 华为 USG6000V 双防火墙 HA / IPsec 安全策略验证 |
