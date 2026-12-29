# H3C HCL 双机实验

使用 HCL移植/templates/amd 中的 msr36_hcl.yml 和 s5800_hcl.yml。保留每台设备 hda 至 hdd 四块 IDE 磁盘和模板定义的 PCnet 辅助网卡。第一串口留空，第二串口连接 Comware。S5800 使用 pci_mode multifunction。当前只在本地 AMD 主机验证。

在 NET 根目录运行以下命令。pair.json 开启 wait_ready，首次启动时由 netsimd 处理 Comware 自动配置提示。若手动启动且未启用等待，看到 Press CTRL_C or CTRL_D to break 后按 Ctrl+C 并回车。

```bash
python3 .agents/skills/netrl-sandbox/scripts/netsim_cli.py create --file netsim/scripts/hcl/pair.json
```

R1 使用 MSR36-20，S1 使用 S5820V2-54QS-GE。链路连接 GE0/0 与 GE1/0/1。拓扑不包含 IP 配置。以下命令适用于本实验的路由器直连端口。

## R1

```
system-view
interface GigabitEthernet0/0
 ip address 10.36.58.1 30
return
```

## S1

```
system-view
interface GigabitEthernet1/0/1
 stp edged-port
quit
interface Vlan-interface1
 ip address 10.36.58.2 30
return
display stp brief
ping -c 5 10.36.58.1
```

等 STP 进入 FORWARDING、地址生效后再测试。反向在 R1 执行 ping -c 5 10.36.58.2。实测范围为以太网链路，未验证 Ser 串口业务。EVE 的 config_hcl.py 没有直接在 netsimd 中执行。
