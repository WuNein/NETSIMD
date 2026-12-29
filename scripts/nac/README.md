# HCIE 有线准入认证 · S6730H-V2（Employee）

对应 [准入认证原题](../../../example/准入认证.txt)。**两轮各 8 台终端通过**，包括 4 台 802.1X PC、2 台 MAC 认证哑终端和 2 台 AP。另行验证了 6 组 RADIUS 计费起止。结果和抓包见下方“完整拓扑实测”。

## 单机共享 Pod

从 NET 工作区根目录执行。需要本地 Docker、编译了 S6700 Pod 适配的 netsimd、已安装的 NAC 镜像及 Alpine 容器。交换机由 Pod 内的容器运行，每台保留独立的 VRP 配置、控制台和 MAC。无线 AP 在本准入测试中由有线认证终端模拟。

```bash
NAC_POD=1 bash netsim/scripts/nac/native.sh
```

默认验收完毕自动清理。加 `NAC_KEEP=1` 保留，结束时在脚本目录运行 `bash hosts.sh clean`。已有 lab.json 时先确认对应沙盒。只读采样在 lab.json 生成后执行。

```bash
cd netsim/scripts/nac
python3 pod_memory.py --interval 3
```

同一个 pod_id 对应一个宿主机 QEMU 进程。pss 为该进程的比例驻留内存，swap 为进程换出量，available 和 host_swap 为宿主机可用内存和全机换出量，单位 MiB。不能把六个节点的 pod_host_rss_mb 相加。内存测试、总量上限和限制见 [共享 Pod 记录](POD.md)。

### 动态 VLAN 网关回归

从 NET 根目录执行 `bash netsim/scripts/nac/gateway.sh`。该脚本使用单独的临时目录和两台交换机，核验 market 的 EAP 成功、计费、动态 VLAN、本地 DHCP 租约、动态 ARP 和到本地网关的 ping。详见[运行条件和验收范围](POD.md)。

## 双机独立 QEMU

从工作区根目录执行。需要 Docker、本机 netsimd 和在线的远端 worker（默认 `worker1`，可通过 `NETSIM_REMOTE_WORKER` 指定）。六台交换机冷启动约 10–15 分钟。

```bash
bash .agents/skills/netrl-sandbox/scripts/ensure_daemon.sh
cd netsim/scripts/nac
bash run.sh
```

默认脚本完成验收后自动清理本次沙箱。若要登录交换机，改用下列流程，在 `netsim/scripts/nac` 目录运行。若已有 lab.json，先核对沙箱归属和状态。

```bash
NAC_KEEP=1 bash native.sh
python3 ready.py
python3 cli.py AGG1 'display access-user'
python3 cli.py AGG2 'display dot1x'
python3 check_native.py
# 查看完本次实验后清理
bash hosts.sh clean
```

`ready.py` 单独运行时只检查运行状态。`check_native.py` 按终端 MAC 核对 VRP 在线表，并检查认证方式、域、池内 VLAN、PC 客户端和服务器日志。任一终端不通过即返回非零。保留现场时，清理命令需使用创建时相同的 NETSIM_URL。

## 镜像和节点放置

|角色|位置|镜像与驱动|
|---|---|---|
|AGG1、AGG2|local|S6730H-V2 NAC 版，独立 QEMU|
|ACC12、ACC13、ACC22、ACC23|worker1|S6730H-V2 原版，独立 QEMU|
|RAD、4 台 PC、2 台哑终端、2 台 AP|local|Alpine 主机与 Docker 辅助进程|

六台交换机的模板 ID 都是 `huaweis6700`，须同时核对所在 worker 的 image_name。原生入口自动设置 `NAC_AGG_WORKER=local`。直接执行 `lab.py` 默认会把汇聚放到远端 worker，适用于原版对照。上述位置适用于未设置 NAC_POD 的原生脚本。NAC_POD=1 时六台都固定在本机使用同一套 NAC 镜像。

已安装的磁盘为 `images/qemu/huaweis6700-V600R025C10SPC500-NAC/virtioa.qcow2`。迁移到新环境时优先使用[镜像包](../../../S6730H-V2/huaweis6700-V600R025C10SPC500-NAC.tgz)和 [SHA-256 文件](../../../S6730H-V2/huaweis6700-V600R025C10SPC500-NAC.tgz.sha256)。以下命令在 NET 根目录执行，仅在目标目录不存在时解包。

```bash
(
  set -e
  name=huaweis6700-V600R025C10SPC500-NAC
  (cd S6730H-V2 && sha256sum -c "$name.tgz.sha256")
  test ! -e "images/qemu/$name"
  tar -xzkf "S6730H-V2/$name.tgz" -C images/qemu
  qemu-img check "images/qemu/$name/virtioa.qcow2"
)
```

### 从本地原始包重新构建（可选）

工作区已构建本地镜像。若没有预打包镜像，在 `netsim/scripts/nac` 中运行 `python3 build_native.py`，然后启动或重新加载本地 netsimd，确保 QEMU 目录指向工作区的 images/qemu。构建依赖 Python 3.11+、gcc、qemu-img、debugfs、unsquashfs 和支持文件区间插入、折叠的文件系统。脚本校验两个原始包的 SHA-256，拒绝覆盖已有输出。仅适用于本实验的 V600R025C10SPC500。S6730H-V2 的转发配置引用了缺失的 libsvc_sfe_nac.so。脚本从本地同版本 AC 镜像提取该模块，在交换机副本中只读挂载，并仅给副本内的转发服务加载 native.c 编译的适配库，将启用准入的二层端口报文交给 NAC 模块。对于题目使用的无标签 EAPOL，适配库保留原协议处理，同时通过交换机的报文复制接口送给 VRP，并补齐 802.1X 的接收类型映射。VRP 发起 RADIUS 交互、选择 VLAN、建立会话和计费。适配库依赖该版本的内部数据布局，不可用于生产设备或其他版本。原始镜像保持不变。

## 拓扑与地址

九台本地 Alpine 节点模拟 RADIUS、PC、哑终端和 AP 的有线接口。AP 只验证源 MAC 免认证，不模拟无线业务。每条 Eth-Trunk 仅接一个成员。

|汇聚 GE1/0/x|接入 GE1/0/1|接入 GE1/0/2|接入 GE1/0/3|用户池|
|---|---|---|---|---|
|AGG1 x=2|ACC12|market|AP1|11–15|
|AGG1 x=3|ACC13|procure|MAC1|21–25|
|AGG2 x=2|ACC22|finance|AP2|31–35|
|AGG2 x=3|ACC23|hr|MAC2|41–45|

AGG1 GE1/0/1 连接 RAD，两个 GE1/0/4 互联。VLAN 60 中 AGG1、RAD、AGG2 分别为 10.1.60.1、.2、.3。测试密码和共享密钥采用题给值。EAP-MD5、明文测试账号和调试日志仅用于隔离实验。

## 完整拓扑实测

[八台终端验收](evidence/native-pass.txt) · [下线后再次认证](evidence/native-repeat.txt) · [VRP 在线表与 RADIUS](evidence/native-full.txt) · [六组计费起止](evidence/native-accounting.txt) · [上下联配置](evidence/tunnel.txt)

|部门|上联 EAPOL 抓包|PC 的 VLAN|同一接入交换机的另一台终端|
|---|---|---|---|
|market|[ACC12](evidence/full-AGG1-ACC12.pcap)|11|AP1 进入 ap_noauthen|
|procure|[ACC13](evidence/full-AGG1-ACC13.pcap)|23|MAC1 获得 VLAN 22|
|finance|[ACC22](evidence/full-AGG2-ACC22.pcap)|35|AP2 进入 ap_noauthen|
|hr|[ACC23](evidence/full-AGG2-ACC23.pcap)|44|MAC2 获得 VLAN 42|

具体 VLAN 随池分配。四台 PC 均收到 EAP-SUCCESS，VRP 记录的接入类型为 802.1X。两台哑终端通过 MAC 认证。AP 按本次拓扑的 MAC 匹配免认证域，无对应 RADIUS 认证请求。六个 RADIUS 会话按用户名和 Acct-Session-Id 核对，测试结束时在实验设备上手动下线，六组 Start 和 Stop 均收到响应。常规脚本在在线阶段验收，不主动踢用户。

首次冷启动时，AGG2 的 Eth-Trunk3 已配置 Employee，但未出现在 display dot1x 中。重新绑定同一模板后恢复。native.sh 在终端启动前检查两台汇聚的 display dot1x 和 display mac-authen，仅在新建且没有终端会话的实验里对异常接口重新绑定。手动运行 `python3 ready.py` 只检查状态。四台 ACC 在 Eth-Trunk1、GE1/0/2 和 GE1/0/3 上启用题给的透传。实验仅验证有线认证、VLAN 授权与计费，192.0.2.254 的 ping 用于触发 ARP，不代表业务网关连通性。

### 原生直连测试

[客户端和交换机记录](evidence/direct-success.txt) · [EAPOL 抓包](evidence/direct-success.pcap) · [正反例和计费摘录](evidence/direct-reject.txt)

直连测试中，market 收到 EAP-SUCCESS，VRP 显示 802.1X 会话、employee 域和 VLAN 12。结束会话后服务器确认了计费 Stop。错误密码测试使用两种网卡。已登记的哑终端网卡在 802.1X 失败后仍能以 MAC 身份上线。未登记的 PC 网卡先后收到用户名和 MAC 两次 Access-Reject。测试时避免把 PC 的 MAC 录入哑终端清单。

### 早期对照记录

[仅补齐 MAC 模块时的复测](evidence/native-retest.txt)中四台 PC 均未在线。[当时的汇聚侧抓包](evidence/native-market.pcap)可见 market 的 Identity 应答，交换机 EAPOL RX 仍为 0。下文的零用户记录来自原版镜像。

## 辅助实验入口

在本目录执行 `bash run.sh assisted` 可从空拓扑运行辅助认证验收。前提是本机 netsimd 已连通远端 worker 且 Docker 可用。首次启动六台交换机约需 10–15 分钟。脚本在退出时销毁本次沙箱，调试时可逐步执行脚本中的命令。辅助模式使用独立认证主机，仅供对照。

[准入和撤销记录](evidence/assisted.txt) · [PC 抓包](evidence/assisted-market.pcap) · [RADIUS 抓包](evidence/assisted-radius.pcap) · [RADIUS 摘录](evidence/assisted-radius.txt)
[第二轮复测](evidence/repeat.txt)中，错误密码时 market 网关 0/3，通过后全部八台终端各 3/3，撤销后全部 0/3。四个 PC 会话均收到计费起止响应。两份抓包和 RADIUS 摘录取自第一轮辅助实验。

## 历史对照 · 原版 VRP 镜像

在本目录执行，要求本机 netsimd 已连接远端 worker，Docker 可用。

```bash
docker build --network host -t netsim-nac .
sh test-radius.sh
python3 lab.py
bash hosts.sh radius
python3 login.py
python3 config.py
sleep 40  # 等待生成树收敛
python3 verify.py
for u in market procure finance hr; do bash hosts.sh pc "$u"; done
bash hosts.sh trigger
sleep 70  # 覆盖 MAC 旁路等待时间
python3 verify.py
sid=$(python3 -c 'import json;print(json.load(open("lab.json"))["sandbox_id"])')
docker logs "$sid-market"
docker logs "$sid-radius"
python3 cli.py AGG 'display access-user'
bash hosts.sh clean
```

### 原版镜像的观察结果与限制

本次设备回显为 S6700 V600R025C10SPC500。独立 QEMU 并发冷启动约十分钟，首次进入 CLI 后还会恢复配置。首次分段下发时根据回显修正了 Eth-Trunk 创建顺序、低复杂度共享密钥确认和 RADIUS 授权监听地址。第二轮已从空配置下发成功。直连口增加 VLANIF 后，未认证时网关探测 0/4，解除模板后 3/3。[直连复测抓包](evidence/native-retry.pcap)包含补齐至 60 字节的 EAPOL v1、v2、v3 以及交换机 Identity 请求和客户端回应。单独使用 802.1X 和 single-terminal 模式也未看到 VRP 的 EAPOL RX 计数增长。

* `test-radius.sh` 在隔离的容器内用 loopback 客户端测试。四个部门和一个已登记 MAC 通过，错误密码与未知用户被拒，计费 Start 和 Stop 均收到 Accounting-Response。
* `verify.py` 的退出码只检查交换机命令和四次 test-aaa。两台汇聚都收到了认证成功回显，[RADIUS 日志](evidence/radius.txt)记录了正确的 Tunnel-Private-Group-Id。设备监听 UDP 3799，向 AGG1 发出的无在线会话 CoA 探测未获回复。
* [终端链路](evidence/ACC12-market.pcap)和[汇聚链路](evidence/AGG1-ACC12.pcap)上都能看到 market 的 EAPOL-Start。用 Wireshark 的 `eapol` 过滤器查看。另一次对照将独立 PC 接到 AGG1 GE1/0/5，[直连抓包](evidence/direct.pcap)也有 Start，[接口计数](evidence/direct.txt)仍为 RX 0。尚未查明帧到达虚拟链路后未计入 VRP 802.1X 接收统计的原因。
* [汇聚回显](evidence/vrp.txt)显示四条 Eth-Trunk 均启用 802.1X 和 MAC 认证，在线用户为零。终端验收需要看到 PC 侧 EAP-SUCCESS、交换机在线表里对应用户和池内 VLAN、哑终端的 MAC 认证记录，以及 AP 匹配 ap_noauthen 且无对应 RADIUS 请求。还需核对实际会话的计费起止记录。这些均未通过端到端验收。

`hosts.sh trigger` 向未配置的 192.0.2.254 发包以触发 ARP，ping 超时符合预期。MAC1、MAC2 分别模拟 procure 和 hr 的哑终端。AP 免认证规则和哑终端账号均使用当次分配的 MAC。清理前可用 `python3 cli.py AGG1 'display access-user'` 查单台设备。若中途退出，保留 lab.json 并执行 `bash hosts.sh clean` 清理。

## 辅助认证实验

在一次性沙箱中执行。下列流程会修改原生配置，保留两台汇聚和四台接入，另外接入两个有线认证主机。所有交换机均为 S6730H-V2。用 `config.py` 建好原生场景并等生成树收敛后，直接执行 `bash exercise.sh`，不要提前启动 PC 侧 supplicant。

|模块|职责|
|---|---|
|AUTH1、AUTH2|Linux 主机，eth0 接本楼 AGG GE1/0/6，地址为 10.1.60.11 和 10.1.60.12。eth1、eth3 接两台 ACC 的 GE1/0/4，运行有线 hostapd。eth2、eth4 接对应的 GE1/0/5，观察哑终端和 AP 的 ARP 源地址。|
|ACC|GE1/0/2 与 GE1/0/4 初始处于 VLAN 90，GE1/0/3 与 GE1/0/5 初始处于 VLAN 91。两个隔离 VLAN 均不进入上联。|
|AGG|Eth-Trunk2/3 取消原生认证模板，改为传递业务 VLAN 标签。VLANIF 网关为 10.楼号.VLAN号.1。|
|控制脚本|核对 hostapd 会话的授权状态、终端 MAC 和用户身份，读取本次 Access-Accept 属性 81，选择池中首个 VLAN，通过 VRP 控制台修改终端口 PVID。哑终端以观察到的 MAC 做 RADIUS PAP 验证。AP 精确匹配本次拓扑的 MAC 后进入实验 VLAN 50。|

这是一次有明确准入和撤销阶段的实验，假定每个端口只连接一台终端。使用独立主机处理认证、脚本控制端口，VRP 原生在线表不记录这些辅助会话。没有实现持续重认证、掉线自动撤权、动态 CoA 或生产级端口安全。实验中断时请销毁该沙箱。勿用于生产网络。
