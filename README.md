# mediarepair

可复用的本地媒体处理库：解析 HLS/DASH 清单与 TS/CMAF(fMP4) 分片，按
parse → transform → validate → commit 四个可恢复阶段修复时间轴
（边界倒退、超阈值跳变、32 位参考时钟回绕），并原子提交产物。
所有时间以整数有理数时基表示，不使用浮点累加；相同输入重复处理
得到相同产物摘要。

## 模块

- `internal/model` — 有理数媒体时基与含阶段/轨道/文件/原始偏移的错误模型
- `internal/manifest` — HLS(media sequence、discontinuity、EXTINF)与
  DASH(静态 MPD、SegmentTemplate/Timeline)解析；拒绝根目录外引用
- `internal/segment` — TS PES 样本、fMP4(go-mp4)样本、RTP 参考时钟解析
- `internal/timeline` — 倒退/跳变/回绕检测与修复，保留原始值与修复依据
- `internal/pipeline` — 四阶段状态机、检查点恢复、确定性重放
- `internal/store` — 原子写（临时文件+rename）、按输入摘要+规则版本寻址
- `internal/verify` — 跨表示层边界与清单/分片时长校验
- `internal/fixture` — 合成样例生成（不引用外部素材）
- `cmd/regress` — 命令入口：generate / run / verify

## 使用

```sh
go mod tidy && go build ./... && go test ./...
go run ./cmd/regress generate --out .tmp/fixtures
go run ./cmd/regress run --input .tmp/fixtures/valid.m3u8 --state .tmp/state
go run ./cmd/regress run --input .tmp/fixtures/boundary.mpd --state .tmp/state --stop-after transform
go run ./cmd/regress run --input .tmp/fixtures/boundary.mpd --state .tmp/state   # 从 transform 恢复
go run ./cmd/regress verify --input .tmp/fixtures/boundary.mpd --state .tmp/state
go run ./cmd/regress run --input .tmp/fixtures/truncated.m3u8 --state .tmp/bad   # 非零退出
```

## 退出码

- `0` 成功
- `2` 输入或校验错误（截断、缺片、非法时基、校验失败等）
- `1` 用法或内部错误

注：经 `go run` 运行时，程序的退出码 2 会显示为 `exit status 2`
（go run 自身以 1 退出）；直接运行构建出的二进制可观察到退出码 2。

## 限制

仅处理本地 HLS/DASH 清单及其 TS、CMAF/fMP4 分片；不解码音视频、不访问
网络；所有引用限制在输入根目录内。单清单 ≤ 1 MiB，单分片 ≤ 64 MiB，
单状态文件 ≤ 16 MiB，超限报错。
