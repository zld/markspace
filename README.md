# mediad

离线批处理媒体管线：解析本地 MP4/fMP4 与跨轨定时元数据，恢复 RTP 丢包与乱序，
把多个码率表示层对齐到同一条媒体时间线，并生成可复核、可续跑的清单。

纯终端形态，无外部服务依赖；全部样例素材由代码生成。

## 快速验证

```sh
go build ./...
go test ./...
go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --report stdout
```

正常样例要求：

| 指标 | 要求 |
| --- | --- |
| `av_sync_ms`（表示层切点最大偏差） | ≤ 40 |
| `loss_recovery_rate` | ≥ 0.95 |
| `latency_p95_ms` | ≤ 100 |
| 表示层切点差（`frame_error_max`） | ≤ 1 帧 |
| 损坏样例 | 打印源位置并拒绝发布 |

续跑等价性（同一工作目录）：

```sh
go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --stop-after-chunks 2
go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64
```

第二次运行续跑已提交块；其 `manifest_sha256` 与一次性连续运行一致。
输入在同一路径被替换后，`index_reused=false`：

```sh
go run ./cmd/mediad demo --seed 7 --loss 0.04 --chunk-size 64 --replace-input
```

退出码：`0` 完成，`1` 输入或处理失败，`2` 参数错误。

## 结构

| 包 | 职责 |
| --- | --- |
| `timeline` | 精确有理时间基、32 位时间戳解回绕、事件排序与去重、带轨道与源偏移的错误记录 |
| `index` | 内容/封装/元数据三路指纹、分片索引存储、元数据缓存、分块检查点 |
| `media` | fMP4 解析、emsg/ID3/SEI/chpl 解析、RTP 重排与丢包统计、表示层对齐 |
| `pipeline` | 指纹判定、元数据缓存、分块提交、清单构建与摘要 |
| `fixture` | 确定性测试素材生成器 |
| `demo` | `demo` 子命令使用的自生成语料 |
| `cmd/mediad` | 终端入口，仅驱动上述库 |

## 指纹与失效

每个输入保留三个相互独立的摘要：

- `container`：影响解析的字节（box 头、moov、分片头）
- `metadata`：定时元数据载荷
- `content`：整文件内容，用于识别同路径替换（等长、mtime 不变也能发现）

判定规则：`content` 相同 → 复用；仅 `metadata` 不同 → 只让元数据缓存与索引记录失效；
`container` 变化 → 重建解析索引。

## 已知环境约束

`go.mod` 的指令行是 `go 1.24.0`，而非任务书写的 Go 1.23。原因：
`github.com/pion/rtp v1.10.6` 的 `go.mod` 声明 `go 1.24.0`，`go mod tidy` 会据此
把本模块升到 1.24.0。在 Go 1.23 工具链下构建需 `GOTOOLCHAIN=auto` 自动下载 1.24
工具链；本地已验证 `go build ./...` 与 `go test ./...` 全部通过。依赖版本
`go-mp4 v1.7.4`、`pion/rtp v1.10.6` 与任务书一致。

验收统计只针对本仓库自生成的样例，不代表任意编码或实时传输的承诺。

## 解析范围与限制

- 支持 `moov` 在前的标准 fMP4（`ftyp`、`moov`、`[moof, mdat]*`，每个 `moof` 恰好一个 `traf`），
  以及非分片 MP4 的 `stbl` 样本表（`stts/stsz/stco/co64/stss`）。
- 不支持 `moov` 出现在 `moof` 之后、每个 `moof` 多个 `traf`、以及 MPEG-2 TS 等封装。
  这些情况会以致命问题报告而不是猜测。
- 定时元数据覆盖 `emsg` v0/v1、ID3v2.3/2.4（`PRIV` 时间戳）、QuickTime `chpl`、AVC SEI
  user-data（type 4/5）；不做任意编码解码。
- RTP 只解析抓包中的 RTP 包并统计重排/重复/丢包；不重建 RTP 承载的媒体码流。
