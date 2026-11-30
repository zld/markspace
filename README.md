# relayctl

区域直播分发节点的内容寻址媒体处理工具。按内容摘要识别变化，只重算受影响
资产，并能定位损坏字节、断点续跑和核对交付校验和。纯本地、纯终端、无外部
服务依赖；所有 MP4/RTP 样例均由代码从数字种子确定性生成。

## 构建与验收

```sh
brew install go@1.23        # 已安装更高版本亦可，go.mod 声明 go 1.23
go mod tidy
go build ./...
go test ./...
go run ./cmd/relayctl demo --root .tmp/demo --seed 17
```

`demo` 退出码：`0` 通过；非零表示输入损坏（2）、无可行方案（3）或校验失败（4）。

## 模块结构

| 包 | 职责 |
|---|---|
| `internal/clock` | 有理数时间基，ticks→精确纳秒分数，溢出即报错 |
| `internal/fault` | 统一错误码 + 源位置（track/packet/byte offset）与退出码映射 |
| `internal/samplemedia` | 确定性 MP4/RTP 夹具生成与截断、坏长度、替换注入 |
| `internal/scan` | 有界 MP4 box 扫描，定位首个不可解析字节；go-mp4 交叉校验 |
| `internal/timeline` | RTP→多轨时间线，左闭右开剪辑、转场保留来源轨道 |
| `internal/index` | 源字节/box/轨道/参数四摘要与原子本地索引 |
| `internal/plan` | 受影响资产 DAG 闭包与质量→预算→体积约束决策 |
| `internal/checkpoint` | 原子断点状态，摘要匹配复用、输入变化使下游失效 |
| `internal/scheduler` | 拓扑执行、幂等重试、失败不标完成、上报首个阻塞依赖 |
| `internal/pack` | 确定性分发资产，清单含片段范围与校验和 |
| `internal/pipeline` | 端到端编排与报告 |
| `cmd/relayctl` | 验收入口（`demo` / `version`） |

## 关键语义

- **内容寻址**：同路径字节替换改变源摘要；仅重封装（box 布局不变、mdat 内容
  变）改变源摘要但不改变 box 摘要。未变化输入重跑 `recomputed=0`。
- **DAG 闭包**：以受影响资产为根，仅运行其依赖闭包；失败节点的依赖方报告
  `blocked_by`，且失败节点永不标记完成。
- **约束顺序**：先满足质量门槛，再在处理预算内选最小交付体积；无可行方案时
  返回 `NO_FEASIBLE_PLAN`，绝不静默降质。
- **确定性**：相同输入、参数与重试次数产出字节级一致的资产，`sha256` 可复现。
- **资源边界**：限制单文件大小、box 大小、嵌套深度、box 数量与容器载荷，
  拒绝越界长度与资源耗尽输入。

## demo 输出字段

`assets`（可交付资产数，正常为 3）、`recomputed`（重算节点数）、`blocked_by`
（首个阻塞依赖）、`fault_offset`（首个不可解析字节，与注入偏移相差 ≤1 字节）、
`resume_ms`（恢复耗时，<5000）、`sha256`（资产根校验和，重跑一致）。
损坏样例的部分结果标记 `undeliverable=true`。
