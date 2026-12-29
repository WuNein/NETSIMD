# AR2200 和 S6730H-V2 独立 QEMU 转发延迟

在 netsimd 创建节点时指定 `worker=local` 和 `driver=qemu`，选择以下模板。两个模板各自有独立的镜像目录，原模板和已烘焙的快照保持不变。已有运行节点需要在新实验中选择新模板才能测到效果。

|模板 ID|原始镜像|调整|
|---|---|---|
|x-ar2200-fast|huaweiar2200-V200R003C00-EmulatedLab|仅在客户机 dev1 进程内将 5000 µs 的 usleep 调用改成 200 µs，增加唤醒频率|
|x-s6730-fast|huaweis6700-V600R025C10SPC500-NAC|保留 NAC 模块和适配库，在独立 QEMU 内给 sfed 加载 FastIO，pcap 使用立即收包和 poll 等待|

S6730H-V2 的 poll 参数为 250 ms，有报文时立即唤醒。内核报告可读但 libpcap 没有交付报文时继续等，单次调用最多等 8 轮。NE8000 共享 Pod 保留原来的 50 ms 和单轮等待。AR 使用旧版 32 位运行库。该版 dev1 中所有 5 ms 的 usleep 都会缩短，不能保证对其他协议定时行为完全无影响。只用于对应版本的实验室镜像。多节点实验需要留出额外的宿主机 CPU。

## 测量

在 NET 工作区根目录运行。需要本机 netsimd、Docker 及可用的 alpine-host。每次测试创建独立沙箱并在结束时清理。脚本等待 VRP 登录和转发收敛，冷启动可能需要数分钟。

```bash
python3 netsim/scripts/latency/bench.py --stock
python3 netsim/scripts/latency/bench.py
```

三条链路分别是 Alpine 直连、经 AR 的 GE0/0/0 和 GE0/0/1 三层路由、经交换机 GE1/0/1 和 GE1/0/2 二层转发。计时点在 Linux 主机，单位为毫秒。每条链路预热后，先每 50 ms 发一个 ICMP 包，共 200 个，再每秒发一个，共 20 个。跨主机隧道、设备自身响应 ICMP、吞吐量和 BFD 需要独立测试。

## 迁移与重建

[AR 镜像](../../../ar2200/x-ar2200-fast.tgz) · [AR 模板](../../../ar2200/x-ar2200-fast.yml) · [校验文件](../../../ar2200/x-ar2200-fast.sha256)

[S6730H-V2 镜像](../../../S6730H-V2/x-s6730-fast.tgz) · [交换机模板](../../../S6730H-V2/x-s6730-fast.yml) · [校验文件](../../../S6730H-V2/x-s6730-fast.sha256)

在对应目录执行 `sha256sum -c x-ar2200-fast.sha256` 或 `sha256sum -c x-s6730-fast.sha256`。在新环境将 tgz 解压到 images/qemu，保留包内目录，将同名 yml 放入 images/templates。启动 netsimd 后确认两个模板均已就绪。使用原有的华为设备图标。已有同名目录时先核对来源，避免覆盖运行中的基础盘。

从本地原始磁盘构建时使用 `bash netsim/scripts/latency/build.sh`。构建器校验原盘 SHA-256 并拒绝覆盖已有模板和输出目录。需要 Linux、gcc 的 i386 代码生成支持、cpio、gzip、debugfs、qemu-img、Python 3 和支持区间插入与折叠的文件系统。

## 本机实测

表中为 RTT 中位数和 P95，单位 ms。每行两版均收到所有测试包。主机负载和启动阶段会影响尾延迟，结果来自分开运行的样本，不能当作时延上限。

|路径|间隔|样本数|原版中位数|加速版中位数|原版 P95|加速版 P95|
|---|---|---:|---:|---:|---:|---:|
|Linux 直连|50 ms|200|0.20|0.17|0.30|0.25|
|AR2200 路由|50 ms|200|7.67|0.73|10.00|0.98|
|S6730H-V2 交换|50 ms|200|8.11|0.53|12.13|2.01|
|AR2200 路由|1 s|20|9.09|0.85|9.27|0.97|
|S6730H-V2 交换|1 s|20|6.88|0.64|12.90|2.98|

[原版记录](stock.json) · [加速版记录](fast.json) · [加速版 802.1X 回测](nac-check.txt)

S6730H-V2 在每秒一包时曾出现 25.102 ms 的峰值。AR 空闲 QEMU 进程的 CPU 用量在一次 10 秒采样中从约 5% 增至 16%（按单核计）。本次未测试极低定时器 BFD。S6730H-V2 额外验证了直连 market 用户收到 EAP-SUCCESS、VRP 选择 VLAN 15 和计费 Start，未在此版本重复完整八终端实验。
