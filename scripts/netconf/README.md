# S6730H-V2 NETCONF 自动化实验

对应工作区的 `example/netconf.txt`。用现有的 V600R025C10SPC500-NAC 镜像即可。交换机的 NETCONF 服务和 YANG 模型由 VRP 提供。脚本在 terminal01 的网络命名空间运行。

## 一次性验收

本地 netsimd 监听 127.0.0.1:18080，需要可用的本地 huaweis6700、alpine-host 模板和 Docker。在当前目录执行以下命令。

```bash
bash run.sh
```

脚本创建隔离沙箱，启动交换机，经控制台按 `switch.txt` 初始化管理口与账号，然后在 terminal01 上通过 SSH 830 写入日志主机并回读，执行一轮监控，保存配置并下载到 `backup/`。退出时删除本次沙箱，保留备份。用 `bash run.sh run` 持续运行，按 Ctrl+C 停止。若非正常退出留下 lab.json，核对沙箱 ID 后可用 `bash run.sh clean` 清理。

## 已有 terminal01

在设备已配置管理地址、账号和 SSH 服务的前提下，复制 automation.py、display.txt、syslog.xml、requirements.txt 到终端。安装依赖后，提供经核实的 OpenSSH known_hosts 文件，其中包括 10.1.0.6 和 [10.1.0.6]:830 两个条目。通过环境变量 SSH_PASSWORD、NETCONF_PASSWORD 指定密码。隔离实验的 `pin.py` 只适用于可信的首次建连，不用于生产环境。题给密码和首次登录策略仅用于本次隔离实验。

```bash
python3 -m pip install -r requirements.txt
python3 automation.py once
python3 automation.py run
```

也可以单独执行 configure、monitor、backup。run 启动时通过 NETCONF 配置一次，再用单调时钟分别调度每 300 秒的监控和每 86400 秒的备份。失败任务 60 秒后重试。重复运行会覆盖当天同名备份。配置文件含敏感信息，应限制访问。监控命令均在 display.txt。

## 设备适配

* 本镜像的本地用户最高权限是 3。NETCONF 账号的本地服务类型为 ssh，SSH 服务类型为 snetconf。netconf 视图用 `protocol inbound ssh port 830`。Vlanif60 为 10.1.60.1/24，管理地址为 LoopBack0 的 10.1.0.6/32。terminal01 使用 10.1.60.2/24，兼作日志目的地址。
* 设备通告 huawei-syslog 和 S6730 偏差模型。使用 `syslog.xml` 对 running 执行 edit-config，再用 get-config 确认 UDP 514。题解的 ietf-syslog 未在该设备的能力中出现。
* 本镜像默认保存到 1.cfg。使用 `save vrpcfg.zip` 显式生成压缩包，在独立 SSH 连接上通过 SFTP 下载，校验 ZIP 后替换本地同名文件。
* 虚拟板卡的供电状态见 display device 的 Power 列。独立电源和风扇没有硬件明细，当前拓扑也没有 OSPF 邻居。仅在风扇输出有两条异常状态时打印 `all fans are faulty`。在安装了依赖的环境执行 `python3 -m unittest test_automation`，可用样例和模拟时钟检查告警和调度。
* [设备回读与监控实录](evidence/once.txt)和[UDP 514 抓包摘要](evidence/syslog.txt)来自隔离实验。抓包验证了发送，未部署长期日志存储服务。

## S5700 V200R001C00 对照实验

在当前目录运行 `bash s5700/run.sh`，使用本地 huaweis5700 模板。该实验先测试 TCP 830 和 SSH 22 的 netconf 子系统，再运行 SSH 监控和 SFTP 备份。持续监控可用 `bash s5700/run.sh run`。仅在隔离实验中使用题给的测试账号。配置与监控命令见 [switch.txt](s5700/switch.txt)、[display.txt](s5700/display.txt)。

S5700-28C-HI VRP 5.110 的[命令回显](s5700/capabilities.txt)未提供 NETCONF，实测 830 拒绝连接，SSH 22 登录成功后请求 netconf 子系统被关闭。脚本显式跳过 NETCONF 配置，不能用它完成题目第 6 项。需要完整下发日志主机时使用上面的 S6730H-V2 实验。

[实测记录](s5700/result.txt)显示内存利用率可读。电源槽位显示 NO、N/A，风扇显示 absent，CPU 使用率和 OSPF 邻居没有返回数据。SFTP 通过绝对路径 /vrpcfg.zip 下载，备份保存在 s5700/backup。
