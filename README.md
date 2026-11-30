# continuity

本地媒体处理内核：对带时间戳的 MP4/MOV 直播主备切换段做**可恢复的时间线校正**、
目标码率处理与确定性清单归并。纯本地、无外部服务依赖，重复投递产出相同的清单与
媒体文件。

## 工具链

- Go（见 `go.mod` 的 `go` 指令；pion/rtp v1.10.6 要求 ≥ 1.24）
- FFmpeg（素材生成、两遍转码、PSNR）

```sh
brew install ffmpeg
go mod tidy
go test ./...
go build ./cmd/continuity
```

## 生成自有样例

```sh
go run ./cmd/fixturegen --out ./tmp/demo
```

产物：两个高复杂度（测试图案 + 时序噪声）H.264 段、一份 RTP 切换记录
`switch.rtp`，以及 `cases/` 下的截断与可替换变体。不引用任何外部素材。

## 运行校验

```sh
go run ./cmd/continuity verify \
  --input ./tmp/demo --out ./tmp/result \
  --target-kbps 800 --workers 4
```

成功输出 JSON，含 `target_kbps`、`actual_kbps`、`bitrate_error_pct`、`psnr_db`、
`manifest_error_ms`、`manifest_sha256` 与每个产物的 SHA-256。自有样例的预期：
码率偏差 ≤ 10%、PSNR ≥ 30 dB、时间误差 ≤ 1 ms。

异常用例：

```sh
# 截断容器：定位错误（含 path/track/offset），退出码 1
go run ./cmd/continuity verify --input ./tmp/demo --out ./tmp/rt --case truncated
# 同路径替换 + 恢复：检测新指纹、失效缓存并重算，退出码 0
go run ./cmd/continuity verify --input ./tmp/demo --out ./tmp/result \
  --case replace --resume
# 参数/越界错误：退出码 2
go run ./cmd/continuity verify --input ./tmp/demo --out ./tmp/rt --target-kbps 0
```

> 注：`go run` 在较新 Go 工具链下会把子进程的非零退出归一为 1；直接运行
> `go build` 出的 `continuity` 二进制时，退出码严格为 0/1/2。

## 幂等与恢复

- 缓存以「内容指纹 + 容器指纹 + 参数哈希」寻址，键不含路径；同路径替换得到新
  指纹即缓存未命中，`InvalidatePath` 还会主动清理旧代产物。
- 恢复索引（journal）原子记录每段的输入指纹、参数、阶段状态与输出摘要；
  内容变更使缓存失效，封装/元数据变更强制重探测。
- 渲染先写 `staging` 临时文件，fsync + rename 原子发布；崩溃残留的临时文件在
  下次启动时丢弃，绝不被当作完成结果。
- 重复执行相同输入，`manifest_sha256` 与产物哈希逐字节一致。

## 模块边界

| 包 | 职责 |
| --- | --- |
| `internal/clock` | 整数有理数时钟，运算溢出即拒绝 |
| `internal/fault` | 带 code/path/track/offset 的定位错误 |
| `internal/probe` | MP4/MOV 轨道与样本读取、限额与边界校验 |
| `internal/fingerprint` | 内容/封装/元数据三层 SHA-256 指纹 |
| `internal/safe` | 不可信路径与目录逃逸防护 |
| `internal/cache` | 可失效的内容寻址磁盘缓存 |
| `internal/index` | 原子恢复索引与陈旧度分类 |
| `internal/plan` | 阶段状态机与可哈希参数 |
| `internal/worker` | 有界并发池，取消贯通生产者/消费者/写入 |
| `internal/merge` | 确定性、单调的归并清单（重叠裁切、间隙标记） |
| `internal/render` | 两遍 FFmpeg 码率处理、实际码率与 PSNR |
| `internal/store` | 临时暂存与原子提交 |
| `internal/switchrec` | pion/rtp 切换记录解析 |
| `internal/pipeline` | 串联全部子系统的可恢复编排 |
| `internal/testmp4` | 纯 Go 的最小 MP4 测试夹具构建器 |

仅处理本地 MP4/MOV 与约定编码；限制单文件大小、轨道数、样本大小与并发数，
拒绝越界偏移与不可信路径。不承诺实时转码或样例之外的编码兼容。
