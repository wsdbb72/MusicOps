# MusicOps Go 核心

MusicOps 的核心、桌面外壳、本地 WebUI 与 Linux 容器均由本目录的 Go 代码实现，运行时不需要 Python。当前正式版本见根目录 `VERSION`（**1.1.21**），用户与开发说明见 [中文 README](../../README.md) 和 [开发与验证](../../docs/开发与验证.md)。

## 目录与入口

- `cmd/musicops`：本地 HTTP 核心、WebUI 与 CLI（`version`、`status`、`jobs`、`job`、`control`、`stop`、`healthcheck` 等子命令）。
- `cmd/musicops-desktop`：Windows/macOS 桌面外壳、核心进程管理与自动更新。
- `cmd/apple-music-wrapper`：Apple Music wrapper 启动器与缺 APK 时的健康端点。
- `cmd/docker-smoke`、`cmd/releasegate`：容器烟测与发布产物门禁校验。
- `internal/`：任务、工作流、Pebble 原生状态、下载、音频验证与入库、凭据 Vault、媒体资料与外部服务。
- `internal/media`：可独立测试的媒体资料与整理模块（元数据、歌词、外部来源、曲库解析、声学与标签索引等）。

数据保存在 Go 原生 Pebble 状态库（schema 2）与平台凭据 Vault 中；旧版 SQLite 档案只作为只读迁移来源，不会被写回。完整迁移契约见 [架构契约](ARCHITECTURE.md)（历史迁移文档）。

## 署名规范

MusicOps 写出的非空歌词（`.lrc` 侧车、内嵌 `LYRICS`、AI 双语、刮削补全与写回提案）末尾统一追加 `- Presented by : MusicOps -`，补充或翻译后的专辑简介（`DESCRIPTION`）、歌手简介（`ARTISTDESCRIPTION`）末尾统一追加 `- Presented by : MusicOps`；重复写入幂等，兼容旧署名自动替换，带时间轴歌词在最后一条有效时间戳 +1 秒处追加；纯音乐/器乐/Instrumental 曲目固定写入 `纯音乐,敬请欣赏` 与 `- Presented by : MusicOps -` 两行，旧占位统一迁移。

## 本机验证

需要 Go 1.26+ 与可用的 FFmpeg、ffprobe：

```sh
cd native/core
go vet ./...
go test ./... -count=1
CGO_ENABLED=0 go build -trimpath -o musicops ./cmd/musicops
```

开发与测试使用临时档案、合成音频和模拟服务，不接触真实账号、种子或音乐库。

独立运行核心服务：

```sh
MUSICOPS_APP_PASSWORD='your-strong-password-16+' \
./musicops --state-dir ./profile/state/native \
           --backup-dir ./profile/state/native-backup \
           --listen 127.0.0.1:8080
```

标准输出首行为 JSON，包含实际监听地址与 `python: false`。开发目录不能指向正在运行的正式 profile 或音乐库。
