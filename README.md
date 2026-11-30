# mediakernel

本地分段媒体处理内核：把不稳定链路上分段到达、可能重复/乱序/丢包的 RTP
轨迹，重组为带随机访问索引的 MP4/MOV，并通过可中断续跑的 DAG 产出可校验
结果。纯本地、无外部服务、无图形界面。

## 构建与测试

```sh
go mod tidy
go build ./...
go test ./...           # 模块测试，可用 -race
bash scripts/accept.sh  # 端到端验收（含退出码与续跑一致性）
```

需要 Go 1.23+（`brew install go@1.23`）。依赖固定在 `go.mod`：

- `github.com/abema/go-mp4 v1.7.4`：MP4/MOV box 与样本表
- `github.com/pion/rtp v1.10.6`：RTP 包头解析

> 工具链说明：`pion/rtp v1.10.6` 的 go.mod 声明 `go 1.24.0`，因此该依赖
> 实际要求 Go ≥ 1.24 的工具链；用真正的 1.23.x 构建会被 Go 工具链拒绝
> （`requires go >= 1.24.0`）。本仓库代码本身不使用 1.24 专属语法，
> `go.mod` 的 `go 1.24.0` 指令是为满足该依赖而由工具链写入的。

## 命令

```sh
# 生成全部样例（good.mp4 / truncated.mp4 / reordered.rtp / interrupted/）
go run ./cmd/mediademo generate --dir .tmp/demo

# 成功路径：带 RTP 轨迹重组 + 半开区间 [2s,5s) 读取
go run ./cmd/mediademo verify \
  --input .tmp/demo/good.mp4 \
  --trace .tmp/demo/reordered.rtp \
  --range 2/1:5/1

# 损坏路径：打印首个错误偏移（误差 ≤1 字节），退出码 2
go run ./cmd/mediademo verify --input .tmp/demo/truncated.mp4

# 中断后续跑：先模拟跑 3 个节点崩溃，再恢复
go run ./cmd/mediademo resume --dir .tmp/demo/interrupted --interrupt-after 3
go run ./cmd/mediademo resume --dir .tmp/demo/interrupted
```

退出码：`0` 成功；`1` 参数/用法错误（含文件不存在）；`2` 输入数据损坏。

## 模块划分

| 包 | 职责 |
|---|---|
| `internal/clock` | 事件时刻与轨道 tick 的整数/有理数精确换算，不可表示即报错 |
| `internal/fault` | 统一错误模型：稳定错误码 + 字节偏移 + 轨道号 + 依赖节点 |
| `internal/rtpin` | RTP 信封解析、按偏移去重/重排、带宽估计与自适应等待窗 |
| `internal/spool` | 落盘区间日志、校验和、原子检查点与重放校验 |
| `internal/mp4scan` | 偏移感知的 box 遍历与样本表展开，精确定位损坏 |
| `internal/index` | 按（轨道，时间）排序的随机访问索引 |
| `internal/range` | 左闭右开区间读取，返回相交样本与来源偏移 |
| `internal/dag` | 幂等键、依赖调度、阻塞定位、原子持久化与重试 |
| `internal/verify` | 有界 SHA-256 摘要、区间哈希与比对 |
| `internal/synth` | 确定性 MP4/RTP 样例生成器，无外部文件依赖 |
| `internal/pipeline` | 五节点 ingest→scan→index→read→checksum 编排 |
| `cmd/mediademo` | 验收入口 |

## 关键约定

- **不伪造数据**：重组遇到缺片只报告首个缺失区间，不填充。
- **幂等**：节点键 = 输入区间 + 配置 + 依赖摘要；输出经临时文件原子落盘，
  重试不会重复追加。
- **可续跑**：修复输入后仅重跑受影响节点；续跑校验和与完整运行一致。
- **资源受限**：单包大小、重排缓存均有上限；所有偏移先对照真实文件大小
  校验，敌对输入不会触发越界读写。
