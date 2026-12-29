# USG6000V eNSP 独立实验

本地模板 x-usg6000v 使用 1 vCPU、2048 MiB RAM、8 张 e1000 网卡。第一个端口是 GE0/0/0，后续依次为 GE1/0/0 至 GE1/0/6。仅供隔离实验。旧版软件及签名库不适合生产网络，管理口不要桥接到外网。

设备默认参数来自 [x-usg6000v.yml](../../../images/templates/x-usg6000v.yml)，磁盘位于 images/qemu/x-usg6000v/hda.qcow2。[pair.json](pair.json) 引用模板 ID，连接两台设备的 GE1/0/0。启动 netsimd 后在 NET 根目录执行以下命令。

```bash
python3 .agents/skills/netrl-sandbox/scripts/netsim_cli.py create --file netsim/scripts/usg6000v/pair.json
```

拓扑仅创建节点和连线。控制台出现 Press ENTER 后回车，以镜像初始账号 admin 和初始密码 Admin@123 登录，按提示选择 Y 并更换密码。测试密码仅存在临时沙箱中。

两端分别配置以下命令，FW2 将接口地址改成 10.99.0.2。

```
system-view
interface GigabitEthernet1/0/0
 ip address 10.99.0.1 30
 service-manage ping permit
 quit
firewall zone trust
 add interface GigabitEthernet1/0/0
 quit
security-policy
 rule name lab-icmp
 source-zone local
 destination-zone trust
 destination-address 10.99.0.0 mask 255.255.255.252
 service icmp
 action permit
return
ping -c 3 10.99.0.2
```

使用 66.USG6000V.zip 中的 VDI 副本转成 QCOW2。在 /etc/rc.user 的 eNSP 启动分支使用 ports.sh 片段，按 eth0 自动生成系统 MAC 和 8 对 UDP 端口。/bin/port-bridge 来自本地 S5700 镜像的启动文件系统。保留原 VRP 程序。验证范围为控制台、业务口双向 ARP 和 ICMP，不包含穿越防火墙的流量。
