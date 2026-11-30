# archive-lab

本地长期媒资归档与历史资产恢复实验台。纯 Go、纯本地、无外部服务依赖。
它解析本地 HLS/DASH 清单，建立内容寻址的输入索引，按质量/码率/预算约束
生成可审计的转换配置，并以流式方式逐分片执行、产出 JSON 报告。

## 技术栈

- Go（见 `go.mod`；`pion/rtp v1.10.6` 自身要求 go 1.24）
- `github.com/abema/go-mp4 v1.4.1`：解析/校验 MP4/fMP4 盒结构
- `github.com/pion/rtp v1.10.6`：RTP 时间戳与包序解析
- 标准库：清单解析、SHA-256、文件流、JSON、testing

## 构建与验收

```sh
go mod tidy
go mod download
go build ./...
go test ./...

# 生成全部样例（正常 / 截断 / 损坏清单 / 同路径替换 / 元数据更新）
go run ./cmd/archive-lab fixture --dir .tmp/cases

# 正常路径
go run ./cmd/archive-lab run --input .tmp/cases/normal.m3u8 \
  --target-bps 800000 --max-bps 900000 --min-psnr 35 --budget-ms 5000

# 损坏路径（定位错误、无索引提交、退出码 2）
go run ./cmd/archive-lab run --input .tmp/cases/truncated.m3u8  ...
go run ./cmd/archive-lab run --input .tmp/cases/malformed.mpd ...
```

> 注意：`go run` 会把任何非零退出码统一包装为 1。要观察真实退出码
> （成功 0 / 参数错误 1 / 损坏输入 2），先 `go build -o archive-lab ./cmd/archive-lab`
> 再直接运行二进制。

## 退出码

| 码 | 含义 |
|----|------|
| 0  | 成功，JSON 报告输出到 stdout |
| 1  | 参数错误 |
| 2  | 输入损坏/不可解析，错误带可定位信息输出到 stderr，且不提交半成品索引 |
| 3  | 其他内部错误 |

## 报告字段

`target_bps`、`actual_bps`、`bitrate_error_pct`、`psnr_db`、
`playlist_drift_ms`、`input_sha256`、`config_sha256`，以及
`index_rebuilt`、`cache`、`report_sha256`、`psnr_available` 等。

## 设计要点

- **统一时间基准**：所有时间换算使用整数纳秒与显式时基，浮点不参与时间
  算术；分片边界累计漂移超过 1ms 即停止合并。
- **内容寻址索引**：索引槽由清单内容摘要命名，路径相对输入根存储，可随
  目录树迁移。路径不变但摘要变化（同路径替换）必然重建索引。
- **索引与缓存分离**：缓存键 = 输入摘要 + 配置摘要。输入变化只使相关缓存
  失效，配置变化只切换缓存键，两者都不会删除仍有效的输入索引。
- **损坏不静默**：截断分片、损坏清单、零 timescale、非法时长等均返回带
  路径/行号/字节偏移/分片序号的 `LocatableError`，且不产生半成品索引。
- **可恢复执行**：逐分片流式处理，每完成一个分片即原子落盘进度；取消或
  损坏后重跑从有效边界恢复，并记录失败阶段与分片序号。
- **确定性**：相同输入与相同配置产生相同的配置摘要与报告摘要。

## 能力边界（不伪造数值）

- 仅处理本地 HLS/DASH 清单与 MP4/fMP4 分片；不承诺解码任意编码，也不修复
  媒体内容。
- PSNR 基于 fMP4 `mdat` 字节样本的真实均方误差计算；当分片不含可测量的
  `mdat` 样本时，运行以可定位错误中止，而不是输出虚构数值。报告以
  `psnr_available` 显式标识指标是否可计算。
- 无损比较（MSE=0）报告为封顶值 60 dB 并标记，而非伪造无穷大。
- 单分片大小与总扫描字节数受上限约束（见 `scan.Limits`），越出输入根
  目录的路径一律拒绝。
