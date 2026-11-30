# mediatrace — 离线媒体处理状态重建

播放故障调查工具。客户端事件、MXF/MP4 轨道和 RTP 记录各自带有不同的时间
基准与可能冲突的旋转、裁剪、色彩描述。本工具在纯本地、无外部服务的条件下：

1. 解析自生成的 MXF KLV、MP4 box、事件日志和 RTP 记录，保留每条记录的来源
   字节偏移；损坏记录标注稳定错误码与偏移后继续恢复后续记录。
2. 把所有时间基准换算到同一个 int64 纳秒时钟，乱序重排、重复幂等去重、RTP
   序号缺口计为丢失，并按事件时间与媒体时间之差统计迟到量。
3. 规划器按“质量门槛优先 → 预算硬限制 → 合格候选中交付字节最少”的固定顺序
   决策；无可行候选时报告 `INFEASIBLE`，不产生交付结果。
4. 有界工作池逐项生成映射，任务失败保留失败位置且不影响独立任务；重复运行
   产生相同的映射与 SHA-256 摘要。
5. 独立校验器重新核对映射数量、时间/字节偏差、质量门槛与预算，拒绝不一致
   结果。

## 环境与构建

目标 macOS（Darwin），需要 Go 1.23：

```sh
brew install go@1.23
go mod tidy
go build ./...
go test ./...
```

依赖固定在 `go.mod`：`github.com/abema/go-mp4 v1.4.0`、
`github.com/pion/rtp v1.10.6`。rtp v1.10.6 的模块声明 `go 1.24` 但其代码不
使用 1.24 语言特性；为满足 Go 1.23 构建要求，其源码原样置于
`third_party/rtp`，仅放宽 go 指令，并通过 `replace` 固定，版本号不变。

## 使用

```sh
go run ./cmd/trace rebuild --fixture <name> --budget <bytes> \
    [--color-policy mxf|mp4] [--workers N]
```

内置样例：`normal`、`damaged`、`boundary`、`recovery`。

退出码：`0` 校验通过；`1` 输入或校验失败；`2` 参数错误。

## 验收场景

| 场景 | 命令要点 | 预期 |
| --- | --- | --- |
| normal | `--budget 120 --color-policy mxf` | 12 项、缺失 1、重复 2，退出 0 |
| damaged | 同上 | 打印稳定错误码与损坏偏移，后续记录恢复，退出 0 |
| boundary | 省略 `--color-policy` | `COLOR_AMBIGUOUS`，拒绝交付，退出 1 |
| recovery | `--budget 120` | `INFEASIBLE`，退出 1；提高到 `--budget 200` 后通过 |

`scripts/acceptance.sh` 依次运行上述场景并核对退出码与输出关键字。

## 模块布局

```
cmd/trace        终端入口与退出码
internal/clock   多时间基准到 int64 纳秒的换算
internal/ingest  MXF KLV / MP4 box / 事件 / RTP 受限解析与损坏恢复
internal/fixture 确定性内置样例生成器
internal/rebuild 统一时钟、重排、去重、缺口与迟到统计
internal/planner 质量门槛 + 预算硬限制 + 最小交付字节决策
internal/worker   有界工作池与确定性逐项映射
internal/validate 独立校验器
internal/report   逐项映射与稳定 SHA-256 摘要
third_party/rtp   pion/rtp v1.10.6 固定源码（仅放宽 go 指令）
```

本工具只读取自生成的元数据与记录，不做媒体解码或画面渲染。单文件大小、
KLV/box 长度、RTP 记录数与工作池并发均有硬性上限，避免异常长度导致越界或
无界分配（见 `internal/ingest/errors.go`）。
