# Huawei NE8000 离线镜像定制（FastIO 低延迟垫片 + PIC 槽位 1–9）

原版 `huaweine8000-V800R025C10SPC500-EmulatedLab` 镜像有两个常见定制需求，现已全部从 `netsimd` 运行时抽离为独立离线构建工具：

1. **FastIO 事件驱动低延迟垫片（[ne8k_fastio.c](ne8k_fastio.c)）**：
   - 原版 `libsfe.so` 使用 `pcap_open_live(..., to_ms=-1)` 配合 `usleep(5000)` 盲轮询（~200 Hz），造成 2 跳转发时延高达 `~16.5 ms`。
   - `libne8k_fastio.so` 拦截 `pcap_open_live` / `pcap_dispatch` / `usleep`，切为 `pcap_set_immediate_mode(1)` + 内核中断驱动 `poll(fd, 50ms)`：**2 跳时延 `16.46 ms → 0.57 ms`（28.7× 提速）、空闲唤醒降低 9×（`198/s → 22/s`）**，轻松支撑 `3ms–15ms` SBFD。
   - 离线构建阶段写入 NE8000 容器镜像 `/usr/lib64/libne8k_fastio.so` 并追加至 `/etc/ld.so.preload`。

2. **PIC 子卡槽位重映射（[patch_pic_slot.py](patch_pic_slot.py)）**：
   - 原版 `/lib/libdrv_basic_stub.so` 硬编码子卡位于 Slot 7（`GE0/7/0..9`）。
   - `patch_pic_slot.py` 离线修改 15 处槽位字节（`phymbusnode7`、`extchnode7`、3 处寄存器立即数、10 处 Mbus 槽位常量），生成 `libdrv_basic_stub_slot{1..9}.so` 并离线存入底座镜像的 `/opt/ensp-appliance/pic-slots/`。
   - 运行期 `netsimd` 只做纯数据驱动的只读挂载（存在对应 `pic-slots/libdrv_basic_stub_slot<N>.so` 即挂载），不再在服务端代码中硬编码 ELF 偏移。

## 编译与离线制作 NE8000 Pod 底座镜像

```bash
# 1. 编译 FastIO 垫片
bash netsim/scripts/images/ne8000/build.sh

# 2. 离线构建（或升级）huaweine8000 Pod 底座镜像（自动打入 FastIO + 生成 Slot 1..9 补丁库）
python3 netsim/scripts/images/ensppod/build_pod_base.py huaweine8000 --force
```

详细逆向与实测原理另见 [ne8000_internals.md](../../../../.agents/skills/netrl-sandbox/references/ne8000_internals.md)。
