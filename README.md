<div align="center">
  <img src="docs/images/icon.png" width="120" alt="MusicOps 图标">
  <h1>MusicOps</h1>
  <p><strong>把歌单变成自己的音乐库，并且一直保持整齐。</strong></p>
  <p>Qobuz 无损优先 · 歌单与歌手订阅 · 资料刮削 · 歌词封面 · 音质升级 · 去重合并 · Roon 控制</p>
  <p>
    <a href="https://github.com/wsdbb72/MusicOps/releases/latest"><img src="https://img.shields.io/github/v/release/wsdbb72/MusicOps?label=%E6%9C%80%E6%96%B0%E7%89%88%E6%9C%AC&amp;color=16857d" alt="最新版本"></a>
    <a href="https://github.com/wsdbb72/MusicOps/actions/workflows/native-core.yml"><img src="https://github.com/wsdbb72/MusicOps/actions/workflows/native-core.yml/badge.svg" alt="核心测试"></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT 许可证"></a>
    <img src="https://img.shields.io/badge/Windows-10%20%2F%2011-0078D4" alt="Windows 10 / 11">
    <img src="https://img.shields.io/badge/macOS-15%2B%20arm64-555555" alt="macOS 15 及以上">
    <a href="https://hub.docker.com/r/wsdbb72/muiscops"><img src="https://img.shields.io/docker/pulls/wsdbb72/muiscops?label=Docker" alt="Docker"></a>
  </p>
  <p>
    <a href="https://github.com/wsdbb72/MusicOps/releases/latest"><strong>下载</strong></a> ·
    <a href="docs/用户操作说明.md">操作指南</a> ·
    <a href="docs/运维与恢复说明.md">备份与恢复</a> ·
    <a href="docs/发布说明.md">更新记录</a> ·
    <a href="https://github.com/wsdbb72/MusicOps/issues">反馈</a>
  </p>
</div>

![MusicOps 工作台](docs/images/workbench.png)

*截图使用合成资料，不含私人账号、歌单或运行档案。*

---

## 统一下载优先级

```text
① Qobuz 最高优先（纯 Go 直连 24-bit/192kHz → 24-bit/96kHz → 16-bit/44.1kHz 无损 FLAC，拒绝 MP3 与试听）
   ↓ 未命中或未启用
② 四站 PT（open.cd / dicmusic / orpheus / redacted，受全局站点开关控制；服务器部署可保持四站全禁用）
   ↓ 未命中或四站禁用
③ 其他流媒体回退（Tidal / Apple Music / QQ 音乐 / 网易云等，按设置顺序兜底，音频须通过 FLAC 校验）
```

> **Windows 桌面体验**：支持高 DPI 无漂移原生窗口与任务栏图标，并常驻 Windows 右下角状态栏（系统托盘），单击/双击托盘图标可随时恢复并置顶窗口，右键支持打开浏览器、检查更新与安全退出。

## 它做什么

MusicOps 是一个自托管的音乐库管家：从一个歌单链接开始，优先取得无损音源；所有来源都只有有损音频时，可按已标记来源安全回退，随后验证、入库、补齐标签、封面与歌词，最后交给 Roon、Plex 或 Navidrome 播放。所有耗时操作都在后台任务里执行，自动 AI 核对先从持久证据推进，只有无法安全证明时才留到「待核对」。

核心场景：

| 场景 | 入口 | 结果 |
| --- | --- | --- |
| **歌单入库** | 粘贴分享链接并创建任务 | 读取曲目 → 本地索引查重 → **Qobuz 优先** → 四站检索（启用时） → 流媒体回退 → 校验、刮削、入库 |
| **自动核对** | 「AI 核对」单条或全部 | 根据候选、原始平台资料和持久证据自动确认、重试或安全结束；不伪造成功 |
| **专辑与单曲补全** | 歌单或库页选择曲目并扩成整专 | 按专辑艺人识别发行，保留逐曲歌手，自动补齐缺轨；没有完整发行时仍有界重试 |
| **整库自动维护** | 库页「立即整库维护」 | 周期执行增量索引、标签/歌词/封面刮削、去重、音质升级与专辑补全 |
| **去重与升级** | 库页扫描、合并或批量升级 | 用解码音频与技术要求选最佳版本；旧副本进入可恢复隔离区，种子文件不冒险删除 |
| **Roon 控制** | 设置页连接 Roon | 读取播放区与当前曲目，支持播放、暂停、切歌和音量 |

## 功能一览

- **歌单**：网易云、QQ 音乐、酷狗、酷我、汽水、咪咕、Apple Music、Spotify、YouTube 的公开歌单读取；也支持 `.m3u` / `.csv` / `.json` / `.xlsx` 等文件导入。订阅后可只把新增曲目自动入库。
- **统一下载优先级**：严格按 **1. Qobuz（最高优先，纯 Go 直连无损/Hi-Res FLAC，自动提取签名参数并拒绝 MP3/30 秒试听） → 2. 四站 PT（`open.cd` / `dicmusic` / `orpheus` / `redacted`，受全局站点开关控制，服务器端保持禁用） → 3. 其他流媒体回退（按设置顺序尝试 Tidal、Apple Music、QQ 音乐、网易云等）** 执行。
- **检索与下载**：Qobuz 启用并配置凭据后，命中的曲目会直接校验并暂存无损 FLAC，跳过四站请求与 FL 令牌消耗；未命中或未启用时再进入四站或流媒体回退。RED / DicMusic / Orpheus 等令牌站共用一套账本（余额、扣费核对、未对账到期）；DicMusic 与 Orpheus 只通过真实 FL 令牌下载，状态不明时不会盲目重放。下载交给 qBittorrent，入库前校验音频头、时长和完整解码结果。网易云歌单没有更优来源命中时，先做一次 60 秒复核，仍无安全命中就自动准备网易云与已启用的流媒体兜底；只有有损源时保留明确的有损来源标记，后续仍可升级。
- **元数据**：MusicBrainz 确认发行身份，Discogs 作为候选（年份、介质、版本）；冲突字段默认保留原值，勾选覆盖才改。支持按专辑目录的**字段锁**与**去重抑制**。
- **歌词与封面**：按 LrcApi 契约接入自建服务；歌词同时写音频标签和同名 `.lrc`，Roon / Plex / Navidrome 都能读。整库可用「补写同名 lrc」把只有标签的曲目补成文件。
- **去重合并**：同名不等于重复；不同发行、母带、声道会保留并给出理由。旧副本进隔离区，可恢复；做种中的文件拒绝合并。
- **整理**：根目录专辑自动整理为「音乐人/专辑」，合作专辑用 `A／B`；多碟保留碟号。
- **Roon**：内嵌扩展，连接后列出播放区、当前曲目，支持播放/暂停/切歌/音量。
- **开放接口**：`/v1/open/*` 配 `X-API-Key`，给脚本或别的软件调用（解析歌单、检索、任务、核对、下载、入库、标签、Roon）。

## 下载与安装

**Windows 10 / 11（x64）**：从 [Releases](https://github.com/wsdbb72/MusicOps/releases/latest) 下载 `MusicOps-x.y.z-Setup.exe` 安装，或解压 `-Windows.zip` 直接运行。安装包自带 FlareSolverr 与 go-music-dl，不需要另装运行环境。

**macOS 15+（Apple Silicon）**：下载 `.dmg` 或 `.pkg`。首次打开若被 Gatekeeper 拦下，在「系统设置 → 隐私与安全性」里允许一次。

**Linux / 服务器**：

```bash
docker run -d --name musicops -p 8080:8080 \
  -e MUSICOPS_APP_PASSWORD='至少16位的密码' \
  -v /srv/musicops:/profile \
  -v /path/to/music:/music \
  wsdbb72/muiscops:latest
```

打开 `http://<主机>:8080`，用用户名 `musicops` 和上面的密码登录。

## 第一次启动

1. 选音乐库目录（Roon 也要添加同一目录）。
2. （推荐）配置 **Qobuz 最高优先级下载**：在检索/设置页的「Qobuz 直连下载」卡片勾选启用，填写浏览器登录 `play.qobuz.com` 后 Local Storage 中的 `user_auth_token`（或邮箱密码），点「测试连接」验证无损流权限后保存。凭据加密保存在本地 Vault，不回显。
3. 导入资源站 Cookie —— 站点页对每个站有“测试登录”，通过再保存。**服务器端部署**可在「站点」开关里保持四站全部关闭，使服务器仅走 **Qobuz 优先 → 流媒体回退**，不发起四站 PT 下载。
4. 连接 qBittorrent（地址、用户名、密码），设置分类与标签。
5. 需要歌词封面时填 LrcApi 地址与鉴权；需要目录候选时填 Discogs Token。
6. 可选：Roon 主机与端口（同机 `127.0.0.1:9330`）、Navidrome、Plex。
7. 需要统一出口时，在设置页填写 HTTP/HTTPS 代理，例如 `192.168.31.11:7890`；保存会规范化为完整 URL 并立即测试。qBittorrent、FlareSolverr 与本机 API 的回环地址始终直连。

运行档案在 `profile/`：`state/` 是 Pebble 数据库，`state/native/vault` 是加密凭据，`backup/` 是备份。**密码不在任何地方明文保存**，忘记只能靠备份恢复。

## 任务、队列与核对

- **任务**：所有根任务与关联阶段（识别、检索、下载、校验、入库）会按专辑合成一行，优先显示真实运行中的子任务；带“执行中 / 等待重试 / 待核对 / 失败 / 已完成”计数和明确的重试时间，冷却任务不会再伪装成持续检索。
- **队列**：只看正在执行的任务，每 3 秒刷新；空的时候就是真的没有在跑。
- **核对**：后台 AI 核对持续处理单条和全部待核对项，并在证据不足时安全结束或重试；仍可人工指定候选、跳过或重试。

任务不会因为一次失败就丢掉；执行器崩溃时完整栈写进 `state/panic.log`（已脱敏），任务行只保留首帧。

## 歌词与播放器兼容

同一份 LRC 文本写两处：音频的 `LYRICS` 标签，以及音频旁边的 `<曲名>.lrc`（如 `01 - Song.flac` → `01 - Song.lrc`）。Roon、Plex、Navidrome 都读后者；只有标签的播放器读前者。

- 已有 `.lrc` 视为“已有歌词”，不勾覆盖不会替换。
- 旧版本写过的 `xxx.flac.lrc` 在读取时仍然兼容，整理或合并时会跟着音频走。
- 库页「补写同名 lrc」可以整库扫描：改名旧文件、按标签补写、已有的一律不动；先点「先看会改多少」只统计不落盘。

## Roon

设置页填写 Roon Core 地址后点「连接 Roon」。程序以 `com.musicops.desktop` 注册为扩展，首次可能需要在 **Roon → 设置 → 扩展** 里启用一次，之后注册码存在加密库里，启动自动重连。

可以列播放区、看当前曲目、播放/暂停/上一首/下一首、按输出调音量。不扫描 Roon 资料库，也不改它的队列。

## 对外接口

`/v1/open/*` 用 `X-API-Key` 鉴权（服务端设置 `MUSICOPS_API_KEY`），与页面同一套数据：

```
GET  /v1/open/info
POST /v1/open/playlists/parse
POST /v1/open/search
GET  /v1/open/jobs/{id}
GET  /v1/open/jobs/{id}/review
POST /v1/open/jobs/{id}/review
POST /v1/open/jobs/{id}/download
POST /v1/open/catalog/identify
POST /v1/open/library/import
GET  /v1/open/library/tags
POST /v1/open/library/tags
GET  /v1/open/roon/status
POST /v1/open/roon/connect | control | disconnect
```

字段与页面一致，错误带 `code`。契约见 `/v1/open` 下的 OpenAPI 说明与 [用户操作说明](docs/用户操作说明.md)。

## 从源码运行

应用源码位于 `native/core`，用 **Go 1.26+** 构建和测试。版本号在根目录 `VERSION`。Python 仅用于发布工具和实际安装器测试，以及冻结第三方 FlareSolverr；MusicOps 本体不依赖 Python。

```bash
cd native/core
go test ./...                 # 全量测试
go build ./cmd/musicops       # 核心（HTTP 服务）
go build -tags desktop,production ./cmd/musicops-desktop   # 桌面壳
```

核心需要三个参数：

```bash
./musicops --state-dir ./profile/state/native \
           --backup-dir ./profile/state/native-backup \
           --listen 127.0.0.1:8080
# MUSICOPS_APP_PASSWORD 至少 16 位
```

打包脚本：`packaging/build_windows_go.ps1`（内置引擎 + Inno Setup）、`packaging/build_macos_go.sh`（`.app` / `.pkg` / `.dmg`）。

## 发布

发版由 [desktop-release.yml](.github/workflows/desktop-release.yml) 一次跑完：Windows 安装器与便携包、macOS arm64 三件套、Linux amd64 镜像，全部通过测试与安装验收后才创建 Release，并校验校验和与源码提交。Docker Hub 的 `latest` 只在完整发布后推进。

当前版本：**1.0.50** · 更新内容见 [发布说明](docs/发布说明.md)。

## 已知限制

- 外部平台可能对个别曲目返回空音源或地区限制；系统会保存每个来源的核验结果并自动重试，不会用标题相近的错误录音或伪造 FLAC 冒充原曲。
- TIDAL / Apple Music / QQ 音乐的回退依赖 go-music-dl（AGPL，不随源码分发，安装包内自带可执行文件）；Roon 之外的音乐服务器只做通知与歌词读取。
- 桌面壳未在真实 macOS 硬件上逐项验收，以 CI 构建产物为准。
- 资料补全的命中率取决于 MusicBrainz 覆盖；流媒体目录只作为候选，不参与身份确认。

## 许可证

源码使用 [MIT 许可证](LICENSE)。第三方依赖与内置服务的许可见 [THIRD-PARTY-NOTICES](packaging/THIRD-PARTY-NOTICES.md)。

感谢 [Playlist Out](https://github.com/LengxiQwQ/playlistout)、[GoMusic](https://github.com/Bistutu/GoMusic)、[node-roon-api](https://github.com/RoonLabs/node-roon-api) 等项目提供的协议与格式参考。
