# 开放接口（供其他软件调用）

核心进程默认只监听 `127.0.0.1`，外部软件在本机用 HTTP 调用即可。要让局域网内的其他机器调用，启动时把 `--listen` 改成 `0.0.0.0:8080`，并设置 `MUSICOPS_API_KEY`（≥16 字符）。**没有 API Key 时只接受 Basic 认证，等同于把页面密码交给调用方。**

- 机器可读契约：`GET /v1/openapi.json`
- 能力自述：`GET /v1/open/info`（版本、数据 schema、端点清单、qBittorrent 是否已配置；不含任何凭据）
- 认证：`Authorization: Basic base64("musicops:<MUSICOPS_APP_PASSWORD>")` 或 `X-API-Key: <MUSICOPS_API_KEY>`
- 页面自己用的 `/v1/*` 不在承诺范围内；本文只描述 `/v1/open/*`。

## 1. 端到端流程

```
解析歌单 → 逐首/逐专建检索任务 → 处理待核对 → 开始下载 → 入库 → 校验
```

### 1.1 解析歌单（只读名单，不下载）

```bash
curl -s -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"platform":"netease","playlist_id":"123456789","save":true}' \
  http://127.0.0.1:8080/v1/open/playlists/parse
```

返回 `name`、`track_count`、`tracks[]`（每首含 `artist`/`title`/`album`）。`downloaded` 与 `imported` 恒为 `false`——解析不碰音频。管理侧歌单拉取接口 `POST /v1/playlists/fetch` 同样支持可选参数 `"include_tracks": true`，用于按需在响应中附带完整曲目列表。

### 1.2 建检索任务

```bash
curl -s -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{
    "job_id":"ext-20261112-001",
    "scene":"playlist",
    "query":"Artist Album",
    "expected_title":"Album",
    "expected_artist":"Artist",
    "enabled_sites":["dicmusic","opencd"],
    "identity":{"evidence_id":"ext-ev-1","kind":"catalog","source":"musicbrainz",
                "subject_id":"<MBID>","tracklist_verified":true,"identity_confirmed":true}
  }' http://127.0.0.1:8080/v1/open/search
```

- 不带 `identity_confirmed`（或为 `false`）时，任务停在 `needs_review` / `review_kind=metadata`：**在拿到身份证据前不会去读站点**。这是有意为之，不是故障。
- `job_id` 缺省会自动生成；重复提交同一个 `job_id` 是重放，不会建第二个任务。
- `enabled_sites` 只接受 `dicmusic` / `orpheus` / `redacted` / `opencd`。

### 1.3 轮询任务状态

```bash
curl -s -H "X-API-Key: $KEY" http://127.0.0.1:8080/v1/open/jobs/ext-20261112-001
```

关键字段：`stage`、`review_kind`、`error_class`、`message`、`paused`、`cancel_requested`。检索的产物是同一种任务：`search:<root>`，用同一个接口查。

`stage=needs_review` 时按 `review_kind` 处理：

| review_kind | 含义 | 可用动作 |
| --- | --- | --- |
| `metadata` | 身份未确认 | 补证据重试不可用，只能 `skip` |
| `search` | 有候选，等选一个 | `accept`（带 `site`+`candidate_id`）/`retry`/`skip` |
| `candidate` | 种子已保存，未下载 | `accept` 或直接调下载接口 |
| `token` | 令牌请求未对账，种子已保存 | 可直接调下载接口（不会二次扣费） |
| `error` | 执行器异常 | `retry`/`skip` |

先读 `GET /v1/open/jobs/{id}/review` 拿到候选清单，再：

```bash
curl -s -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"action":"accept","site":"dicmusic","candidate_id":"dicmusic:12345"}' \
  http://127.0.0.1:8080/v1/open/jobs/search:ext-20261112-001/review
```

### 1.4 开始下载

```bash
curl -s -X POST -H "X-API-Key: $KEY" -H 'Content-Type: application/json' -d '{}' \
  http://127.0.0.1:8080/v1/open/jobs/process:search:ext-20261112-001/download
```

`{}` 表示使用已保存的 qBittorrent 配置。返回 `download_task_id`。之后可以 `pause` / `resume` / `recheck` / `delete`（`delete` 只从客户端移除种子，**保留已下载文件**）：

```bash
curl -s -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"action":"pause"}' \
  http://127.0.0.1:8080/v1/open/jobs/<id>/download/control
```

### 1.5 入库与校验

下载完成后入库由工作流自己推进；外部软件自己抓到的文件走这两步：

```bash
# 1) 上传（multipart/form-data，字段名 file）
curl -s -H "X-API-Key: $KEY" -F file=@./track.flac http://127.0.0.1:8080/v1/audio/incoming

# 2) 带元数据入库
curl -s -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"source":"incoming/track.flac","artist":"Artist","album":"Album","title":"Title","track":1}' \
  http://127.0.0.1:8080/v1/open/library/import
```

`import` 只接受本机状态目录、临时目录或音乐库内的路径，拒绝符号链接；返回 `request_id`、`path`、`sha256`，之后 `GET /v1/library` 能看到这条记录。`incoming/` 的位置跟随“临时下载与处理目录”设置：启用独立 SSD 目录后，上传落在那里，验证后的成品写到音乐库。

### 1.6 读写标签

```bash
curl -s -H "X-API-Key: $KEY" 'http://127.0.0.1:8080/v1/open/library/tags?path=incoming/track.flac'
curl -s -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"path":"incoming/track.flac","tags":{"genre":"Ambient","date":"2019-01-02"}}' \
  http://127.0.0.1:8080/v1/open/library/tags
```

字段白名单：`title/artist/album/albumartist/tracknumber/discnumber/date/genre/composer/lyrics`。只支持 FLAC；写入前后都有校验，失败自动恢复原文件。

## 2. 第三方播放器个人订阅接口（`/v1/open/track-requests*`）

面向第三方音乐播放器（如 iOS / Android / 桌面端）开放个人单曲一键订阅与歌单缺曲批量补全能力。

### 2.1 鉴权与权限范围（Scope 隔离）

- 统一采用**个人订阅令牌**（`Authorization: Bearer <个人令牌>`），由已绑定用户通过配套 Telegram Bot 自助签发、轮换与吊销；客户端**无需**持有 WebUI 管理密码或实例级 `X-API-Key`。
- 服务端按 `scopes` 严格隔离权限：
  - `listening:read`：仅允许访问本人 `/v1/open/listening/me*`（旧只读统计令牌无 `scopes` 字段时默认等价于 `["listening:read"]`，**绝不允许**访问 `/v1/open/track-requests*`，否则返回 `403 FORBIDDEN_SCOPE`）。
  - `track_requests:read`：允许校验绑定与查询本人单曲/批次请求进度。
  - `track_requests:write`：允许提交本人入库请求与重试失败单项（若令牌仅含 `track_requests:write`，查询时需额外附带批次返回的 `X-Receipt-Token` 头或 `receipt_token` 查询参数）。
- 同一用户可在服务端同时持有独立的只读统计令牌与播放器订阅令牌，互不覆盖；解绑账号时调用 `DELETE /v1/open/listening/tokens/{user_id}` 将全部吊销（也可传 `?slot=track_requests` 单独吊销）。

### 2.2 服务端约束与限流规则

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| 单批曲目上限（`max_batch_size`） | `50` | 超过 50 项返回 `400 BATCH_TOO_LARGE`，客户端按 50 首分批提交 |
| 建议轮询间隔（`poll_interval_seconds`） | `5` 秒 | 批次所有条目进入终态（`completed=true`）后应停止轮询 |
| 记录保留期（`retention_days`） | `30` 天 | 持久化于数据目录 `track-requests.json`，重启不丢失；超期查询返回 `410 EXPIRED` |
| 每用户限流 | `60` 次/分钟 | 超限返回 `429 RATE_LIMITED` 并附带 `Retry-After`（秒）响应头 |
| 平台归一化映射 | `wy`→`netease`, `tx`→`qqmusic`, `kg`→`kugou`, `kw`→`kuwo`, `qs`→`qishui`, `am`→`applemusic`, `qobuz`→`qobuz` | ID 统一保留为字符串 |

### 2.3 校验个人订阅令牌：`GET /v1/open/track-requests/me`

```bash
curl -s -H "Authorization: Bearer $PERSONAL_TOKEN" \
  https://musicops.example.com/v1/open/track-requests/me
```

响应（`200 OK`）：

```json
{
  "ok": true,
  "user": { "user_id": "tg_1001", "username": "alice", "display_name": "Alice" },
  "user_id": "tg_1001",
  "username": "alice",
  "scopes": ["track_requests:read", "track_requests:write"],
  "max_batch_size": 50,
  "poll_interval_seconds": 5,
  "retention_days": 30,
  "rate_limit": { "requests_per_minute": 60 },
  "supported_platforms": [
    { "code": "netease", "aliases": ["wy", "netease"] },
    { "code": "qqmusic", "aliases": ["tx", "qqmusic"] },
    { "code": "kugou", "aliases": ["kg", "kugou"] },
    { "code": "kuwo", "aliases": ["kw", "kuwo"] },
    { "code": "qishui", "aliases": ["qs", "qishui"] },
    { "code": "applemusic", "aliases": ["am", "applemusic"] },
    { "code": "qobuz", "aliases": ["qobuz"] }
  ]
}
```

### 2.4 提交单曲或批量缺曲请求：`POST /v1/open/track-requests`

- 需具备 `track_requests:write` 权限。
- 强烈建议携带 `Idempotency-Key: <本次提交唯一值>` 请求头：同一用户使用相同幂等键重试时，直接返回原批次结果（`HTTP 200 OK`，`idempotent_replay: true`），绝不重复入队。
- `origin` 支持 `now_playing`（默认，播放中一键订阅）与 `playlist_import`（歌单缺曲批量补全）。
- 单项校验：`title` 必填；`artist` / `artists[]` 至少非空其一，或提供有效 `source.platform` + `source.id`。某一项信息不全仅该项返回 `rejected`，**不阻塞**同批其他有效曲目。
- 版本保护：保留 `title` 中的原始版本后缀（如 `Live`、`Remix`、`Acoustic`、`翻唱` 等），避免录音室版与现场/翻唱版串版误判。

```bash
curl -s -X POST \
  -H "Authorization: Bearer $PERSONAL_TOKEN" \
  -H "Idempotency-Key: import-20261229-001" \
  -H "Content-Type: application/json" \
  -d '{
    "origin": "playlist_import",
    "items": [
      {
        "client_item_id": "row-1",
        "title": "海阔天空",
        "artist": "Beyond",
        "album": "华纳超极品音色系列",
        "duration_ms": 239560,
        "source": { "platform": "wy", "id": "1357374736" },
        "exact_version": true
      }
    ]
  }' https://musicops.example.com/v1/open/track-requests
```

响应（首次受理 `202 Accepted`；幂等重放 `200 OK` 且 `idempotent_replay: true`）：

```json
{
  "ok": true,
  "batch_id": "trb_8f9a1c2d3e4f5a6b",
  "receipt_token": "trrcpt_...",
  "origin": "playlist_import",
  "idempotent_replay": false,
  "poll_interval_seconds": 5,
  "expires_at": "2027-01-28T09:22:35Z",
  "summary": {
    "total": 1,
    "accepted": 1,
    "already_in_library": 0,
    "in_progress": 0,
    "rejected": 0
  },
  "items": [
    {
      "client_item_id": "row-1",
      "request_id": "trq_1a2b3c4d5e6f7a8b",
      "job_id": "trjob-9c8d7e6f5a4b3c2d",
      "title": "海阔天空",
      "artist": "Beyond",
      "status": "queued",
      "final": false,
      "reused": false,
      "retryable": false
    }
  ]
}
```

> 提交响应 `summary`（**受理态分类**）中的 `accepted`（新受理入队）、`already_in_library`（库内已有）、`in_progress`（复用在途任务，`reused=true`）、`rejected`（入参校验未通过）四个计数**严格互斥**，之和恒等于 `total`；即使已受理条目后续执行失败，幂等重放时仍计入 `accepted`（而非 `rejected`）。批次轮询响应 `GET /v1/open/track-request-batches/{batch_id}` 的 `summary` 则为 **7 态实时状态分布**（`queued`/`processing`/`needs_review`/`imported`/`already_in_library`/`failed`/`rejected`），详见 2.8 节。

### 2.5 查询单曲请求状态：`GET /v1/open/track-requests/{request_id}`

```bash
curl -s -H "Authorization: Bearer $PERSONAL_TOKEN" \
  https://musicops.example.com/v1/open/track-requests/trq_1a2b3c4d5e6f7a8b
```

响应（`200 OK`）：

```json
{
  "ok": true,
  "request_id": "trq_1a2b3c4d5e6f7a8b",
  "batch_id": "trb_8f9a1c2d3e4f5a6b",
  "client_item_id": "row-1",
  "job_id": "trjob-9c8d7e6f5a4b3c2d",
  "title": "海阔天空",
  "artist": "Beyond",
  "album": "华纳超极品音色系列",
  "source": { "platform": "netease", "id": "1357374736" },
  "status": "processing",
  "final": false,
  "reused": false,
  "retryable": false,
  "message": "处理中",
  "created_at": "2026-12-29T09:22:35Z",
  "updated_at": "2026-12-29T09:22:35Z",
  "expires_at": "2027-01-28T09:22:35Z"
}
```

### 2.6 分页查询批次进度：`GET /v1/open/track-request-batches/{batch_id}`

支持 `limit`（默认 `50`，范围 `1..100`）与 `offset`（默认 `0`）：

```bash
curl -s -H "Authorization: Bearer $PERSONAL_TOKEN" \
  'https://musicops.example.com/v1/open/track-request-batches/trb_8f9a1c2d3e4f5a6b?limit=20&offset=0'
```

响应（`200 OK`）：

```json
{
  "ok": true,
  "batch_id": "trb_8f9a1c2d3e4f5a6b",
  "origin": "playlist_import",
  "completed": false,
  "poll_interval_seconds": 5,
  "created_at": "2026-12-29T09:22:35Z",
  "expires_at": "2027-01-28T09:22:35Z",
  "summary": {
    "total": 2,
    "queued": 1,
    "processing": 0,
    "needs_review": 0,
    "imported": 0,
    "already_in_library": 1,
    "failed": 0,
    "rejected": 0
  },
  "items": [],
  "limit": 20,
  "offset": 0,
  "has_more": false,
  "next_offset": null
}
```

### 2.7 单项重试：`POST /v1/open/track-requests/{request_id}/retry`

仅允许对本人且当前状态为 `failed` 且 `retryable: true` 的单项重新入队（不重跑整批）：

```bash
curl -s -X POST -H "Authorization: Bearer $PERSONAL_TOKEN" \
  https://musicops.example.com/v1/open/track-requests/trq_1a2b3c4d5e6f7a8b/retry
```

响应（`202 Accepted`）：

```json
{
  "ok": true,
  "request_id": "trq_1a2b3c4d5e6f7a8b",
  "batch_id": "trb_8f9a1c2d3e4f5a6b",
  "job_id": "trjob-newjobid12345678",
  "previous_job_id": "trjob-9c8d7e6f5a4b3c2d",
  "status": "queued",
  "final": false,
  "retryable": false,
  "retry_count": 1
}
```

### 2.8 状态机与互斥计数说明

批次查询 `summary` 中以下 7 个状态**严格互斥**（总和恒等于 `total`）：

| status | 含义 | 是否终态（`final`） | 允许单项重试（`retryable`） |
| --- | --- | --- | --- |
| `queued` | 已受理并排入任务队列 | 否 | 否 |
| `processing` | 检索、选源、下载、校验或入库处理中 | 否 | 否 |
| `needs_review` | 存在多版本冲突或需在 WebUI/Bot 人工核对 | 否 | 否 |
| `imported` | 已成功下载并写入本地音乐库（媒体服扫描后可见） | 是 | 否 |
| `already_in_library` | 本地曲库已存在同版本音轨，未重复入队 | 是 | 否 |
| `failed` | 执行失败、已取消或已跳过 | 是 | 是（`retryable=true`） |
| `rejected` | 请求项缺必填字段或平台不支持，未入队 | 是 | 否 |

## 3. 错误码

| code | HTTP | 含义 | 处理 |
| --- | --- | --- | --- |
| `AUTH_REQUIRED` | 401 | 没有凭据或凭据错误 | 补 `Authorization: Bearer`、`X-API-Key` 或 Basic |
| `FORBIDDEN_SCOPE` | 403 | 个人令牌缺少所需 scope（例如只读统计令牌调用订阅接口） | 通过 Telegram Bot 签发对应权限的个人订阅令牌 |
| `FORBIDDEN_OWNER` | 403 | 试图查询或重试其他用户的请求/批次 | 仅可访问本人提交的 `request_id` / `batch_id` |
| `INVALID_REQUEST` | 400 | 字段不合法；可能带 `field` | 按 `field` 修正 |
| `BATCH_TOO_LARGE` | 400 | 单批曲目数超过 50 | 按 `max_batch_size` 分批提交 |
| `WORKFLOW_REJECTED` | 409 | 当前阶段不能执行该动作 | 先查任务状态 |
| `RETRY_NOT_ALLOWED` | 409 | 当前请求不是 `failed` 且 `retryable=true` 状态 | 不可重试 |
| `NOT_FOUND` | 404 | 没有这个任务/请求/批次/文件 | — |
| `EXPIRED` | 410 | 请求或批次已超过 30 天保留期 | 如仍需入库可重新提交 |
| `RATE_LIMITED` | 429 | 触发每用户每分钟限流 | 按 `Retry-After` 响应头等待后重试 |
| `TOKEN_NOT_SETTLED` | 409 | 令牌状态不允许下载 | 去令牌页核对，或等 30 分钟到期 |
| `NO_TORRENT_RECEIPT` | 409 | 这条任务没有保存的种子 | 重新检索 |
| `CATALOG_UNAVAILABLE` | 502 | 目录查询失败 | 稍后重试 |
| `PLAYLIST_UNAVAILABLE` | 502 | 歌单平台不可用 | 检查平台与名单 ID |

## 4. 行为约定

- 所有接口都是**显式动作**：解析不下载，检索不下载，下载不扣第二次令牌，入库不删源文件。
- 同一资源最多一次 `usetoken`；令牌待核对（`REQUEST_UNKNOWN`/`EXPIRED`）仍可下载，因为下载只读已保存的种子。
- 未确认身份不会擅自读站点；凭据类的错误不会把密码写进响应或日志。
- `POST` 请求体上限 1 MiB；路径参数只接受库内路径，拒绝 `..` 与符号链接。

## 5. 变更策略

`/v1/open/*` 的字段名与错误码只增不改；删除或改名会先在新版本里保留一段时间的旧别名。页面用的 `/v1/*` 不在此承诺内。
