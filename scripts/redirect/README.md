# S5700 接口级 ACL 重定向

在本目录运行 python3 s5700.py 创建本地三节点实验。两端为 x-s6730-fast，核心为 x-s5700-redirect。首次启动时先完成两端的控制台密码设置，等配置恢复完成后运行 python3 configure.py SRC DST，再运行 python3 core5700.py。脚本从当前目录读取 lab.json。

新镜像在虚拟机内的 VRP 与 port-bridge 之间运行 UDP 中继，不需要设置 s5700_redirect。不要同时开启宿主机补偿。原版 huaweis5700 保持独立。打包文件位于仓库根目录下的 s5700/x-s5700-redirect.tar，包含相对于 images 的模板与磁盘。构建脚本 guest/build.sh 仅针对本项目的 V200R001C00 原盘，在已有输出磁盘时停止。

适用于独立无标签物理端口以及 **802.1Q Trunk 单/多 VLAN 链路**（如 HCIE `Core1:GE0/0/4 <-> FW1:GE1/0/1` 承载 `VLAN 204/205`）的 IPv4 重定向实验。中继按 `(port, vlan)` 维度从 ARP 学习本机与对端 MAC，同时从对端发来的 OSPFv2 LSU（Type 1/2/3/5）及常规 IPv4 流量自动学习每个 VLAN 对应的可达前缀表；在命中重定向（`dst_mac == Core1`）时，自动按目的 IP 最长前缀匹配选择目标 VLAN（单 VLAN 或默认回退），改写 `src_mac`/`dst_mac`/802.1Q VLAN Tag，并扣减 TTL 与重算 IPv4 校验和。若同一 `(port, vlan)` 观察到多个对端 MAC 则暂停改写 20 分钟；未学习到 ARP 时原样传递；TTL 耗尽时丢弃，不生成 ICMP 超时报文。

在核心先 ping 10.1.200.14，确认 display arp 中有 GE0/0/2 的动态记录，再执行以下命令。若过早配置导致流量仍走普通出口，在接口下 undo traffic-redirect inbound acl 3000 后重新下发。

```
system-view
interface GigabitEthernet0/0/3
 traffic-redirect inbound acl 3000 ip-nexthop 10.1.200.14
```

SRC 上执行 ping -a 10.1.51.1 10.1.60.1，依次改为 52 至 56。抓取 input、normal 和 redirect 三条链路。51 至 55 应从 redirect 出口发出，56 应走 normal。撤销后全部走 normal。修复前后抓包见 s5700-capture.txt 和 s5700-fixed.txt。配置仅由 VRP 处理，链路修复只处理从核心发出且目的 MAC 仍为核心自身的 IPv4 帧。

镜像内修复的抓包见 s5700-guest.txt。第二轮把 SRC 到 10.1.60.0/24 的路由改为经 10.1.200.21 从 GE0/0/4 进入，回程仍从 GE0/0/3 返回，第三轮恢复 SRC 路由并撤销重定向。等待 STP 状态为 FORWARDING 后再测。
