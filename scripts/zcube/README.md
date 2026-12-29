# ZCube 推理网络缩比沙盒

目标是用虚拟交换机和硬件 RDMA 端点复现 GPU 网络接线。先看 [MLX 接线方案与验收步骤](HARDWARE.md)。目前可运行的包级基线是 [八台虚拟机的 Soft-RoCE 实验](#soft-roce)。

## 可选的流级模型和外部优化示例

[netsimd 流量回放接口](FLOWS.md) 不启动虚拟机。下文的搜索、评分与代理示例均为独立客户端，服务端只负责仿真。

在 netsim/scripts/zcube 目录执行命令。Python 3.10+，流级仿真使用标准库。打开 example/index.html 查看已生成的离线报告。复现实验：

```bash
python3 sandbox.py --seed 42 --steps 80 --out run
python3 report.py run
python3 sandbox.py --design run/candidate.json --trace run/test.json
python3 -m unittest -v
```

## 接线与预算

参考[智谱 ZCube 文中图 7 和接线公式](https://www.zhipuai.cn/zh/research/160)。采用从 0 开始的编号，n 个端点每端两口，m=n/k。端点 i 分别接 A[i%m] 和 B[i//k]，两组间为完全二分图。默认 n=32、k=8，A、B 各 4 台，64 条接入链路，16 条组间链路。每方向容量 25 Gbit/s，可用 --gbps 调整。候选只交换同组端点插口，保持每台 k 个接入口、每端双口与完整组间互联，不能靠加带宽得分。

对照组是本项目定义的简化基线。Clos 将两口分别按连续编号接入两组 Leaf，ROFT 两口均按编号取模接入两组 Leaf。每组都是 m 台 Leaf，共享 m 台 Spine，每台 Leaf 接全部 Spine。每次传输在同一组内选直连或经一台 Spine。两者均为 12 台交换机、32 条交换机间链路。接入预算相同，芯片端口和组间链路总数不同。没有复刻厂商生产环境或专有路由算法。

## 评分模型

- 流量 JSON 为批次列表，每批内的 [源端点, 目的端点, MiB] 同时开始，上一批全部完成后下一批才开始。默认前半端点 Prefill，后半 Decode。12 批交替生成均匀、热点汇聚、固定配对，每批 n 个 4 至 256 MiB 的合成 KV 流。训练用种子 42，留出集合并种子 43 到 47 共 60 批。不要用留出集反复选参。
- spread 按请求顺序选择当前累计分配字节峰值最小的路径，平局优先短路径。hash 为可复现的伪随机选路。ZCube 可同交换机直达或跨组转发。每个方向独立，按端到端最大最小公平分配带宽，每完成一条流就重新分配。无固定时延、协议头、包级缓存、PFC、ECN、重传或 GPU 计算。
- 成本 ms = 0.60 × 流完成时间 P99 + 0.25 × 平均流完成时间 + 0.15 × 平均批次完成时间。越低越好，非 TTFT。goodput 为总载荷比特数除以批次总时间。hot_fabric_MiB 为各有向组间链路的最大单批分配量前五名，不代表队列深度。
- 内置搜索为随机提案、只接受改善的爬山法，用于提供基准。没有训练神经网络。example/report.json 保存接受的动作和原始分数。改变种子或角色布置可能改变排序。

## AI 接口

通过 Python 导入 sandbox.Env 或启动 python3 agent.py，逐行收发 JSON。示例：

```json
{"op":"reset","n":32,"k":8,"seed":42,"gbps":25,"policy":"spread"}
{"op":"step","action":["a",0,1]}
{"op":"observe"}
```

reset 返回设计、训练流量和指标，step 交换 a 或 b 组两个端点的接线，返回完整设计、指标和 reward（上一步成本减当前成本），再次执行相同动作可回滚。步数预算由调用方控制。保存返回的 design 对象即可用 --design 复评。固定 n、k、流量、带宽和策略，避免跨预算比较。独立评分接受自定义流量，不应允许代理改写评测文件。

<a id="soft-roce"></a>

## 八台虚拟机的 Soft-RoCE 路径验证

```bash
python3 sandbox.py --n 4 --k 2 --steps 10 --out mini-run
read -rsp 'rdma-host root password: ' ZCUBE_LAB_PASSWORD
export ZCUBE_LAB_PASSWORD
python3 live.py
python3 live.py --design mini-run/candidate.json
unset ZCUBE_LAB_PASSWORD
```

本地 127.0.0.1:18080 需注册 rdma-host，且宿主机安装 tcpdump。每次创建 8 台单核、640 MiB 的 Debian QEMU，合计 5 GiB 配额。4 台双网口端点运行 RXE，4 台 Linux 节点用静态 IPv4 路由模拟交换机。mini.json 为参考拓扑，live.py 自动配地址和路由，依次选取每条 A 到 B 互联做 64 轮 4096 字节 ibv_rc_pingpong，抓包校验 UDP 4791。默认释放本次沙盒，--keep 保留并打印 ID。使用隔离网络，勿公开控制台。

live-result.json 和 mini/verified.json 分别记录参考与候选的自检。此测试只验证物理接线对应的虚拟路径和 verbs 通信，未重放 32 端点负载，也不能据此比较硬件性能。无需 DAC、GPU、物理交换机或 VF。DAC 到货后可另做双口 25G 硬件标定，不会增加独立交换路径数量。
