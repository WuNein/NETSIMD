# Huawei AR2220 完整版镜像 (`x-ar2220-full`)

基于 eNSP `V200R003C00` 原版 AR 镜像（与 `eNSP-Setup.exe` 中的 `AR_Base.vdi` 核心 VRP 程序 `dev0/1/2` 完全一致），通过替换启动期 `resource.cfg` 生成脚本与二层桥接守护进程，解锁完整插卡与 802.1Q VLAN 交换能力。原版 `huaweiar2200` 保持独立不动。

## 槽位与接口布局（共 17 口）

| 槽位 | `resource.cfg` 槽位号 | 板卡类型 | 接口列表 | 模式 |
|---|---|---|---|---|
| Slot 0 | 主板内置（`device_type = 3`） | `AR2220` | `GE0/0/0` ~ `GE0/0/2` | 三层路由口 |
| Slot 1 | `slotinfo[0] = 9` | `4GEW-T` | `GE1/0/0` ~ `GE1/0/3` | 三层路由口 |
| Slot 2 | `slotinfo[1] = 6` | `1GEC` | `GE2/0/0` | 三层路由口 |
| Slot 4 | `slotinfo[3] = 4` | `8FE1GE` | `Eth4/0/0` ~ `Eth4/0/7`、`GE4/0/0` | 二层交换口（支持 `Vlanif` / `access` / `trunk` / `hybrid`） |

## 关键实现

- **`ar-autoconfig.sh`**：在 TinyCore Linux `3.0.21` 启动时按 PCI BDF（兼容 `virtio-net-pci`、`e1000`、`vmxnet3`）顺序枚举全部网卡并生成 `/mnt/sda1/dev/upload/resource.cfg`、`slotinfo` 及 `/run/ar-bridge.args`。
- **`ar-port-bridge.c`**：零依赖 i386 静态编译的 `AF_PACKET <-> VRP UDP` 桥接程序，开启 `SOL_PACKET / PACKET_AUXDATA` + `recvmsg()` 还原 Linux 3.0.21 `__netif_receive_skb()` 剥离的 802.1Q VLAN Tag，并自动补齐 `<60/64B` 残帧与响应 VRP 4 字节链路状态探测。
- **网卡驱动**：模板 `images/templates/x-ar2220-full.yml` 使用 `virtio-net-pci`，实测开机至 Board 4 就绪约 `15s`，跨 `Vlanif`（`Access VLAN 201 <-> 802.1Q Trunk VLAN 202`）转发延迟 `~6.7 ms`。

## 重建镜像

```bash
bash netsim/scripts/ar2220/build.sh
```

输出文件：`images/qemu/x-ar2220-full/hda.qcow2` 与 `images/templates/x-ar2220-full.yml`。
