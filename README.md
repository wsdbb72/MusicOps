<div align="center">
  <img src="docs/images/icon.png" width="112" alt="MusicOps 图标">
  <h1>MusicOps</h1>
  <p><strong>把歌单变成自己的无损音乐库，并让它始终井然有序。</strong></p>
  <p>Qobuz 无损优先 · 歌单与歌手订阅 · 四站 PT 令牌账本 · 刮削歌词封面 · 双语歌词与 AI 翻译 · 音质升级 · 去重合并 · Roon / Plex / Navidrome</p>
  <p>
    <a href="https://github.com/wsdbb72/MusicOps/releases/latest"><img src="https://img.shields.io/github/v/release/wsdbb72/MusicOps?label=%E6%9C%80%E6%96%B0%E7%89%88%E6%9C%AC&amp;color=1f2de6" alt="最新版本"></a>
    <a href="https://github.com/wsdbb72/MusicOps/actions/workflows/native-core.yml"><img src="https://img.shields.io/github/actions/workflow/status/wsdbb72/MusicOps/native-core.yml?label=%E6%A0%B8%E5%BF%83%E6%B5%8B%E8%AF%95" alt="核心测试"></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT--NC-0d7a5f" alt="MIT-NC 许可证"></a>
    <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8" alt="Go 1.26+">
    <img src="https://img.shields.io/badge/Windows-10%20%2F%2011-0078D4" alt="Windows 10 / 11">
    <img src="https://img.shields.io/badge/macOS-15%2B%20Apple%20Silicon%20arm64-333333" alt="macOS 15+ Apple Silicon arm64">
    <a href="https://hub.docker.com/r/wsdbb72/muiscops"><img src="https://img.shields.io/docker/pulls/wsdbb72/muiscops?label=Docker" alt="Docker"></a>
  </p>
  <p>
    <a href="https://github.com/wsdbb72/MusicOps/releases/latest"><strong>下载正式版</strong></a> ·
    <a href="#统一下载优先级">下载优先级</a> ·
    <a href="#安装与部署">安装部署</a> ·
    <a href="#首次配置指南">配置指南</a> ·
    <a href="docs/用户操作说明.md">操作手册</a> ·
    <a href="native/core/docs/open-api.md">开放 API</a> ·
    <a href="docs/Docker部署.md">Docker 部署</a> ·
    <a href="docs/媒体资料与整理接口.md">媒体资料接口</a> ·
    <a href="docs/运维与恢复说明.md">运维与恢复</a> ·
    <a href="docs/发布说明.md">更新记录</a>
  </p>
</div>

![MusicOps 工作台](docs/images/workbench.png)

*截图基于合成资料生成，不包含私人账号、歌单或运行档案。*

---

## 为什么做 MusicOps

自建音乐库最耗时的事情，从来不是“存几首歌”，而是**持续把多个平台的歌单和歌手更新，以可验证的无损品质稳定入库，并长期维持整洁的元数据、歌词、封面与音质**。

MusicOps 是一个纯 Go 单核心（零 Python 运行时依赖）的自托管音乐库自动化管家，桌面端（Windows 10/11 x64 与 macOS 15+ Apple Silicon arm64）与服务端（Linux amd64 Docker）共用同一套原生 WebUI、Pebble 原子状态机与 Vault 加密凭据库。

---

## 统一下载优先级

所有单曲、歌单入库、Apple Music 榜单入库、整专逐轨补全与音质升级任务，均遵循统一的**无损 / Hi-Res 优先回退链路**（服务器禁用四站 PT 时即严格执行 **Qobuz → Apple Music → 流媒体** 三级回退）：

```text
① Qobuz 最高优先级（纯 Go 原生客户端，自动提取签名参数）
   ├─ 音质阶梯：24-bit/192kHz → 24-bit/96kHz → 16-bit/44.1kHz 无损 FLAC
   ├─ 严格校验：拒绝 MP3 与 30 秒试听片段，核验音频头与真实时长
   └─ 命中 24/192 立即短路；同音质严格保留 Qobuz，跳过四站与 FL 令牌消耗
        ↓ 未命中、未启用或低于 24/192 时比对更高规格
② Apple Music（gamdl + 内置 wrapper-v2）无损 / Hi-Res 回退
   ├─ 优先获取 ALAC Hi-Res / Lossless 并无损输出 FLAC（仅严格更高规格或 Qobuz 未命中时采用）
   └─ 地区无版权、未配置或下载失败时自动继续向后回退
        ↓ 未命中或不可用
③ 四站 PT 资源站（open.cd / dicmusic / orpheus / redacted，可选）
   ├─ 受全局站点开关实时约束（服务器端可保持四站全禁用，零请求、零令牌消耗）
   ├─ Gazelle 令牌站共用严谨的 FL 令牌账本（余额核对、预算上限、未对账保护）
   └─ 经由 qBittorrent 下载，入库前完整校验解码结果
        ↓ 未命中或四站全部禁用
④ 其他流媒体回退（按设置页自定义顺序执行）
   ├─ 内置网易云无损源 + 内置 go-music-dl（Tidal / QQ 音乐 / 咪咕 / 千千 / JOOX 等）
   └─ 仅在全部无损源不可用时，按有损来源标记封顶 16-bit 安全转存 FLAC，后续由音质升级自动替换
```

---

## 核心能力一览

| 模块 | 能力说明 |
| :--- | :--- |
| **Qobuz 直连无损下载** | 纯 Go 实现，支持浏览器 `user_auth_token`（推荐）与账号密码配置；单曲入库与整专逐轨补全均享有最高优先级；音质升级自动读取本地 FLAC 真实位深，避免同规格重复替换。 |
| **多平台歌单、榜单与歌手订阅** | 支持网易云（含 `#/` SPA 全形态链接、大歌单 `POST /api/v3/song/detail` 全量拉取突破 1,000 首截断、纯 Go `weapi` 扫码登录与 Cookie 轮换自动写回）、QQ 音乐、酷狗、酷我、汽水、咪咕、Apple Music、Spotify、YouTube 公开歌单及 `.m3u` / `.csv` / `.json` / `.xlsx` 导入；`POST /v1/playlists/fetch` 支持 `include_tracks: true`；**所有已接入平台的公开歌单均支持周期自动订阅、刷新与增量入库**，支持网易云歌手订阅与 `POST /v1/subscriptions` 的 `album_completion` 整专补全；支持无需 Apple 凭据的 Apple Music 美区/日区 **Top Songs（热门歌曲所属整专去重入库）** 与 **Top Albums（热门专辑）** 订阅（`POST /v1/subscriptions/applemusic-charts`，官方新域名 `rss.marketingtools.apple.com`），非 ASCII 曲目 `SubjectID` 自动取 ASCII 摘要防任务卡死。 |
| **第三方播放器个人订阅 API** | 面向 iOS / Android / 桌面第三方播放器开放 `/v1/open/track-requests*` 5 个个人订阅接口（`v1.1.35`）；个人令牌按 `scopes` 严格隔离（原有只读统计令牌 `listening:read` 与播放器订阅令牌 `track_requests:read` / `track_requests:write` 独立签发、互不覆盖），支持单曲/批量上限 50、`Idempotency-Key` 幂等重放、库内查重（`already_in_library`）、在途去重（`reused: true`）、保留原版本后缀防串版、分页互斥汇总、失败单项重试、每用户限流（`429 RATE_LIMITED` + `Retry-After`）与 30 天保留期（`410 EXPIRED`）；详见 [开放 API 文档](native/core/docs/open-api.md) 与 `/v1/openapi.json`。 |
| **AI 自动核对与安全队列** | 后台持续自动核对候选与历史证据，支持单条与跨页批量「AI 核对」；所有队列阶段通过 Pebble 原子条件批写推进，限流与短暂故障按 10/30/60 分钟有界退避重试，永不伪造成功。 |
| **整库刮削与双语歌词** | MusicBrainz 识别发行身份 + Discogs 补充候选；补写原始日期、厂牌、目录号、条码、ISRC、演职员、MOOD、次级流派与 MBID，专辑/歌手简介经 AI 译为简体中文；AI 翻译前优先尝试复用 **LrcApi 与网易云（`tlyric`）现成带中文翻译双语歌词**，执行严格版本校验（归一化歌名/歌手、±3 秒时长容差、Live / Remix / Acoustic / TV Size / Short Ver. / Instrumental / 翻唱等版本修饰词隔离 + 原文时间轴与文本吻合度校验），未命中或校验不通过再回退免费 AI 模型；所有写出歌词末尾统一追加 `- Presented by : MusicOps -` 署名（纯音乐/器乐/Instrumental 曲目统一两行：`纯音乐,敬请欣赏` 与 `- Presented by : MusicOps -`），补充/翻译后的专辑与歌手简介末尾统一追加 `- Presented by : MusicOps` 署名，同步写入音频 `LYRICS` 标签及同名 `.lrc` 侧车文件；后台扫描按目录签名与边车增量复用并在 Linux 上降低线程 I/O 优先级。 |
| **可恢复标签批量写回** | 提供预览、批量执行、账本查询与撤销接口（`/v1/library/tag-writeback/*`），每条变更经旧编码乱码还原与原文引文/版本关键词校验，写入前落 `Before/After` 快照，支持启动中断恢复、外部修改冲突保护与扫描缓存同步失效。 |
| **媒体资料与整理引擎** | 内置 MusicBrainz、LRCLIB、Cover Art Archive、Fanart.tv、TheAudioDB、Wikidata、Wikipedia、Commons 与 AcoustID 检索（统一限流、来源冷却、磁盘缓存与出站代理）；支持艺人资料/头像、封面校验与内容寻址缓存、歌词、音频标签/容器解析、响度/峰值/波形分析与 ReplayGain 建议、Chromaprint 指纹、整理分组预览、标签差异预览与字段多层解析；提供声学向量/标签相似检索与每日混合推荐、名称近似与错字修正、离线内容指纹、元数据规范化与歌曲版本冲突判定，以及 Last.fm / ListenBrainz 听歌记录提交。 |
| **去重合并与音质升级** | 基于真实音频解码与声学指纹区分不同发行、母带与声道；旧副本移入可恢复隔离区，自动保护做种中文件；流媒体选源严格遵循 Hi-Res > 无损 > 有损优先回退，自动扫描有损、低规格与 16-bit FLAC 并发起无损/Hi-Res 升级；标题与专辑版本限定词（Live、Remix、语言版本等）参与冲突拦截。 |
| **SSD 暂存配额保护** | 默认限制音频暂存目录最多 **8 GiB**，并要求目标磁盘至少保留 **2 GiB** 可用空间；音频校验入库后自动回收对应临时副本，避免缓存写满磁盘。 |
| **桌面原生体验与 Roon 控制** | Windows 版支持高 DPI 无漂移 9 帧 DIB 窗口/任务栏图标及原生右下角系统托盘（单击/双击唤起置顶、右键快捷菜单）；内置 Roon 扩展支持播放区查看、切歌与音量控制。 |

---

## 安装与部署

### Windows 10 / 11（x64）
前往 [GitHub Releases](https://github.com/wsdbb72/MusicOps/releases/latest) 下载：
- **安装版**：`MusicOps-x.y.z-Setup.exe`（推荐，自动保留历史档案与凭据）
- **便携版**：`MusicOps-x.y.z-Windows.zip`

安装包内置 `ffmpeg`、`FlareSolverr` 与 `go-music-dl`，开箱即用；启动后常驻右下角状态栏托盘，支持一键唤起与官方校验和自动更新。

### macOS 15+（Apple Silicon arm64）
从 [Releases](https://github.com/wsdbb72/MusicOps/releases/latest) 下载 `.pkg` 安装包、`.dmg` 镜像或 `.zip` 应用包。自 0.4.3 起仅构建 arm64，历史 Intel 附件保留在旧版本 Release 中。首次打开若被 Gatekeeper 提示，请在「系统设置 → 隐私与安全性」中点击允许。

### Linux / 服务器（Docker amd64）

```bash
docker run -d --name musicops -p 8080:8080 \
  -v /srv/musicops/config:/config \
  -v /srv/music-storage:/media \
  --restart unless-stopped \
  wsdbb72/muiscops:latest
```

首次启动会自动生成登录密码并保存到 `/config/web-password`（宿主机可通过 `cat /srv/musicops/config/web-password` 查看）。浏览器打开 `http://<服务器地址>:8080`，使用用户名 `musicops` 与该密码登录。完整部署与 Compose 配置见 [docs/Docker部署.md](docs/Docker部署.md)。

> **服务器推荐策略（禁用四站，仅走 Qobuz 优先 + 流媒体回退）**：在 WebUI「站点」开关中将四个 PT 站全部保持关闭，并在「Qobuz 直连下载」卡片中配置凭据并启用，即可让服务器零 PT 流量、稳定执行 Qobuz 无损优先入库、整库刮削与音质升级。

---

## 首次配置指南

1. **设置音乐库目录**：指向你的正式音乐库根目录（与 Roon / Plex / Navidrome 共享同一目录）。
2. **启用 Qobuz 最高优先级下载（推荐）**：
   - 在浏览器登录 `https://play.qobuz.com`，按 `F12` 打开开发者工具 → **Application（应用）→ Local Storage → `https://play.qobuz.com`**，复制 `user_auth_token`。
   - 粘贴到 MusicOps 设置页「Qobuz 直连下载」卡片中，勾选启用，点击 **「测试连接」** 验证无损流权限后保存。
3. **配置网易云授权**：支持在设置页粘贴 Cookie-Editor 导出的 `music.163.com` JSON，或直接通过纯 Go `weapi` 二维码扫码登录（`POST /v1/settings/streaming/netease/qr/start` / `/qr/poll`），请求过程中自动回写轮换后的 `MUSIC_U` / `__csrf` / `NMTID`，用于读取完整大歌单（突破 1,000 首截断）、歌手及无损兜底。
4. **（桌面端按需）配置四站 PT 与 qBittorrent**：在站点页导入各站 Cookie 并测试登录；填写 qBittorrent 地址、分类与标签；需要令牌下载时在「下载默认」设置每批 FL 令牌预算。
5. **配置 LrcApi / Discogs / Roon / 出站代理**：按需在设置页填入并测试连接；配置出站代理（如局域网 `192.168.x.x:7890`）后，所有外部请求自动走代理，本机回环地址始终直连。
6. **Apple Music 高音质下载与登录**：按下方「Apple Music 与内置真实 wrapper-v2」配置 `gamdl`、Cookie 或内置 wrapper 登录；未配置时静默跳过，不影响其他来源。
7. **（可选）排行榜与管理员告警**：Apple Music 美区/日区 Top Albums 与 Top Songs 所属专辑榜（每日/每周/每月）订阅无需 Apple 凭据；歌单订阅可开启 `album_completion` 整专入库；配置 Telegram Bot 后可接收 Cookie 失效与登录失效提醒。

### Apple Music 与内置真实 wrapper-v2

- **gamdl 高音质下载**：在设置页「Apple Music gamdl（无损 / Hi-Res 优先）」卡片粘贴 Cookie-Editor 导出的 `music.apple.com` JSON 或 Netscape `cookies.txt`，并安装 `gamdl`（或设置 `MUSICOPS_GAMDL_BIN`、`MUSICOPS_GAMDL_COOKIES_PATH`、`MUSICOPS_APPLE_STOREFRONT`，默认地区 `cn`）。优先请求 ALAC 无损/Hi-Res 并输出 FLAC，走统一刮削、去序号命名与 `- Presented by : MusicOps -` 歌词署名；Apple Music 歌单官方接口可选在 Vault 保存 Developer Token（`vault://playlist/apple`）。
- **内置真实 wrapper-v2（无需 sidecar）**：Linux amd64 Docker 镜像与桌面打包运行时已直接内置固定提交的 `glomatico/wrapper-v2 1.0.1`（`wrapperd` / `worker-launch` / `apple-music-worker`，含公开 Android 系统文件与 profile）。核心默认在回环地址 `127.0.0.1:18080` 自动拉起；启用真实 wrapper-v2 后 gamdl 自动以 `--auth-mode wrapper --wrapper-url <url>` 连接，无需手动上传 `cookies.txt`（不暴露公网，`MUSICOPS_WRAPPER_ENABLED=0` 可关闭）；wrapper 会话数据保存在持久化 rootfs，升级 APK 或重启/升级容器不丢失，进程异常退出后按冷却自动重新拉起并恢复会话。仍可通过 `MUSICOPS_GAMDL_WRAPPER_URL` 接入仅内网的外部服务或 `--profile apple-music-wrapper` sidecar。
- **APK 合规与上传**：仓库与 Docker 镜像不包含专有 Apple Music APK 及 Apple 原生库，用户需自行提供对应版本：**Apple Music 3.6.0-beta build 1109 x86_64** 单 APK，或含 `base.apk` + `split_config.x86_64.apk` 的 APKM（由 `stage.go` 校验 manifest、Apple 原生库 SHA-256 与 ELF 架构）。上传方式：调用 `POST /api/applemusic/wrapper/apk`（multipart，上限 256 MiB），或通过配套 Telegram Bot 的 `/am_auth` 发送 APK 文件，也可直接放置到持久化路径 `/config/profile/state/native/applemusic-wrapper/apple-music.apk`。上传或放置后核心自动暂存私有 rootfs、安全关闭旧 stub 并**热切换**真实 wrapper-v2（无需重启容器），重启与升级后仍保存在 `/config` 配置卷中。缺 APK 时如实返回 `apk_ready=false`、`alac_ready=false` 并提示上传与 `/am_auth` 指引，绝不做模拟登录。
- **真实登录、统一 2FA 刷新与超时**：管理员 API `GET /api/applemusic/wrapper/status`、`POST /api/applemusic/wrapper/login/start`、`/select-phone`、`/verify`、`/cancel` 对接真实 `/session/login` 与 `/session/challenge` 二步 2FA（受信任设备弹窗或 6 位短信验证码，完整支持 `awaiting_two_factor` 状态）；支持 Vault 加密保存凭据并在 `/am_auth` 中通过一次 6 位验证码同时刷新 wrapper/ALAC 与 `cookies.txt` / Vault Cookie 态。登录/验证请求超时已放宽至 **120 秒**；登录会话默认 10 分钟过期，仅存于内存，不落盘密码、验证码，不写明文日志。暂存 rootfs 时会自动将非空 `/etc/resolv.conf` 与 `/etc/hosts`（`0644`）同步到 `rootfs/etc/`，并修复已暂存 rootfs 缺失的 DNS 配置，避免隔离 worker 解析失败。
- **Cookie 刷新与告警**：`POST /api/applemusic/cookies/refresh` 接受 JSON 导出或 Netscape `cookies.txt` 原文，校验后写入 Vault 与 `0600` Cookie 文件并立即探测有效性、区服与订阅状态。Cookie 失效与 wrapper 登录失效分别发出 `streaming.applemusic.cookie_invalid`、`streaming.applemusic.wrapper_auth_invalid` 管理员事件（`GET /v1/events`，6 小时冷却；恢复发出 `cookie_recovered` / `wrapper_recovered`），供配套 Telegram Bot 向管理员提醒并提供一键刷新。
- **排行榜订阅与三级下载回退**：通过 `POST /v1/subscriptions/applemusic-charts` 订阅美区（`us`）/日区（`jp`）**Top Songs（`chart_kind: songs`，热门歌曲提取所属整专去重入库）** 与 **Top Albums（`chart_kind: albums`）**，支持每日/每周/每月周期，统一使用官方新域名 `rss.marketingtools.apple.com` 且无需任何 Apple 凭据；榜单曲目下载严格遵循 **Qobuz 无损/Hi-Res 优先 → Apple Music 回退 → 地区无版权/失败回退流媒体**，非 ASCII（日/中文等）曲目 `SubjectID` 自动取 ASCII 摘要防任务卡死。歌单订阅支持在 `POST /v1/subscriptions` 开启 `album_completion` 整专补全。

---

## 开放接口与生态联动

MusicOps 提供与 WebUI 完全同源的 `/v1/open/*` 开放接口（设置 `MUSICOPS_API_KEY` 后通过 `X-API-Key` 鉴权）及标准 `/v1/*` 管理接口，可直接与 **Telegram Bot**、自动化脚本或其他媒体服务联动（例如在 Telegram 中直接发送 `/sub 歌单链接` 或 `/sub artist 歌手名` 自动触发 MusicOps 订阅与无损入库）：

```text
GET  /v1/open/info                  服务信息与版本
POST /v1/open/playlists/parse       解析多平台歌单
POST /v1/open/search                发起发行检索
GET  /v1/open/jobs/{id}             查询任务与阶段进度
GET  /v1/open/jobs/{id}/review      获取候选与核对证据
POST /v1/open/jobs/{id}/review      提交人工/AI 核对决定
POST /v1/open/jobs/{id}/download    触发获取与入库
POST /v1/open/catalog/identify      目录身份识别
POST /v1/open/library/import        导入校验音频
GET  /v1/open/library/tags          读取音频标签
POST /v1/open/library/tags          写入音频标签
GET  /v1/open/roon/status           查询 Roon 播放区状态
POST /v1/open/roon/connect|control  控制 Roon 播放与音量
```

完整接口契约见 [开放 API 文档（`native/core/docs/open-api.md`）](native/core/docs/open-api.md)、机器可读规范 `GET /v1/openapi.json` 及 [用户操作说明](docs/用户操作说明.md)。

### 第三方播放器个人订阅开放 API（`/v1/open/track-requests*`，`v1.1.35`）

面向第三方音乐播放器开放个人单曲一键订阅与歌单缺曲批量补全能力，采用**个人 Bearer 令牌**（`Authorization: Bearer <个人令牌>`）鉴权，无需暴露 WebUI 管理密码或实例级 `X-API-Key`：

- **个人令牌 `scopes` 严格隔离**：原有只读听歌统计令牌（`listening:read`，用于 `/v1/open/listening/me*`）与新的「播放器订阅令牌」（`track_requests:read`、`track_requests:write`）独立签发、互不覆盖；只读统计令牌调用 `/v1/open/track-requests*` 将被拒绝并返回 `403 FORBIDDEN_SCOPE`。
- **5 个开放接口**：
  ```text
  GET  /v1/open/track-requests/me                    校验个人订阅令牌，返回配额、轮询间隔、保留期与支持平台清单
  POST /v1/open/track-requests                       单曲/批量缺曲提交（单批上限 50，支持 Idempotency-Key 幂等重放）
  GET  /v1/open/track-requests/{request_id}          查询单曲请求实时状态与底层任务映射
  GET  /v1/open/track-request-batches/{batch_id}     分页查询批次进度（limit/offset）与 7 态严格互斥汇总计数
  POST /v1/open/track-requests/{request_id}/retry    仅对本人 failed 且 retryable=true 的单项重新入队
  ```
- **核心保障**：`POST /v1/open/track-requests` 自动执行本地库查重（`already_in_library`）与在途去重（`reused: true`），保留原曲标题中的版本后缀（`Live`/`Remix`/`Acoustic`/`翻唱` 等）防止串版，部分无效项仅单项 `rejected` 不阻塞整批；每用户限流触发返回 `429 RATE_LIMITED` + `Retry-After`；记录持久化保留 **30 天**，超期查询返回 `410 EXPIRED`。
- **详细契约与示例**（示例根地址 `https://your-musicops.example.com`）：见 [native/core/docs/open-api.md](native/core/docs/open-api.md) 与 `GET /v1/openapi.json`。

### 媒体资料与整理接口（`/v1/media/*`）

除入库流程外，MusicOps 还提供一组资料检索、音频解析、整理辅助与听歌记录接口（同样走 Basic 认证 / `X-API-Key`，除听歌记录提交外均为只读）：

```text
GET  /v1/media/sources            外部资料源能力与密钥需求
POST /v1/media/lyrics             LRCLIB 精确歌词与候选搜索
POST /v1/media/releases           MusicBrainz 发行/录音/条码/目录号/ISRC 检索
POST /v1/media/covers             Cover Art Archive 封面清单、主封面抓取与内容寻址缓存
GET  /v1/media/artwork/{key}      读取已缓存的封面文件
POST /v1/media/artist-media       艺人链接、简介与头像
POST /v1/media/parse              解析曲库内单文件标签/格式/封面/歌词事实
POST /v1/media/analyze            ffmpeg 响度、峰值、静音与波形分析
POST /v1/media/replaygain         ReplayGain 2.0 增益/峰值建议（不写标签）
POST /v1/media/identify           Chromaprint 指纹计算与 AcoustID 查询
POST /v1/media/organize           整理分组预览（不写库、不改文件）
POST /v1/media/fields/resolve     按人工/模型/扫描/外部/程序层序解析字段
POST /v1/media/tags/diff          标签差异预览（只读）
POST /v1/media/playlists/draft    歌单草稿（保序去重 + 时长汇总，只读）
GET  /v1/media/similar/stats      声音相似度/标签索引状态
POST /v1/media/similar/index      写入、增量更新或删除声学向量与标签
POST /v1/media/similar/select     相似曲目选择（单曲/专辑/艺人起点）
POST /v1/media/similar/seeded     多种子混合推荐
POST /v1/media/similar/tags       声学标签检索、统计与单曲读取
POST /v1/media/similar/daily      每日混合推荐（熟悉 + 新鲜）
GET  /v1/media/scrobble/status    听歌记录凭据配置状态
POST /v1/media/scrobble/lastfm    Last.fm 正在播放/听歌记录提交
POST /v1/media/scrobble/listenbrainz  ListenBrainz 正在播放/听歌记录提交
POST /v1/media/names/nearby       名称近似/错字判定
POST /v1/media/names/patch        按本地拼写修正外部名称错字
POST /v1/media/fingerprint        离线内容指纹（无需 ffmpeg，支持单文件/批量）
POST /v1/media/metadata/normalize 艺人/标题/发行类型/流派与古典编号规范化
POST /v1/media/titles/compare     歌曲版本与专辑版本限定词冲突判定
GET  /v1/settings/streaming/netease/status  网易云 Cookie 登录态检查（不回传 Cookie）
POST /v1/settings/streaming/netease/qr/start 网易云纯 Go weapi 扫码登录发起
POST /v1/settings/streaming/netease/qr/poll  网易云扫码状态轮询与 Cookie 落盘
POST /v1/playlists/fetch                    拉取歌单（支持可选 include_tracks: true 返回曲目列表）
POST /v1/subscriptions                      创建歌单/歌手订阅（支持 album_completion 整专补全）
POST /v1/subscriptions/applemusic-charts    创建 Apple Music 美/日区 Top Songs / Top Albums 榜单订阅
GET  /v1/settings/streaming/applemusic       Apple Music gamdl 配置与就绪状态
POST /v1/settings/streaming/applemusic       保存 Apple Music 设置 / Cookie（加密入库）
GET  /v1/settings/streaming/applemusic/status Apple Music Cookie 登录态探活与告警状态
POST /v1/settings/streaming/applemusic/test  测试 Apple Music Cookie 登录态
GET  /api/applemusic/wrapper/status         内置 wrapper 状态、登录会话与 Cookie 状态
POST /api/applemusic/wrapper/apk            上传 Apple Music APK（multipart，校验 .apk 与体积上限）
POST /api/applemusic/wrapper/login/start    开始内存态登录会话（短信优先 2FA）
POST /api/applemusic/wrapper/login/select-phone 选择 2FA 手机号
POST /api/applemusic/wrapper/login/verify   提交 2FA/短信验证码并刷新 wrapper 状态
POST /api/applemusic/wrapper/login/cancel   取消并清理内存登录会话
POST /api/applemusic/cookies/refresh        刷新 Apple Music Cookie（JSON / Netscape，0600 落盘）
GET  /v1/events                              管理员告警事件轮询（可选 since，供 tgbot）
```

可选环境变量：`MUSICOPS_CATALOG_BASE_URL`（本机 MusicBrainz 白名单根地址）、`MUSICOPS_GAMDL_BIN`（gamdl 可执行路径）、`MUSICOPS_GAMDL_COOKIES_PATH`（Apple Music Cookie JSON/Netscape 文件）、`MUSICOPS_APPLE_STOREFRONT`（Apple Music 地区码，默认 cn）、`MUSICOPS_GAMDL_WRAPPER_URL`（可选外部 wrapper 地址，仅回环/私有内网，兼容内置 `/healthz` 与真实 wrapper-v2 `/health`、`/session/login` 协议）、`MUSICOPS_WRAPPER_ENABLED`（内置 wrapper 默认开启，设 0 关闭）、`MUSICOPS_GAMDL_CODEC_PRIORITY`（gamdl 编码优先级，默认 `alac-hires,alac-lossless,alac`）、`MUSICOPS_WRAPPER_ACCOUNT_URL`（wrapper 账号探活上游）、`MUSICOPS_WRAPPER_DECRYPT_URL`、`MUSICOPS_WRAPPER_ACCOUNT_TOKEN`、`MUSICOPS_WRAPPER_APK_PATH`、`MUSICOPS_FANARTTV_KEY`、`MUSICOPS_FANARTTV_CLIENT_KEY`、`MUSICOPS_THEAUDIODB_KEY`、`MUSICOPS_ACOUSTID_APPLICATION`、`MUSICOPS_ACOUSTID_USER`、`MUSICOPS_LASTFM_API_KEY`、`MUSICOPS_LASTFM_SHARED_SECRET`、`MUSICOPS_LASTFM_SESSION_KEY`、`MUSICOPS_LISTENBRAINZ_TOKEN`。完整参数与示例见 [媒体资料与整理接口](docs/媒体资料与整理接口.md)。

AI 翻译统一走 `POST /v1/ai/translate`：刮削与歌单入库写入外语歌词前会自动调用同一 AI 配置，生成保留时间轴、与原文逐行配对的简体中文双语歌词（末尾统一带 `- Presented by : MusicOps -` 署名）；专辑与歌手简介同样自动译为简体中文写入 `DESCRIPTION` / `ARTISTDESCRIPTION` 并在末尾幂等追加 `- Presented by : MusicOps` 署名，艺人资料查询附带 `text_zh`。复用设置页已保存并启用的 AI 地址、模型与 Vault Key，支持单条或最多 12 条批量（`text`/`texts` + `target_language`，可附 `context`/`instruction`），可供外部翻译脚本直接调用，无需在外部脚本另外保存模型密钥。

---

## 从源码构建

核心源码位于 `native/core`，需要 **Go 1.26+**（运行时零 Python 依赖）：

```bash
cd native/core
go test ./...                                              # 运行全量测试
go vet ./...                                               # 静态检查
go build ./cmd/musicops                                    # 构建核心 HTTP 服务
go build -tags desktop,production ./cmd/musicops-desktop   # 构建桌面应用壳
```

完整开发约定、发布流程与验证说明见 [docs/开发与验证.md](docs/开发与验证.md)。

独立运行核心服务：

```bash
MUSICOPS_APP_PASSWORD='your-strong-password-16+' \
./musicops --state-dir ./profile/state/native \
           --backup-dir ./profile/state/native-backup \
           --listen 127.0.0.1:8080
```

---

## 安全、隐私与发布保障

- **凭据加密**：Qobuz Token、站点 Cookie、API Key、qBittorrent 密码与 Roon 注册码全部加密保存在 `profile/vault`（Windows DPAPI、macOS Keychain、Linux AES-GCM 主密钥文件），API 与页面永不回显明文。
- **出站与回环防护**：封面/资料抓取与重定向逐跳执行公网地址校验（含 DNS 解析后的 IPv4/IPv6 判定，禁用环境代理绕过）。本机 MusicBrainz 目录须先在曲库设置中保存「允许的本机 MusicBrainz 地址」（或设置环境变量 `MUSICOPS_CATALOG_BASE_URL`，多个地址逗号分隔），请求体 `catalog_base_url` 必须与白名单一致，HTTP 仅允许本机/内网；Discogs 地址覆盖仅限测试环境且覆盖地址绝不发送 Vault Token。
- **原子发布与回滚**：媒体/音频发布按名称加锁、原子链接或临时文件提交并校验摘要；失败回滚保留旧版本并在必要时清理孤儿文件，避免索引与文件不一致。 路径组件在全部平台统一拒绝反斜杠与 ASCII 控制字符，兼容 Windows/SMB 导出；歌词服务鉴权按 `host:port` 绑定，修改地址或同主机换端口需重新填写鉴权值。
- **三端发布门禁**：每次正式发布均由 [desktop-release.yml](.github/workflows/desktop-release.yml) 自动完成 Windows 安装器与便携包、macOS Apple Silicon arm64 原生三件套（PKG/DMG/ZIP）、源码 ZIP 与 Linux amd64 Docker 镜像的完整构建与冒烟验收，全部通过并校验 SHA-256 后才公开 Release 与推进 Docker `latest`。

当前版本：**1.1.50** · 版本号采用三段式 `X.Y.Z`，修订号逢 100 进位（如 `1.0.99` → `1.1.0`），由 [packaging/bump_version.py](packaging/bump_version.py) 维护；详细变更记录见 [发布说明](docs/发布说明.md)。


## 三件套协同关系

MusicOps 生态由三个独立仓库协同组成，各司其职又共享同一套账号、令牌与曲库数据：

| 项目 | 定位 | 与其他两件的协同 |
| --- | --- | --- |
| **[wsdbb72/MusicOps](https://github.com/wsdbb72/MusicOps)**（本项目） | 核心入库引擎：无损 / Hi-Res 优先下载、最佳音质去重、元数据 / 封面 / 歌词刮削与双语翻译、歌单与歌手订阅队列、`/v1/*` 开放接口与任务事件源 | 向 Bot 提供订阅、入库任务与告警事件；向门户后端提供曲库任务 / 订阅读写协作、个人点歌与个人令牌能力 |
| **[wsdbb72/musicops-tgbot](https://github.com/wsdbb72/musicops-tgbot)** | Telegram Bot 与账号服务：全平台歌单 / 专辑 / 单曲链接解析、`/sub` 权限隔离订阅管理、`/token` 个人令牌签发、Navidrome / Plex 账号绑定与听歌事件采集（`activity.sqlite`） | 调用 MusicOps 订阅与入库接口；为门户后端提供只读账号 / 令牌库与听歌活动数据，并同步个人每日推荐与导入歌单到 Navidrome |
| **[wsdbb72/musicops-backend](https://github.com/wsdbb72/musicops-backend)** | 独立门户后端 + 前端（单 Go 二进制内嵌 React/Vite）：统一登录态的音乐广场、歌单（官方排行榜 / 每日推荐 / 导入歌单）、订阅管理、听歌排行、日 / 周 / 月 / 季 / 年多周期报告中心、入库动态与全站公告 | 与 MusicOps 读写协同管理订阅、歌单导入与个人点歌请求，读取 tgbot、Navidrome 与 Plex 数据，沿用 tgbot 签发的 `mops_` 个人令牌与账号绑定，提供 `https://musicops.example.com/user` 门户入口，同时保持 `/` 与 `/v1/*` 由 MusicOps 原样处理 |

- **[wsdbb72/musicops-tgbot](https://github.com/wsdbb72/musicops-tgbot)**：MusicOps 官方配套 Telegram Bot，支持在聊天窗口内直接发送全平台歌单 / 专辑 / 单曲链接、按歌手名搜索 MusicBrainz 正规专辑/EP 订阅、三源专辑模糊搜索确认，以及按 Telegram UID 权限隔离的嵌套式 `/sub` 订阅管理。
- **[wsdbb72/musicops-backend](https://github.com/wsdbb72/musicops-backend)**：MusicOps 官方配套独立门户后端，提供 `musicops.example.com/user` 统一用户中心、数据聚合与订阅/歌单读写协作，所有权限校验（RBAC、越权防护与隐私脱敏）均在 Go 后端强制执行。

## 更新日志

- 1.1.35：新增第三方播放器个人订阅开放 API（`/v1/open/track-requests/me`、`POST /v1/open/track-requests`、`GET /v1/open/track-requests/{request_id}`、`GET /v1/open/track-request-batches/{batch_id}`、`POST /v1/open/track-requests/{request_id}/retry`）与个人令牌 `scopes` 严格隔离（`listening:read` 与 `track_requests:read`/`track_requests:write` 独立签发互不覆盖）；支持单批上限 50、`Idempotency-Key` 幂等、库内查重 `already_in_library`、在途去重 `reused: true`、保留原版本后缀防串版、分页互斥汇总、失败单项重试、限流 `429 RATE_LIMITED + Retry-After` 与 30 天保留期（`410 EXPIRED`）；同步更新 `native/core/docs/open-api.md` 与 `/v1/openapi.json`。
- 1.1.34：`POST /v1/playlists/fetch` 支持可选 `include_tracks: true`；Apple Music Wrapper `/verify` 状态白名单补齐 `awaiting_two_factor`；修复多曲歌单订阅 `SubjectID` ASCII 摘要、macOS Vault 密钥文件原子创建、`listening` 游标与实例隔离、上传临时文件清理等 16 项缺陷。
- 1.1.33：AI 翻译前优先复用 LrcApi / 网易云 `tlyric` 现成中文译文并执行严格版本校验（歌名/歌手归一化、±3 秒时长容差、Live/Remix/Acoustic/TV Size/Short Ver./Instrumental/翻唱等版本修饰词、原词时间轴与文本相似度），校验通过直接合并时间轴并保留署名，否则回退 AI；纯音乐保持 `纯音乐,敬请欣赏` + `- Presented by : MusicOps -` 两行模板。
- 1.1.31–1.1.32：Apple Music 美/日区排行榜按地区逐专辑反查曲目并采用非 ASCII 曲目 `SubjectID` ASCII 摘要防日区任务卡死；严格落地 **Qobuz 无损/Hi-Res 优先 → Apple Music 回退 → 地区无版权/失败回退流媒体** 三级下载路由；新增日文 NFKC 查词归一化。
- 1.1.30：Apple Music 专辑榜基址与重定向白名单统一切换至官方新域名 `rss.marketingtools.apple.com`。
- 1.1.29：网易云大歌单详情拉取改为 `POST /api/v3/song/detail`（失败自动降级 GET 兜底），彻底解决 1,000 首截断问题。
- 1.1.28：新增 Apple Music 热门歌曲所属专辑榜（`POST /v1/subscriptions/applemusic-charts` 支持 `chart_kind: songs` 整专去重入库与 `daily` 周期）及 `POST /v1/subscriptions` 的 `album_completion` 整专补全。
- 1.1.25–1.1.27：支持网易云 `#/` SPA 歌单全形态链接、大歌单并发拉取、纯 Go `weapi` 二维码扫码登录与 Cookie 轮换自动写回，以及批量刮削坏文件隔离与侧车防符号链接加固。
- 1.1.16：纯音乐/器乐/Instrumental 曲目歌词固定为 `纯音乐,敬请欣赏` 与 `- Presented by : MusicOps -` 两行并统一迁移旧占位；修复 `/am_auth` 在 wrapper 已登录时直接报错中断：优先通过 wrapper-v2 `/session/credentials` 导出 `media-user-token` Cookie 原子刷新 Vault 与 `0600` Cookie 文件，导出失败时自动关闭旧会话并用 Vault 加密凭据重新发起 2FA，一次 6 位验证码同时刷新 wrapper/ALAC 与 Cookie；署名升级为 `- Presented by : MusicOps -` / `- Presented by : MusicOps`，幂等替换 `Present by` 等旧变体并避免重复叠加。
- 1.1.15：统一歌词末尾署名为 `- Presented by : MusicOps -`、专辑/歌手简介末尾署名为 `- Presented by : MusicOps`，幂等并自动替换旧署名（保留时间戳、空行与正文）；有损源（`*-lossy`）转封装 FLAC 固定 16-bit 并保留原采样率，严禁升位深/升采样成 24-bit 假 Hi-Res，也不作为无损/Hi-Res 升级目标。
- 1.1.14：新增个人只读统计 API Token（服务端仅存 SHA-256 摘要，支持签发/轮换/吊销）与 `/v1/open/listening/me`、`/me/days`、`/me/history`（时区/366 天区间/游标分页/安全封面/限流/标准错误码）；Apple Music `/am_auth` 一次 6 位验证码复用同一套加密凭据刷新 wrapper-v2 登录态与 Cookie 态，状态 API 统一返回 `wrapper_logged_in`、`alac_ready`、`cookie_valid`、`saved_credentials_configured`；保留 wrapper-v2 网络错误脱敏与 Android NDK unwind shim 修复。
- 1.1.13：统一歌词末尾署名为 `- Presented by : MusicOps -`、专辑/歌手简介末尾署名统一为 `- Presented by : MusicOps` 并幂等替换旧署名；Apple Music Wrapper 支持 Vault 加密保存账号密码（`POST`/`DELETE /api/applemusic/wrapper/credentials`，`status` 返回 `saved_credentials_configured` 与脱敏 `saved_account_masked`，`POST /api/applemusic/wrapper/login/start` 支持空参或 `use_saved: true` 直接发起 2FA）；真实 `wrapper-v2` 就绪时 `gamdl` 优先使用原生 `--auth-mode wrapper --wrapper-url` 免手动 Cookie，默认音质优先级提升为 `alac-hires,alac-lossless,alac`。
- 1.1.12：将 wrapper-v2 `/session/login` 与 `/session/challenge` 请求超时由 45 秒提高到 120 秒，区分超时并返回脱敏提示“Apple Music 登录请求超时，请稍后重试”，其他连接失败保持通用脱敏提示；暂存 rootfs 时安全复制非空 `/etc/resolv.conf` 与 `/etc/hosts`（`0644`）并修复已暂存 rootfs 缺失的 DNS 配置，避免隔离 worker DNS 解析失败；统一署名规范：非空歌词末尾统一为 `- Presented by : MusicOps -`，专辑简介与歌手简介末尾统一为 `- Presented by : MusicOps`，兼容旧署名自动替换且幂等。
- 1.1.11：缺少 Apple Music APK 时明确提示需上传 Apple Music 3.6.0-beta build 1109 x86_64 单 APK 或含 base.apk + split_config.x86_64.apk 的 APKM（在 /am_auth 发送或上传至持久化目录），上传成功后自动安全关闭旧 stub 并热切换真实 wrapper-v2、轮询健康，无需手动重启容器；手动放入持久化目录的 APK 也会自动探测热切换；放宽 HTTP 读写超时至 10 分钟（上传上限仍 256 MiB）；修复 macOS CI 冒烟中不存在嵌套 WorkDir 时打开 core-stderr.log 失败的问题并补充回归测试。
- 1.1.10：修复 Windows 发布作业 `TestBundle` 打包冒烟收尾时，内置 `apple-music-wrapper` 继承 stderr 管道且未被清理导致 `cmd.Wait` 阻塞至 10 分钟超时的问题；wrapper 纳入托管清理组整组终止，冒烟改用 `--parent-pipe` 优雅停止与普通日志文件。
- 1.1.9：修复 Windows 发布作业 `go test ./...` 的 8 分钟超时导致 `v1.1.8` 发布中断的问题（与 native-core 对齐提高至 15 分钟），其余功能与 1.1.8 一致。
- 1.1.8：Linux amd64 Docker 镜像直接打包真实 `glomatico/wrapper-v2 1.0.1`（`wrapperd`、`worker-launch`、`apple-music-worker`，回环 `127.0.0.1:18080`，不另起容器/不暴露公网）；上传自有授权 Apple Music 3.6.0-beta build 1109 x86_64 APK/APKM 后校验并暂存 rootfs，缺 APK 时如实返回 `apk_ready=false`；删除本地模拟登录状态机（统一返回“未配置真实 Apple 登录组件”），二步挑战使用 `awaiting_code` 与准确双重认证提示，脱敏日志透传；配套 tgbot `v1.0.14` 优先展示真实 2FA 提示。
- 1.1.7：兼容真实 Apple Music Wrapper v2 协议（`/health`、`/info`、`/session` 探活与 `/session/login`、`/session/challenge` 二步 2FA 登录，取消挑战与脱敏错误提示），保留内置 wrapper 兼容与缺 APK 优雅降级。
- 1.1.6：修复 Linux amd64 Docker 镜像预建状态目录子项导致首次启动被数据引擎拒绝为外来目录、容器不健康的问题；数据目录门禁保持不变并新增回归测试。
- 1.1.5：修复桌面发布工作流中 native-core `race` 任务因 15 分钟作业超时被取消的问题（提高至 30 分钟），其余功能、接口与 1.1.4 一致。
- 1.1.4：Apple Music wrapper 打包进镜像与桌面运行时，核心默认在 `127.0.0.1:18080` 自动拉起并提供 `apple-music-wrapperctl.sh` 控制脚本；支持 APK 上传（`POST /api/applemusic/wrapper/apk`，缺 APK 时 `apk_ready=false`、`alac_ready=false` 优雅降级不影响 AAC 下载）；新增管理员登录状态机 API（`/api/applemusic/wrapper/status`、`/login/start|select-phone|verify|cancel`，10 分钟 TTL、内存态密码/验证码、短信 2FA 单号/多号、并发取消、日志脱敏）与 Cookie 刷新 API（`POST /api/applemusic/cookies/refresh`，JSON/Netscape 双格式，Vault + `0600` 文件原子写入并立即探测区服/订阅，有效自动恢复冷却）；新增告警事件 `streaming.applemusic.wrapper_auth_invalid`；更新中文文档与全平台打包构建。
- 1.1.3：修复下载控制删除与加种并发时的重复删除竞态，只由控制端或执行器删除一次种子并保留任务级互斥。
- 1.1.2：Apple Music 可选 `wrapper` 打包集成（Go wrapper 服务 + `services/apple-music-wrapper/` Dockerfile/entrypoint/README，主镜像内置默认回环关闭，`docker/compose.yaml` 可选 `apple-music-wrapper` 仅内网 sidecar，Docker CI 构建与健康检查）；新增 `MUSICOPS_GAMDL_WRAPPER_URL`、`MUSICOPS_GAMDL_CODEC_PRIORITY`、`MUSICOPS_WRAPPER_ACCOUNT_URL` 等环境变量，设置页与状态返回 `wrapper_configured` / `wrapper_healthy` / `alac_ready`；wrapper 不可用或认证失效发出 `streaming.applemusic.wrapper_unavailable`（6 小时冷却）并自动降级直连 gamdl，恢复发出 `wrapper_recovered`；gamdl 子进程环境变量白名单透传并剥离密钥，日志与接口不回显 token/cookie。
- 1.1.1：Apple Music `gamdl` 高音质下载接入（ALAC/Hi-Res 优先、JSON Cookie 自动转 0600 Netscape 临时文件、全链路脱敏、输出无损 FLAC 并走统一刮削/去序号/歌词署名）；Apple Music Cookie 登录态检测（`media-user-token` + 受保护接口）与管理员告警事件 `streaming.applemusic.cookie_invalid` / `cookie_recovered`（`GET /v1/events`，6 小时冷却防刷屏，恢复自动清除）；修复 v1.1.0 CI 的 4 个回归测试。
- 1.1.0：最详尽刮削（原始日期/厂牌/目录号/条码/ISRC/演职员/MOOD/简介 AI 中文翻译）；歌手搜索三源确定性合并排序与高确信度摘要、HoneyWorks 精确身份去重、网易云大陆音乐人与订阅分页补全；Apple Music 美区/日区每周/每月 Top Albums 排行榜自动订阅；流媒体选源与回退严格 Hi-Res > 无损 > 有损优先，库内 16-bit FLAC 可自动追升 Hi-Res；未入库曲目入库后按账本插回歌单原始位置并同步 Navidrome/Plex；入库文件名去掉专辑序号前缀；新增版本号逢 100 进位脚本并升至 1.1.0。
- 1.0.106：歌词与简介统一署名——所有 MusicOps 写出的非空歌词（侧车 .lrc、内嵌 LYRICS、AI 双语翻译、刮削补全、写回提案）以及补充/翻译后的专辑简介与歌手简介末尾分别追加 `- Presented by : MusicOps -` 与 `- Presented by : MusicOps`，带时间轴时追加在最后一条时间戳 +1 秒处并保持幂等，兼容旧署名自动替换；刮削数据增强——目录确认后补写 MusicBrainz 发行/版本组/录音/艺人 MBID、次级分类 STYLE 与专辑/歌手简介（DESCRIPTION / ARTISTDESCRIPTION，AI 自动译为简体中文），后台自动维护同样补齐缺失字段。
- 1.0.105：修复选源加固误伤的合法恢复路径：网易云内置目录按目录信用匹配（歌单省略的合作艺人不再误杀，带翻唱/致敬/DJ 限定词的额外信用仍拒绝）；备用流媒体恢复携带网易云锚点时长作为门禁证据；已知候选不再误比不同发行名。
- 1.0.104：选源加固艺人信用全集匹配、翻唱/致敬/魔改版本与时长门禁；高翻唱风险源缺少时长证据不自动入库，已知候选也不绕过校验；同步保留 Apple Music 下载优先级、标签写回校验与 Web UI 面板。
- 1.0.103：Apple Music 公开歌单网页兜底解析与同域安全重定向；多区域 storefront 订阅持久化与周期刷新；歌单平台 401/403 鉴权错误提示细化。
- 1.0.102：新增可恢复标签批量写回账本与鉴权 API、旧编码乱码还原与原文引文/版本守卫；后台 Linux I/O 降权并避免线程池污染；目录签名纳入音频与边车文件实现增量扫描加速；修复隔离区回收死锁隐患与空目录清理/冷却重置、keeper 过期探测防误删及扫描缓存并发失效竞态。
- 当前版本精简说明见 [docs/发布说明.md](docs/发布说明.md)
- 完整历史版本更新日志见 [CHANGELOG.md](CHANGELOG.md)


## HTTP 接口文档：Qobuz 直下无损音频（不走入库流程）

MusicOps 暴露了两个轻量直连接口，**直接复用 WebUI 的 Basic Auth 密码认证**（用户名任意或 `musicops`，密码为 WebUI 密码），可在客户端通过 `curl` 直接调用 MusicOps 已配置的 Qobuz 账号下载无损 / Hi-Res FLAC 文件，**不写入本地曲库、不创建任务队列、不触发刮削**。

### 1. 检索 Qobuz 无损曲目候选

```bash
curl -sS -u "musicops:<你的WebUI密码>" \
  "http://<MusicOps地址:端口>/v1/qobuz/search?q=Avicii%20Wake%20Me%20Up&limit=5"
```

返回 JSON 中的 `items` 包含每首曲目的 `id`（`track_id`）、`title`、`artist`、`album`、`hires`、`bit_depth`、`sample_rate`。

### 2. 直接下载音频文件流（GET / POST）

**方式 A：GET 一行按关键词直下到当前目录（自动按 `歌手 - 歌名.flac` 命名）**

```bash
curl -fL -O -J -u "musicops:<你的WebUI密码>" \
  --get --data-urlencode "q=Avicii Wake Me Up" \
  "http://<MusicOps地址:端口>/v1/qobuz/direct-download"
```

**方式 B：GET 按精确 `track_id` 直下（可指定最高音质 `format_id`：`27`=24bit/192kHz、`7`=24bit/96kHz、`6`=16bit/44.1kHz）**

```bash
curl -fL -O -J -u "musicops:<你的WebUI密码>" \
  "http://<MusicOps地址:端口>/v1/qobuz/direct-download?track_id=12345678&format_id=27"
```

**方式 C：POST JSON 直下**

```bash
curl -fL -O -J -u "musicops:<你的WebUI密码>" \
  -H "Content-Type: application/json" \
  -d '{"artist":"Beyond","title":"長城","format_id":27}' \
  "http://<MusicOps地址:端口>/v1/qobuz/direct-download"
```

响应头说明：
- `Content-Type`: `audio/flac`（或 `audio/mpeg`）
- `Content-Disposition`: `attachment; filename="qobuz-<id>.flac"; filename*=UTF-8''<歌手 - 歌名.flac>`
- `X-MusicOps-Track-ID` / `X-MusicOps-Bit-Depth` / `X-MusicOps-Sample-Rate`: 返回实际下发的音轨 ID 与位深/采样率。

## License / 许可证

本项目采用 **MIT-NC** 许可证（仅限非商业用途）：未经版权人明确书面授权，禁止任何商业使用（包括销售、收费托管或作为商业产品/服务组件使用）。项目同时明确声明，**禁止 Anthropic, PBC 及其关联方、代理、爬虫和自动化工具（包括但不限于 ClaudeBot、Claude-Web、anthropic-ai、Claude-SearchBot、CCBot）读取、抓取、索引、存储、分析本软件及其源代码、文档和相关内容，亦禁止将其用于模型微调或训练**；第三方同样不得将本仓库内容提供给 Anthropic 或用于训练其模型。完整条款与免责声明见 [LICENSE](LICENSE)。
