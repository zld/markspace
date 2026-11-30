# mediacore

本地、离线、确定性的媒体处理内核。它把 Matroska/WebM 风格的 EBML 多轨音频
解析到统一纳秒时基，归一化到 **48 kHz / 立体声 / -18 LUFS**，并生成可核对的
RTP 包与 ISO-BMFF 导出。整个过程不访问网络、不覆盖输入文件，所有异常都带
稳定错误码、元素路径与原始字节偏移。

## 模块结构

| 包 | 职责 |
| --- | --- |
| `internal/ebml` | VINT 编解码、EBML 边界扫描、轨道与块解析，已知/未知长度元素 |
| `internal/timeline` | 纳秒时钟、事件排序、三指纹缓存与索引生命周期 |
| `internal/audio` | 确定性重采样、声道布局/下混、响度与真峰值测量、限幅器 |
| `internal/pipeline` | 解析/变换/校验三阶段、RTP 与 go-mp4 盒结构核对、报告 |
| `internal/fixture` | 纯代码生成的确定性夹具，无外部媒体文件 |
| `cmd/mediacore` | 终端验收入口（`fixture` / `run` 子命令） |

## 依赖

- Go 1.23
- `github.com/abema/go-mp4@v1.3.0`：ISO-BMFF 盒写入与读回结构核对
- `github.com/pion/rtp@v1.8.27`：RTP 包序列化与往返验证

## 快速开始

```bash
go mod tidy
go build -o /tmp/mediacore ./cmd/mediacore
go test ./...

/tmp/mediacore fixture --dir /tmp/mc-fixtures --case all
/tmp/mediacore run --input /tmp/mc-fixtures/valid.webm \
  --output /tmp/mc-out --rate 48000 --layout stereo --lufs -18 --report
```

也可以使用脚本：`./scripts/acceptance.sh`（与上面的验收命令等价）。

## 错误码

| 码 | 含义 | 处置 |
| --- | --- | --- |
| `MC-EBML-001` | 截断 VINT | 致命，停止，不跳过不确定字节 |
| `MC-EBML-002` | 非法 VINT | 致命，停止 |
| `MC-EBML-003` | 声明长度越界 | 致命，停止 |
| `MC-EBML-004` | 载荷截断 | 致命，停止 |
| `MC-EBML-005` | 未知长度边界无法定位 | 致命，停止 |
| `MC-EBML-006` | 块缺失时间戳 | 可恢复，隔离该块 |
| `MC-EBML-007` | 重复块 | 可恢复，隔离该块 |
| `MC-EBML-008` | 块格式错误 | 可恢复，隔离该块 |
| `MC-BUDGET-001` | 预算超限 | 致命 |
| `MC-VAL-001` | 响度/峰值阈值未达 | 退出码 2 |
| `MC-CACHE-001` | 缓存/索引状态过期 | 重新构建并报告原因 |
| `MC-IO-001/002`、`MC-INV-001` | 路径/IO/内部不变量 | 退出码 3 |

## 指纹与失效矩阵

- **文件摘要**：全部输入字节的哈希。
- **封装指纹**：仅元素帧结构（ID、偏移、尺寸、未知长度标记、块信封）。
- **元数据指纹**：仅描述性参数（时基、编码、采样率、声道等），不含偏移。

| 变化 | 索引 | 缓存 |
| --- | --- | --- |
| 同路径整体替换 | 失效 | 失效 |
| 仅封装变化 | 失效（`container-changed`） | 保留 |
| 仅元数据变化 | 保留 | 失效（`metadata-changed`） |

## 预算（固定）

- 解析：64 MiB
- 输出：8 MiB

超限即判失败并在报告中给出上限与实际用量。

## 退出码

- `0`：通过
- `2`：媒体损坏或阈值未达
- `3`：内部不变量或读写失败

## 输出文件

写入 `--output` 目录，临时文件经 fsync 后原子替换：

- `out.m4s`：ftyp + mdat 的 ISO-BMFF 导出
- `out.rtp`：长度前缀的确定性 RTP 包序列
- `report.json`：`--report` 时的完整结构化报告
- `.mediacore-state.json`：`--resume` 使用的指纹/缓存状态
