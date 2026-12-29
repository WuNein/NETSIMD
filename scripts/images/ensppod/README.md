# eNSP Pro 共享 Pod 底座镜像离线构建指南

## 为什么要离线构建底座镜像？

华为 eNSP Pro 设备镜像（NE8000 / S6730H-V2 / AirEngine AC & AP）默认以单机独占 VM 方式启动（`ensp-appliance.service` 独占整台虚拟机，单台消耗 `3–5 GiB` 内存）。

为了在同一台 `5.10.0-ensp` KVM 虚拟机内弹性共享运行多个设备容器（`ensp-pod` 模式），只需一次性离线构建轻量 CoW 底座镜像（`<data-dir>/ensp-pod/<group>-base.qcow2`）：

1. 屏蔽原厂单机自启服务 `ensp-{appliance,console,phy,reboot}.service`，启用 `pod-shell.service` 供 `netsimd` 挂载运行期编排代理；
2. 针对 `huaweiwlan`（AC + AP 合一 Pod）：从 AP 镜像只读盘复制 `AP_qemu.tar.gz` 到 `/root/workspace/cc_packages/`；
3. 针对 `huaweis6700`：离线校验 `libsvc_sfe_nac.so` SHA256 并将 [s6700 NAC 补丁](../s6700/README.md) 写入 `/opt/ensp-appliance/adapter.so`（原版保留为 `adapter.so.orig`）；
4. 针对 `huaweine8000`：离线将 [FastIO 垫片](../ne8000/README.md) 打入容器镜像 `/etc/ld.so.preload`，并预生成槽位 1–9 补丁库到 `/opt/ensp-appliance/pic-slots/libdrv_basic_stub_slot{1..9}.so`。

整个构建过程全程**无 root（零 sudo / 零 guestfish）**，且 **`netsimd` 运行时彻底不再执行 GRUB 改盘、二进制补丁或 `docker commit`**。

## 使用方法

```bash
# 单独构建某个 Pod 底座（已存在时默认跳过，加 --force 覆盖重建）
python3 netsim/scripts/images/ensppod/build_pod_base.py huaweis6700 --force
python3 netsim/scripts/images/ensppod/build_pod_base.py huaweine8000 --force
python3 netsim/scripts/images/ensppod/build_pod_base.py huaweiwlan --force

# 一次构建全部三种底座
python3 netsim/scripts/images/ensppod/build_pod_base.py all --force
```

输出路径：`$NETSIM_DATA_DIR/ensp-pod/{huaweine8000,huaweis6700,huaweiwlan}-base.qcow2`（默认 `./data/ensp-pod/`）。
