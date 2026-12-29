# netsimd 流级仿真接口

默认使用本地 CPU。每次请求独立执行，无须创建沙盒 ID、分配虚拟机、启动容器或连接物理网卡。外部程序负责生成拓扑、选路、修改方案和计算奖励。netsimd 只模拟已指定路径的流量竞争并返回结果。

## 快速运行

从 NET 根目录任选一种方式运行。CLI 还接受标准输入，文件名用 - 。

```bash
python3 .agents/skills/netrl-sandbox/scripts/netsim_cli.py simulate-flows netsim/scripts/zcube/incast.json
curl -sS -H 'Content-Type: application/json' --data-binary @netsim/scripts/zcube/incast.json http://127.0.0.1:18080/api/v1/simulate/flows
```

[incast.json](incast.json) 中两个源各发送 12,500,000 字节，共用 25 Gbit/s 链路。第二条流晚 2 ms 到达。第一条流先独占 2 ms，两条流共享 4 ms，最后第二条流独占 2 ms。每条流完成时间均为 6 ms，整个批次耗时 8 ms。

## 请求和观测

POST /api/v1/simulate/flows 接收 JSON。路径节点名由调用方定义，服务端不查询真实网络。

| 输入 | 语义 |
|---|---|
| links_gbps | 有向链路字典，键为 A>B，值为十进制 Gbit/s。双工时另列 B>A。可通过独立中间节点表示并行链路。 |
| batches | 非空二维数组。前一批全部结束后下一批从 0 ms 开始。 |
| path | 依次列出源、转发节点和目的。每一跳都必须存在，不能重复节点。 |
| bytes | 正整数，单流最多 1 TiB。 |
| start_ms | 可选，相对本批开始时间，默认 0，最大 3600000。 |

流体模型 fluid-max-min-v1 在每次流到达或完成后重算端到端最大最小公平速率。假设链路工作守恒，各方向独立。忽略计算、排队细节、传播、包头、丢包、重传和协议状态。该模型适合在一致假设下比较拓扑和流量分布，无法预测 GPU TTFT、PFC、ECN 或真实 ASIC 行为。

| 输出 | 语义 |
|---|---|
| fct_ms | 与输入顺序对应的二维数组，从各自到达到完成的耗时。 |
| batch_ms、elapsed_ms | 每批从时间零到最后一条流完成的时间、所有批次总时长，包含空闲时间。 |
| mean_ms、p50_ms、p99_ms | 全部流的均值及最近秩分位数。 |
| goodput_gbps | 端到端总有效载荷比特数除以总时长。只计算一次源数据。 |
| links | 逐方向给出累计字节 bytes、最大单批字节 peak_batch_bytes、最大并发流数 peak_flows、总时段平均利用率 utilization（0 到 1）。 |

本地保护限制为 16 MiB 请求体、65536 条有向链路、4096 批、每批 512 条流、共 65536 条流、每条路径 2 到 32 个节点。链路容量范围为 0.001 至 1000000 Gbit/s。参数错误返回 400，仿真超时返回 408，同时计算的两个槽位均被占用时返回 429。

## 重放既有 ZCube 数据

在本目录运行以下命令。replay.py 是客户端适配器，负责将参考设计与 MiB 负载转换为显式路径和字节。外部程序也可直接构造 HTTP 请求，无须依赖 Python 代码。

```bash
python3 replay.py example/zcube.json example/test.json > result.json
python3 replay.py example/roft.json example/test.json --export > request.json
```

变更拓扑后由调用方同步更新路径。对比时保持批次、源宿、载荷、起始时刻和预算一致。需要验证真实协议收发时再用 [live.py 实验](README.md)，这一步才会启动虚拟机。
