# Apple Music wrapper（内置运行时与可选 sidecar）

本目录把可选的 Apple Music 解密 wrapper 作为独立、可审计的受控服务纳入 MusicOps 仓库。
Linux amd64 主镜像在 `/opt/musicops/wrapper-v2` 直接打包真实开源
`glomatico/wrapper-v2 1.0.1`（提交 `c87379dc611e48d92d7dbd55d70ec337b0b12dab`，Unlicense）的
`wrapperd`、`worker-launch`、`apple-music-worker` 与公开 Android 系统文件/profile；仓库内的
`native/core/cmd/apple-music-wrapper` 是启动器与缺 APK 时的诚实健康端点。不含 Python，也不把
任何商业 APK、账号密码、验证码、Cookie 或 Token 写进镜像与 Git。

## 运行方式

### 1. 单容器内置运行（Linux amd64 镜像，默认开启）

主镜像 `/opt/musicops` 已打包上述真实 wrapper-v2 与 `apple-music-wrapperctl.sh` 控制脚本。
未设置外部 `MUSICOPS_GAMDL_WRAPPER_URL` 时，Go 核心默认在本机回环 `127.0.0.1:18080` 拉起启动器：
若存在通过校验的 APK 与 rootfs，启动器会 `exec` 真实 `wrapperd` 并真实连接 Apple；否则运行轻量
健康端点并报告 `apk_ready=false`。`MUSICOPS_WRAPPER_ENABLED=0` 可关闭内置 wrapper。容器内不发布
额外宿主机端口。

**真实登录所需文件**：管理员必须上传自有授权的 Apple Music 3.6.0-beta build 1109 x86_64 单 APK
或 APKM（含 `base.apk` + `split_config.x86_64.apk`）到 `POST /api/applemusic/wrapper/apk`。启动器
按上游 profile 校验 manifest、每个 Apple 原生库 SHA-256 与 ELF 架构后暂存到受控 rootfs
（默认 `/config/profile/state/native/applemusic-wrapper/rootfs`），并保留已有会话/设备身份。
默认 APK 路径 `/config/profile/state/native/applemusic-wrapper/apple-music.apk`。缺少 APK 或校验
失败时 `apk_ready=false`、`alac_ready=false`，缺少 APK 时登录接口明确返回“尚未上传 Apple Music APK
（需 Apple Music 3.6.0-beta build 1109 x86_64 单 APK 或含 base.apk + split_config.x86_64.apk 的
APKM），请先在 /am_auth 发送 APK 文件或上传至持久化目录后重试”，绝不模拟验证码发送或伪造登录成功。
通过 `POST /api/applemusic/wrapper/apk` 上传或直接写入持久化 APK 路径后，核心会自动安全关闭旧 stub、
启动真实 `wrapperd` 并复测健康，无需重启容器。

### 2. 独立 sidecar（兼容）

```bash
docker build -f services/apple-music-wrapper/Dockerfile -t musicops-apple-music-wrapper:local .
docker compose -f docker/compose.yaml --profile apple-music-wrapper up -d --build
```

sidecar 只通过 Docker 内网 `expose: 18080` 暴露，**不要**加 `ports:` 映射到宿主机或公网。
该 profile 从仓库源码本地构建（`musicops-apple-music-wrapper:local`），不依赖另行发布的镜像。
给 MusicOps 容器设置 `MUSICOPS_GAMDL_WRAPPER_URL=http://apple-music-wrapper:18080` 即可接入。

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `MUSICOPS_GAMDL_WRAPPER_URL` | 核心调用外部 wrapper 的地址，仅允许回环、私有 IP、`.internal`/单标签 Docker 服务名 |
| `MUSICOPS_WRAPPER_ENABLED` | 内置 wrapper 开关，默认开启；设 `0` 关闭 |
| `MUSICOPS_WRAPPER_LISTEN` | 内置 wrapper 仅允许回环地址，默认 `127.0.0.1:18080`；sidecar 容器内用 `0.0.0.0:18080` |
| `MUSICOPS_WRAPPER_APK_PATH` | 受控 Apple Music APK 路径（缺失时 `apk_ready=false`） |
| `MUSICOPS_WRAPPER_V2_DIR` | 真实 wrapper-v2 运行时目录，镜像内默认 `/opt/musicops/wrapper-v2` |
| `MUSICOPS_WRAPPER_ROOTFS` | 可选，APK 校验暂存的 rootfs 路径，默认在 APK 同目录 `rootfs` |
| `MUSICOPS_WRAPPER_ACCOUNT_URL` | 可选，wrapper 账号探活上游（`GET`） |
| `MUSICOPS_WRAPPER_ACCOUNT_TOKEN` | 可选，访问上述上游的 Bearer Token，仅从环境读取 |
| `MUSICOPS_WRAPPER_DECRYPT_URL` | 可选，`POST /v1/decrypt` 解密上游地址 |
| `MUSICOPS_WRAPPER_LOGIN_PHONES` | 可选，登录 2FA 可选手机号列表（逗号分隔，返回时脱敏） |
| `MUSICOPS_GAMDL_CODEC_PRIORITY` | 传给 gamdl 的编码优先级，未设置用设置页保存值，默认 `alac` |
| `MUSICOPS_APPLE_STOREFRONT` | Apple Music 地区码，默认 `cn` |

## 接口与安全

- `GET /healthz`：存活与配置状态，返回 `ok`、`configured`、`account_configured`、`apk_ready`、`logged_in`、`alac_ready`、`account_masked`。
- `GET /v1/account`：代理上游账号探活，只返回状态码分类，不回传上游响应体、Token 或 Cookie；缺少 APK 时 `alac_ready=false`。
- `POST /v1/decrypt`：有界请求体（32 MiB）的解密代理，未配置时返回 503。
- `POST /v1/login/start`、`/v1/login/select-phone`、`/v1/login/verify`、`/v1/login/cancel`、`GET /v1/login/status`：仅保留兼容端点，轻量 wrapper 统一返回 `APPLEMUSIC_WRAPPER_LOGIN_NOT_CONFIGURED`（“未配置真实 Apple 登录组件”），绝不本地模拟或接受任意验证码；真实登录由 `wrapper-v2` 的 `/session/login`、`/session/challenge` 完成，日志只记录方法、路径、状态码和耗时，绝不记录请求体、密码、验证码、Cookie 或响应体。
- 核心管理员 API：`GET /api/applemusic/wrapper/status`、`POST /api/applemusic/wrapper/apk`、`POST /api/applemusic/wrapper/login/start|select-phone|verify|cancel`、`POST /api/applemusic/cookies/refresh`（JSON 或 Netscape，写入 Vault 与 `0600` Cookie 文件并立即探测有效性/区服/订阅）。
- 默认只绑定回环 `127.0.0.1:18080`；sidecar 容器内显式绑定 `0.0.0.0:18080` 但不发布端口。`apple-music-wrapperctl.sh start|stop|restart|status|healthcheck` 与 `--healthcheck` 用于受控管理。

## 署名规范

经 MusicOps 下载、刮削或翻译写出的非空歌词（`.lrc` 侧车、内嵌 `LYRICS`、AI 双语与写回提案）末尾统一追加 `- Presented by : MusicOps -`，专辑简介（`DESCRIPTION`）、歌手简介（`ARTISTDESCRIPTION`）末尾统一追加 `- Presented by : MusicOps`；重复写入幂等，兼容旧署名自动替换，带时间轴歌词在最后一条有效时间戳 +1 秒处追加。

## 核心探测与告警

核心通过 `internal/gamdl.ProbeWrapper` 探测上述接口，并兼容外部真实 Apple Music Wrapper v2（`/health`、`/info`、`/session` 与 `/session/login`、`/session/challenge` 登录协议），在设置页与 `/v1/settings/streaming/applemusic/status` 返回 `wrapper_configured`、`wrapper_healthy`、`apk_ready`、`alac_ready` 等字段。Cookie 失效发出 `streaming.applemusic.cookie_invalid`（恢复 `cookie_recovered`）；wrapper 不可用发出 `streaming.applemusic.wrapper_unavailable`，wrapper 登录失效发出 `streaming.applemusic.wrapper_auth_invalid`（恢复 `wrapper_recovered`），均带 6 小时冷却防刷屏。缺少 APK、未配置 wrapper 或登录失效时自动降级直连 gamdl / AAC，不阻塞主流程。
