# MusicOps Go 核心

MusicOps 的核心、桌面外壳、本地 WebUI 与 Linux 容器均由本目录的 Go 代码实现，运行时不需要 Python。当前正式版本见根目录 `VERSION`（**1.1.35**），用户与开发说明见 [中文 README](../../README.md)、[开放 API 文档](docs/open-api.md)（机器可读契约 `GET /v1/openapi.json`）和 [开发与验证](../../docs/开发与验证.md)。

## 目录与入口

- `cmd/musicops`：本地 HTTP 核心、WebUI 与 CLI（`version`、`status`、`jobs`、`job`、`control`、`stop`、`healthcheck` 等子命令）。
- `cmd/musicops-desktop`：Windows/macOS 桌面外壳、核心进程管理与自动更新。
- `cmd/apple-music-wrapper`：Apple Music wrapper 启动器与缺 APK 时的健康端点。
- `cmd/docker-smoke`、`cmd/releasegate`：容器烟测与发布产物门禁校验。
- `internal/`：任务、工作流、Pebble 原生状态、下载、音频验证与入库、凭据 Vault、媒体资料与外部服务。
- `internal/media`：可独立测试的媒体资料与整理模块（元数据、歌词、外部来源、曲库解析、声学与标签索引等）。

数据保存在 Go 原生 Pebble 状态库（schema 2）与平台凭据 Vault 中；旧版 SQLite 档案只作为只读迁移来源，不会被写回。完整迁移契约见 [架构契约](ARCHITECTURE.md)（历史迁移文档）。

## 近期核心能力与开放接口

- **第三方播放器个人订阅开放 API（`/v1/open/track-requests*`）**：
  - 个人 Bearer 令牌按 `scopes` 严格隔离：原有只读统计令牌（`listening:read`，用于 `/v1/open/listening/me*`）与播放器订阅令牌（`track_requests:read`、`track_requests:write`）独立签发、互不覆盖，越权调用返回 `403 FORBIDDEN_SCOPE`。
  - 提供 5 个开放接口：`GET /v1/open/track-requests/me`、`POST /v1/open/track-requests`（单曲/批量上限 50、`Idempotency-Key` 幂等重放、库内查重 `already_in_library`、在途去重 `reused: true`、保留原版本后缀防 Live/翻唱串版）、`GET /v1/open/track-requests/{request_id}`、`GET /v1/open/track-request-batches/{batch_id}`（分页与 7 态严格互斥汇总计数）、`POST /v1/open/track-requests/{request_id}/retry`（失败单项重试）。
  - 支持每用户限流（`429 RATE_LIMITED` + `Retry-After`）与 30 天持久化保留期（超期返回 `410 EXPIRED`）；完整契约见 [docs/open-api.md](docs/open-api.md) 与 `GET /v1/openapi.json`。
- **下载源回退与 Apple Music 热门榜单订阅**：
  - 严格执行 **Qobuz 无损/Hi-Res 优先 → Apple Music（gamdl + 内置 wrapper-v2）回退 → 四站 PT（可选）/流媒体回退**；
  - `POST /v1/subscriptions/applemusic-charts` 支持美区/日区 **Top Songs（`chart_kind: songs`，热门歌曲所属整专去重入库）** 与 **Top Albums（`chart_kind: albums`）**，统一使用官方新域名 `rss.marketingtools.apple.com`，非 ASCII 曲目 `SubjectID` 取 ASCII 摘要防止工作流校验拒绝导致任务卡死。
- **网易云与歌单/授权能力**：
  - 支持网易云 `#/` SPA 歌单链接与 `POST /api/v3/song/detail` 全量拉取（解决 1,000 首截断，失败自动降级 GET 兜底）；纯 Go `weapi` 二维码扫码登录（`POST /v1/settings/streaming/netease/qr/start|poll`）与 Cookie 轮换自动写回 Vault；
  - `POST /v1/playlists/fetch` 支持可选 `include_tracks: true`；`POST /v1/subscriptions` 支持 `album_completion` 整专补全；Apple Music Wrapper 支持一次 2FA 同步刷新 wrapper/ALAC 与 Cookie，`/verify` 状态白名单完整支持 `awaiting_two_factor`。

## 歌词翻译复用与署名规范

AI 翻译前优先尝试复用 **LrcApi 与网易云（`tlyric`）现成带中文翻译双语歌词**，并执行严格版本校验（归一化歌名/歌手、±3 秒时长容差、Live / Remix / Acoustic / TV Size / Short Ver. / Instrumental / 翻唱等版本修饰词隔离 + 原文时间轴与文本吻合度校验），未命中或校验不通过再回退 AI 模型。

MusicOps 写出的非空歌词（`.lrc` 侧车、内嵌 `LYRICS`、现成译文合并、AI 双语、刮削补全与写回提案）末尾统一追加 `- Presented by : MusicOps -`，补充或翻译后的专辑简介（`DESCRIPTION`）、歌手简介（`ARTISTDESCRIPTION`）末尾统一追加 `- Presented by : MusicOps`；重复写入幂等，兼容旧署名自动替换，带时间轴歌词在最后一条有效时间戳 +1 秒处追加；纯音乐/器乐/Instrumental 曲目统一写入 `纯音乐,敬请欣赏` 与 `- Presented by : MusicOps -` 两行，旧占位统一迁移。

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
