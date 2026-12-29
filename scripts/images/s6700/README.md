# S6730H-V2 NAC 动态 VLAN 镜像补丁（`libhws6700_nac_adapter.so`）

## 背景与原理

华为 eNSP Pro `huaweis6700-V600R025C10SPC500-NAC` 镜像在配置有线准入（802.1X / MAC 认证 + RADIUS 动态下发 VLAN Pool）与聚合口 `Eth-Trunk` `hybrid tagged vlan` 组合时，原镜像 `sfed` 中的 NAC 适配表项与实际端口 VLAN 映射存在偏差，导致认证通过后终端无法拿到动态 VLAN 的 DHCP/转发流量。

[s6700_nac_adapter.c](s6700_nac_adapter.c) 针对 `V600R025C10SPC500` 的 `libsvc_sfe_nac.so`（SHA256 `331d027de44d2211f1770abad952be362c04ea8a609baf7b13effb8d6e3c3889`）提供透明 `LD_PRELOAD` 适配层，在离线构建阶段替换 Pod 底座镜像中的 `/opt/ensp-appliance/adapter.so`（挂载为容器 `/ensp-nac.so`）。

> 本补丁完全属于**镜像构建层**，`netsimd` 运行时不再内嵌或动态注入任何 `.so` 二进制。

## 编译与单元测试

```bash
bash netsim/scripts/images/s6700/build.sh
```

输出产物：`netsim/scripts/images/s6700/dist/libhws6700_nac_adapter.so`，并自动编译运行 [nac_vlan.c](testdata/nac_vlan.c) 单元测试。

## 离线打入 `huaweis6700` Pod 底座镜像

```bash
python3 netsim/scripts/images/ensppod/build_pod_base.py huaweis6700 --force
```

脚本会校验镜像内 `libsvc_sfe_nac.so` 的 SHA256，匹配时自动备份原始 `/opt/ensp-appliance/adapter.so.orig` 并将编译好的 `libhws6700_nac_adapter.so` 离线写入 `/opt/ensp-appliance/adapter.so`。
