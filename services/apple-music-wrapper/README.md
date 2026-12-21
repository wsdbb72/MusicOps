# Apple Music wrapper（可选 sidecar）

本目录把可选的 Apple Music 解密 wrapper 作为独立、可审计的受控服务纳入 MusicOps 仓库。
服务本身是仓库内 `native/core/cmd/apple-music-wrapper` 编译出的静态 Go 二进制，不引入第三方
Python/下载二进制，也不把任何 Cookie、Token 或账号写进镜像与 Git。

## 运行方式

### 1. 单容器内置运行（推荐，默认 compose 即可）

主镜像 `/opt/musicops` 已打包 `apple-music-wrapper` 二进制。设置以下任一环境变量后，容器启动
脚本会自动在回环 `127.0.0.1:8090` 拉起 wrapper，并让核心通过 `http://127.0.0.1:8090` 调用：

- `MUSICOPS_WRAPPER_ENABLED=1`
- `MUSICOPS_WRAPPER_ACCOUNT_URL=https://...`（wrapper 账号/解密上游地址）
- `MUSICOPS_WRAPPER_DECRYPT_URL=https://...`（可选，解密代理上游地址）

未设置时 wrapper 不启动，主进程正常启动，Apple Music 仍走 gamdl 直连路径。

### 2. 独立 sidecar

```bash
docker build -f services/apple-music-wrapper/Dockerfile -t musicops-apple-music-wrapper:local .
docker compose -f docker/compose.yaml --profile apple-music-wrapper up -d --build
```

sidecar 只通过 Docker 内网 `expose: 8090` 暴露，**不要**加 `ports:` 映射到宿主机或公网。
该 profile 从仓库源码本地构建（`musicops-apple-music-wrapper:local`），不依赖另行发布的镜像。
给 MusicOps 容器设置 `MUSICOPS_GAMDL_WRAPPER_URL=http://apple-music-wrapper:8090` 即可接入。

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `MUSICOPS_GAMDL_WRAPPER_URL` | 核心调用 wrapper 的地址，仅允许回环、私有 IP、`.internal`/单标签 Docker 服务名 |
| `MUSICOPS_WRAPPER_LISTEN` | wrapper 监听地址，默认 `127.0.0.1:8090`；容器内用 `0.0.0.0:8090` |
| `MUSICOPS_WRAPPER_ACCOUNT_URL` | 可选，wrapper 账号探活上游（`GET`） |
| `MUSICOPS_WRAPPER_ACCOUNT_TOKEN` | 可选，访问上述上游的 Bearer Token，仅从环境读取 |
| `MUSICOPS_WRAPPER_DECRYPT_URL` | 可选，`POST /v1/decrypt` 解密上游地址 |
| `MUSICOPS_GAMDL_CODEC_PRIORITY` | 传给 gamdl 的编码优先级，未设置用设置页保存值，默认 `alac` |
| `MUSICOPS_APPLE_STOREFRONT` | Apple Music 地区码，默认 `cn` |

## 接口与安全

- `GET /healthz`：存活与配置状态，返回 `ok`、`configured`、`account_configured`、`alac_ready`。
- `GET /v1/account`：代理上游账号探活，只返回状态码分类，不回传上游响应体、Token 或 Cookie。
- `POST /v1/decrypt`：有界请求体（32 MiB）的解密代理，未配置时返回 503。
- 日志只记录方法、去掉查询参数的路径、状态码和耗时；不记录请求头、查询串、Cookie 或响应体。
- 默认绑定回环；容器内显式绑定 `0.0.0.0` 但不发布端口。`--healthcheck` 供 Docker HEALTHCHECK 使用。

## 核心探测与告警

核心通过 `internal/gamdl.ProbeWrapper` 探测上述接口，在设置页与 `/v1/settings/streaming/applemusic/status`
返回 `wrapper_configured`、`wrapper_healthy`、`alac_ready` 等字段。wrapper 不可用或账号认证失效时写入
管理员事件 `streaming.applemusic.wrapper_unavailable`（6 小时冷却防刷屏），恢复后自动清除并发出
`streaming.applemusic.wrapper_recovered`；未配置 wrapper 时不告警、不阻塞主流程，自动降级为 gamdl 直连。
