MusicOps 1.1.51

- **修复调度器暂停/恢复看门狗边界竞态与跨平台测试稳定性**：`Execution.Checkpoint` 在暂停唤醒与返回前刷新活动心跳，看门狗同步识别 `PauseRequested` 状态，防止 Windows 等高抖动环境下刚恢复的任务在极短窗口内被误判空闲超时；为 Linux 歌单同步测试补齐 `MUSICOPS_VAULT_KEY_FILE` 临时密钥路径。
- 包含 1.1.50 全部改动：Plex 歌单同步 HTTP 400 修复、阻止内部榜单/补单误建歌单、个人点歌与开放封面修复、`/tmp` 写满封堵与曲库/WebUI 加固。

MusicOps 1.1.50

- **修复 Plex 歌单同步必报 HTTP 400 (`access blocked`)**：`PlexSyncPlaylist` 调整为先搜索匹配曲目再创建歌单，`POST /playlists` 必带首曲 `uri=server://<machineIdentifier>/com.plexapp.plugins.library/library/metadata/<ratingKey>`（支持 `/identity` 回退并统一编码），避免空 `uri` 触发 Plex 400 与大歌单 URL 超长，剩余曲目按序追加且不重复首曲。
- **阻止内部榜单与缺失补单任务误同步为 Navidrome / Plex 歌单**：`syncPlaylistToMusicServers` 入口新增 `shouldSkipMusicServerPlaylistSync` 过滤，跳过 `sub-applemusic-charts-*`、`applemusic-charts-*`、`apple-music-*`、`tg-pl-*`、`fix-*`、`trjob-*`、`trbatch-*` 及热榜缺失补单（含 `缺失补单`、`[applemus-`、`[netease-` 或 `YYYY-MM-DD-` 开头且含 `netease-`/`apple`）等非用户歌单批次，避免在音乐服务器中自动生成散碎专辑名歌单；普通用户歌单订阅（`netease-*`、`applemusic-pl-*`、`qq-*`、`spotify-*` 等）继续按原设计正常同步。
- **修复个人点歌、开放封面与调度并发阻塞缺陷**：`POST /v1/open/track-requests` 增加 `source.id` 校验/归一化、UTF-8 500 字节标签截断、永久参数错直接落盘 `failed` 终止 30 秒死循环重试、响应 `items` 补齐 `title`/`artist`、修复幂等重放误计 `rejected` 并复用批次曲库快照；放行持 `listening:read` 的个人 Bearer 令牌访问 `/v1/media/artwork/{key}`，区分令牌签发 400/409/500 错误码并按 `UnixNano()` 对齐听歌历史游标；修复看门狗暂停竞态与 `ErrStale` 健康态污染、拆分 `claimFair` 通道锁并原子化 `RecoverInterrupted` 退避。
- **封堵 `/tmp` 写满缺口与曲库/WebUI 稳定性加固**：Hi-Res FLAC 帧校验改 `ffmpeg pipe:0` 内存流且继承调用方 `ctx`，网易云频谱分析临时文件迁入受管目录，`docker/entrypoint.sh` 配置持久 `TMPDIR` 并启动清理残留；`GET /v1/jobs?roots=1` 遇孤儿子任务优雅回退且兼容 `cursor` 游标；`audio_cache` 后台刷新纳入生命周期管理；批量刮削改流式读取 FLAC 封面防 OOM、WAV 转 FLAC 同步执行后置刮削、歌词回填接入目录过滤与实例状态、支持 `[00:00.00]` 双语译文；WebUI 轮询严格校验响应状态并在切页清理定时器。
- **回归测试**：新增 `playlists_test` 真实 Plex 400 契约测试及 `listening`/`scheduler`/`workflow`/`app` 全套回归测试，`go vet ./...`、`go test -race` 与全量 `go test ./...` 通过。

MusicOps 1.1.49

- **修复 Apple 榜单补单超时与热点接口阻塞**：`/v1/subscriptions/applemusic-charts/run` 不再因复用替换任务而全量扫描 22 万条工作流根索引，改为维护增量替换索引并在未命中时按 `(base, revision, attempt)` 有界点查候选；歌单/榜单曲库索引在发布后不再重新全量读取 10.5 万条库记录与巨型扫描缓存，改为监听已提交的 `library/album-audio/` 变更做增量合并、删除/别名等场景才回退全量重建，并将扫描元数据缓存于内存；`/v1/jobs?live=1` 对 running/recovery/queued/paused 统一施加 600 条任务扫描预算与总量上限，避免大队列下 30 秒级超时。
- **解除榜单 p2 任务在所有执行通道的饿死**：调度器加权轮转认领从 aux 扩展到 identify / publish / transcode / aux / download 全部通道，p2 榜单任务不再被历史 p1 大积压长期压住，同时保留未列优先级回退。
- **回归测试**：新增增量歌单缓存（关闭数据库后仍能合并新发布记录）与全通道 p2 抢占总测试；`go vet ./...`、`internal/audiorelease`、`internal/scheduler`、`internal/taskrepo`、`internal/workflow`、`internal/app` 全量测试通过。

MusicOps 1.1.48

- **流媒体回退层酷狗降权至末位**：两条网易云备用流媒体恢复路径（`recoverNeteaseFromSecondaryStreams` 与 `recoverNeteaseByTitleDuration`）统一源顺序为 `qqmusic -> kuwo -> kugou`（新增共享顺序表 `neteaseSecondaryStreamSources`），QQ 音乐/酷我优先，酷狗仅在末位兜底——针对 kugou-lossy 错版批次降低再次引入错版的风险。无损主源优先级不变：Qobuz（启用时）/ Apple Music ALAC 优先，`downloadpolicy` 主回退链（qobuz → applemusic → tidal → qqmusic → netease → …）本就不含酷狗。新增顺序断言回归测试。
- 包含 1.1.47 全部修复：自动维护缓存阶段防卡死、发布槽位孤儿任务释放与 aux 加权轮转调度；歌单同步截断保护（`musicservers` 匹配退化时拒绝重写截断远端完整歌单）。

MusicOps 1.1.47

- **修复曲库自动维护 `phase=cache` 长时间卡死**：自动回收已发布缓存时不再逐条回查库记录/逐文件 stat，改索引大小快照预过滤；为已入库缓存校验增加 512 MiB 哈希预算、上下文取消与进度心跳；隔离区回收读取历史订阅清单加 5 秒预算，超时安全跳过可选的隔离区清理，不再阻塞后续刮削、去重与升级。生产缓存额度提升至 512 GiB，缓存阶段通过后继续进入 scrape。
- **修复已完成工作流遗留发布任务占死 publish 槽位**：孤儿任务恢复在 `Interrupt` 返回 `ErrStale` 且工作流已终结/已切换活动任务时，通过 `AbandonOwned` 安全释放历史运行中任务，不再让单个旧任务永久占住唯一发布并发。
- **解除 aux 通道高优先级历史积压对榜单/订阅的饿死**：新增 `ClaimPriority` 与 aux 加权轮转调度（p1/p2/p5 各 2 份、p10/p50 各 1 份），保留未列优先级回退，p1 旧补专积压不再独占 4 个 aux 槽位，榜单与订阅可持续出队。
- **回归测试**：新增缓存哈希预算/取消/进度测试、孤儿任务释放测试、优先级分层认领与 aux 轮转调度测试；`go vet` 与相关包 `go test` 通过。

MusicOps 1.1.45

- 整理散曲时遇到双份歌词或目标歌词冲突会保留原件并提示；整张专辑整理失败时先恢复文件，再逐条核验库记录回滚。
- WAV 回收先写入并同步恢复凭据，写入失败时保留源文件；崩溃遗留的空凭据会在确认目标音频缺失后自动清理并复用，已存在回收目标时改用时间戳文件名。
- 单曲提交和重试先保存请求与待入队任务，重启后按同一任务 ID 恢复；判重仅核验匹配的音频，文件移走后不再误报已入库；过期仍待启动的记录自动清除待启动标记，后台恢复退出时复位恢复状态；保存失败重放测试跨平台运行。
- 合集回退测试不再访问外部封面服务，超时诊断包含工作流和任务阶段。

MusicOps 1.1.44

- **修复历史榜单/订阅任务下游优先级丢失（P0）**：旧版未持久化 `priority` 的榜单/订阅任务下游会回退为默认 10。`workflow.EffectivePriority` 现在按不可变 `BatchID/JobID` 识别历史 `sub-applemusic-charts-*`（priority=2）、普通 `sub-*` 订阅（priority=5）与 `trjob-*` 单曲请求（priority=1）；所有阶段子任务（search/process/download/publish）创建时显式继承并持久化父优先级；订阅与榜单入队复用旧任务时若 `Priority<=0` 或高于目标值，自动创建目标优先级替换任务族并取消旧族；播放列表入队复用同样按有效优先级升级。
- **修复 Apple Music wrapper `worker_io_error` 锁死登录**：`worker_io_error` 返回明确提示；内置 wrapper 登录遇 `worker_io_error/worker_busy/worker_timeout/worker_unavailable` 时自动重启内置 wrapper 并重试一次，避免单个卡死 worker 让后续登录持续 `worker_busy`。
- **回归测试**：新增历史榜单/订阅/单曲优先级推断与 `identify->search` 下游继承测试；`go vet ./...` 与 `go test -race` 定向包通过。

MusicOps 1.1.43

- **修复恢复流水线时被 15 万历史队列同步核对阻塞（P0）**：`POST /v1/control {"action":"resume"}` 的 `ReconcileQueuedSuperseded` 全量扫描改为 4 秒时间预算的 `ReconcileQueuedSupersededContext` 最佳努力核对（超时忽略并继续恢复），不再让 HTTP 请求和流水线停等数十分钟；调度器 `BeforeExecute/ReconcileClaimedSuperseded` 继续在每次认领前拦截失效 queued 任务。
- **包含 1.1.42 / 1.1.41 修复**：启动后台旧重试规范化与 queued 一致性核对分别限 2 秒 / 4 秒预算；音频缓存热路径只解析活跃引用、queued 保护扫描限制 2000 行 / 2 秒；订阅歌单增量同步 priority=5 替换历史低优先级任务族并取消旧任务族；调度器 15 分钟无心跳看门狗与重排退避；Qobuz 请求节流与 403/429 冷却。

MusicOps 1.1.42

- **限制启动后台历史队列核对的时间预算（P0 续修）**：`normalizeLegacyRetrySchedules` 与 `reconcileSupersededQueuedTasks` 在 15 万 queued 队列上逐行点查工作流任务会连续读取数十 GB、拖慢所有下载和订阅检查。现分别限制为 2 秒 / 4 秒时间预算（感知 ctx 取消）后让路，剩余历史行保持原样、不删除任何有效任务；启动后台任务不再持续压垮机械盘 I/O。
- **保留 1.1.41 全部修复**：热路径只解析活跃缓存引用、queued 保护扫描 2000 行 / 2 秒上限、订阅增量 priority=5 替换任务族、调度空闲看门狗、Qobuz 节流与 403/429 冷却。

MusicOps 1.1.41

- **修复 1.1.40 在 15 万历史队列上的缓存引用扫描阻塞（P0 热修）**：热路径 `reserveAudioCacheContext` / 下载缓存预留改为只解析实时活跃状态引用（`running` / `paused` / `blocked` / `recovery_required`），不再因维护性保护扫描 queued 历史队列；维护清理的 queued 保护扫描限制为最多 2000 行 / 2 秒，并保持先 queued 后活跃的快照顺序消除 queued→running 状态迁移竞态；`queued` 引用继续跨 worker 共享 2 分钟 TTL 缓存与后台刷新。确保 15 万历史队列下 8 个 worker 槽位持续流动，不再出现 55 分钟级卡死。
- **订阅歌单增量同步加固（包含 1.1.40 修复）**：订阅任务复用校验优先级，历史 priority=10 遗留任务在增量同步时自动生成 priority=5 替换任务族并取消旧任务族，避免新增曲目被 15 万历史队列饿死；Apple Music 榜单 priority=2、单曲点歌 priority=1；保留已见缺失曲目 6 小时冷却语义。
- **验证**：`go vet ./...` 通过，`go test -race` 修改包与 `internal/app` 定向测试通过，CI race / ubuntu / macOS / Windows / Linux amd64 全部绿灯；1.1.41 生产镜像 `wsdbb72/muiscops:1.1.41` 与桌面 Release 同步发布。

MusicOps 1.1.40

- **修复全部 worker 槽位被音频缓存引用扫描永久占满（P0）**：根因是 `activeAudioCacheReferences` 在每次 `reserveAudioCache` 写入暂存音频前同步遍历 `queued` 等全部状态任务（15 万条历史队列）并对每个唯一工作流任务逐条点查，导致 `search_applemusic` / `netease_album` 等 8 个执行线程长时间卡在 Pebble 读放大与块设备等待中，且不响应取消。现在活跃状态（`running` / `paused` / `blocked` / `recovery_required`）保持实时扫描，`queued` 引用改为跨 worker 共享缓存（2 分钟 TTL、后台刷新）且不再逐条点查工作流任务；回收引用解析延迟到真正需要删除文件时才执行，并支持 `context.Context` 取消；执行器内的缓存预留统一传入任务上下文，消除 55+ 分钟卡死与槽位饥饿。
- **调度器新增无心跳执行看门狗与安全回收**：`scheduler.Config` 增加默认 15 分钟 `TaskIdleTimeout` 与 15 秒巡检的 `WatchdogInterval`；执行期间 `Checkpoint` 心跳刷新最近活动时间，超时取消该任务上下文并释放 worker 槽位；暂停中的任务不会误杀；新增 `WorkflowHooks.Timeout` 安全结算钩子，默认先中断为待核对，应用层对可安全重放的检索/下载/网易云回退任务自动重排并附 2 分钟退避，避免全部槽位再次被永久占满。
- **Qobuz 请求节流与 403 退避保护**：`internal/qobuz` 增加默认 120ms 请求间隔与 403 失效后 10 分钟、429 后 60 秒的冷却窗口；冷却期间快速返回 `ErrRateLimited` 不再触网，不做任何验证码/Cloudflare 绕过，线上 Qobuz 仍保持禁用。
- **订阅歌单增量同步优先出队与手动刷新修复**：复用既有订阅任务族时校验任务优先级；历史低优先级（priority=10）遗留任务在增量同步发现新歌时自动生成替换任务族（priority=5）并安全取消旧任务族，避免新增曲目被 15 万历史队列饿死。
- **测试与验证**：新增调度器空闲超时回收与超时钩子测试、缓存引用跳过 `queued` 大队列与上下文取消测试、Qobuz 403 冷却测试；`go vet ./...` 通过，`go test -race ./internal/scheduler ./internal/qobuz ./internal/workflow ./internal/taskrepo` 全绿，`internal/app` 定向 `-race` 与 CI 全量 `-race` 验证。

MusicOps 1.1.39

- **修复启动阶段 `task_recovery` 阻塞 `scheduler_start`（P0）**：启动时仅同步恢复少量 `running` / `recovery_required` / `interrupted` 任务，秒级进入 `scheduler_start`；大队列 `queued` 历史重试规范化与失效排队清理改为在 `scheduler_start` 之后由生命周期管理的低优先级后台任务分批限速执行，每页休眠并感知 `ctx.Done()`，`Close()` 可立即优雅退出且不与 `runner.Stop()` 竞争。补充大队列快速启动与取消的 `-race` 测试。
- **任务优先级分级出队（P1）**：工作流默认优先级调整为 10；用户单曲点歌 / Open API 单曲请求为 1，Apple Music 榜单订阅、榜单导入与热歌榜为 2，普通用户订阅歌单增量同步与交互式媒体入库为 5，历史批量回填保持默认 10。`/v1/playlists/fetch` 与 `/v1/playlists/enqueue` 支持可选 `priority`，并按 `task-index` 数值升序优先出队；补充 taskrepo 出队顺序、工作流默认优先级与榜单优先级测试。
- **Apple Music 榜单运行接口契约对齐**：`POST /v1/subscriptions/applemusic-charts/run` 支持可选 `limit` / `chart_limit` 临时限制本次抓取数量（不改写订阅持久化配置），响应返回 `playlist_id` 与 `name`，并对非法负数限制返回明确 `INVALID_REQUEST`；配合服务端脚本先保存订阅再以合法 `playlist_id` 运行。
- **验证**：`go vet ./...` 通过；`go test -race ./internal/workflow ./internal/taskrepo ./internal/scheduler` 通过，`internal/app` 除本机缺少 ffmpeg 的既有转码测试外全量通过。

MusicOps 1.1.36

- **第三方播放器个人订阅开放接口与排行榜安全/一致性加固（全量审阅 P2 & 关键 P3 修复）**：
  - **尊重全局 `StreamingEnabled` 开关**：`enqueueSingleTrackRequest` 在 `loadDownloadSettings()` 成功时直接按 `settings.StreamingEnabled` 赋值，不再在关闭流媒体下载时强行保持 `true`。
  - **修复带曲目编号归档路径查重漏判**：`isTrackAlreadyInLibrary` 复用 `trackPathOf(e.File)` 剥离 `01 - ` / `01. ` 等前置曲目编号，避免已入库的 Live/Remix 或 `exact_version=true` 曲目漏判重复入队。
  - **消除持全局锁线性性能退化**：`openCreateTrackRequests` 将只读的 `isTrackAlreadyInLibrary` 预检移出 `store.mu` 锁临界区（并保留幂等快路径与锁内双检）；构建在途去重索引时跳过已落盘终态，观测到记录进入终态时回写 `rec.Status` 并随 `saveLocked` 一并持久化。
  - **幂等重放汇总口径一致**：`buildCreateResponseForBatch` 显式处理 `trackStatusFailed`，使 `ENQUEUE_FAILED` 幂等重放与首次响应计入一致的 `rejected` 字段，不再误计入 `accepted`。
  - **输入边界、重试上限与重定向白名单加固**：`POST /v1/open/track-requests` 增加 `title`/`artist`/`album` 300 字符上限、`artists` 32 项上限与 `cover_url` 仅允许 `http://`/`https://` 校验；`POST /v1/open/track-requests/{request_id}/retry` 增加 `RetryCount` 上限（10 次，超限返回 `409 RETRY_LIMIT_EXCEEDED`）；`fetchAppleMusicTopSongs` 附加 `appleMusicChartRedirectCheck` 重定向白名单校验。
- **回归测试**：补充上述全部修复点的单元测试（`track_requests_test.go`、`applemusic_charts_test.go`），`go vet ./...` 与 `go test -race -count=3` 全绿。

MusicOps 1.1.35

- **实现第三方播放器个人订阅开放接口（Issue #36 / #37）**：
  - **个人令牌 Scope 隔离（向后兼容）**：在 `listening` 令牌模型与管理端签发接口（`POST /v1/open/listening/tokens`）中支持可选 `scopes` 字段（`listening:read`、`track_requests:read`、`track_requests:write`）；旧版无 `scopes` 字段的只读统计令牌默认等价于 `["listening:read"]`，禁止调用 `/v1/open/track-requests*` 接口（返回 `403 FORBIDDEN_SCOPE`）。同一用户可共存独立的只读统计令牌与播放器订阅令牌，并支持按槽位（`?slot=track_requests`）或全量吊销。
  - **新增 5 个第三方播放器开放接口**（严格走个人 Bearer 令牌 + `scope` 校验 + 每用户限流 `429 RATE_LIMITED` + `Retry-After`，绕过管理 BasicAuth）：
    - `GET /v1/open/track-requests/me`：校验个人订阅令牌，返回脱敏用户信息、`scopes`、`max_batch_size`（50）、`poll_interval_seconds`（5）、`retention_days`（30）与归一化支持平台清单（`wy`/`netease`、`tx`/`qqmusic`、`kg`/`kugou`、`kw`/`kuwo`、`qs`/`qishui`、`am`/`applemusic`、`qobuz`）。
    - `POST /v1/open/track-requests`：支持 `Idempotency-Key` 幂等防重（重放返回 `200` + `idempotent_replay: true`）、单曲/批量缺曲异步受理（`202 Accepted` + 随机 `receipt_token` + 严格互斥汇总 `accepted`/`already_in_library`/`in_progress`/`rejected`）、保留版本后缀防 Live/翻唱串版、本地曲库/归档查重、在途指纹去重（`reused: true`）以及部分无效项不阻塞整批。
    - `GET /v1/open/track-requests/{request_id}`：实时映射底层工作流状态为标准态（`queued`/`processing`/`needs_review`/`imported`/`already_in_library`/`failed`/`rejected`），支持归属隔离（`403 FORBIDDEN_OWNER`）、`404 NOT_FOUND`、`410 EXPIRED` 与 `receipt_token` 凭证校验。
    - `GET /v1/open/track-request-batches/{batch_id}`：支持 `limit`/`offset` 分页查询整批进度与 7 态严格互斥汇总。
    - `POST /v1/open/track-requests/{request_id}/retry`：仅允许本人对 `failed` 且 `retryable: true` 的单项重新入队并返回新 `job_id`。
  - **持久化与保留期**：批次与请求记录原子持久化至状态目录 `track-requests.json`（0600 权限，重启不丢失），保留 30 天，超期查询返回 `410 EXPIRED`。
- **文档与测试**：更新 `native/core/docs/open-api.md` 与 `GET /v1/openapi.json` / `GET /v1/open/info`；新增 `internal/listening/scopes_test.go` 与 `internal/app/track_requests_test.go`，`go vet ./...` 与 `go test -race` 全绿。

MusicOps 1.1.34

- **修复 Issue #34 全部 8 项缺陷**：
  - 非网易云多曲歌单订阅（`queueSubscriptionAlbum`）改用 SHA-256 前 8 字节十六进制 ASCII 摘要生成 `SubjectID`（`playlist:album:<hash>:<count>`），避免含空格或中日韩文触发 `ErrInvalidRequest` 导致任务卡死在 `recovery_required`。
  - 修复 `listening.EventStore.History` 单边日期范围过滤（仅传 `from` 或仅传 `to`），拆分为两个独立边界判断。
  - Web UI `appJS` 顶部显式声明 `var libraryAutomation = null;`，避免自动化接口失败时抛出 `ReferenceError` 导致概览/曲库页面崩溃。
  - macOS `vault` 启用 `MUSICOPS_VAULT_KEY_FILE` 时对齐 `protect_linux.go` 安全实现：仅在 `os.ErrNotExist` 时加锁原子创建 32 字节密钥文件，严格校验 `rand.Read`/写盘错误与长度 `== 32`，拒绝符号链接、相对路径与宽权限文件，防止越界 Panic 与覆写主密钥。
  - 修复 Web UI 任务页「待核对」筛选死分支：`(reqView === "tasks" && taskFilter === "review")` 时请求 `/v1/jobs?review=1&counts=1`，切换待核对筛选按钮时重置分页并触发 `load()`，统一分页游标体系。
  - `POST /v1/audio/incoming` 与歌单 multipart 上传在 `ParseMultipartForm` 成功后立即 `defer r.MultipartForm.RemoveAll()`，避免大文件上传泄漏临时文件。
  - `POST /api/applemusic/wrapper/login/verify` 状态白名单补充 `LoginStateAwaitingTwoFactor`。
  - Windows 更新交接脚本等待列表更新为 `@('MusicOps.exe','musicops-core.exe','apple-music-wrapper.exe','MusicOps-worker.exe')`。
- **修复 Issue #35 全部 8 项加固与一致性问题**：
  - `listening.Service.{Me,Days,History}` 直接使用 `profile, ok := s.guard(w, r, bearerToken(r))`，不再丢弃已鉴权的 `Profile`。
  - 定义 `listening.ErrInvalidCursor` 哨兵错误：`History` 仅对非法游标返回 `400 INVALID_REQUEST`，存储/上游异常返回 `503 UPSTREAM_UNAVAILABLE`。
  - 将 `listeningMu` 与 `listeningSvc` 下沉为 `App` 实例字段，消除进程级全局单例导致的跨实例目录/令牌串扰与旧实例滞留。
  - `listening.EventStore.History` 将 `play_id` 的 `TrimSpace` 与 `UnixNano` 回退计算提前到游标过滤之前，防止空 `play_id` 翻页重复或 `limit=1` 死循环。
  - `listening/upstream.go` 的 `isPrivateHost` 改用 `netip.ParseAddr` 严格校验 `IsLoopback() || IsPrivate()`，并设置 `CheckRedirect` 返回 `http.ErrUseLastResponse` 禁止重定向。
  - `sameOriginMutationAllowed` 改为仅当 `X-API-Key` 通过 `MUSICOPS_API_KEY` 常量时间校验时豁免同源检查，移除未使用的 `X-MusicOps-Key`。
  - `applyAppleMusicCookieContent` 返回真实 `subscriptionActive`，`POST /api/applemusic/cookies/refresh` 如实输出 `subscription_active`。
  - `desktop.CoreHandle` 持有 `stdinW` 并提供幂等 `Close()` 方法，`EnsureCore` 保留管道引用防止 GC 提前关闭 `--parent-pipe` 致核心意外退出。
- **跨仓契约增强**：`POST /v1/playlists/fetch` 支持请求体可选字段 `include_tracks: true`，为真时在响应中返回 `tracks` 数组（含 `title`、`artist`、`album`、`duration_ms` 等字段），默认 `false` 保持向后兼容。
- **回归测试**：新增 `internal/listening/issues34_35_test.go`、`internal/vault/protect_darwin_test.go`、`internal/updater/handoff_test.go`、`internal/desktop/handle_close_test.go`、`internal/app/issues34_35_test.go`；`go vet ./...` 与 `go test -race` 全绿。

MusicOps 1.1.33

- **AI 翻译前优先复用 LrcApi / 网易云现成中文译文**：对需要中文翻译的非中文歌曲，按顺序查询已配置 LrcApi 的候选双语歌词与网易云 `tlyric` 双语歌词，通过校验后直接合并到本地时间轴并保留结尾署名 `- Presented by : MusicOps -`，跳过 AI 翻译；纯音乐仍严格保持 `纯音乐,敬请欣赏` 与署名两行。
- **严格版本校验防串版**：校验归一化歌名/歌手匹配、曲目时长容差（±3 秒）、Live / Remix / Acoustic / TV Size / Short Ver. / Instrumental / 翻唱等版本修饰词与专辑版本一致性，以及远端原词与本地歌词的时间轴和文本相似度；现成译文还需包含有效中文译文，任一校验失败即回退原 AI 模型翻译。
- **回归测试**：新增 `lyrics_translation_source_test.go` 覆盖 LrcApi / 网易云命中跳过 AI、Live vs Studio、专辑 Live、Remix / TV Size / Acoustic / Instrumental、时长差过大、原词文本/时间轴不匹配、无译文/非中文译文回退 AI 以及纯音乐两行模板；`go vet ./...` 与定向 `go test -race ./internal/app -run 'TestPreTranslatedLyrics|TestTranslate|TestAITranslate|TestArtwork|TestInstrumental|TestFetchLRCLIB|TestFetchArtworkWithDuration'` 通过。

MusicOps 1.1.32

- **修复日文/中文曲名证据主体 ID 导致任务卡死**：Apple Music 排行榜曲目此前把 `textnorm.Fold` 后的日文/中文艺人与曲名直接拼入 `applemusic:track:<albumID>:<folded>` 证据 `SubjectID`，不满足工作流 ASCII 校验，`Complete` 以 invalid data request 拒绝后任务停在 recovery_required，日区两榜大量曲目永远无法入库；改为 `applemusic:track:<albumID>:<sha256 前 8 字节十六进制>`（专辑级为 `applemusic:album:<albumID>`，无专辑 ID 时按艺人/专辑/曲名摘要），榜单任务可在不泄露原文的情况下通过校验并继续下载。
- **版本说明**：1.1.31 仅以 Docker 镜像形式存在（未发布桌面 Release），本版本包含 1.1.31 全部修复并作为首个含排行榜路由修复的公开完整版本；生产服务器自本版本起执行日区两榜实机验证。
- **回归测试**：更新排行路由测试断言 SubjectID 为 ASCII 摘要；`go vet ./...` 通过，定向 `go test -race ./internal/app -run TestAppleMusicChart|TestSongsChart|TestDownloadPolicy` 通过。

MusicOps 1.1.31

- **修复 Apple Music 美/日区排行榜入库过少与下载路由**：榜单条目不再仅以专辑名整专入队，改为按榜单地区用 iTunes Lookup 逐专辑反查曲目列表并按曲目入队（避免 entity=song 单次 200 条截断）；每条曲目生成已确认且符合工作流 ASCII 校验的 `applemusic:track:<albumID>:<hash>` 身份与“艺人 + 曲名”检索词，已见但未入库的专辑采用 24 小时冷却并兼容旧版本遗留行自动补排。
- **严格三级下载回退**：排行榜曲目统一走 `Qobuz 优先（任一规格命中即不再探测 AM）→ Apple Music gamdl → 流媒体（网易云/四站/内置引擎）`；修正 `ExplicitFallback` 仅接受 `PlaylistTrack == ExpectedTitle` 导致图表曲目无法回退流媒体的缺陷；默认来源规范顺序调整为 qobuz、applemusic、tidal。
- **日文查词归一化加固**：Qobuz 与内置流媒体引擎搜索新增 NFKC 归一化（全角英文、半角片假名、组合字符）及“曲名 + 艺人 / 纯曲名”变体；引擎仅在首个检索词零结果时继续尝试后续变体。
- **回归测试**：新增排行曲目逐专辑反查不截断、日文 NFKC 查词、Qobuz→AM→流媒体报道顺序与回退单测；`go vet ./...` 通过，定向 `go test -race` 通过。

MusicOps 1.1.30

- **修复 Apple Music 专辑榜旧域名 301 回归**：`applemusic_charts.go` 的 albums 榜单默认基址与兜底基址由 `https://rss.applemarketingtools.com` 统一改为 `https://rss.marketingtools.apple.com`（与 songs 榜一致），并允许榜单请求重定向到 `rss.marketingtools.apple.com`，其他跨域跳转仍拒绝。
- **回归测试**：新增默认域名与重定向策略单测；`go test -race ./internal/app -run TestAppleMusicChart` 全绿。

MusicOps 1.1.29

- **彻底修复网易云大歌单 1,000 首截断回归**：`neteaseSongDetails` 改为 `POST /api/v3/song/detail`（`application/x-www-form-urlencoded` 表单体 `c=...`），不再把 200 首歌曲 ID 拼到 GET URL 触发网易云网关拒收；批次保持 200 首、并发 worker 调整为 3 降低风控概率；POST 返回 HTTP 400/404/405 或空响应时自动降级为每批 100 首的 `GET /api/v3/song/detail?c=...` 兜底并保持原始顺序。
- **回归测试**：全部网易云详情测试桩统一改用 `r.FormValue("c")`，新增 POST 表单分批拉取 550 首保序不截断测试与 POST 405 自动回退 100 首 GET 兜底测试；`go vet ./...` 通过，`go test -race ./internal/...` 除本机缺 ffmpeg 用例外全部通过，仓库 0 处旧品牌提及。

MusicOps 1.1.28

- **新增 Apple Music 热门歌曲所属专辑榜（Top Songs → 所属整专）**：`POST /v1/subscriptions/applemusic-charts` 新增 `chart_kind`（`albums` 默认 / `songs`）、`limit`（songs 默认 50、可配 10–100）并支持 `daily` 周期；songs 模式读取 `rss.marketingtools.apple.com` 热门歌曲榜，从条目 `url` 提取专辑 ID 去重后按每批 ≤50 个调用 iTunes Lookup 反查精确专辑名与艺人名，未命中或缺少链接时记录日志并回退歌曲自身信息；每张所属专辑以 `TrackOnly=false` + 已确认 `applemusic:album:<id>` 身份整专入队，已入库自动跳过；订阅 ID 保持 `applemusic-charts-{storefront}-{period}`（albums 完全兼容）并新增 `applemusic-charts-{storefront}-songs-{period}`。
- **歌单订阅整专补全持久化**：订阅新增 `album_completion` 字段并在 `POST /v1/subscriptions` 支持设置，开启后每次周期刷新检测到新增曲目时自动按所属整专入队；网易云热歌榜（3778678）等歌单订阅可每日增量整专入库。
- **回归测试**：新增 `applemusic_songs_chart_test.go` 覆盖美/日区 songs 订阅创建持久化、定时调度、已有专辑跳过、同专辑多歌去重、Lookup 50 条分批与精确专辑名、回退、整专身份，以及网易云热歌榜 `album_completion` 周期刷新整专入队；`go vet ./...` 通过，`go test -race ./internal/...` 除本机缺 ffmpeg 用例外全部通过，仓库 0 处旧品牌提及。

MusicOps 1.1.27

- **修复网易云扫码登录实机风控拒绝**：`qr/start` 与 `qr/poll` 改用标准 `weapi`（两轮 AES-128-CBC + RSA-1024）加密请求，携带 `Origin`/`Referer`/Chrome 131+ `User-Agent` 以及 `os=pc; appver=3.0.18.203152; channel=netease` 设备 Cookie；生产服务器实测 `weapi` 与 `eapi` 均可返回 `unikey` 和 `801 等待扫码`，最终采用 `weapi`。
- **会话 Cookie 透传与缓存**：新增按 `unikey` 缓存的临时会话表（互斥锁 + 10 分钟 TTL 自动清理），把 `qr/start` 请求与响应下发的 `NMTID` 等全部设备 Cookie 在 `qr/poll` 时原样携带；`800`/`803`/风控拒绝后自动清理。
- **结构化终态拒绝与 803 合并落盘**：非 800/801/802/803 错误码（如 `8821`/`-462`/`400`）返回 HTTP 200 JSON `{"ok":true,"status":"rejected","code":...,"message":...,"error":...}`，便于下游立即停止轮询；`803` 合并会话与响应全部 `Set-Cookie`（含 `MUSIC_U`/`__csrf`/`NMTID`）并补齐 `os=pc`/`appver=3.0.18.203152` 后加密写入 Vault 并绑定 `playlist-sources["netease"]`。
- **回归测试**：新增 `netease_qr_weapi_test.go` 覆盖 `weapi` 加解密与 `encSecKey` 校验、`qr/start → qr/poll` 透传 `NMTID`、801/802/803/800/风控拒绝、会话 TTL 过期与合并保存；`go vet ./...` 通过，`go test -race ./internal/...` 除本机缺 ffmpeg 用例外全部通过，仓库 0 处旧品牌提及。

MusicOps 1.1.26

- **修复 Native core CI 并发分组互相取消**：`native-core.yml` 原按 `github.event_name == 'workflow_call'` 区分可复用调用，但被调用工作流中的 `github.event_name` 仍是调用方事件（`workflow_dispatch`），导致 desktop-release 复用调用与 `main` 推送共享 `native-core-refs/heads/main` 分组并互相取消；现改用每次运行唯一的 `native-core-<run_id>-<run_attempt>` 分组并关闭取消，两个 CI 工作流恢复稳定通过。
- **完整保留 1.1.25 全部功能**：网易云 `#/` SPA 歌单链接全形态解析；`neteaseSongDetails` 每批 200 首 × 最多 4 并发保序拉取与 3 分钟订阅超时；受鉴权保护的网易云扫码登录 `start/poll`（800/801/802/803，授权后落盘 Vault 与 `playlist-sources`）；共享连接池、`os=pc; appver=8.10.35`、`Set-Cookie` 轮换回写与 `neteaseCookieStatus` 二次复核；批量刮削单坏文件隔离与致命错误保底；侧车 `.lrc`/封面禁符号链接与大小上限；AI 翻译 502/503/504 瞬态短重试；仓库代码、文档与提交信息保持 0 处旧品牌提及。
- **回归与验证**：`go vet ./...` 通过，`go test -race ./...` 除本机 macOS 缺少 ffmpeg 的用例外全部通过；发布工作流安装 ffmpeg 后全矩阵通过。

MusicOps 1.1.25

- **网易云 `#/` SPA 路由歌单链接全形态解析**：`playlistIDFromURL` 在主路径/查询未命中时解析 `#`/`!` 子路由，兼容 `#/playlist?id=...&creatorId=...`、`#/m/playlist`、`#/my/m/music/playlist`、`#/discover/toplist?id=...`、`/playlist/<id>`，并保持 QQ 音乐/酷狗/酷我/咪咕的 `#/` 回退与单曲链接拒绝。
- **网易云大歌单并发加速与订阅超时放宽**：歌单拉取超时由 45 秒放宽至 3 分钟；`neteaseSongDetails` 升级为每批 200 首 + 最多 4 个并发 worker（复用共享连接池、按批次索引保序合并），保留 429 退避与单批失败保留已取曲目并标记 `truncated=true` 语义，`<=200` 首单协程执行。
- **网易云二维码扫码登录与 Cookie 自动保活**：新增受鉴权保护的 `POST /v1/settings/streaming/netease/qr/start` 与 `/qr/poll`，映射 800/801/802/803 状态并在授权后捕获全部 `Set-Cookie`、补齐 `os=pc`/`appver=8.10.35`、加密写入 Vault 并绑定歌单源；`neteaseGet` 复用共享连接池客户端，自动合并轮换的 `MUSIC_U`/`__csrf`/`NMTID`（互斥且不打印明文）；账号状态在首次 `code==200 && profile==nil` 时改用 `/api/nuser/account/get` 二次复核防误判。
- **批量刮削与侧车安全加固**：单个损坏/不可读音频文件隔离不中断整批，并为致命错误保留固定摘要槽位不被跳过项挤掉；读取 `.lrc`/封面侧车统一 `os.Lstat` 拒绝符号链接并限制 `.lrc <= 2 MiB`、封面 `<= 10 MiB`；AI 翻译对 502/503/504 仅短退避重试 1 次，429/鉴权失败立即止损。
- **前序深度修复汇总**：冷启动 O(1) 跳过、大歌手订阅 4m 超时与基线缓存、`.m4a/.ogg` 真实 codec 识别、双语 `.lrc` 侧车与纯音乐两行规范、Navidrome/Plex 歌单防清空与 POST、AI 翻译止损、跨源抗噪与嵌套括号、Apple Music 429 止损、ALAC 防降级、`artistnorm` 简繁一致等全量复核保留。

MusicOps 1.1.24

- **统一 OpenCC 完整繁简归一与 50+ 高频双语艺人别名**：将仓库内置 SHA-256 校验的 OpenCC `TSCharacters.txt` 统一接入 `textnorm.Fold`、`artistnorm` 与 `foldPlaylistMatchText`，彻底消除 Qobuz / Apple Music / 四站 PT 的繁简失配；扩充 50+ 组华语/粤语/日语中英文双名别名表并支持 `LatinAlias` 英文检索回退。
- **修复 Qobuz 艺人匹配误杀并优化 Qobuz / Apple Music 搜索词**：`rankQobuzTracks` 改为分别校验曲目艺人与专辑艺人（保留防翻唱/DJ 护栏并排除 `Various Artists` 等合辑名），彻底消除本名/艺名（如 `Tim Bergling` / `Avicii`）与 OST 曲目误杀；`qobuzSearchQueries` 优先使用剥离宣传括号与 `feat.` 后的干净主标题及英文艺名回退，避免网易云错误专辑名污染检索。
- **流媒体版本比对豁免 Remaster 并剥离影视宣传括号**：`songversion` 新增 `StripPromoAnnotations` 与 `ConflictForStreaming`，自动剥离网易云影视/综艺/游戏/宣传说明括号并豁免 `(Remastered)` 发行版，同时 100% 严格保留 `Live / 伴奏 / Instrumental / 翻唱 / 粤语版 / TV Size / Acoustic` 等防错版护栏。
- **合作歌手与四站 PT 抗噪补强**：流媒体匹配兼容曲名内 `(feat. X)`、安全拆分英文逗号多歌手、非翻唱风险目录在主标题精确+版本无冲突+时长差 ≤3s 时容忍合作歌手不完整；四站 PT `reviewmatch` 补齐多歌手别名匹配、不再因网易云错归合辑而误杀 PT 正规原专辑，并兼容 `open.cd` 繁简/别名与前置 `[年份]`。

MusicOps 1.1.23

- **下载控制与种子归属校验串行化**：`controlDownload` 将全部控制动作（`pause` / `resume` / `recheck` / `delete`）纳入与 `ensureTorrent` 同一把任务锁，根治下载刚启动时并发控制引发的 `OWNERSHIP_FAILED` 竞态。
- **流媒体回退保留瞬态错误类别与取消清理**：`SearchPlan` 持久化 Qobuz / Apple Music 优先检索阶段的 `QobuzClass` / `GamdlClass`，避免限流或网络抖动在 `acquireFallback` 中被覆盖为 `ClassNoResult` 而直接 `skipped`；检索取消或 checkpoint 失败时自动清理已暂存音频文件，杜绝 `incoming/` 残留。
- **简介与翻译缓存加固及淘汰优化**：`descriptionTextCache` 键纳入当前 AI 翻译配置摘要，翻译失败降级英文不再写入 6 小时缓存；`descriptionTextCache` 与 `aiTranslateCache` 满容时先清理已过期条目并批量淘汰最老 10% 条目。
- **刮削容错与准确度细节优化**：非 loopback 环境下主封面服务偶发报错时允许外部封面兜底且不丢弃已抓歌词；`wikipedia.SearchArtistBio` 收紧前缀匹配仅接受括号消歧义标题，避免短艺人名误命中无关词条；Apple Music 官方曲名不再误剥真实数字标题前缀。

MusicOps 1.1.22

- **Qobuz / Apple Music 按序音质降级与同音质优先**：`searchOnce` 严格落地 `Qobuz 24/192 → AM 24/192 → Qobuz 24/96 → AM 24/96 → Qobuz 16/44.1 → AM 16/44.1 → 四站 PT → 流媒体回退`；Qobuz 拿到 `24-bit/192kHz` 时立即短路，低于 `24/192` 时继续比对 Apple Music，仅当 AM 音质严格更高时采用 AM，同音质严格保留 Qobuz 并清理多余暂存文件。
- **Qobuz 检索与下载提速、抗抖动与防降级保护**：修复 `localWorkflowQualityRank` 误将 DSD / 高规格 ALAC / WAV 当作 16/44.1 导致升级任务降级覆盖的缺陷；`tryQobuzStream` 新增元数据剪枝与下载前规格剪枝（不白下低规格 FLAC），仅在命中 `24-bit/192kHz` 时立即停止；`qobuz.Client` 的 API 与音频下载新增 HTTP 5xx 退避重试（最多 2 次）。
- **Apple Music / gamdl 超时保护与瞬时重试**：`gamdl.Run` 绑定默认 4 分钟单次超时上限防止卡死槽位；`tryGamdlStream` 遇到 wrapper `503` / `worker_busy` 自动退避 2 秒重试 1 次，且入库标签标题同步清洗前导曲序。
- **四站 PT 并发检索与流媒体回退去重提速**：`observe` 将启用的四站 PT 检索升级为并发执行（保持站点结果与证据严格确定性顺序），耗时降至约 1×；`acquireFallback` 自动跳过已在优先级阶段试过且未命中的 Qobuz / Apple Music，避免重复请求；网易云 Hi-Res 频谱校验在任意窗口确认真 Hi-Res（`≥ -65dB`）后立即短路返回，大幅降低 `ffmpeg` 耗时。

MusicOps 1.1.21

- **信息刮削并发化与去重加速**：批量刮削（FLAC 与非 FLAC）将 `scrapeDescriptionTags` 从逐曲循环提至专辑级仅查询一次，避免整专 N 倍重复请求；专辑简介与歌手简介改为并发抓取，并新增按实例/数据源隔离的 6 小时内存缓存；歌手缺 MBID 或 Wikidata/MusicBrainz 无百科外链时自动按艺人规范名兜底查 Wikipedia（`SearchArtistBio`），提升简介覆盖率。
- **歌词/封面抓取并发与容错增强**：`fetchArtworkContext` 改为歌词与封面并发拉取，且主歌词服务偶发失败时不阻断封面拉取与 LRCLIB 兜底；`fetchLRCLIBCleanLyrics` 新增纯文本歌词次级兜底（同专辑 > 跨专辑，仍保持同步歌词最高优先），提升冷门曲目歌词成功率。
- **信息翻译效率、成功率与一致性提升**：`translateTextsWithAI` 新增批内去重（副歌等重复行只译一次，译文 100% 一致）、内存缓存扩容至 `8192`、对瞬时 `429`/5xx 增加 2 次退避重试；歌词翻译自动忽略 MusicOps 署名行不送翻、不误判双语，单块容量提升至 36 行 / 1800 字，大多数歌曲单次请求完成翻译且严格遵守总超时预算。
- **曲库去重与入库准确度及吞吐优化**：修复 `duplicateRank` 对无点号 `dsf`/`dff` 格式的 DSD 识别缺陷；强化 `trackTitle` 与入库 `stripLeadingTrackNumberFromTitle` 支持多盘与中文顿号前导曲序清洗（不误伤 `7 Years`/`1989`/`24K Magic`）；去重指纹并发默认升至 `2`（支持 `MUSICOPS_DEDUPE_WORKERS` `[1,8]` 调节），自动补歌词/封面并发升至 `3`；`publishReceipts` 增加取消上下文即时检查。

MusicOps 1.1.20

- **订阅检查按 ID 粒度并发隔离**：将全局单把 `subscriptionCheckMu` 升级为按 `playlist_id` 粒度隔离（涵盖普通歌单/歌手订阅与 Apple Music 排行榜订阅），后台自动巡检不再阻塞不同订阅的手动检查或批量刷新，同一订阅并发检查仍严格去重。
- **修复手动检查订阅被 6 小时缺失冷却静默跳过**：`manual=true` 时绕过 `RetryMissing` 冷却期（与 `AlbumRetry` 口径一致），用户点击立即检查可立刻重排仍缺失曲目（已有在途任务仍由 `queueSubscriptionAlbumGroup` 去重）。
- **独立本地匹配超时预算与过期冷却键自动清理**：为本地曲库存在性比对分配独立 60 秒上下文，避免远端拉取耗时挤占匹配预算；远端返回完整名单时自动清理已移除曲目的旧 `RetryMissing`/`AlbumRetry` 键，防止 `subscriptions.json` 持续膨胀。

MusicOps 1.1.19

- **修复大库启动期 HTTP `/healthz` 长时间不可达（unhealthy）**：将 `normalizeLegacyRetrySchedules` → `recoverOrphanedTasks` → `reconcileSupersededQueuedTasks` → `runner.Start` 放入受生命周期管理的有序引导协程并同步最多等待 5 秒；中小库在返回前即同步完成，数十 GB 大库在 5 秒后立刻释放启动流程让 `:8080` 与 `/healthz` 就绪，同时严格保证恢复完成后调度器才开始认领任务。新增 `ReconcileQueuedSupersededContext` 支持关闭时立即中断。
- **提升 Pebble 块缓存与 MemTable 容量**：默认 `CacheSize` 由 `8 MiB` 提升至 `64 MiB`（支持通过 `MUSICOPS_PEBBLE_CACHE_MB` 在 `8~512 MiB` 间配置），`MemTableSize` 提升至 `16 MiB`，大幅降低多十 GB Pebble 库在高 IO 磁盘上的随机读放大。

MusicOps 1.1.18

- **简介重复署名自动收敛**：`AppendMusicOpsTextAttribution` 在末尾连续出现多条新旧署名（如历史重复写入的 `- Presented by : MusicOps` / `- Present by : MusicOps` / `来自:MusicOps`）时自动收敛为单次 `- Presented by : MusicOps`，防止再次刮削/更新后保留重复署名；补充回归单测。
- **继承 1.1.17 全部修复并触发全平台正式发布**：含 wrapper-v2 `/session` 瞬时 `503 worker_busy` 重试与 10 分钟持续繁忙告警升级、wrapper-v2 协议缓存消除 `/healthz` 404 刷屏、Apple Music 优先命中后禁止网易云误回退、以及 `MIT-NC` 许可证与 `robots.txt`。

MusicOps 1.1.17

- **修复 wrapper-v2 瞬时 worker 回收误报登录过期与持续繁忙告警**：`/session` 遇 `503 worker_busy` 或瞬时超时时指数退避重试 3 次，短暂回收归类为瞬态 `APPLEMUSIC_WRAPPER_WORKER_BUSY` 且 10 分钟宽限期内不误报「登录过期」；若持续繁忙超过 10 分钟则自动升级告警，避免掩盖真实 worker 卡死。
- **消除 wrapper-v2 `/healthz` 404 日志刷屏**：为 `ProbeWrapper` 与 `detectAppleMusicWrapperProtocol` 增加线程安全的协议缓存，探测确认为 `wrapper-v2` 后直接走 `/health`、`/info`、`/session`，遇 404/405/400 时自动清除缓存回退，彻底消除每分钟重复 `/healthz` 404 WARN 日志。
- **修复 Apple Music 优先命中后误触发网易云回退**：`execute.go` 判定 `neteaseSource` 时补齐 `&& !gamdlHit` 守卫，防止 Apple Music ALAC 优先命中后被 `markNeteaseSourceFallback` 覆盖。
- **许可证与回归验证**：合并 `main` 的 `MIT-NC` 许可证（含禁止 Anthropic 读取/抓取声明）与 `robots.txt`；新增协议缓存、持续繁忙升级告警回归测试，全量 `go vet ./...` 与竞态单测通过；版本升至 `1.1.17`。

MusicOps 1.1.16

- **修复 /am_auth 在 wrapper 已登录时中断**：wrapper-v2 返回已登录时不再直接报错；统一登录优先通过 `GET /session/credentials` 导出 `music_user_token` 生成 `media-user-token` Cookie 并原子写入 Vault 与 `0600` Cookie 文件；若现有会话无法导出或校验失败，自动 `POST /session/close` 后用 Vault 加密凭据重新发起 2FA，一次 6 位验证码同时刷新 wrapper/ALAC 与 Cookie；Cookie 文件优先原子替换，遇到容器单文件绑定挂载或只读父目录时自动回退为校验后原地写入，保证 `cookies.txt` 真实更新。登录/验证响应如实返回 `wrapper_logged_in`、`alac_ready`、`cookie_valid`、`saved_credentials_configured`、`cookie_synced`，不输出账号密码、验证码、Cookie 或 Token。
- **署名升级为 Presented by**：歌词末尾统一为 `- Presented by : MusicOps -`，专辑简介与歌手简介末尾统一为 `- Presented by : MusicOps`；幂等替换旧变体 `- Present by : MusicOps -`、`- Present by : MusicOps`、`Present by MusicOps`、`- Present by MusicOps`、`来自:MusicOps`、`来自：MusicOps` 等，词边界匹配避免重复叠加。
- **纯音乐/器乐固定两行歌词**：纯音乐、器乐、Instrumental、伴奏等曲目固定写入 `纯音乐,敬请欣赏` 与 `- Presented by : MusicOps -` 两行；原本无歌词或仅有 `纯音乐` / `Instrumental` 等占位歌词时统一迁移为这两行，不保留其他占位内容。
- **回归与验证**：新增 wrapper 已登录复用现有会话导出 Cookie、以及关闭旧会话后一次 2FA 刷新 wrapper 与 Cookie 的回归测试；署名幂等与旧变体迁移测试、`go test ./...` 与 `go vet ./...` 通过；版本升至 `1.1.16`。

MusicOps 1.1.15

- **统一署名冒号格式**：歌词末尾统一为 `- Presented by : MusicOps -`，专辑简介与歌手简介末尾统一为 `- Presented by : MusicOps`；重复写入幂等，自动替换 `Presented by MusicOps`、`- Presented by MusicOps -`、`- Presented by MusicOps`、`来自:MusicOps`、`来自：MusicOps` 等旧签名，保留原有时间戳、空行与正文内容。
- **有损源转码封顶 16-bit**：流媒体有损源（`*-lossy`）转封装 FLAC 固定 16-bit S16 并保留原采样率，严禁升采样/升位深成 24-bit 假 Hi-Res，也不得被 Hi-Res 升级逻辑当作无损/Hi-Res 升级目标；输出校验 STREAMINFO 位深上限。
- **回归与验证**：`go test ./internal/lrc ./internal/app ./internal/tagwriteback ./internal/media/curation/fillverify` 与 `go vet ./...` 通过；版本升至 `1.1.15`。

MusicOps 1.1.13

- **统一署名规范**：MusicOps 写出的非空歌词末尾统一为 `- Presented by : MusicOps -`，补充或翻译后的专辑简介（`DESCRIPTION`）与歌手简介（`ARTISTDESCRIPTION`）末尾统一为 `- Presented by : MusicOps`；重复写入幂等，兼容旧署名自动替换。
- **Apple Music Wrapper 加密保存凭据**：支持将账号密码加密保存到 Vault，新增 `POST`/`DELETE /api/applemusic/wrapper/credentials`；`status` 返回 `saved_credentials_configured` 与脱敏的 `saved_account_masked`，`POST /api/applemusic/wrapper/login/start` 支持空参或 `use_saved: true` 复用已保存凭据直接发起 2FA，接口不返回密码或 Cookie/Token。
- **wrapper-v2 原生鉴权与音质优先级**：真实 `wrapper-v2` 就绪时，`gamdl` 优先使用原生 `--auth-mode wrapper --wrapper-url`，无需手动抓取 Cookie；默认编码优先级提升为 `alac-hires,alac-lossless,alac`。
- **回归与验证**：`go test ./internal/lrc ./internal/gamdl ./internal/vault ./internal/applemusicwrapper` 通过；版本升至 `1.1.13`。

MusicOps 1.1.12

- **wrapper-v2 登录超时修复**：`POST /session/login` 与 `POST /session/challenge` 的请求超时由 45 秒提高到 120 秒，匹配真实 worker 启动与 Apple 认证耗时；分离 `context.DeadlineExceeded`/网络超时并返回脱敏提示“Apple Music 登录请求超时，请稍后重试”，其他连接失败仍返回通用脱敏错误，不输出密码、验证码或响应体。
- **隔离 rootfs DNS 配置**：暂存 `wrapper-v2` rootfs 时安全复制非空常规文件 `/etc/resolv.conf` 与 `/etc/hosts` 到 `rootfs/etc/`（权限 `0644`），并为已暂存且校验一致的 rootfs 补写缺失 DNS 配置，避免 `apple-music-worker` 在隔离环境内 DNS 解析失败；不改动会话 `data/` 与 APK 标记。
- **统一署名规范**：MusicOps 写出的非空歌词末尾统一为 `- Presented by : MusicOps -`，补充或翻译后的专辑简介（`DESCRIPTION`）与歌手简介（`ARTISTDESCRIPTION`）末尾统一为 `- Presented by : MusicOps`；重复写入幂等，兼容旧署名自动替换，纯文本与带时间轴歌词分别按纯文本末尾或最后时间戳 +1 秒追加。
- **回归与验证**：`go test ./internal/applemusicwrapper ./internal/app -run 'TestAppleMusicWrapper|TestWrapperV2'` 通过；署名相关回归覆盖歌词、简介、旧署名替换与幂等；版本升至 `1.1.12`。

MusicOps 1.1.11

- **缺 APK 文案与上传热切换修复**：内置轻量 wrapper 在缺少 Apple Music APK 时统一返回清晰指引“尚未上传 Apple Music APK（需 Apple Music 3.6.0-beta build 1109 x86_64 单 APK 或含 base.apk + split_config.x86_64.apk 的 APKM），请先在 /am_auth 发送 APK 文件或上传至持久化目录后重试”，不再只显示“未配置真实 Apple 登录组件”；`POST /api/applemusic/wrapper/apk` 保存并校验成功后自动安全关闭旧 stub/旧 wrapperd，拉起真实 `wrapperd` 并轮询 `/health` 复测健康；持久化目录中手动放入的 APK 也会在下一次探测时自动暂存并热切换，无需 SSH 重启容器。将核心 HTTP 读写超时放宽至 10 分钟，匹配 256 MiB APK 上传与校验耗时。
- **macOS CI 冒烟修复**：`internal/smoke/smoke.go` 在打开 `core-stderr.log` 前执行 `os.MkdirAll(work, 0o700)`，修复 macOS 原生安装器测试传入不存在嵌套 `WorkDir` 时失败的回归，并新增单元测试覆盖。
- **合规与回归验证**：Apple 专有 APK 仍绝不进入 Git 仓库或 Docker 镜像，仅由用户上传至持久化目录；`go vet ./internal/applemusicwrapper ./internal/smoke ./internal/app` 与 `go test ./internal/applemusicwrapper ./internal/smoke ./internal/app -run TestAppleMusicWrapper` 通过；版本升至 `1.1.11`。

MusicOps 1.1.10

- **CI 发布门禁修复**：Windows 桌面发布作业的打包冒烟 `TestBundle` 在 `internal/smoke` 触发 `panic: test timed out after 10m0s`，原因是 `runLive` 收尾时等待核心子进程退出：Windows 不支持 `os.Interrupt`，核心被强制结束后，内置 `apple-music-wrapper` 仍继承并持有冒烟的 stderr 管道，且未纳入托管子进程清理组，导致 `cmd.Wait` 永久阻塞。现将内置 wrapper 纳入托管子进程清理组/进程组并在停止时整组终止；冒烟核心改以 `--parent-pipe`  stdin 关闭优雅停止，stderr 落到普通文件（不创建继承管道）并设置 `WaitDelay` 与有界等待，同时排空 stdout，彻底避免后代持有句柄阻塞等待。
- **回归与验证**：`go vet ./...`、`go test ./internal/smoke ./internal/applemusicwrapper ./internal/releasegate`、目标 `internal/app` wrapper/solver 测试及 Windows 交叉编译测试通过；版本升至 `1.1.10`。

MusicOps 1.1.9

- **CI 发布门禁修复**：Windows 桌面发布作业的 `go test ./...` 原先使用 `-timeout=8m`，完整测试套件（尤其 `internal/app`）在该 runner 上刚好超过 8 分钟而被 `panic: test timed out` 中断，导致 `v1.1.8` 未进入 macOS/Docker 构建与 Release 发布。现将该步骤超时与 `native-core.yml` 对齐为 `-timeout=15m`，测试范围与其余流程不变；功能、接口、配置与 `1.1.8` 完全一致。
- **回归与验证**：本机 `go test ./...` 通过；版本升至 `1.1.9`。

MusicOps 1.1.8

- **真实 Apple Music Wrapper v2 直接打包进镜像**：`docker/Dockerfile` 多阶段构建固定版本 `glomatico/wrapper-v2 1.0.1`（提交 `c87379dc611e48d92d7dbd55d70ec337b0b12dab`，Unlicense）的 `wrapperd`、`worker-launch` 与 `apple-music-worker`（Linux amd64 / x86_64），连同公开 Android 系统文件与 profile 一起放入 `/opt/musicops/wrapper-v2`；不使用独立容器、不发布公网端口。未设置外部 wrapper 时，内置启动器仅在回环 `127.0.0.1:18080` 启动真实 wrapper-v2。商业 APK 不进入 Git 或镜像：管理员仍通过 `POST /api/applemusic/wrapper/apk` 上传自有授权 Apple Music 3.6.0-beta build 1109 x86_64 APK/APKM，启动器按上游 profile 校验 manifest 与每个 Apple 原生库 SHA-256/ELF 架构后暂存私有 rootfs 并保留会话/设备身份数据。
- **禁止模拟登录与准确 2FA 文案**：删除内置 Go wrapper 的本地模拟登录状态机，`/v1/login/*` 统一返回 `APPLEMUSIC_WRAPPER_LOGIN_NOT_CONFIGURED`（“未配置真实 Apple 登录组件”），绝不任意接受验证码。wrapper-v2 二步挑战返回 `awaiting_code`，文案改为“Apple 已触发双重认证，请查看受信任设备弹窗或短信验证码，回复 6 位验证码”，不再在未传 `prefer_sms` 时伪称已发送短信。wrapper 子进程脱敏日志透传到容器日志，接口只返回脱敏错误且绝不回显密码、验证码、Cookie 或 Token。
- **配套 Telegram Bot v1.0.14**：`/am_auth` 优先展示后端真实 2FA `message`，区分 `two_factor/awaiting_code` 与 `awaiting_sms_code`，仅在确认短信状态时提示短信已发送；状态面板识别 `apk_ready` 并在缺少 APK 时提示需上传 build 1109 x86_64 APK/APKM。
- **回归与验证**：更新 `applemusicwrapper`、`app` 的 wrapper-v2 探活/二步挑战/未配置拒绝/脱敏测试与 Dockerfile 核查；版本升至 `1.1.8`。

MusicOps 1.1.7

- **Apple Music 真实 wrapper-v2 协议兼容**：外部 `MUSICOPS_GAMDL_WRAPPER_URL` 指向 wrapper-v2 时，状态探测自动从 `/healthz` 回退到 `/health`、`/info`、`/session`，校验 `protocol_version=1` 与运行时 profile 后报告 `apk_ready`、`logged_in`、`alac_ready`；登录状态机按真实协议调用 `POST /session/login`（`username`/`password`）与 `POST /session/challenge`（`challenge_id`/`code`，空验证码取消），支持直接登录成功与二步 2FA 挑战，错误仅返回脱敏后的稳定中文提示，不回显密码、验证码或原始响应。保留内置 wrapper 的 `/healthz` 与 `/v1/login/*` 兼容，不改变缺 APK 优雅降级与回环/内网地址限制。
- **回归与验证**：新增 wrapper-v2 探活/协议不兼容、二步 2FA、直接登录、取消挑战与错误脱敏回归测试；`go test ./...`、`go test -race ./...` 与 `go vet ./...` 通过；版本升至 `1.1.7`。

MusicOps 1.1.6

- **Linux 容器首次启动修复**：`docker/Dockerfile` 在镜像构建阶段预建了 `/config/profile/state/native/applemusic-wrapper`，导致首次启动时数据目录非空且没有 owner 标记，Go 核心的数据引擎按外来目录拒绝打开（`refuse non-MusicOps data directory`），容器不健康并使 `v1.1.5` 发布链路在 Linux amd64 job 中断。现移除该预建目录，改由核心在数据存储打开后按需创建 APK 子目录，保留原有的数据目录所有权校验与拒绝外来目录门禁不变；同时新增 Dockerfile 回归测试防止再次预建状态目录子项。
- **回归与验证**：`go test ./...` 与 `go vet ./...` 通过；重新发布完整工作流验证 Linux amd64 Docker 镜像健康检查、重启持久化与 Release 发布；版本升至 `1.1.6`。

MusicOps 1.1.5

- **CI 发布门禁修复**：桌面发布工作流复用 `native-core.yml` 的 `race` 任务，在 Ubuntu 上安装 ffmpeg 后执行 `go test -race ./...`（`internal/app` 约 6.5 分钟），合计耗时达到原 `timeout-minutes: 15` 被取消，导致 `v1.1.4` 发布运行无法进入 Release 与 Docker `latest` 发布阶段。现将 `race` 作业超时提升至 30 分钟，保留原有测试范围与 `go test -race ./... -count=1 -timeout=15m` 命令不变。
- **回归与验证**：独立 `Native core development checks` 的跨平台与 `race` 任务已通过；本次发布重新运行完整桌面发布工作流并验证 Windows 安装器、macOS arm64/amd64 原生安装器、Linux amd64 Docker 镜像 `1.1.5` 与 GitHub Release `v1.1.5` 全链路通过；版本升至 `1.1.5`。

MusicOps 1.1.4

- **Apple Music wrapper 内置运行时与 APK 管理**：主 Docker 镜像与 Windows/macOS 桌面打包内置 `apple-music-wrapper` 二进制与 `apple-music-wrapperctl.sh` 控制脚本；Go 核心在未设置外部 `MUSICOPS_GAMDL_WRAPPER_URL` 时默认于回环 `127.0.0.1:18080` 拉起内置 wrapper（`MUSICOPS_WRAPPER_ENABLED=0` 可关闭），保留外部 wrapper/sidecar 兼容。缺少 Apple Music APK 时优雅降级为 `apk_ready=false`、`alac_ready=false`，不影响核心功能与 AAC 下载；新增管理员接口 `POST /api/applemusic/wrapper/apk`（multipart 上传，校验 `.apk` 后缀、非空与体积上限，存入受控数据目录并触发内置 wrapper 初始化/重启）。
- **登录状态机与 Cookie 刷新 API**：新增 `GET /api/applemusic/wrapper/status`、`POST /api/applemusic/wrapper/login/start|select-phone|verify|cancel`（与现有管理 API 相同的管理员鉴权），状态枚举 `idle/starting/awaiting_phone_selection/awaiting_sms_code/awaiting_code/authenticated/failed`，默认 TTL 10 分钟，密码与 2FA 验证码仅内存态、注销/过期/完成即清零且日志与响应脱敏；短信 2FA 单手机号直接进入 `awaiting_sms_code`，多手机号返回 `phone_options` 与 `awaiting_phone_selection`，支持并发取消。新增 `POST /api/applemusic/cookies/refresh` 支持 JSON 导出与 Netscape `cookies.txt`（`format=auto`），校验后安全写入 Vault 与配置 Cookie 路径（`0600`），立即探测有效性、区服与订阅状态并在有效时恢复告警冷却。
- **告警事件与文档**：wrapper 登录失效新增明确事件类型 `streaming.applemusic.wrapper_auth_invalid`（与 Cookie 失效 `streaming.applemusic.cookie_invalid` 一并供 tgbot 识别与一键刷新），恢复仍为 `wrapper_recovered` / `cookie_recovered`；更新中文 README、Docker 部署、用户操作说明、发布说明与 wrapper 文档。
- **回归与验证**：新增登录状态机（单号/多号短信 2FA、超时清理、并发取消、日志脱敏、密码不落盘）、Cookie 刷新（JSON/Netscape、`0600`、告警恢复、错误校验）、APK 上传（后缀/空文件/超大/路径/权限）、状态接口鉴权与字段、内置回环监听校验与降级测试；`go vet ./...`、`go test ./...`、`go test -race ./...` 通过；版本升至 `1.1.4`。

MusicOps 1.1.3

- **下载控制删除竞态修复**：修复 `POST /v1/jobs/{id}/download/control` 的 `delete` 与下载执行器加种/取消并发时重复调用 qBittorrent 删除接口（CI `race` job 中删除计数为 2）的问题；控制端删除与执行器 `ensureTorrent` 加种/启动决策改为共用同一任务级互斥锁，删除要么命中执行器已添加的种子，要么执行器在加种前观察到取消，并移除执行器取消路径中的二次清理删除，只由控制端或 `cancelDownload` 执行一次删除。
- **回归与验证**：`go test -race -count=10 ./internal/app -run TestDownloadControlPausesResumesAndDeletes` 全部通过；`go vet ./...` 与 `go test ./internal/app ./internal/qbittorrent ./internal/gamdl` 通过；版本升至 `1.1.3`。

MusicOps 1.1.2

- **Apple Music `wrapper` 打包集成**：新增可审计的 Go wrapper 服务（`native/core/cmd/apple-music-wrapper`、`native/core/internal/applemusicwrapper`）与 `services/apple-music-wrapper/`（Dockerfile、entrypoint、中文 README）；主镜像内置 wrapper 二进制，默认关闭，仅在 `MUSICOPS_WRAPPER_ENABLED=1` 或配置上游账号/解密地址时于容器回环 `127.0.0.1:8090` 启动（1.1.4 起统一改为默认 `18080` 并由核心管理）；`docker/compose.yaml` 提供可选 `apple-music-wrapper` profile sidecar，仅内网 `expose: 8090`（后续版本为 `18080`）、不发布宿主机端口；Docker 发布工作流增加 wrapper 镜像构建与健康检查。
- **Wrapper 探活、状态字段与降级**：新增 `MUSICOPS_GAMDL_WRAPPER_URL`、`MUSICOPS_GAMDL_CODEC_PRIORITY`、`MUSICOPS_WRAPPER_ACCOUNT_URL`（及可选 `MUSICOPS_WRAPPER_DECRYPT_URL`、`MUSICOPS_WRAPPER_ACCOUNT_TOKEN`）；核心仅接受回环/私有/内网 Docker 服务名 wrapper 地址，子进程环境变量白名单透传并剥离其他 `MUSICOPS_` 凭据；日志与接口不回显账号密码/token/cookie；设置页、状态与 `/v1/events` 返回 `wrapper_configured`、`wrapper_healthy`、`alac_ready`；wrapper 不可用或账号认证失效时发出 `streaming.applemusic.wrapper_unavailable`（6 小时冷却防刷屏），恢复后自动清除并发出 `streaming.applemusic.wrapper_recovered`，同时自动降级直连 gamdl，不阻塞主流程。
- **CI 跨平台回归修复**：Windows 测试改用与 Unix 一致的 Go 探测 helper 进程（经测试二进制自执行模拟 gamdl），不再依赖 `#!/bin/sh` 脚本与 POSIX 权限位断言；修复下载控制测试中 qBittorrent 加种与暂停/恢复/删除并发时 `ReconcileAdd` 误报归属失败（`ADD_FAILED`）的竞态，取消请求优先于步骤失败；Docker 发布工作流的 wrapper 构建步骤改经环境变量传递版本号。
- **回归与验证**：新增 wrapper 配置/监听地址校验、账号与解密代理脱敏、健康检查、gamdl 子进程环境变量透传与密钥剥离、wrapper 告警冷却/恢复、Apple Music 状态字段与不可用自动降级测试；补充并发恢复后加种归属回归测试；`go vet ./...`、`go test ./...`、Windows 交叉编译测试与重点包 `-race` 通过；版本升至 `1.1.2`。

MusicOps 1.1.1

- **Apple Music gamdl 高音质下载接入**：新增 `internal/gamdl` 包装 gamdl CLI（`--song-codec-priority alac` 优先 Hi-Res 无损 ALAC），支持 `MUSICOPS_GAMDL_BIN`、`MUSICOPS_GAMDL_COOKIES_PATH`、`MUSICOPS_APPLE_STOREFRONT`；Cookie-Editor JSON / Netscape Cookie 自动转换为 0600 临时 Netscape `cookies.txt`，子进程输出全量脱敏，绝不输出 cookie/token。ALAC 输出经 ffmpeg 转为无损 FLAC 并校验，统一走刮削、去序号命名与歌词 `- Presented by : MusicOps -` 署名；已接入 Qobuz 之后、四站之前的高音质优先检索、流媒体回退 Hi-Res 探测与全库音质升级链路，未配置时静默跳过。
- **Apple Music Cookie 登录态检测与管理员告警事件**：新增 `GET/POST /v1/settings/streaming/applemusic`、`GET /v1/settings/streaming/applemusic/status`、`POST /v1/settings/streaming/applemusic/test` 与持久化管理员事件 `GET /v1/events`（支持 `since`）。探活检查 `media-user-token` 存在性并通过受保护账号接口验证有效性；gamdl 返回登录失效/401/403/cookies expired 时立即标记失效，发出 `streaming.applemusic.cookie_invalid`（error，code `APPLEMUSIC_COOKIE_EXPIRED`）事件，6 小时冷却防刷屏；Cookie 恢复有效或更新后自动清除告警并发出 `streaming.applemusic.cookie_recovered`（info）事件。
- **CI 回归修复**：修复网易云 Hi-Res 优先探测导致的高音质层级回归、exclusive 网易云歌单回退越界探测 tidal/applemusic、库维护扫描缓存中已转为无损的过期有损候选重复建升级任务、以及标签路径去序号命名清理 `- ` / `. ` / 空白与索引测试预期。
- **回归与验证**：新增 `internal/gamdl` 与 `internal/app/applemusic_test.go` 覆盖 JSON→Netscape 转换、gamdl 命令构建/失败识别、Cookie 健康状态机与告警冷却/恢复；`go test ./...` 与重点包 `-race` 通过。

MusicOps 1.1.0

- **最详尽刮削与双语简介**：MusicBrainz 发行详情补齐原始发行日期、厂牌、目录号、条码、录音 ISRC 与多艺人演职员 CREDITS；与标题/艺人/专辑/曲目/碟号/日期/流派 STYLE/分类/MOOD/封面/双语歌词一并传递写入，专辑简介与歌手简介经现有 AI 接口译为简体中文后持久化；`tagwriteback` 写回路径内嵌统一歌词署名。
- **搜索与订阅深度优化**：歌手搜索并发收齐 MusicBrainz / iTunes / 网易云三源后按固定权重确定性合并排序（CJK 优先网易云），新增精确匹配、来源、地区、流派、活跃年份、专辑数、热门歌等摘要字段；修复 HoneyWorks 与 CHiCO with HoneyWorks 被模糊包含误并；订阅歌手专辑目录分页上限提升至 50 页并显式标记截断，网易云歌手曲目分页补全不漏页。
- **Apple Music 美区/日区排行榜订阅**：新增每周/每月 `us` / `jp` Top Albums 排行榜专辑自动订阅，自动去重并入队现有识别下载流程，提供 `GET/POST /v1/subscriptions/applemusic-charts` 与 `/run` 手动触发。
- **Hi-Res 优先选源与全库音质升级**：所有流媒体选源与回退严格按 Hi-Res(24bit / >44.1kHz) > 无损 FLAC > 有损排序，并加入确定性 tie-breaker；开启「16-bit 追升 Hi-Res」时库内 CD 级 FLAC 自动进入升级池并经全帧解码校验与回滚保护替换。
- **歌单原始位置回填**：未入库曲目持久化目标歌单与原始精确位置账本，后台入库完成后自动插回/重排原位置（幂等、可重启恢复），并同步已配置的 Navidrome / Plex 歌单。
- **入库命名去掉专辑序号前缀**：发布/整理文件名使用干净曲名，同目录重名曲目确定性追加 ` (2)` 等后缀防覆盖；`TRACKNUMBER` / `DISCNUMBER` 等排序标签保持准确，旧前缀文件兼容恢复。
- **版本号规则**：新增 `packaging/bump_version.py`，修订号逢 100 进位（如 `1.0.99` → `1.1.0`）；当前版本升至 `1.1.0`。

MusicOps 1.0.106

- **歌词统一署名**：所有 MusicOps 写出的非空歌词（侧车、内嵌 LYRICS、AI 双语、刮削补全、写回提案）末尾统一追加 `- Presented by : MusicOps -`；带时间轴在最后一条时间戳 +1 秒处追加并幂等，兼容旧署名自动替换，纯文本换行追加，校验与双语结构不受影响；专辑简介与歌手简介在补充或翻译后末尾统一追加 `- Presented by : MusicOps`。
- **刮削数据增强**：补写 MusicBrainz 发行/版本组/录音/艺人 MBID、次级流派 STYLE，以及专辑/歌手简介（DESCRIPTION / ARTISTDESCRIPTION，AI 译为简体中文，缺失才写）；后台自动维护同步补齐。
- **校验兼容**：fillverify 对 lyrics 逐字校验先剥离统一署名，署名歌词不被拦截，篡改内容仍拦截。
- **回归与验证**：署名/简介/MBID 回归新增；`go vet`、交叉构建与关键包 `-race` 通过。

MusicOps 1.0.105

- **目录信用匹配**：网易云内置目录搜索改为“期望艺人必须命中、允许目录保留歌单未列出的合作信用”，额外信用带翻唱/致敬/DJ/伴奏等限定词仍拒绝，协作歌曲缺艺人仍拒绝；修复歌单省略合作艺人导致的整条搜索落空。
- **已知候选边界**：`knownSong` 下载前校验不再误比不同发行名的专辑，版本词冲突、艺人信用与时长校验全部保留。
- **恢复证据**：备用流媒体恢复计划携带网易云锚点目录时长，高翻唱风险源时长门禁与按标题+时长恢复继续生效。
- **回归与验证**：4 个 CI 回归用例与 MC HotDog / Snow (Hey Oh) 防护用例全部通过；`go vet`、Linux/Windows 交叉构建通过。

MusicOps 1.0.104

- **选源错版拦截**：流媒体候选按期望艺人、曲名、专辑版本与目标时长联合校验；MC HotDog `贫民百万歌星`、Red Hot Chili Peppers `Snow (Hey Oh)` 等目标不再放行 225 秒翻唱、Tribute、Cover、Slowed+Reverb 或时长严重不符候选。
- **艺人信用严格匹配**：多艺人协作按全集精确匹配，`A & B`、`A feat. B` 与 `A / B` 等价；候选缺少艺人、只给出部分艺人、混入额外艺人或艺人名带 `Cover/Tribute/DJ/Instrumental` 等限定词时拒绝。双语艺人名可匹配已审阅的中文或英文半名，不把 `翻唱自...` 当别名。
- **版本与时长门禁**：版本词覆盖 tribute、reverb、cover-by、slowed、sped up、nightcore、piano/guitar、男女声、烟嗓、伴奏与语言/现场版本；候选专辑或歌名新增期望没有的版本属性即拒绝。期望时长存在时，目录与下载后实际时长都须落在安全容差内。
- **低可信源与已知候选**：kugou/kuwo/migu/qianqian/joox 等高翻唱风险源缺少目标时长或候选时长时宁可跳过继续找下一源；`knownSong` 直接下载前同样执行艺人、曲名、版本和时长校验，不再绕过搜索匹配。
- **配套收口**：保留 Apple Music 下载优先级调整、`fillverify` 乱码还原/原文引文校验接入标签写回与 Web UI 批量撤销面板；协作歌曲与普通单曲保留放行路径，不误杀。
- **回归与验证**：新增 MC HotDog、Snow (Hey Oh)、协作/单曲、高翻唱风险源、已知候选与版本词回归；`go vet`、Linux/Windows 交叉构建、相关 `-race` 测试通过。

MusicOps 1.0.103

- **Apple Music 公开歌单兜底**：未配置凭据时直接读取 `music.apple.com` 公开歌单页面；配置凭据但官方 API 返回 401/403/非 200 或解析失败时自动回退公开页面，回退失败时保留双侧错误。
- **公开页面解析**：优先解析 `serialized-server-data`，兼容曲目标题、`artistName`/`subtitleLinks`、`tertiaryLinks` 专辑名与毫秒时长；无曲目时兜底解析 `MusicPlaylist` JSON-LD 与 ISO-8601 时长；按曲目 ID 或标题/艺人/时长去重保序，过滤歌单头与推荐歌单。
- **同域安全重定向**：生产环境仅允许 HTTPS `music.apple.com`，测试环境仅允许同一 loopback host/port；最多 5 次重定向，跨域、非 HTTPS、内网、异常 URL 与循环拒绝，公开页面请求不携带凭据。
- **多区域订阅**：链接识别、订阅持久化与周期刷新保留 Apple Music storefront，避免非国区歌单刷新退回默认地区；手动保存/更新订阅支持显式 storefront。
- **鉴权错误提示**：平台歌单请求 401/403 返回更明确的鉴权失败/权限拒绝提示，保留原有错误前缀。
- **回归与验证**：新增公开页面、JSON-LD、重定向安全、storefront 识别/持久化/刷新测试；`go vet`、Linux/Windows 交叉构建与相关 `-race` 测试通过。


MusicOps 1.0.102

- **后台 I/O 降权**：Linux 后台扫描、刮削与封面 worker 通过 `ioprio_get/ioprio_set` 保存并降低当前线程 I/O 优先级，结束后恢复原优先级并解锁线程，避免低优先级泄漏到 Go 线程池污染前台 I/O；非 Linux 平台保持 no-op。
- **目录签名与边车增量扫描**：自动化扫描新增目录级签名，纳入音频文件、`.lrc`、封面图片与同名/同前缀边车文件的名称、大小、mtime，并校验 `DirModNS`、封面/歌词时间字段与 TTL；边车或时间窗口变化时回退逐文件扫描，配合失效代数与 CAS 提交后复查防止并发失效快照复活。
- **旧编码乱码修复与原文引文校验**：新增 `internal/media/curation/fillverify`，支持 Latin-1/Windows-1252 误解码的 GBK、Big5、Shift-JIS 候选检测与置信度排序，短全重音西文词降置信度并标记需复核；原文引文校验强制来源可验证并守卫版本关键词，补充繁体、日文与全角版本词归一化及标题/专辑字段隔离基线。
- **可恢复标签批量写回账本与 API**：新增 `internal/tagwriteback` 持久化账本与 `POST /v1/library/tag-writeback/preview|apply|revert`、`GET /v1/library/tag-writeback/runs`（统一鉴权）；写前保存 `Before/After` 与 `writing` 状态，启动恢复中断项并按当前标签对账撤销，支持撤销冲突检测与 `force`；在库内路径/符号链接复核后写回并同步失效扫描缓存和歌单缓存，拒绝越界路径与非普通文件。
- **隔离区回收与扫描缓存修复**：清理已恢复/超时无文件的空隔离目录壳（只删除空目录），无回收后进入冷却并在新合并回执写入时重置冷却；keeper 快照过期时重新探测实际音频标签与时长后再允许回收，防止损坏或错配 keeper 误删隔离副本；修复隔离区清理与缓存锁交互死锁隐患，并强化扫描缓存失效代数、路径别名匹配与 CAS 并发复查。
- **回归与验证**：新增上述能力的单测与 `-race` 并发测试；`go vet ./...`、Linux/Windows 交叉构建、相关包 `-race` 测试及生产 Linux amd64 二进制构建通过。

MusicOps 1.0.101

- **本轮收口**：清零两轮审阅残留 8 项与复核收口 6 项，聚焦凭据回滚、任务替换事务、扫描缓存、候选校验、发布校验与非标准标签。
- **凭据与设置**：AI Key 保存失败时按旧地址主机的原文和绑定主机恢复，不误删旧主机有效 Key；Cookie 保存按 `app/settings/cookies` 设置键加锁串行化，避免并发覆盖与错误回滚；非 FLAC 容器跳过 `ALBUMARTISTS` 非标准 `-metadata` 键并保持返回字段准确。
- **订阅替换事务**：`playlist:<baseJobID>` 锁覆盖分配/写盘/创建替换任务全过程，先建新任务再取消旧任务族；复用已有替换任务前补齐旧任务族取消，避免新旧并行；创建后回滚取消新任务的 `flows.Control` 错误返回调用方，不再静默吞错。
- **扫描缓存防复活**：复用缓存结果不再整份写回；仅按活跃扫描路径追踪失效代数并在扫描结束回收；flush CAS 提交后复查失效代数，删除在 CAS 前并发失效的条目，确保过期快照不会复活。
- **候选与别名校验**：移除 `兔子舞` 匹配中未校验艺人/专辑/时长的 `penguinsgame` 快捷分支，统一由 Gelato 双语别名约束放行；旧持久化计划缺少 `SelectedSite` 观测或未观测 `SelectedCandidateID` 时失败关闭，不再无条件注入候选队列。
- **发布校验**：`CheckManifest` 仅放行根 `Contents/_CodeSignature`、嵌套 `.app/Contents/_CodeSignature` 与 `.framework/.../_CodeSignature`，继续拒绝普通目录 `_CodeSignature`；目录符号链接解析真实目标，断链或逃出 bundle 拒绝，bundle 内合法链接跳过重复遍历。
- **回归与验证**：补充对应回归测试与 `-race` 并发测试；`go build ./...`、`go vet ./...`、Windows/Linux 交叉构建及 `internal/smoke`、`internal/releasegate`、相关 `internal/app` 测试通过。

MusicOps 1.0.100

- **安全与发布边界加固（审阅 issue 1 / issue 4 清零）**：歌词/封面抓取与封面代理强制公网地址策略（DNS 解析后校验 IPv4/IPv6、禁用环境代理绕过、每次重定向复检）；人工/AI 审核 `accept` 校验候选必须来自观测候选；歌单/预检不再向回环地址携带 Vault 凭据，生产模式禁用回环 catalog 覆盖；`startSearch`/`downloadJob` 使用任务级互斥与凭据代次 CAS 防止并发覆盖或删除；`workflow_yml` 输入改由环境变量传递并校验；旧库迁移任务消息清除全部凭据关键字；`mediatx` 按名称加锁并原子发布、回滚校验摘要；容器入口使用 `mktemp` 防符号链接；`releasegate`/`smoke` manifest 拒绝路径穿越并校验文件集合；`audiopublish` 独立临时文件与目录锁；`lrc`/`flactags` 在不支持硬链接的文件系统回退 `O_EXCL` 写入；`dataengine` 仅清理自有临时文件并写入初始化标记；`secretGen` 设置上限与全局序列；路径组件按 GOOS 区分并拒绝 Windows 保留名；SQLite URI DSN 正确转义。
- **业务链路修复（审阅 issue 2 清零）**：网易云歌单全部曲目不可取时返回错误，不再覆盖本地完整歌单/订阅；Gelato 兔子舞别名增加曲名/专辑约束；通用 FLAC 标签写入补齐 `ARTIST`/`ARTISTS` 摘要；`releaseidentity` 不再把曲目标题与观测专辑标题做版本词冲突误判；AI 翻译超时纳入 stop-error 并受整体截止时间约束；歌词回填可覆盖零字节/占位 `.lrc`；`ingestDownload`/`ingestPlaylistStream` 在 `Release` 成功后失败时回滚当前曲目；upgrade 审核报告保留 `QualityImproved`；`playlistSlug` 支持纯中文并 slug 化 intake 歌单 ID；修复 `allSameAlbum` 零 ID 误判与 `songversion` 同名限定词去重；歌单流发布改为先新索引后删旧文件，并新增 `RollbackPublished` 清理孤儿文件，避免旧/新文件双丢。
- **迁移、去重与维护（审阅 issue 3 清零）**：桌面壳旧配置迁移失败不再阻断启动；`sitefree` HTML 畸形标签边界保护；旧库 live 迁移支持仅元数据模式、逐条跳过冲突/缺失记录并修正 SQLite DSN；`duplicateRestore` 可续跑并流式计算哈希；`duplicateMerge` 标签修改支持事务回滚；`compilationMerge` 逆序回滚并写入回执；`compilationMerge`/`artistFolderRelocate` 纳入 `duplicateMu` 串行保护；所有读改写设置迁移至 `casMutateJSON`/`updateJSONSetting`/`updateTypedSetting`，扫描与重复缓存增量更新。
- **性能与生命周期（审阅 issue 4 清零）**：仅补歌词 sidecar 时不再整文件备份；任务列表消除 N+1 读取并复用已发布根缓存；`/v1/library/files` 分页与歌手目录整理增加缓存/索引；后台 goroutine 纳入 `App.Close` 等待；歌单并发入队替换任务按 `baseJobID` 原子创建；修复生命周期关闭竞态、`mediatx` 替换冲突恢复与订阅旧版大写 ID 兼容。
- **测试与构建**：新增覆盖上述边界的 Go 回归测试；`go build ./...`、`go vet ./...` 与除 `internal/app` 外全部 `go test` 通过（`internal/app` 仅剩本机缺少 ffmpeg 的既有解码相关测试失败）；Windows/Linux 交叉构建通过。
- **第二轮复核残留清零**：Discogs 请求体地址覆盖生产禁用且覆盖地址绝不携带 Vault Token；歌词服务鉴权改为按 `host:port` 绑定并迁移旧 host-only 凭据，测试改址无论 HTTP/HTTPS 都须重填鉴权；本机 MusicBrainz 通过曲库设置项 / `MUSICOPS_CATALOG_BASE_URL` 白名单恢复并明确报错；旧版大写 `.m3u` 歌单在订阅/附加/检索/截断回退全链路兼容；`lrc`/`flactags` 硬链接不支持识别兼容 Windows 原始错误码；路径组件全平台拒绝 `\` 与 ASCII 控制字符；`RollbackPublished` 损坏专辑槽/CAS 失败安全清理并补相册索引；`audiopublish` 同 RequestID 并发正确 replay 且回滚持同一路径锁；`updateJSONSetting` 不写空值键；`secretGen` 淘汰同步清理凭据保证活跃回滚；`dataengine` 初始化标记原子写入并可恢复半截标记；Plex/Navidrome/AI/歌词/qBittorrent 设置保存按设置键串行化保证 Vault 主机绑定一致。

MusicOps 1.0.99

- **刮削自动翻译**：`POST /v1/ai/translate` 的翻译逻辑抽成可复用的内部助手；整库/单文件刮削、歌单入库在写入歌词前自动为外语歌词追加简体中文译文（保留 LRC 时间轴与元数据，跳过中文歌词/作曲作词信息，AI 未配置或失败时保持原文不阻断刮削）；艺人资料查询在非中文简介上附带 `text_zh` 简体中文译文。
- **网易云 Cookie 登录态检查**：新增 `GET /v1/settings/streaming/netease/status`，仅返回 `saved/logged_in/vip_type/nickname/code` 等状态，不返回 Cookie 本身，供定时巡检与管理员失效提醒使用。
- **新翻译助手测试**：新增歌词双语翻译、中文跳过/幂等/英文凭据跳过、AI 未配置回退与 Cookie 登录/失效状态接口测试。

MusicOps 1.0.98

- **语言与版本限定词补全**（`internal/songversion`）：补充 `普通话/汉语/广东话/台语/闽南语/客家话`、`DJ 版 / DJ Mix`、`TVsize` 等版本词，并纳入专辑版本冲突判定；保留 `DJ Got Us Fallin' In Love` 等正常歌名不误判。
- **流媒体选源版本校验加固**（`internal/app/streamengine.go`）：歌单候选显式复核标题版本冲突（保留 Gelato 兔子舞 remix 别名）；修复仅存在旧 `Identity.Payload` 曲目名时误用专辑名比对标题的问题；订阅单曲的引擎检索优先使用“艺人 + 曲名”，减少仅按专辑名检回其他版本/合辑的情况。
- **网易云单曲检索专辑版本过滤**（`internal/app/netease.go`）：无 `PlaylistTrack` 的单曲检索也拒绝专辑带 `Live/粤语版/普通话版` 等额外版本限定词的候选；标题版本词归一化与流媒体选源共用 `foldPlaylistMatchText`（`internal/app/netease_recovery.go`）。
- **回归测试**：新增语言/版本词、歌单标题与专辑版本拒绝、旧版歌单身份标题恢复、订阅检索词、网易云单曲专辑版本过滤等测试。

MusicOps 1.0.97

- **移除未使用的 DSP/OPRA 模块**：服务器对音乐播放与音效无消费方，删除 `internal/media/dsp/`（含内嵌约 1 MB OPRA 数据与 6 个 `/v1/media/dsp/opra/*` 接口），缩减二进制体积；仅被 DSD 测试生成器引用的 `sdm` 迁移至 `playback/dsdio/sdm`。
- **新增离线内容指纹接口**：`POST /v1/media/fingerprint` 无需 ffmpeg/fpcalc 即可计算 FLAC/MP3/M4A/OGG/WAV/APE/WV/AIFF/DSF/DFF 与标签无关的内容指纹，支持单文件与最多 200 条批量，用于去重与跨库比对。
- **新增元数据规范化接口**：`POST /v1/media/metadata/normalize` 暴露艺人署名拆分、标准艺人串、标题 feat 嘉宾、合辑占位判定、发行类型/版本后缀解析、流派拆分与古典目录号识别。
- **新增歌曲版本冲突判定接口**：`POST /v1/media/titles/compare` 复用流媒体选源同一套规则，返回双方版本限定词与标题/专辑版本冲突结果，便于入库前复核候选。
- **文档同步**：移除 OPRA 相关说明并补充上述接口示例。

MusicOps 1.0.96

- **媒体资料与整理能力**：新增 `/v1/media/*` 接口与 `internal/media` 纯 Go 模块，覆盖外部资料源（MusicBrainz、LRCLIB、Cover Art Archive、Fanart.tv、TheAudioDB、Wikidata、Wikipedia、Commons、AcoustID）、歌词/发行/封面/艺人资料、曲库文件解析、响度与 ReplayGain 建议、Chromaprint 指纹识别、整理分组预览与字段多层解析、标签差异预览、歌单草稿（保序去重与时长汇总）、名称近似与错字修正、Last.fm/ListenBrainz 听歌记录提交。
- **声学相似与每日推荐**：内置声学向量/标签索引（支持增量 Upsert、按 ID 删除、写时复制与确定性落盘）、相似/多种子/每日混合推荐与流派标签统计。
- **内置 OPRA 耳机均衡目录**：`/v1/media/dsp/opra/*` 提供厂商/产品/EQ 检索、映射（最多 32 段并钳位）与 AutoEq/Equalizer APO 文本导入，可直接转换为 `dsp/peq` 段参数；数据按 CC BY-SA 4.0 保留来源与许可说明。
- **选源与选版修复**：歌曲版本冲突识别接入选源/恢复链路，降低错版（如语言/版本不符）音频入库概率。
- **接口加固与成本优化**：请求体上限明确拒绝超限；曲库相对路径增加符号链接逃逸校验；封面内容寻址缓存支持长期缓存与 `If-None-Match` 304；听歌记录走统一出站代理客户端并支持播放门槛过滤；索引落盘移出读锁且按 ID 排序。

MusicOps 1.0.95

- **多歌手专辑艺人标签补齐（Navidrome 合作专辑归属）**：在保持 `ALBUMARTIST` 单值主艺人（兼容 Plex）的同时，写入多值 `ALBUMARTISTS` 标签，供 Navidrome 把合作专辑挂到每位合作歌手主页。修复 1.0.94 后 Navidrome 点击第二歌手看不到合作专辑的问题。
- **回归测试**：更新多歌手标签与 scrape 断言覆盖 `ALBUMARTISTS`。

MusicOps 1.0.94

- **Plex 多歌手标签修正**：`ARTIST` 只写入主艺人，完整多歌手列表保留在多值 `ARTISTS` 标签（供 Navidrome/OpAmp 多歌手解析）。Plex 不拆分 `" / "` 并把分隔符当成歌手名字、还会把重复 `ARTIST` 用 `;` 拼进 `originalTitle`；改为单值主艺人后 Plex 曲目艺人恢复为干净的主艺人名，合作信息保留在歌名/`ARTISTS` 中。
- **回归测试**：更新多歌手标签写入断言。

MusicOps 1.0.93

- **合辑封面扫描性能**：全库自动化检查目录封面时，首个可读曲目标签判定为非合辑即停止继续读取该目录其余文件，避免缺目录封面的普通专辑被逐首读取元数据。

MusicOps 1.0.92

- **Qobuz 直下 POST artist/title 回落匹配**：当 Qobuz 仅以艺人本名登记（如 `Tim Bergling` 而用户传 `Avicii`）导致严格艺人匹配失败时，显式 `artist` + `title` 请求退回仅按标题与版本限定词严格匹配并按相关度取首个候选，修复 POST JSON 直下返回 404。

MusicOps 1.0.91

- **歌单原专辑优先，根除合辑错版本**：`hasPlaylistRow` 跨专辑匹配不再让群星 / Various Artists 合辑里的同曲副本满足明确指向原专辑的歌单行；原专辑入库后歌单会使用原版本，显式选择合辑歌单的行仍按合辑专辑匹配。
- **合辑目录统一封面**：流媒体入库、种子入库与全库自动化扫描会为缺少目录封面的合辑目录写入确定性的 `cover.jpg`（优先保留已有合法封面），避免 Plex / Navidrome 把某首单曲内嵌封面误当成整张合辑封面。新增 `flactags.ReadFrontCover` 仅读元数据块中的前封面。
- **Qobuz 直链接口修复**：Basic Auth 按 README 接受任意用户名（密码仍常量时间比较），兼容 `-u anyuser:<WebUI密码>`；Qobuz 候选匹配合并曲目艺人与专辑艺人，修复 POST JSON 指定 `artist/title` 时因艺人本名/艺名差异返回 404；POST JSON 同时支持 `q` 与 `query` 字段。
- **回归测试**：新增合辑错版本防护、合辑目录封面写入/保留/扫描补齐、Qobuz 任意用户名认证与 GET/POST 直下测试。

MusicOps 1.0.90

- **多歌手展示分隔符修正**：`ARTIST` 单值展示串由 `" • "` 改为 `" / "`。Plex/OpAmp 的 `line_credits` 解析器支持 `/`、`&`、`,`、`;`，不支持 `•`；改用 `" / "` 后 Plex 曲目/专辑艺人可在 OpAmp 中拆成多个可点击的独立歌手并正确进入歌手主页；`ARTISTS` 多值标签保持离散歌手列表供 Navidrome/Roon 使用。`splitPlaylistArtists` 仍兼容旧版 `" • "` 字符串读回。
- **回归测试**：更新多歌手展示串断言。

MusicOps 1.0.89

- **多歌手标签标准化（`ARTIST` 展示串 + `ARTISTS` 多值）**：
  - FLAC/Vorbis 统一写入：`ARTIST` 存单个展示字符串（`" • "` 连接，避免 Plex 把重复 `ARTIST` 注释用 `;` 拼进 `originalTitle`）；多歌手时写入多值 `ARTISTS` 标签（Picard/Navidrome/Roon 约定）；`ALBUMARTIST` 只保留主艺人，避免 `A、B` 被识别成单个歌手。
  - `netease_album.go`：重写 `splitPlaylistArtists`，支持括号内不拆、`、;；／`、带空格 `/`、`feat./ft./featuring`（含 `feat.初音ミク`）、带空格 `•` 拆分；`syncArtistTagAliases`、`writeFLACTags`、`writeGenericFLACTags` 同步清理 `ARTIST_CREDIT`/`ARTISTS_CREDIT`/`ARTISTS_SORT`/`ALBUM ARTIST`/`ALBUM_ARTIST`/`ALBUMARTIST_CREDIT`/`ALBUMARTISTS`/`ALBUM_ARTISTS`/`ALBUMARTISTS_CREDIT`/`ALBUMARTISTS_SORT` 等旧别名。
  - 各来源（网易云/Qobuz/流媒体引擎）不再用重复 `ARTIST` 写多歌手，读取统一走 `fileArtistValues` 兼容多值 `ARTISTS`。
  - 回归测试覆盖多歌手拆分、规范化写入与别名清理。

MusicOps 1.0.88

- **全量审阅回归修复（标签与刮削）**：
  - `playlist_scrape.go`：歌单/整专刮削暂存写标签时保留源 FLAC 已有的有效 `ARTIST`/`ALBUMARTIST`（仅做多歌手规范化与别名清理），仅在缺失时用计划艺人补齐，修复 1.0.87 导致整专每首歌被统一改写成同一歌手的回归。
  - 入库目录取主艺人（`download.go` / `playlist_stream.go`），不再生成 `A _ B` 合并歌手目录；非合辑 ALBUMARTIST 清洗也归一为主艺人（`library_selected.go`）。
  - `scrape_batch.go`：仅需补歌词 sidecar（标签无变化且无内嵌封面）时不再提前返回 `unchanged`；多艺人回退拼接改用 ` / ` 分隔。
  - `media.go`：`writeFLACTags` 统一加路径锁避免并发读-改-写互相覆盖；删除 `ARTIST`/`ALBUMARTIST` 时同步清理 `ARTISTS`/`ARTIST_CREDIT`/`ALBUM ARTIST`/`ALBUM_ARTIST`/`ALBUMARTIST_CREDIT` 别名；`generic_tags.go` 优先读取规范的 `albumartist` 键；网易云 `DATE` 写入判断同时检查 `YEAR`/`DATE`。
- **网易云 Hi-Res 真伪校验加固**（`netease_quality.go` / `netease.go` / `streamengine.go`）：
  - 高于 44.1kHz 的 FLAC 在解析失败、频谱分析失败/未完成或任务取消时按“未验证”拒绝并回退 `lossless`，不再把无法验证的 Hi-Res 当无损入库；被取消的核验直接终止流程。
  - 多窗口（前/中/后三段）频谱分析并取最高高频能量，降低安静段误杀；`hires` 单层下载失败、返回非音频或 FLAC 损坏时继续尝试 `lossless`，仅鉴权/限流错误立即终止。
  - 内置网易云下载引擎回退路径同样执行频谱校验；回落说明按实际采样率输出（44.1kHz/48kHz/96kHz 等）。
- **AI 翻译接口加固**（`ai_translate.go`）：
  - 按上游错误类型返回明确状态码与 code（`AI_AUTH_FAILED` / `429 AI_RATE_LIMITED` / `503 AI_UNAVAILABLE` 等）；批量失败仅在契约/输出格式类错误时回退逐条，鉴权、限流、瞬态错误不再放大请求。
  - 多行文本（歌词等）强制走单条保留换行结构；按 `MaxOutputTokens` 预算拆分批量；新增 3 并发槽位限制与 6 小时/512 条结果缓存；空译文报错，提示词声明待翻译文本为不可信数据，限制 `target_language` 长度。
- **回归测试**：新增 AI 翻译（限流不扇出、多行单条、缓存命中）、网易云 Hi-Res（未验证/损坏 FLAC/单层下载失败回退）、歌单刮削保留源 ARTIST 等用例。

MusicOps 1.0.87

- **多歌手作品标签规范化**（`internal/app/netease.go` / `streamengine.go` / `qobuz.go` / `netease_recovery.go` / `catalog.go` / `library_selected.go` / `playlist_scrape.go`）：
  - `ARTIST` 保持多值并新增按 `feat.` / `ft.` / `featuring` 拆分；`ALBUMARTIST` 统一取主艺人单值，不再输出 `A / B` 这类被 Plex 当成单个歌手名、被路径规则拼成 `A _ B` 的合并值。
  - 写入前同步清理陈旧的 `ALBUM ARTIST`、`ALBUM_ARTIST`、`ALBUMARTIST_CREDIT`、`ARTISTS`、`ARTIST_CREDIT` 别名；`writeFLACTags` 在写入 `ARTIST`/`ALBUMARTIST` 时同样清理，避免同一首歌在多端被识别成简体/繁体/英文多个歌手。
  - 歌单抓取暂存写标签同样拆分多歌手并只写主艺人 `ALBUMARTIST`，避免新入库曲目再次产生合并歌手。
  - MusicBrainz 目录补全的 `AlbumArtist` 也取主艺人，避免标签补全重新写回合并歌手。
- **FLAC 通用写标签保留多值**（`internal/app/generic_tags.go`）：
  - `writeGenericTags` 对 FLAC 改为通过 `flactags.Write` 直接更新 Vorbis Comment，保留多值 `ARTIST`、封面与其他未修改注释，不再用 ffmpeg 把多个值用 ` / ` 拼成单值；非 FLAC 继续走 ffmpeg 流复制路径。
  - `probeGenericAudio` 读取 FLAC 时直接解析多值 `ARTIST`/`ALBUMARTIST`，避免 ffprobe 折叠重复注释导致刮削按单歌手处理。
- **回归测试**（`internal/app/multi_artist_test.go`）：覆盖 feat 拆分、主艺人选择、别名清理、多值 FLAC 写入与标签键映射。

MusicOps 1.0.86

- **网易云音质优先真 Hi-Res 并拒绝假 Hi-Res**（`internal/app/netease.go` / `netease_quality.go`）：依次探测 `hires` → `lossless`；对高于 44.1kHz 的 FLAC 用内置 ffmpeg 解码采样并做频谱分析，识别 22.05kHz 以上无有效能量的升频/AI 扩频假 Hi-Res 并跳过，自动回退到 44.1kHz 真无损并把选源原因写入入库说明。
- **统一 AI 翻译接口**（`ai_translate.go` / `aiclient.go`）：新增 `POST /v1/ai/translate`，复用已保存的 MusicOps AI 配置（Responses API 的地址、模型与 Vault Key），支持单条/最多 12 条批量翻译；未配置 AI 时返回 `503 AI_NOT_CONFIGURED`。
- **代码审阅 15 条修复**：
  - 批量刮削分离内嵌 LYRICS 标签与 sidecar 写入条件，`overwrite=false` 时不再用缺失副本覆盖已有可用歌词；双拼写 sidecar 与多值 LYRICS 任一可用即保留；零字节/占位 sidecar 走覆盖修复；元数据补齐歌词字段锁直接按专辑 guard 判定并涵盖早退分支，歌词服务返回空时仍用现有内嵌歌词补齐 `.lrc`。
  - 自动维护：`embedded` 模式仅对 FLAC 且确认存在/成功内嵌封面后才删除同名 jpg，非 FLAC 与硬链接 FLAC 保留 sidecar；检测条件与写入器对齐，消除「干净 sidecar 无内嵌标签」与「目录有效封面 + 损坏 jpg」造成的永久回填；回滚不再重复拼接根因。
  - 工作流 `needs_review` 索引回填增加基于 root 索引值的 CAS 条件与冲突重试，并清理已转出/已删除/值与当前不符的陈旧索引行。
  - 去重别名恢复 `restoreAliasedRelease` 在路径变化时同步删除旧路径 release/album 二级索引。
  - 搜索启动、暂停/取消、下载控制、歌单 supersede/enqueue、令牌核对/回退、孤儿恢复与 WAV 批处理等所有幂等请求 ID 统一经过有界生成器。
  - 流媒体 FLAC 校验与转码统一优先解析安装包内置 `tools/ffmpeg(.exe)`，再回退 PATH；缺失时仍 fail-closed。
  - URL clean-origin 校验补充 `ForceQuery`、裸 `?`/`#`；Navidrome 解析 Subsonic error code（40/41/42/43/44/50）与 HTTP 401/403 归类 `ErrAuthFailed`，错误密码不再误报服务不可用；通用格式未确认目录刮削透传 `overwrite`。
- **配套 tgbot 审阅修复**（musicops-tgbot）：修复订阅失败仍登记 owner、无协议/短链网易云歌手链接规范化、目录分页异常与完整度透传、iTunes 歌手严格匹配、歌曲时长优先排序、feat/ft 词边界、歌单 DB/HTTP 过滤与禁止同名认领覆盖、QQ 短页声明数校验、flow 迟到密码 tombstone、告警冷却与 match_stage 延迟构建 client 等 15 条。

MusicOps 1.0.85

- **修复 #26 全部残余与回归**：
  - 流媒体 FLAC 全帧解码校验在找不到 `ffmpeg` 时改为 fail-closed（拒绝未校验音频入库），不再静默返回成功。
  - 自动维护遵守歌词/封面的 `embedded` / `sidecar` 写入模式：`embedded` 只内嵌封面并清理同名 jpg；自动维护写 sidecar、内嵌封面与刷新摘要合并为事务，失败按序回滚并恢复原音频/sidecar。
  - 失败下载人工重试的幂等请求 ID 改走有界生成器，长任务 ID 不再触发 `INVALID_REQUEST`。
  - 发行路径二级索引在 `Relocate`、`indexRecordAt` 替换与 `pruneMissingIndexed` 清理时同步删除旧路径索引，避免陈旧行残留。
  - 元数据补齐分离内嵌歌词与 sidecar 条件：已有可读 `.lrc` 在未勾选覆盖时不再被目录歌词替换，只补缺失副本，并保留损坏占位 sidecar 的修复能力。
  - 冒烟门禁显式校验 `jobs` / `count` / `receipts` 字段存在与类型，并重算转码输出文件 SHA-256 与回执摘要比对。
  - 工作流新增 `needs_review` 二级索引（含旧库一次性回填与原子维护），待审核列表改为仅扫描待审核索引，不再全量扫描历史任务。
- **tgbot #6 配合修复**（musicops-tgbot）：网易云歌手链接单次入库规范化为站点歌手 ID 作为 `subject_id`；每日推荐只认领带 `[MusicOps Daily]` 注释或已登记的受管歌单；iTunes 目录分页移除 5 页硬上限并输出 `truncated`/`reason`；catalog-map 索引标明完整性并在未命中或投影不完整时回退 `search3`；`nav_db` 查不到或过滤歌单时回退 HTTP 校验。

MusicOps 1.0.84

- **自动维护与刮削识别目录级封面**（`internal/app/library_automation.go` / `scrape_batch.go`）：新增 `automationCoverCache` 与 `folderHasValidCover`，识别目录级 `cover/folder/front.(jpg|jpeg|png)` 封面（与 Navidrome / Plex / Roon 的目录封面规则一致）。已有目录封面的专辑不再被判为缺封面并在自动维护中重复刮削，刮削写 sidecar 时也不再覆盖/重复写入已有目录封面的曲目。
- **标签清洗拦截问号占位歌手**（`internal/app/tag_hygiene.go`）：`ARTIST` / `ALBUMARTIST` 仅由单个或多个问号（含全角 `？`）或空白组成时一律视为垃圾值拦截，避免历史乱码被写入；保留合法歌曲名/专辑名中的单问号（如 `?`、`？`）。
- **回归测试**（`internal/app/metadata_safety_test.go`）：覆盖目录级 `Cover.jpg` 识别与单问号歌手垃圾值判定。

MusicOps 1.0.83

- **版本对齐全面加固（应用内入库与歌单匹配）**：
  - 新增统一版本限定词包 `internal/songversion`，按词边界识别 `live / remix / acoustic / instrumental / 伴奏 / karaoke / cover / demo / sped up / slowed / 0.8x / tv / anime / 语言版` 等，并严格双向比对；修复 `Alive/Demons/Discover` 子串误判与 `0.8x`、`TV Size`、`acoustic`、`伴奏` 等漏判。
  - NetEase 检索遇到持久化 `NeteaseSongID` 不再退而命中其它版本；专辑补全使用 `NeteaseAlbumID` 精确锚点并仅保留目标曲目；辅助流标题+时长恢复补充歌手校验与 10 秒时长收敛；音源 URL 按 hires→lossless→exhigh 逐级挑选无损，使用魔数识别真 FLAC。
  - Qobuz 排名移除丢弃 `Version` 的裸标题降级；直连下载在指定歌手/标题时不再返回首个任意结果；整专升级校验覆盖所有本地曲目。
  - 单曲/补专任务记录 `PlaylistTrack` 与期望时长，下载包只入库与目标曲目版本/歌手/时长一致的文件，并在中途失败时完整回滚。
  - `reviewmatch` 与 `searchdecision` 的版本/版次冲突判定复用统一版本词规则。
- **订阅与歌单同步修复**：
  - 取消每次核对 100 个专辑组硬截断，支持庞大歌单完整排队；修复分页 20 页上限（QQ/酷狗/Apple Music/YouTube）与网易云歌手曲目分页。
  - 网易云歌单详情按 `trackIds` 原顺序保留重复曲目、灰歌不误判截断、失败分批保留前缀；歌曲详情 100 首/批、200 批、节流与 429/5xx 重试；响应上限 8MB。
  - 非网易云多曲订阅专辑具备已确认身份，不再卡死 `needs_review`；`needs_review` 任务同目标复用不反复取消；任务 key 纳入 `NeteaseAlbumID`；专辑标签后缀匹配修复 `Hits` 误命中 `Greatest Hits`；订阅进度写回不再覆盖用户并发修改；歌词在库检查并发提升至 4。
  - 远端歌单截断时把远端新增曲目合并进本地完整名单，而非丢弃。
- **元数据、封面与自动维护**：
  - 修复自动维护新检查点/崩溃恢复后永不调度的问题；自动封面刷新遵守字段锁且不覆盖有效歌词/封面；刮削批量响应字段兼容修正，失败项才释放冷却。
  - 非 UTF-8 标签的 FLAC 不再被误判为 `flac-lossy`；多艺人/群星专辑按 `ALBUMARTIST` 正确分组刮削；通用格式标签写入接受标准 ffmpeg 键名并增加硬链接保护；重复文件恢复校验 CAS 结果并记录回滚错误；外部封面回退不再因时长未知全部落空。
- **稳定性与安全**：
  - 日志脱敏补充 `Bearer` 令牌与 `token/access_token/refresh_token/client_secret` 等字段；主服务与数据服务优雅关闭增加 30 秒超时；Navidrome/Plex 响应体读取增加上限；LRC 解析兼容 UTF-8 BOM 与 UTF-16 LE/BE。

MusicOps 1.0.82

- 防止非合辑单曲入库继承上游 `Various Artists` 或 `COMPILATION=1` 标签（`library_selected.go` / `qobuz.go` / `netease.go` / `streamengine.go`）：新增 `sanitizeNonCompilationAlbumArtist`，当非合辑专辑/单曲已明确具备具体艺人时，阻止上游合辑标签覆盖并清理误带的 `COMPILATION=1`。
- 兼容 qBittorrent `5.3.x`（`qbittorrent.go` / `qbittorrent_settings.go`）：将支持版本范围由 `4.6.0-5.2.2` 扩展至 `4.6.0-5.x`，并在配置测试时明确区分 `UNSUPPORTED_VERSION` 错误码。
- 支持内网与 Docker 同网段明文 HTTP 歌词/封面服务（`lyrics.go` / `artwork.go`）：在保持公网地址强制 HTTPS 的前提下，允许 `http://lrcapi:28883` 等同机/Docker 单标签内网服务名保存、免鉴权连通测试与刮削调用。

MusicOps 1.0.81

- 修复发布工作流 `desktop-release.yml` 中 `docker_latest` 任务因未直接依赖 `windows` 任务导致 `RELEASE_VERSION` 为空而无法自动推进 Docker `latest` 标签的问题。

MusicOps 1.0.80

- 修复流媒体入库覆盖原文件元数据标签、普通歌曲与自动维护缺封面问题：
  - **保留既有标签并置底写入来源标记**（`library_selected.go` / `qobuz.go` / `netease.go` / `streamengine.go`）：新增 `mergedRawWithMusicOpsSource` 与 `readFLACRawTags`，在写入 `MusicOps source=...` 注释时深拷贝并保留原有的 `DATE`、`TRACKNUMBER`、`DISCNUMBER`、`GENRE`、`ISRC`、`LYRICS` 等全部 Vorbis Comment 字段，彻底避免清空原文件标签。
  - **Qobuz 与网易云元数据补全与普通歌曲封面嵌入**（`internal/qobuz/client.go` / `qobuz.go` / `netease.go` / `netease_album.go`）：`Track` 补齐 `DiscNumber`/`ReleaseDate`/`Genre`/`CoverURL`；`neteaseSong` 补齐 `TrackNumber`/`PublishTime`；普通网易云与 Qobuz 入库时在原 FLAC 缺封面或缺曲目号/日期时自动补嵌封面并补写缺失字段。
  - **自动维护刮削写入 FLAC 内嵌封面与外部封面回退**（`library_automation.go` / `library_ops.go`）：`writeAutomationArtworkMode` 写完 sidecar 后同步向 FLAC 嵌入 `PICTURE` 前封面并刷新发布摘要；`fetchArtworkContext` 在 LrcAPI 无结果时回退 Apple Music / Deezer 公开目录封面。

MusicOps 1.0.79

- 修复 3 项跨平台与并发 CI 单测回归：
  - `library_selected.go`：`ffprobe` 标签白名单补充 `album_artist`，兼容新版 ID3v2 MP3 `TPE2` 专辑艺人解析（修复 `TestLibraryWorkflowExpandAcceptsMultiArtistAlbum`）。
  - `taskrepo`（`tasks.go` / `repository.go`）：并发 `Claim` 与 `apply` 的 CAS 重试次数提升至 128 轮并将单轮退避封顶收紧至 2ms，消除 Windows 高并发场景下偶发 `ErrStale` 失败。
  - `app.go` / `auto_review.go` / `token_reconcile.go` / `token_chain_test.go`：为 `App.now` 时钟函数增加 `nowMu` 读写锁保护及测试原子时钟，彻底消除 `-race` 数据竞争检测告警。

MusicOps 1.0.78

- 修复歌单/歌手订阅在远端返回截断或预览名单时直接丢弃远端新增曲目的缺陷（`subscriptions.go`）：即使远端响应因灰色/不可用曲目触发截断（且无论远端返回曲目数是否大于等于本地缓存数量），均改为将远端新出现的曲目合并追加到本地完整名单、更新本地 `.m3u` 并立即入队，同时保留本地历史完整名单不丢失。

MusicOps 1.0.77

- 彻底清零复核 Issues **#24（14 条未修 + 27 条部分修复）** 与 **#25（32 条新增缺陷）** 全部问题，并保留 `MusicOps source=...` 注释置底：
  - **高危与跨平台（#25 H1/H3）**：修复 Roon 扩展 token 主机绑定读写不一致并兼容旧字面量 `"roon"` 自动迁移；抽离 `isUpdateInstallConfirmed` 至无 build tag 文件修复 Linux `go vet`/`go test` 编译。
  - **发布流水线与供应链安全（#24 16-R04/R05、#25 M18~M21）**：保留 macOS arm64 与 Intel amd64 双架构构建并为 Intel 预编译 `ffmpeg`/`ffprobe` 补齐精确 SHA-256 强制校验（不移除 quarantine）；`native-core.yml` 接入 `desktop-release.yml` 作为发布阻塞门禁；Docker tag 严格禁止覆盖且 `latest` 推进加入语义版本单调守卫；发布分支守卫限定 `main` 与 `codex/release-*`。
  - **下载、曲库、媒体与协议全链路补齐（#24 & #25）**：统一受控发布与入库名称清洗；网易云二次流媒体回退增加预算上限；迁移中断重试补齐首轮已入库回执；裸专辑搜索不再绕过核身门禁；qBittorrent 含端口凭据自动迁移旧键；媒体抓取走应用内代理同时保留 SSRF 防护；消除控制端点与执行器重复删种；FLAC 音频校验增加帧同步码与 `ffmpeg` 全帧解码校验；`audiorelease` 流式校验/分页回填/崩溃 `.partial` 自愈/过期二级索引清理；`rpc` checkpoint 原子回执幂等；`lrc` 非覆盖写接入生产路径；`docker-smoke` 改用命名卷消除宿主机 `0777`。

MusicOps 1.0.76

- 彻底清零静态审查 GitHub Issues **#9 ～ #19 全部 132 项 P3 问题**，完成独立全量代码审阅、四平台交叉编译与 27 个核心包全量单测验收：
  - **CI / 工程与发布（#18）**：彻底修复 macOS Intel (`macos-15-intel`) `brew install ffmpeg` 从源码编译 100 分钟超时问题（改用 GitHub Releases 固定预编译 `ffmpeg-darwin-x64` / `ffprobe-darwin-x64` 二进制）；`docker-smoke` 改用粘滞位 `01777`、`token_reconcile` 兜底续跑 held 任务、同步 `docs/Docker部署.md` 与 `docs/运维与恢复说明.md`、清理废弃 `packaging/smoke_engines.py`。
  - **HTTP / WebUI / 凭据与桌面（#9 / #10 / #19）**：`reviewWorkflowJobs` 流式分页、WebUI 轮询句柄去重与指数退避/分块提交/保留提示、回环 HTTP `lyricsAuthSaved` 对齐、Cookie 并发检查与 CAS 安全合并、Qobuz/Plex/Navidrome Vault 写失败回滚、Qobuz 跨主机重定向剥离认证头与并发内存上限、`netproxy` 大小写不敏感清洗与密码脱敏、桌面 `core-start.lock` 防双开与 64 KiB 有界 stderr 缓冲、CLI `--wait` 与超时溢出校验。
  - **下载 / 曲库 / 歌单 / 刮削 / 媒体与迁移协议（#11 ～ #17）**：`audiorelease` 引用计数路径锁/流式摘要/`ErrMissing` 修复、`flactags.ReadFile` 改流式仅读元数据、`wavflac` 非 8 倍数位深与 Latin-1/UTF-8 编码与 RIFF 块解析、`lyrics_backfill` 纳入后台追踪与有界失败列表、CSV 流式行上限与毫秒时长上界、MusicBrainz 发行目录翻页、网易云媒体下载逐跳重定向白名单、`reviewai.Cache` FIFO 上限、`autoReviewAttempts` 实例隔离、`sqlitemigrate` 复用隔离库与空间预检、`taskrepo` 批量抢占与短退避、`tokenledger` 坏 hold 自愈与 1 MiB 行上限。

MusicOps 1.0.75

- 集中清零静态审查 GitHub Issues **#9 ～ #19 全部 P2 问题** 并完成独立全量代码审阅与四平台（Windows / Linux / macOS arm64 / macOS amd64）交叉编译验收：
  - **下载、归档与入库链（#11）**：`mediatx` Replace 中断自愈、完成/候选失败消息按 UTF-8 4000B 边界截断、开放导入幂等键纳入源文件 SHA256、缓存回收释放全局锁并容错 qBittorrent 离线、取消下载实删 qBittorrent 种子、流媒体回退补齐 Checkpoint、IPv6 zone RFC 6874 转义、v2 种子补齐根目录名、`ReconcilePublishedRoot` 保护活动任务、`ErrRequestNotSent` 释放未发送令牌。
  - **曲库、去重、歌单与刮削（#12 / #13 / #14）**：曲库索引/字段锁 fail-closed、令牌账本历史终态淘汰与 `spentKey` 归档、写标签统一刷新摘要与自动化扫描缓存、路径推断防库根当艺人、权限跳过保护剪枝、FLAC 读标签改前缀读取、M3U 无艺人含 `" - "` 互逆编解码、审计缓存按 jobID 位图压缩、YouTube `nextPageToken` 全量翻页、网易云缺失曲目差集防错位、订阅统一 `upsert`、AI 复核仅成功递增计数、CAS 冲突有界重试、4 MiB AI 响应上限、FLAC 标签流式写入。
  - **媒体、迁移、协议与跨模块（#15 ～ #19）**：`audiorelease` 路径锁大小写归一与删文件重发自愈、`wavflac` 唯一临时文件与流式内嵌封面、SQLite 导入 O(1) 流式游标、`tokenledger` 边界账号匹配与 `EXPIRED` 恢复、`open.cd` 分页解析、求解器超时对齐、托管引擎健康检查防重定向与回环校验、桌面进程身份校验与 `Stop` 等待退出、macOS 菜单栏补齐「检查更新」与「开机自动启动」、Win32 回调 `sync.Once` 复用、媒体抓取 SSRF 严格域名白名单与私网拦截，以及全量审阅发现的 `App.Close()` `engineStopping` 并发关闭竞态修复。

MusicOps 1.0.74

- 修复取消任务时按路径裸删库文件的回归（#22）：`Release` 现在返回 `Created`，只有本次真正创建、且没有其他 root 记录引用、磁盘摘要仍与本次写入一致的音频才会被回滚删除；歌词 sidecar 只在本次确实写入时才删除。
- 迁移回退补齐真实标记（#23）：无回执回退按 `migrated` 错误类清理 `needs_review` job，并清理迁入的 token 账本行；清理为 0 时接口返回失败而不是假成功。
- xlsx 导入改为逐单元格累加长度并即时判上限，不再先 `strings.Join` 放大内存（#23）。
- `HEAD` 与 `GET` 同等对待副作用接口的跨站拦截；同源判断兼容默认端口与 scheme，并在反代只改写 `Host` 时依浏览器 `Sec-Fetch-Site: same-origin` 正常放行（#23）。
- 重复提交同一 `job_id` 时先拒绝，避免覆盖后清掉运行中任务的 Cookie 与歌单清单文件（#9）。
- 补齐静态审查中的若干 P2：torrent 空整数解析 panic、小时级限流重试后继任务 ID 重复、intake 间隔溢出与同秒任务 ID、超大 `.lrc` 被刮削覆盖、封面内嵌硬链接守卫取值、LRC 时间戳回绕、AI `ambiguous:null` 被当作 false、非 UTF-8 页面证据切片越界、Qobuz 直下文件名编码、Roon dB 音量判定、multipart 上传预落盘、字段锁并发丢锁、`..` 前缀文件名被跳过、0 字节文件被索引为已发布、WAV 批量遍历上限与批次回滚、Navidrome 失败回显令牌、解密重放整文件读内存、Docker 密码文档与实现不一致。
- 文档与打包说明同步 1.0.74、macOS arm64/amd64 双架构，并修正《启动说明》中“不含 FFmpeg/ffprobe”的过时描述。

MusicOps 1.0.73

- 修复桌面版写请求被 CSRF 中间件拦截返回 403 的回归问题（#20）：桌面代理转发前剥离 `Origin`/`Referer`，同时在同源校验中兼容 `wails.localhost`、`X-Forwarded-Host` 与 `MUSICOPS_ALLOWED_ORIGINS`。
- 补齐验证 Issue #21 中的全部残余 P1 项：SQLite 迁移游标改用精确位置与数值比较；封面解码增加 2500 万像素面积上限防 OOM；`taskrepo.Control` 补齐 `recover` 动作使非工作流转码自动恢复生效；入库中段取消回滚已落盘文件与路径索引；迁移无回执回退支持清理半套残留数据；`playlist-sources` 坏文档自动跳过脏字段并自愈写回；xlsx 列数上限收紧至 256 并限制 8 MiB 输出；对带副作用的 GET 接口同样启用跨站拦截。

MusicOps 1.0.72

- 集中修复静态代码审计（GitHub Issues #9～#19）全部 33 项 P1 高优问题：
  - **安全与鉴权（#9 / #10）**：阻断 `/v1/audio/release` `source_name` 路径穿越；写接口增加同源/CSRF 与 `Content-Type` 校验；严格解析 `loopbackURL` 防止歌单/Discogs 凭据外带；桌面代理改用动态 `CoreHandle` 以支持核心重启无缝重连。
  - **下载、归档与入库链（#11）**：修复归档至 `seeds/` 后重试所有权误判；`audiopublish` 补齐 CAS 失败回滚、过期 path key 回收及 `%02d` 轨号补零一致；引擎音频流增加 `MaxStagedAudioBytes` 防静默截断；bencode 解析增加深度上限防栈溢出；归档/入库期间增加取消检查并避免已落库后误回滚收据。
  - **曲库、去重、刮削与订阅（#12 / #13 / #14）**：消除自动去重与手动合并 ABBA 死锁；修复合并→恢复后再合并隔离区冲突；所有 FLAC/非 FLAC 刮削写入器统一强制 `IdentityConfirmed` 确认门控；订阅手动检查增加在途专辑任务去重；修复 xlsx 行列越界 OOM、Spotify 分页与 `playlist-sources` 迁移格式问题。
  - **媒体、迁移与启动自愈（#15～#19）**：FLAC 校验改为流式解码与单遍 MD5 防 OOM；补齐非工作流转码任务中断恢复；修复历史令牌重放、迁移无回执假回退、非 ASCII 路径 ID 碰撞与 SQLite WAL 漏拷；残缺/不可解 rendezvous 启动自动清理恢复；修正 README Docker `/config` 挂载说明。

MusicOps 1.0.71

- 新增 macOS Intel (`amd64` / `x86_64`) 原生桌面端构建、签名、验收测试与自动发布流程：今后所有正式版本均同时发布 `macOS-arm64`（Apple Silicon）与 `macOS-amd64`（Intel Mac）的 `.pkg` / `.dmg` / `.zip` 安装包及对应校验文件。
- 为 macOS Intel (`darwin/amd64` / `x86_64`) 桌面端新增自动更新支持（自动匹配 `MusicOps-<version>-macOS-amd64.pkg`）。
- 缩短歌单周期订阅的缺失曲目重试冷却时间：由 `7 天` 调整为 `6 小时`，避免因偶发网络波动或临时未命中导致缺失曲目长时间无法重新入队补齐。

MusicOps 1.0.70

- 优化全库歌词封面补齐的服务熔断策略：由「单次上游超时即立即中断整轮」调整为「连续 3 次瞬时失败才触发熔断，任意一次成功或跳过即重置计数」，避免个别冷门曲目在 `lrcapi` 上游（如 `api.lrc.cx`）偶发 10 秒超时就导致整轮剩余曲目提前中止。

MusicOps 1.0.69

- 修复「获取 → 快速入库与周期订阅」粘贴任意平台歌单链接（如 `https://music.163.com/playlist?id=...`）时误将用户歌单 URL 作为 `fetchRemotePlaylist` 的第 4 个测试覆盖参数传入、导致必报 `歌单拉取失败：歌单测试地址只能指向本机` 的缺陷，并将大歌单拉取超时从 45 秒放宽至 120 秒。
- 修复 Windows 桌面端右键托盘点击「检查更新」弹窗选择「是」后无下文的问题：Windows 原生 `MessageBoxW` 确认后返回 `"Yes"` 而非自定义文案 `"下载并安装"`，导致更新流程直接静默返回；现已兼容 `"Yes" / "是" / "Ok" / "下载并安装"`，并将安装包下载超时由 30 秒提升至 10 分钟（版本检查保持 30 秒独立超时）。

MusicOps 1.0.68

- 修复全库自动维护中「音质升级」与「补全专辑」共用同一个 200 任务配额池导致待升级有损曲目过多时把整专补全（`expand`）完全饿死为 0 的缺陷：同时开启两项时自动拆分为独立配额（各 100 项），单开一项时仍独占全部 200 配额，保证每轮自动维护均可双线并行推进。
- 修复 Linux CI 测试环境缺少 `MUSICOPS_VAULT_KEY_FILE` 导致 AI 别名与 qBittorrent 缓存保护单测返回 `503 SETTINGS_UNAVAILABLE` 的问题。

MusicOps 1.0.67

- 修复开启 AI 助手后，检索未命中触发 `researchAlias` 别名搜索时仅修改 `decision.Action = ActionResearch` 而未将 `AIEnabled / AIGrounded / AIProposedQuery` 同步写回 `report`，导致 `workflow.Complete` 门控持续拒绝返回 `complete search workflow: invalid data request`、任务掉入 `RECOVERY_REQUIRED` 并被 `auto_review` 反复重启死循环占满并发槽位的致命缺陷。

MusicOps 1.0.66

- 修复第三方外部客户端（如 `OpAmpHarmony`）通过 `POST /v1/search` 投递未确认单曲任务时直接被判 `IDENTITY_UNCONFIRMED` 滞留待核对、随后被自动跳过且未下载的问题：在 `identify` 阶段新增 `confirmExternalSearchIdentity`，优先调用网易云检索自动补齐曲目/专辑/时长身份，未命中但启用流媒体时凭明确曲名与艺人放行至 Qobuz 优先及多源流媒体无损核验下载链路。
- 修复外部客户端调用 `POST /v1/search` 默认传入 `scene=upgrade` 且不带本地替换基线 `LibraryTracks`、也不带 `source_track_ids` 时，分别触发下载阶段 `missing verified upgrade baseline` 或入队阶段 `409 WORKFLOW_REJECTED` 的问题：自动将此类外部实时搜索归一化为 `playlist` 单曲场景并补齐 `source_track_ids` 占位项。

- 优化调度优先级分层：即时单曲/外部客户端投递（`POST /v1/search`）保持最高优先级 `1`，批量歌单导入与周期订阅展开调整为 `10`（仍高于后台曲库自动维护 `50`），避免后台大歌单长时间阻塞即时点歌与外部软件自动补曲。

MusicOps 1.0.65

- 修复 `audiorelease.RefreshPathDigests` 遇到历史陈旧二级路径索引时报 `library release conflict: release record does not match edited path` 并导致整轮曲库增量索引与四大自动维护中止的致命缺陷，并补充批量摘要刷新单文件降级容错。
- 增量索引单文件限速由 `10ms` 调优至 `2ms`（提速 5–6 倍），并在遍历曲库时自动跳过 `RoonBackup`、`.ndignore`、`.plexignore` 与 NAS 回收站目录。
- 新增统一脏标签识别（空串、`[Unknown Artist/Album]`、`[unknown]`、`??+` 编码乱码、非曲名纯点号占位，精确保留合法《？》/《...》作品名），修复非 FLAC（MP3/M4A）空白标签被路径推断掩盖导致不写回的缺陷，支持刮削自动覆写脏占位符、拒绝写回垃圾目录值，并在写入 `ALBUMARTIST` 时自动清理残留的脏 `ALBUM ARTIST` / `ALBUM_ARTIST` 别名键。

MusicOps 1.0.64

- 修复反复 `IDENTITY_UNCONFIRMED` 的待核对任务在手动点击「AI 核对全部」或后台自动核对时无限原地重试无法消除的问题，重试仍无法确认身份后自动安全跳过结束。
- 新增 `GET /v1/qobuz/search` 与 `GET/POST /v1/qobuz/direct-download` 直下接口（复用 WebUI Basic Auth 认证，直接返回无损/Hi-Res FLAC 文件流，不走完整入库流程），并补充完整 `curl` 接口文档至 README。
- 获取页「快速入库与周期订阅」提至首屏，支持海外无审查歌手搜索订阅（MusicBrainz + Apple Music 多区补全）、全平台歌单/专辑/单曲直达，并支持歌单选择「仅下载歌单单曲」或「下载所属整张专辑」。
- 修复后台自动 AI 核对死循环重审引发的内存持续上涨问题（引入冷却窗口与重试上限），并自动清理无候选的幽灵待核对任务。
- 优先刮削带 `[mm:ss.xx]` 时间轴的 LRC 同步歌词（自动向 LRCLIB 补齐）；修正 DSD（1-bit）音质去重排序，严格保证 `DSD > 24bit Hi-Res > 16bit CD 无损 > 有损`。
- 新增曲库 `.wav` / `.ape` / `.ncm` 自动扫描接口与一键转 FLAC 入口；损坏/0 字节 `.flac` 标记 `corrupt` 缓存防刷屏；为 Windows 外部命令行子进程加 `HideWindow + CREATE_NO_WINDOW` 根治黑框闪屏；修复任务列表分页加载与自动刷新冲突。

MusicOps 1.0.55

- 全量重构信息架构与功能放置：按「获取 → 看进度 → 养护曲库 → 改配置」将顶栏重排为「概览 / 获取 / 任务 / 曲库 / 设置」五大分区，每页只做一类事；下载源并入设置左侧目录并消除多处重复链路条。
- 全新「录音棚铭牌」浅暗双主题视觉（跟随系统深浅色，支持顶栏一键切换浅色/暗色/自动）：浅色采用骨白底纸 `#F3F1EC`，暗色采用深墨绿灰 `#151A18`，以电平绿与削波红按真实运行状态着色，工作台进度升级为 7 段录音棚电平表条。
- 交互全面升级：「获取」页合并歌单链接与关键词检索为同一智能输入框，自动识别平台链接并切换「入库并订阅 / 搜索并入库」；「任务」详情改为右侧滑出式抽屉，关闭后保留筛选与滚动位置；新增 `Ctrl+K` 全局命令面板与页内非阻塞二次确认条；「曲库」收敛为四模块「维护计划」铭牌，低频工具统一归入整理工具。
- 修复超大专辑（如 154 首游戏原声带）在整专补全核查时触发 `catalog: invalid identify request` 的上限缺陷（`catalogMaxTracks` 提升至 1000 并补齐空标题与超长字段防御）。

MusicOps 1.0.54

- 全量按 frontend-design 规范推倒重做外观与交互系统：采用 Hi-Fi 母带监听台美学（炭黑底噪面 #111110、拉丝石墨机箱面板 #181816、暖象牙纸白 #F2EFE9 与唯一母带琥珀金 #E2A857 主色），去除浮动卡片套壳与冗余装饰，统一为 1px 蚀刻发丝分隔列表与精致内凹控件。
- Windows 桌面端切换为无边框暗色一体化顶栏（macOS 同步沉浸式隐藏标题栏），彻底消除突兀的白色原生标题条，顶栏右侧集成最小化 / 最大化 / 隐藏到托盘控制。
- 重塑「搜索」页为居中母带检索台，「下载源」顶部新增三级无损优先级链路实时状态条，并新增全局桌面快捷键（`/` 快速检索、`1–5` 秒切五大工作区、`Esc` 返回列表）。
- 深度性能优化与彻底根治卡在「正在读取」：全部 5 大视图改用 `Promise.all` 并行拉取 + 10s/15s 超时保护；引入 Stale-While-Revalidate 缓存秒切、任务列表摘要比对防全量重排、`visibilitychange` 托盘隐藏自动暂停轮询及 CSS `contain: layout style` 长列表优化。

MusicOps 1.0.53

- 全面按 taste-skill 暗夜母带控制台（blue-black-cornflower）推倒重做 WebUI 视觉系统与 5 分区顶栏交互，补齐「导入歌单与订阅」抽屉全套暗夜组件样式。
- 新增歌单链接自动识别平台、一键「导入并开启周期自动订阅」与更直观的「快速检索入库」模式，静默轮询保留已展开面板状态。
- 修复 Windows 打包 goversioninfo -icon 参数位置导致任务栏无图标的问题，新增 AppUserModelID 绑定、PE 图标门禁、托盘右键 WM_NULL 收起修复及关闭窗口最小化至托盘后台常驻。
- 加固 Qobuz 客户端：解耦元数据超时与大体积 Hi-Res FLAC 流传输超时（遵循动态出站代理）、bundle 签名 400 自动强制重抓自愈，并补齐 expand（单曲扩整专）场景的 Qobuz 最高优先级。
- 整库维护支持伪装 .flac 有损文件自动回退探测转入音质升级池、缺失文件静默清理不刷屏，并新增「16-bit 追升 Hi-Res」可选开关。

MusicOps 1.0.52

- 重构 WebUI 信息架构与交互逻辑：顶栏从 8 个重叠入口精简为「工作台 / 搜索 / 音乐库 / 下载源 / 设置」5 个清晰分区（保持上下布局）。
- 「下载源」按统一下载优先级（① Qobuz 优先 / ② 四站 PT / ③ 流媒体回退）归位管理，修复原搜索页误嵌配置卡且事件未绑定的问题。
- 「音乐库」与「设置」全面升级为二级分段导航，「搜索」与单曲手动刮削将低频高级选项收进折叠区，工作台批量操作栏在未勾选任务时自动隐藏，彻底告别页面杂乱。

MusicOps 1.0.47

- 订阅检查结果分别统计新增缺曲、已见缺曲，以及目标专辑待补全的在库曲目。

MusicOps 1.0.46

- 新增网易云歌手订阅，按歌手 ID 定时检查最近 100 首已署名的曲目，支持仅跟踪新增曲目或同时入库当前曲目。
- 歌单订阅复用曲库索引核对，保留刷新来源和重试记录，界面显示下次检查时间。

MusicOps 1.0.45

- 音乐目录请求超时后，整库刮削和补专会退避两分钟，避免每张专辑重复等待超时。

MusicOps 1.0.44

- 整库维护遇到多个服务同时退避时，下一轮按最长退避时间安排，避免歌词或封面的短退避提前重试目录服务。

MusicOps 1.0.43

- 补专任务创建和执行校验支持使用 APE 4.11 的文件头与嵌入标签核验曲目身份，修复该格式能建立索引却无法创建补专任务的问题。

MusicOps 1.0.42

- 整库补专遇到目录服务长时间退避时，本轮剩余专辑复用已有核查结果，未核查的专辑等待下一轮。音质升级任务仍会正常排入。

MusicOps 1.0.41

- 整库刮削遵循音质升级开关。关闭时仍报告损坏文件，但不创建需要下载的替换任务。

MusicOps 1.0.40

- 整库补专核查兼容旧索引里缺少时长的曲目。缺少有效时长时，目录匹配仍会核验曲名、歌手和专辑，避免一首曲目的空时长导致整张专辑的核查请求被拒绝。

MusicOps 1.0.39

- 歌单默认核对在完成持久化索引存在性判断后，专辑是否存在、是否缺轨和是否需要补专也继续使用同一索引快照；此前这部分会重新对数千行执行 stat 和标签读取。真实 4085 首歌单在 1.0.38 上仍曾超过 120 秒未返回，本次把整条默认摘要路径都固定在目录快照上。
- Windows 核心启动的内置服务现在加入 `KILL_ON_JOB_CLOSE` 作业对象。即使主程序被强退、崩溃或安装器被迫结束旧进程，FlareSolverr、go-music-dl 以及它们启动的浏览器和驱动也不会继续孤立运行。
- Windows 更新安装器会在替换程序前只关闭安装目录 `tools\services` 下由 MusicOps 管理的辅助进程，再检查主程序和核心占用。它不会终止主程序、后台核心或取消任务；即使旧版曾异常退出并留下辅助服务，也能继续安全升级。
- 新增强制父进程退出后后代进程必须消失的 Windows 回归测试，并把“升级时清理孤立辅助服务”加入真实安装器验收。1.0.38 的歌单索引并发保护、4 行/3 秒有界修复和 open.cd 站点限速继续保留。
MusicOps 1.0.38

- 修复大量入库任务同时运行时，歌单索引签名频繁变化会让最多 16 个未命中行全部进入精确修复，导致歌单请求长时间占用 CPU 的问题。现在精确修复只处理前 4 行，并受 3 秒硬截止时间约束；超时后立即返回当前索引快照，后续由持久化核对缓存和后台维护继续收敛。
- open.cd 的搜索请求现在与其他 tracker 一样执行每站共享的 2 秒读取间隔；登录预检不受此限。这样 80 张专辑并发入队时不会在一秒内向同一站点突发多个 search 请求，同时保留独立站点之间的并行度。新增 open.cd 搜索限速与预检不等待的回归测试。
- 保留 1.0.37 的默认索引快照路径、v6 缓存兼容、截断文件名有界恢复、真实专辑缺轨分类、verify=1 全新精确缓存，以及通过 REST 返回的 draft ID 完成 Release 发布的修复。

MusicOps 1.0.37

- 修复歌单核对已经使用 Pebble 目录后仍会为大量候选文件逐项执行磁盘 `stat` 和标签读取的问题。默认歌单预览、入队和自动订阅现在直接使用持久化曲库索引快照；只有少量未命中行会在 16 行硬上限内执行精确修复，不会再因文件系统缓存过期而给整张歌单标成缺失。
- 兼容并迁移 1.0.30 留下的 v6 元数据扫描缓存。v7 新增的歌词摘要时间戳会按需回填，原有 74,979 条歌手、专辑、曲名、时长与总轨数字段全部保留，升级后不再丢弃缓存并重读整个音乐盘。
- 专辑总轨数缺失不再等同于“缺轨”。界面把“后台目录核验”与已确认的 11 首缺轨、专辑缺失分开显示，避免把数千个正常单曲或旧标签误排成整专任务；目录核验仍由现有自动补全流程继续处理。
- 修复截断文件名造成的假缺失：路径只能保存到固定长度时，会在有界范围内读取候选文件的嵌入完整标题、歌手、专辑与时长完成匹配。真实 4,085 首歌单复核结果为“曲目在库 4,085、缺失 0”，其中唯一一首次前假缺失已恢复。
- 真实本机性能验收：4,085 行冷歌单核对约 6 秒，Pebble 索引约 2 秒，核心进程读盘增量为 0；重复请求直接复用持久化核对结果。
- 修复正式发布流水线连续在资产上传完成后报 `Could not identify the newly created draft` 的问题。现在通过 GitHub REST 创建 draft 并直接保存返回的 release ID，后续上传、大小与 SHA-256 校验、公开操作全部使用这个 ID，不再查询默认排除 draft 的列表接口。Docker `latest` 仍只在完整 Release 验证成功后推进。
- 新增索引快照无磁盘读取、v6 缓存迁移、有界截断标题修复、未知专辑总轨数分类和发布工作流回归测试。

MusicOps 1.0.36

- 修复歌单摘要和歌单存在性核对绕过低 I/O 通道的问题。旧索引记录若只有 SHA-256、没有 size/mtime 快照，1.0.35 会逐首全速哈希；本机真实 4,085 行歌单实测曾持续约 100 MB/s 并在 5 分钟内未返回。现在歌单存在性以索引路径上的普通文件是否存在为准，不再为渲染歌单读取音频正文，只做 stat 并补写快照。
- 旧记录的快照每 200 首批量写回数据库；下次歌单核对直接使用 size/mtime 做 O(1) 校验。音频完整性仍由全库校验和音质升级流程负责，二者不再绑定到每次歌单页请求。
- 修复正式发布脚本在仓库历史 Release 超过 100 条后只查看第一页、无法识别刚创建 draft 的发布编排缺陷；现在分页查找并按资产摘要验证后才公开。
- 保留 1.0.35 的准备阶段取消修复：真实 1.0.35 扫描停止在 4.59 秒进入 `cancelled`，随后 `E:` 读取为 0、核心读取 0.13 MB/s。


MusicOps 1.0.35

- 修复 1.0.34 在重复扫描刚开始、仍处于歌单 M3U 与本地索引准备阶段时，停止按钮不能及时结束任务的问题。歌单目录遍历、每个 M3U 读取、4,085 行歌单索引和整库候选分组现在都会周期性检查取消信号。
- 真实 1.0.34 本机验收中，重复扫描期间 `E:` 音乐盘读取峰值已从旧版约 130–208 MB/s 降到 2.02 MB/s，平均 0.62 MB/s；发送停止后采样峰值 0.91 MB/s、核心读取峰值 0.13 MB/s。1.0.35 进一步保证停止状态不会卡在准备阶段。
- 保留 1.0.34 的后台优先级、动态 PCM 限速、合并复制限速、异步进度、独立指纹缓存版本和 100 组检查点。新增准备阶段取消回归测试。


MusicOps 1.0.34

- 修复重复扫描在用户听歌时长时间占满音乐库磁盘的问题。Windows 上原始文件哈希改到线程级后台 I/O 优先级，并限制为平均 8 MiB/s；重复项的 PCM 解码使用低于普通优先级的独立进程，并按文件大小和时长动态计算读取倍率，把压缩源读取控制在同一字节预算附近，不再以磁盘全速连续回读。
- 扫描后的“合并重复项”校验和跨盘隔离复制也使用同一套后台优先级、限速和取消机制；同一组保留文件只校验一次，不再为每个别名重复全量哈希与解码。
- 手动“低频扫描重复”改为后台任务，页面每秒显示已校验数/总数；即使页面关闭、代理断线、请求中断或用户停止扫描，已完成结果也会保留，下一次从检查点继续。重复指纹缓存改为独立版本，今后元数据索引升级不会再连带丢弃全部音频指纹并触发整库重读。
- 暂停调度或点击停止会真正取消正在运行的重复扫描与合并复制，最多在约一个 256 KiB 读块后退出；暂停状态下不会启动新扫描，界面会持续显示运行、停止或失败状态。
- 保留 1.0.33 的流媒体回退重试终态修复，避免同一个解码失败每 30 秒重新进入回退和待核对。

MusicOps 1.0.33

- 修复自动 AI 核对对“流媒体回退任务”只读取 `ProcessRetryCount`、忽略回退阶段 `SearchRetryCount` 的问题。此前同一个流媒体解码失败会在待核对与回退之间每 30 秒循环，反复下载和解码，造成持续峰值磁盘 I/O。
- AI 核对现在识别任务是否已由父搜索进入回退路径，并把回退次数纳入同一持久预算。预算耗尽后自动跳过并落终态，不再无限重试；仍允许新回退任务进行有界的一次修正。
- 新增真实父回退路径的回归测试，覆盖“回退失败后立即结束”与原先会无限循环的场景。
- 保留 1.0.32 的持久维护计划、每日低速重索引和数据库文件集合读取；`go test`、`go vet` 与三平台发布门禁必须再次全绿后才发布。
MusicOps 1.0.32

- 自动维护计划写入 Pebble：应用重启后从上一轮完成时间继续，不再每次启动都固定等 5 分钟再跑一轮全库维护；失败任务 5 分钟后重试，用户主动取消不自动追跑。
- 常规 6 小时维护不再先遍历整棵音乐目录。索引完成后直接读取 Pebble 中已发布的文件集合，避免同一轮先全盘重索引、再全盘枚举两次。
- 全库一致性核对最多每 24 小时执行一次，并改为每首音频间隔 10 ms 的低速模式。真实 75k 级曲库实测：1.0.31 未变更文件核对时读取峰值为 90–207 MB/s；1.0.32 同样位置采样约 0–1.2 MB/s，CPU 大多数采样接近 0。
- 手动“重新索引”继续可用，并同样受低速节流；新增目录选择或索引检查点版本变化时会自动触发一次完整核对。全库刮削、去重、专辑补全和音质升级仍使用持久索引与增量缓存。
- 新增重启计划、失败重试、24 小时索引期限、目录切换、无需文件系统二次遍历，以及新鲜索引跳过全库重扫的回归测试。
MusicOps 1.0.31

- 修复空闲和暂停时 MusicOps 仍持续高读盘的问题。任务页此前每次轮询计数都会全量遍历全部工作流历史与失败任务索引；现在由 Pebble 已提交变更驱动摘要失效，只有工作流或任务阶段真实变化时才重建。
- 任务进度、百分比和提示文字更新不再触发计数重建；密集状态变化按 10 秒窗口合并。空闲、暂停或没有队列变化时保持零全量扫描。
- 桌面任务页在空闲或暂停时把状态轮询降到 10 秒，活跃队列仍保持快速刷新。任务数、待核对、失败和完成数会在变化后自动更新，不再固定在旧值。
- 本机 18,548 条历史工作流实测：1.0.30 在调度器空闲、后台维护未运行时仍持续读取约 5–21 MB/s；1.0.31 连续 30 秒采样为 0 MB/s，缓存命中的 20 次计数请求平均约 38 ms（包含诊断进程启动时间）。
- 新增提交后观察器、并发缓存合并、进度更新不失效、真实状态变化会失效，以及失败事务不通知观察器的回归测试；`go test`、`go vet` 与跨平台发布门禁必须全部通过后才创建正式 Release。
MusicOps 1.0.30

- 整库维护改为索引优先的低影响模式：扫描、重复指纹、补图和歌单存在性校验各只使用一个工作通道，并在文件之间主动节流，避免多个随机读同时抢占音乐库磁盘。
- 未变化的音频继续直接复用 Pebble 扫描索引，不重新读取标签；封面和歌词侧车先比较大小与修改时间。相同长度且时间戳未变化的歌词内容兜底改为按路径分片，每轮约检查 1/28，不再每次扫描重读全部歌词。
- 封面校验缓存的有效期调整为 30 天；普通侧车新增或修改仍会通过 metadata 变化立即失效，低概率时间戳碰撞则通过分片内容摘要最终发现。
- 修复未加空格的紧凑全角斜杠无法拆分多歌手的问题，例如 `A路人／LKs／LS` 现在会得到三位独立歌手；`AC/DC` 这类 ASCII 紧凑斜杠名称仍保持完整。
- 歌手目录整理与标签匹配共用同一套分隔规则，避免同一组多歌手在检索、刮削和目录归并中产生不同结果。
- 保留 1.0.29 的 DicMusic 个人免费实体解码、qBittorrent 永久做种保护、离线清理拒绝和单曲补整张专辑修复。
MusicOps 1.0.29

- 修复 DicMusic/Orpheus 详情页把“个人免费”写成 HTML 数字实体时未被识别的问题。真实 FL 标记现在会正确进入个人免费直下；需要令牌的条目仍只通过可核实的 FL 令牌按钮下载，不会退化成普通下载。
- 网易云歌单的四站候选全部失败并转流媒体回退时，任务结果会保留候选站点和拒绝原因，能直接看出为什么没有进入 qBittorrent。
- 网易云歌单订阅不再把“网易云来源”误当成“仅网易云”：任务会先真实检索四个 PT 站，只有四站没有可安全获取的候选时才按网易云优先顺序流媒体兜底，使合格种子重新进入 qBittorrent。
- 永久做种目录不再计入临时 SSD 缓存上限，也不会被临时缓存回收路径删除；qBittorrent 暂时离线时仍保留完整原件，避免种子变成 `missingFiles`。已配置 qBittorrent 但暂时不可达时，程序也会拒绝清理无法核验归属的 `downloads`；只有未启用 qBittorrent 时才会按原有安全边界清理过期临时下载。
- 整库维护现在每轮都会清理超过保留时间的可重建网易云/转码暂存，即使缓存尚未达到高水位也不会长期占用 SSD；正在执行或被任务引用的文件仍受保护。
- 歌单里只有一首歌存在、但它所属专辑尚未完整时，订阅任务会重新请求整张专辑曲目，不再把计划错误缩成单曲并永久停在专辑不完整状态。
- 手动立即检查现在会忽略专辑补全的自动冷却；旧状态里未来 7 天的重试键不会再阻止用户立即补专，自动检查仍保留冷却以防重复排队。
- 扫描缓存升级到 v7：标准与旧式歌词侧车除大小、时间外还校验内容 SHA-256；即使新旧歌词字节数相同且文件时间戳未变化，含 `***` 的替换也会触发重新处理。
- 设置页与运维文档同步说明临时缓存上限不包含永久做种原件。
- 全量 Go 测试、`go vet`、Windows/macOS/Linux 发布门禁和安装包验收必须全部通过后才创建正式 Release。
MusicOps 1.0.28

- 修复整库“音质升级”仍会被单个站点限流推入流媒体的问题。当 open.cd、DicMusic 已无结果而 Orpheus 仍处于 `Retry-After` 限流期时，任务现在使用独立的 12 次每小时重试预算，不再在第三次搜索后误判为站点已全部完成。
- 普通网络错误、候选冲突、分页截断、认证失败和缺做种仍保持原有边界；本次只扩大已被证据确认的限流重试范围。
- 新增升级场景限流与普通网络错误的分流回归测试，确保网易云歌单源回退与整库升级都不会再次把临时限流当成完整四站检索结果。
- 整库扫描缓存现在同时校验标准与旧式歌词侧车文件的大小和修改时间；兼容性版本升级会触发一次重扫，使已有 `***` 遮罩歌词重新进入刮削，不再因为封面未变化而永久复用旧结论。
- 损坏音频修复键升级到 `corrupt-repair-v4`，旧版本已完成或跳过的损坏文件会在本轮重扫后获得一次新的安全修复尝试；不会删除做种源或重复处理健康文件。
- 保留 1.0.27 的独立限流预算、真实 Retry-After、实时任务进度、自适应调度、损坏 FLAC 自愈和持久歌单审计缓存。
MusicOps 1.0.27

- 站点限流不再消耗普通网络错误的 3 次重试额度。网易云歌单会保留独立的每小时限流重试预算，最多持续 12 次；仍有 Retry-After 时不会因为搜索计数耗尽而整批切到流媒体。
- 升级前已经耗尽 3 次搜索次数的限流任务也会自动继续使用新预算，避免旧任务在下一次执行时直接回退。
- 本版保留 1.0.26 的 Retry-After 间隔、实时进度显示、自适应 aux 调度、损坏 FLAC 自愈和持久歌单审计缓存。
MusicOps 1.0.26

- 网易云歌单不会因为单个站点短时限流就在一分钟内整批切到流媒体。限流、网络错误和浏览器挑战现在使用完整的 10、30、60 分钟重试预算；站点返回 `Retry-After` 时会采用实际剩余冷却时间，最长一小时。
- 认证失效和站点接口契约错误仍会安全回退或进入可诊断状态，已有候选、候选页截断和版本冲突继续走核对路径。
- 本版保留 1.0.25 的实时进度显示与更宽的 aux 调度，以及 1.0.24 的损坏 FLAC 自愈修复。

MusicOps 1.0.25

- 长时间运行的专辑流媒体任务现在会把真实曲目进度和最近检查点显示到任务列表，不再一直显示“已排队流媒体”。
- aux 执行槽从 2 增加到 4，避免少数大型专辑回退任务长期占满通道，让检索、获取和后续下载继续推进。
- 本版继续包含 1.0.24 的损坏 FLAC 自愈修复，以及 1.0.23 的歌单审计缓存和自动核对修复。

MusicOps 1.0.24

- 损坏 FLAC/伪 FLAC 的修复不再依赖“音质升级”总开关。服务器关闭有损升无损时，只要刮削/维护启用，真实损坏文件仍会进入 `corrupt-repair-v3` 流媒体回退；普通有损文件不会被误升级。
- 升级工作流提交前会再次探测当前文件身份和格式。缓存里仍完整、但磁盘文件已被替换或破坏的陈旧行不会再跨越 API 生成重复 `HTTP 422 LOCAL_IDENTITY_UNAVAILABLE`，也不会反复写同一维护错误。
- 新增“关闭音质升级仍修复损坏文件”和“陈旧身份在 HTTP 前被拒绝”的行为约束。
- 本版包含 1.0.23 的持久歌单审计缓存、旧维护缓存直接复用、1.0.22 的自动核对与分页修复；全量 `go test ./...`、`go vet ./...` 和跨平台发布门禁必须再次全绿。

MusicOps 1.0.23

- 暂停把维护扫描元数据版本作为缓存命中的前置条件。旧缓存的大小和 mtime 未变化时直接复用，避免每次升级后为了补 `Artists`/`TRACKTOTAL` 字段而重新读取全部 75,000 个文件；真实维护扫描从预计一小时恢复为正常增量速度。
- 歌单审计新增持久结果缓存。缓存键同时包含歌单内容摘要和已索引曲库 SHA 身份摘要，记录每行存在性、目标专辑状态和补全需求；应用重启后可直接命中，歌单内容或曲库发布记录变化会自动失效。
- 默认缓存有效期 6 小时，最多保留 16 份歌单审计；过期记录和损坏/长度不符的结果会被安全丢弃并重新审计。`summary=1` 与完整逐曲响应共享同一份缓存。
- 新增重启后命中、歌单内容变更失效和旧维护缓存不复读文件的回归测试。
- 本版包含 1.0.22 的全自动核对、任务分页、运行项置顶、四站全禁用流媒体回退、损坏 FLAC v3 重试与歌单审计缓存修复；`go test`、`go vet` 和跨平台发布门禁必须再次全绿。

MusicOps 1.0.22

- 全量歌单审计改为复用维护扫描缓存中的多歌手、专辑、曲名、时长和显式 `TRACKTOTAL`，按文件 size/mtime 校验失效；4,085 行回归测试在关闭底层索引后仍可完成存在性判断，证明无需逐行重读 FLAC 正文。`GET /v1/playlists/tracks` 新增 `summary=1`，只返回完成概览，不再强制内联整张曲目表。
- 修复大型任务页只显示排队项、隐藏旧运行项的问题：实时索引先按 running/recovery、queued、paused 优先级保留任务，再按更新时间截断；根任务分页只在首页合并实时快照，前端跨页按 job/root ID 去重，冷却队列不再每页重复出现。
- 只剩冷却任务时任务页仍会定时刷新；有 worker 运行时按 5 秒刷新，仅在等待重试时降低到 30 秒，避免页面内容停在旧状态。
- 自动 AI 核对改为直接读取 blocked/recovery task 索引，不再每 30 秒遍历一万条以上历史工作流。零候选的获取/流媒体校验失败会按重试预算自动重试或切换回退，最终自动结束，避免长期停在待核对。
- 四站全部停用时，已确认身份且允许流媒体的整专补全、歌单、补轨和升级任务会直接走流媒体来源；网易云 `trk-netease-*`、歌曲 ID 和专辑 ID 计划也统一识别为来源平台回退，不再产生 `invalid data request`。
- 非网易云来源的三次站点重试预算耗尽后，速率限制或临时网络故障转为有界流媒体回退；候选歧义、鉴权、访问限制和 API 契约异常仍保留人工/AI 核对。
- 损坏 FLAC 重试键升级为 `corrupt-repair-v3`，避开旧跳过任务冷却；本地身份失败、文件不存在和质量不成立响应均包含精确实体路径，合辑及 `艺人 - 专辑` 目录继续按路径恢复身份。
- `go test ./...`、`go vet ./...` 和新增的 4,085 行歌单、分页、自动核对、全禁用站点与三站冷却回归测试通过。

MusicOps 1.0.21

- 任务页改为按专辑根任务聚合，实时子任务优先于历史排队项；默认打开“执行中”，运行中、等待重试和待核对数量分别清楚显示，不再用旧子任务或历史完成项冒充当前状态。
- “执行中”筛选现在包含等待冷却的任务。底部调度卡在 worker 空闲但队列仍有时显示“后台正在等待重试”，列出具体等待时间和数量，解决大量任务存在却看起来完全停止的问题。
- 检索冷却直接读取底层 task 的 `NotBeforeNS`，真实显示“等待至 HH:mm”；任务被 claim 后清除过期等待时间，不再把已经开始的请求继续标成冷却。
- 网易云来源歌单在四站出现临时失败或登录过期时，先自动复核一次（60 秒），仍没有安全精确命中就直接使用已确认的网易云歌曲/专辑身份继续兜底。候选歧义、错误录音和明确的不完整结果仍保留核对，不会无条件 fallback。
- 正式版任务页、移动端顶部导航和运行状态视觉同步到新的垂直工作台布局；390px 宽度下全部导航项可直接看到且无横向页面溢出。
- 包含 1.0.20 的全部歌单审计续跑、网易云身份证据和专辑完整性修复。

MusicOps 1.0.20

- 修复完整歌单预览在检查“目标专辑是否缺失”时逐首扫描同名音频、导致 4085 行名单超过 5 分钟超时的问题。目标专辑不存在时会立即判定需要补全，不再先执行昂贵的跨专辑标题扫描。
- 为常见的扁平 `歌手 - 专辑` 目录增加安全候选索引；仍然通过内嵌专辑和歌手标签复核，不会仅凭目录名把不同发行版合并。
- 新增扁平目录专辑存在性和跨专辑补全回归测试。

MusicOps 1.0.19

- 修复歌单入库把“歌曲已在其他专辑或合集里存在”误当成“目标专辑已经完整”的问题。开启整张专辑补全后，只要歌单目标专辑不存在、缺轨，或当前曲目尚未出现在该目标专辑中，就会继续创建补全任务，不再被跨专辑同名录音提前跳过。
- 歌单订阅使用同一套专辑补全判定。订阅巡检不再因为曲目出现在精选集或合辑中而忽略歌单指向的正式单曲/专辑。
- 歌单曲目预览新增目标专辑存在、目标专辑缺轨和仍需处理状态。页面现在分别显示“曲目已在库”和“按目标专辑补全仍需处理”，并默认勾选真正需要补全的项目，不再把“库里有一首同名录音”显示成整单完整。
- 新增跨专辑录音、扁平目录标签、订阅巡检和歌单预览回归测试，覆盖“目标专辑缺失但同曲已在合辑”的真实漏单场景。

MusicOps 1.0.18

- 音乐库维护补齐独立的一键入口：全库音质升级、全库单曲补整专、全库标签/歌手/专辑/封面/歌词刮削、歌手目录归一，以及包含去重的“立即维护全库”均可直接启动后台任务。
- 新增 `POST /v1/library/expand/whole`。它只运行经目录确认且确实存在缺轨的专辑补全，不触发刮削、音质升级或去重；已有维护运行时明确返回未重复启动。
- 四站设置现在是全局允许列表：保存为空时，连旧任务里已经固化的站点快照、候选列表和已排队种子收据也会被强制停用；非空时只允许任务快照与当前允许列表的交集。服务器的临时四站停用因此对新旧任务都生效，流媒体回退不受影响。
- 歌手目录整理按钮明确标为“一键补全歌手目录”，沿用已审阅的简繁、中英文歌手别名归并和 `ALBUMARTIST` 优先目录规划。
- 本版包含 1.0.17 的全部歌词清洗、整专 PCM 去重、艺人别名、硬链接保护、缓存限额与发布摘要修复。

MusicOps 1.0.17

- 修复内置 go-music-dl 对 JOOX 曲目返回 404 时整条流媒体回退直接失败的问题。现在会使用 JOOX 官方公开曲目接口按精确曲目 ID 取得播放地址，只允许 `joox.com` 域名，并继续受 320 MiB 暂存上限、完整音频识别和解码校验约束；真实接口与真实 320 kbps 下载已验证。
- JOOX 官方接口会校验参数顺序。客户端保留约定的参数顺序并加入回归测试，避免排序后的同名参数得到 HTTP 401。
- JOOX 网络客户端现在对每次跳转重新校验目标主机，只允许 joox.com 及其子域，并限制跳转次数，防止播放地址接口被重定向到未批准的主机。
- 恢复进程后，10/30/60 分钟检索退避会写回持久化最早执行时间并立即释放 worker，不再让四个执行槽被长时间休眠占满；剩余退避时间会被校验且不会改变原始截止点。
- 修复标签、内嵌歌词、封面和整库刮削写回后只刷新一条发布记录的问题。现在同一物理文件上的所有发布身份与专辑别名会原子刷新摘要和文件快照，避免下一次发布校验误报 `committed release target no longer matches its record`。
- 整库重索引会识别“文件仍存在、字节已被正常写标签修改、发布记录摘要仍旧”的情况，安全刷新所有关联回执，而不是把文件当成新曲目或永久卡在待核对。
- 发布摘要刷新会比较解析后的绝对路径和符号链接目标，覆盖 Windows 8.3 临时路径与库目录别名，避免同名文件因路径写法不同而漏刷新。
- 发布收据新增持久化路径反向索引：升级后首次维护一次性建立索引，之后整库刮削按文件直接定位对应回执，不再为每首歌扫描整个数据库；索引写入与路径迁移使用同一原子提交，并自动修复旧版本遗漏。
- 硬链接拒绝现在发生在任何备份或恢复之前，失败不会替换 inode、拆开硬链接或改变文件；去重补标签若摘要提交失败也会真正恢复原文件并如实报告恢复结果。
- 刮削会同时检查内嵌歌词与标准/旧式 .lrc；旧式文件若仍含 ***，会用干净歌词重写标准 sidecar 并删除旧脏副本。
- 标签或歌词写入失败时会恢复原文件；写入成功后才移除备份，避免半写入文件破坏已发布录音。
- 原地标签、内嵌歌词和刮削写入会拒绝硬链接文件，避免替换 inode 时悄悄拆分用户的链接或破坏做种文件。
- 兼容早期人工/回退导入写下的 `Lossy source:` 注释，此类 FLAC 容器会继续参与音质升级，不再被误认为真正无损来源。
- 本地手动入库上限提升到 320 MiB，与内部下载暂存一致；multipart 解析只保留小内存窗口，长 FLAC 不再被迫降采样才能入库。
- 歌手归一化新增经过审阅的中英文别名和简繁异体处理，并用于歌单去重、重复扫描、目录匹配、整库刮削与发布身份；合辑优先使用专辑艺人建目录，同时保留每首歌自己的歌手。
- 单曲补整张专辑时会按完整 PCM 指纹识别已经存在于其他专辑目录或语言化目录中的同一录音，避免重复下载，同时仍拒绝标题相同但音频不同的版本。
- 带 `****`、`f***` 等遮罩占位符的歌词不再被当成完成结果；刮削会尝试 LRCLIB 的精确曲名、歌手和优先专辑匹配，仍无干净歌词时不写入假数据。
- 新增 JOOX 官方接口、真实播放地址回退、旧有损标记兼容、同路径多发布身份刷新、重索引自愈和写入回滚回归测试。
- 全量 `go test ./...` 与 `go vet ./...` 通过。

MusicOps 1.0.16

- 修复“发布记录仍存在、记录路径已被去重或维护移动”时只显示底层 `lstat ... no such file`、无法进入安全自愈的问题。发布校验、重放和提交目标检查现在统一识别文件缺失，并按原 RequestID、RootID、曲目号、摘要和完整解码重新绑定。
- 恢复回执中的旧路径现在只作为候选提示：路径缺失或摘要不符时会继续做唯一摘要核对，不再过早失败；路径经真实目标解析后仍必须位于音乐库内，库内符号链接也不能越界读取库外文件。
- 去重合并会把被隔离版本的发布身份原子链接到保留的最佳音质文件，歌单可见性和任务校验不再引用隔离区旧路径；旧发布回执仍可按原摘要、格式和来源验证，数据库中的同一个物理文件也不会在下一轮扫描中被误报成新的重复项。
- 去重恢复会使用记录中保存的原发布路径、摘要、格式和来源，把请求身份原子恢复到真正还原的文件；恢复后同一录音可再次参与合法去重，不会留下永久别名。
- 连续去重形成的 `旧身份 → 中间版本 → 最终保留版本` 别名链会解析到最终文件，并限制深度、拒绝循环；重复扫描只让规范记录代表物理文件，发布校验、路径查询、整库列表和旧回执验证不会因中间版本再次被隔离而掉歌。
- 元数据索引记录以及 MP3、AAC、ALAC、M4A、APE、DSF 等已支持曲库格式现在也能参与去重别名和恢复；大文件摘要与候选扫描改为流式处理，不再受音频下载暂存区 320 MiB 内存上限影响。
- 新增发布记录路径消失、旧路径提示失效/摘要不符、符号链接越界、App 级移动文件自愈、去重链接与恢复往返、恢复后重复扫描和多候选摘要拒绝的回归测试。
- 全量 Go 测试、重复回归和 `go vet ./...` 通过；本机未启用 CGO，因此 Windows `-race` 不可用，并发敏感路径使用高频重复测试覆盖。

MusicOps 1.0.15

- Navidrome 的同步扫描请求改用独立的 2 分钟超时。大型曲库扫描超过 15 秒时，不再在发布完成消息里误报“扫描未成功”，而普通 ping、Plex 和其他音乐服务器请求仍保持 15 秒快速失败。
- 新增慢响应 HTTP 与短超时回归测试，确认长扫描可以成功、真正超时仍返回网络错误。

MusicOps 1.0.14

- 发布回执现在持久化最终入库路径。正常下载、网易云流媒体和本地受控发布都会把已校验路径写入回执，后续记录丢失时可直接按原路径校验恢复。
- 发布记录自愈新增精确路径快路径：仅当路径位于音乐库内、文件为普通文件、摘要完全一致且解码通过时才登记；路径缺失、越界或被替换时立即给出明确错误，不再退回整库全量哈希扫描。
- 去重恢复也把原库路径作为精确恢复提示，搬回文件后只校验该文件，避免大型曲库恢复时产生数小时级 IO。
- 新增精确路径、越界路径、缺失路径和真实发布任务恢复测试；旧版无路径回执仍保留兼容回退。

MusicOps 1.0.13

- 修复去重移动或索引清理后，磁盘文件仍存在但 `library/audio/<request_id>` 发布记录已被删除，发布任务反复报 `audio file missing` 的问题。发布校验现在只在原记录确实缺失、回执身份可验证时执行安全自愈。
- 自愈会用原 RequestID、RootID、曲目号、SHA-256 和格式重建发布记录；文件必须在音乐库内、摘要唯一、完整解码通过，并把新路径和专辑映射原子写回。摘要不匹配、多份同摘要文件、路径越界或 FLAC 缺少完整解码器时继续失败，不伪造成功。
- 去重回执现在携带发布身份；恢复文件后会立即重建或迁移原发布记录。旧回执仍由发布任务在重试时按确定性 RequestID 和文件摘要恢复。
- `VERIFY_FAILED` 现在包含具体 RequestID 和自愈失败原因，不再只有笼统的 `audio file missing`。
- 新增记录被索引清理、恢复后重建、旧路径迁移、重复摘要拒绝和真实发布任务自动恢复的回归测试。

MusicOps 1.0.12

- 修复多曲目专辑中“根任务已完成、活动发布子任务却失败”时被误显示为已入库的问题。根任务汇总现在会读取活动任务的真实终态，失败任务优先显示错误原因，不再被兄弟任务的成功状态掩盖。
- 任务计数同样读取活动任务的失败状态，因此“已完成根任务 + 失败发布子任务”会出现在 `failed` 数量中，不再出现页面显示失败但总数仍为 0 的矛盾。
- 已完成根任务下存在 `failed` 活动任务时，核对重试现在允许直接恢复该任务，并按发布子任务 ID 重回 `publishing` 阶段；不再返回 `WORKFLOW_REJECTED` 或要求重建整张专辑。
- 用户主动停止整库维护时，去重扫描现在作为正常取消结束，不再写入“重复扫描失败: context canceled”的假故障。
- 新增完成根任务、失败活动任务和错误汇总的回归测试，连续重复执行验证状态与重试语义一致。
MusicOps 1.0.11

- 修复大型任务库重启时启动阶段偏慢的问题。旧版配置迁移和活动数据迁移回执现在记录源 SQLite 的文件大小与纳秒修改时间；来源未变化时直接走快速回执，不再每次启动都复制、打开或完整哈希旧库。
- 排队任务对账改为先在一个只读快照中筛出真正过期的少数任务，只有这些任务进入写事务。数千个仍有效的排队项不再逐个产生 no-op CAS，调度器可以更快开始恢复和运行。
- 启动日志新增“检查排队任务与当前工作流阶段”和完成状态；无过期项也会明确记录，不再在恢复阶段长时间没有输出。
- 新增损坏 SQLite 指纹快速路径、当前排队任务 revision 不变和过期任务仍安全取消的回归测试。
- 整库去重现在会在移动任何文件前检查所有排队、运行、暂停和恢复中的升级/补全任务；任务仍引用的库文件会让整组合并返回 `MERGE_ACTIVE_WORKFLOW`，避免文件被隔离后任务随即失败。
- 工作流创建与去重合并共用同一互斥锁，已有任务和刚创建的升级任务都受到保护；扫描缓存中的文件消失、路径身份不足，或排队期间源文件已经被转成无损时，都作为过期快照静默跳过，不再反复产生 HTTP 400/422 维护失败。
- 新增活动路径保护、扫描文件消失、损坏文件身份不足和“排队期间已完成音质升级”的回归测试；同时放宽完整套件负载下的本地工作流时序断言，消除偶发超时。MusicOps 1.0.10

- 网易云等远端歌单刷新只返回截断或预览名单时，不再让已有完整本地 M3U 永远卡住。只要本地规范名单比远端预览更长，就保留原文件、继续创建入库任务并继续订阅核对；没有更长本地名单时仍拒绝覆盖和排队。
- 待核对页现在为聚合后的根任务返回实际可操作的子任务 ID。“AI 核对全部”、批量重试和批量控制会直接作用于处于 needs_review 的子任务，不再把根任务 ID 误当成核对 ID。
- 全选当前页后的批量操作按每批 50 项自动分片，避免页面可选 100 项但后端一次最多处理 50 项而导致整批失败；结果仍逐项汇总成功与失败原因。
- 上传歌单改为同目录临时文件加原子替换，进程中断不会留下半份 M3U。
- 新增截断歌单复用、较小本地名单拒绝复用、订阅继续排队、子任务核对 ID 和前端批量分片回归测试。
MusicOps 1.0.9

- 修复任务统计与“核对”页不一致的问题。核对列表现在按根任务聚合完整任务族，只要检索、获取或元数据子任务需要核对，就会显示对应根任务和具体子任务状态。
- 修复根任务本身已完成、只有子任务处于 needs_review 时核对页为空的问题。人工重试、AI 核对全部和批量重试现在都能看到并处理这些任务。
- 新增父子任务核对列表回归测试，连续重复执行验证计数与可见项一致。
MusicOps 1.0.8

- 歌单订阅现在按网易云专辑 ID 建立稳定分组。缺少专辑 ID 时，分组键同时包含艺人和专辑名；没有艺人时按曲目独立处理，避免不同歌手的同名《Greatest Hits》被错误混成一个专辑任务。
- AI 核对遇到“多曲目但身份仍未确认”的元数据任务时，会结束这个无效混合分组，不再反复重试后回到同一个待核对状态。下一轮订阅检查会使用专辑 ID 或艺人感知分组重新建立可执行任务。
- 新增同名专辑冲突、未知专辑身份和混合身份循环的回归测试。
MusicOps 1.0.7

- 任务页、活动队列和待核对页现在都有同一组批量控制，可直接全选当前页、只选择待核对/失败项或清空选择，再执行批量继续、暂停、重试和取消；队列刷新后选中状态仍会保留。
- 整库刮削入口明确标注覆盖标签、歌手、专辑、封面和歌词，并提升为自动维护区的直接操作。后台继续按独立时间片扫描全库，缺失资料与封面歌词会在后续轮次自动续跑。
- 批量操作逐项返回成功或失败原因，某个任务状态不允许操作时不会再静默跳过。
MusicOps 1.0.6

- Windows 任务栏小图标改为高对比的专用 16px 简化图标，不再因原图标缩小发糊而显示成空白；窗口与任务栏图标随安装资源一致更新。
- 标题、歌手和专辑的检索与身份比对统一做 Unicode NFKC 与完整大小写折叠，覆盖全角、半角假名、分解重音、西里尔文、排版引号与破折号、零宽字符和省略号，避免同一录音因符号或字体差异被拆散。

MusicOps 1.0.5

- 修复 Docker 音乐库中存在单个不可读系统目录（例如 root 所有的 `.thumbnails`）时，整库增量索引和自动维护直接中止的问题。权限不足或扫描过程中消失的可选目录/文件现在会被跳过，其他音乐目录继续建立索引。
- 新增文件系统错误分类回归，区分可跳过的权限/消失错误与必须报告的持续 I/O 故障，不会把真正的扫描失败写成成功。
- 针对远端 3 TiB、Docker 只读媒体挂载场景验证索引、刮削、去重、升级和专辑补全能够继续运行。
- 修复远端歌单返回截断或公开预览名单时的数据覆盖风险：不再写入或覆盖已保存的完整名单，不创建订阅或下载任务，也不推进已见曲目状态；保留原名单并在 30 分钟后重新检查。
- 修复分页接口声明还有曲目但提前返回空页时被误判为完整的问题；保存歌单改为原子替换，进程中断不会留下半份 M3U。

MusicOps 1.0.4

- 修复 1.0.3 的 30 天封面身份刷新只触发复查、却不会覆盖“能完整解码但属于错误专辑”的有效旧封面。到期任务现在会以覆盖模式重新取得该曲目的当前封面。
- 新增回归：先用一张可完整解码的旧封面建立缓存，再执行到期刷新，确认服务返回的新封面确实原子替换旧文件。
- 去重缓存迁移、外部改动失效、内部安全校验和原有非覆盖行为保持不变；全量 Go 测试与静态检查通过后发布。

MusicOps 1.0.3

- 整库维护的标签刮削、歌词封面和去重改为独立时间片。标签积压不会再饿死封面，去重长扫描也不会再让音质升级和专辑补全整轮等待；去重指纹从持久缓存续跑。
- 已存在的封面现在会完整解码验证并记录文件签名。截断、半写、假图片或损坏的 `.jpg` 不再被视为已完成；外部替换/损坏会立即使缓存失效，完全可解码的封面也会每 30 天重新核验并刷新一次。
- 专辑补全核查改为持久化 TTL：每张专辑首次出现或本地文件变化时会核对目录总轨数，因此 `01`–`09` 而发行版有 10 首这类尾部缺歌也会补齐；同一专辑在 30 天内不重复请求目录服务，每次维护最多核查 200 张。
- 同一目录内混有多张专辑时会按规范专辑名拆成多个补全任务，专辑艺人只作为检索提示；每首曲目的独立歌手保持不变，避免 `MIXED_ALBUM` 反复失败或同一专辑因艺人标签差异被拆散。
- 去重指纹缓存改为独立存储，并在标签扫描前先迁移旧缓存，避免手工扫描、自动刮削和自动去重同时写同一个 JSON 快照造成缓存覆盖或重复完整解码。

MusicOps 1.0.2

- 修复中断检索在自动恢复预算耗尽后仍无法进入终态的问题：安全结束接口过去只接受下载处理任务，导致搜索结果持续返回 `WORKFLOW_REJECTED`，自动 AI 核对永远无法清零。
- 检索任务现在可在恢复次数或搜索重试次数任一达到 3 次上限后安全取消并标记为跳过；预算尚未耗尽时仍拒绝提前跳过。下载处理任务原有的不可重放安全策略保持不变。
- 新增真实中断链路回归：连续恢复并再次中断三次、验证第四次恢复被拒绝、验证耗尽后任务进入 `skipped` 且底层任务为 `cancelled`，同时验证提前跳过会被拒绝。

MusicOps 1.0.1

- 修复中断检索达到自动恢复上限后仍被显式重置、导致再次回到待核对并形成无限循环的问题。
- 自动恢复现在在恢复次数或搜索重试次数任一达到硬上限时直接安全结束；未下载、未入库，也不会伪造成功。
- 新增 100 轮重复回归，覆盖提前重试、两个独立预算耗尽和危险处理任务不得自动恢复。
- AI 核对全部的结果文案改为“已提交推进”，并明确提交项仍会继续自动复核最终状态，避免把短暂进入检索误报为已完成。

MusicOps 1.0.0

- MusicOps 本体正式完成 Go 重构：核心、HTTP WebUI、桌面壳、数据迁移与自动化均不再依赖 Python。
- 新增基于调度器状态索引的实时任务视图。根任务已经归档、但检索或补全子任务仍排队时，任务页和队列页会直接显示并持续刷新该子任务，不再藏在稳定 ID 分页深处。
- 自动核对现在对可证明的单项和全部待核对任务自动推进；中断检索、平台无源、候选不唯一等情况都会在有限重试后稳定到确认、重试或无源终态，不会无限回到待核对。
- 单曲专辑补全改用 `ALBUMARTIST` 或目录专辑艺人识别发行，同时保留每首曲目的独立 `ARTIST`；多歌手合辑不再因第一首歌手不同而静默漏任务。
- 重新添加入库歌单时，会取消旧任务族中仍在运行或待核对的全部子任务，再创建新的修订任务；不会再出现同一首歌新旧两条检索链并行。
- 歌单本地去重支持“多人公益单曲/纪念单曲”的长歌手列表：在曲名、专辑和实测时长同时一致时，本地版本只需与平台歌手列表共享至少一位准确艺人即可确认；短歌手列表仍要求全体匹配。
- 歌词/封面服务返回文本占位或无封面时，不再把整首曲目记为失败：有效歌词照常保存，无效封面直接跳过；真正的 HTTP、网络、超时故障仍触发熔断与自动重试。
- 整库维护继续覆盖增量索引、全库刮削、歌词封面、PCM 去重、音质升级、单曲专辑补全、SSD 缓存上限与自动重试；损坏副本、qBittorrent 占用和活动任务均有保护。
- 完成全量 Go 测试与 `go vet`，Windows 六种安装器场景、Linux 原生 HTML/镜像验收、macOS arm64 打包验收、发布门禁和 Docker latest 全部通过。
- 现场歌单共 4,085 首：4,082 首已在库中按标题、歌手、专辑与时长核实；3 首在网易云公开外链及已启用流媒体中都返回无可用音频，任务保留逐来源证据并继续自动重试，未用错误录音或伪 FLAC 冒充完成。

MusicOps 0.4.153

- 修复流媒体写入 FLAC 时把 `A / B / C` 或分号分隔的多歌手写成一个 `ARTIST` 值的问题。现在每位歌手分别写入独立曲目歌手；专辑歌手仍保留完整合作署名。
- 网易云精确歌曲 ID 通过内置下载引擎取源时，会再次回写歌单中的曲名、原专辑、分离歌手和对应歌曲封面；回写或封面校验失败时不会把该文件交给入库。
- 使用真实歌单中的《一话一世界》增强回归：14 位歌手必须形成 14 个独立 `ARTIST` 值，封面和歌词保持不变。现场已存在文件也已按原歌单修复并验证。
- 修复 torrent 预留把“剩余下载量”和已写入磁盘的字节同时计入 8 GiB 限额的问题；轮询现在按 qBittorrent 的实际进度持续收缩预留，并发种子不会重复占用。
- 8 GiB 活动缓存限额现在只统计 `incoming/downloads/seeds` 等可重建暂存；去重隔离区作为可恢复数据单独维护，不再被当成下载缓存，也不会因触发限额而被误删。
- 修复缓存超过两倍上限时回收量被硬截成 8 GiB 的错误：现在以限额一半作为回收后的目标水位，不会再出现“清理执行了但仍超过 8 GiB、下一字节继续被拒”的循环，并保留整数溢出保护。
- 缓存接近限额时，已由库内 SHA-256 证明且不受活动任务保护的副本会立即回收；对刮削后字节已变化的旧 `downloads/seeds` 任务目录，在整目录超过一小时、无活动任务且未被 qBittorrent 占用时按可重下载缓存回收；超过 72 小时的历史任务 ID 不再永久保护这些缓存。成功隔离副本仍保留至少一小时，历史任务引用只保护回执创建后的前 6 小时；keeper、哈希、路径和缺失歌单证明继续保留。
- 增量索引不再在发出首个进度前对整库逐文件执行 `stat`；现在先读取元数据快照，再在目录遍历时校验访问到的文件。7.5 万首现场库实测可连续显示进度，并在遍历结束后用已访问路径直接清理缺失映射。
- 多歌手分隔进一步收紧：`A / B` 仍拆成独立歌手，`AC/DC` 这类不带分隔空格的单体艺名保持完整。回归已改用《一话一世界》真实 14 位歌手全文。
- 全量 Go 测试、静态检查和正式发布门禁通过后发布。
MusicOps 0.4.152

- 本轮代码与此前 0.4.151 修复相同；0.4.151 的 Docker 标签由被取消的旧运行提前占用，正式版因此使用 0.4.152 重新执行全部三平台构建和发布门禁。

MusicOps 0.4.151 (unpublished)

- 缓存回收改为按需、有界执行：只在全局缓存超过 75% 水位时计算差额，并在每个安全候选达到目标后立即停止扫描，不再先遍历全部下载、做种和隔离目录。
- 过期暂存、已由库内 SHA-256 证明的发布副本和安全隔离回执现在逐项回收；每释放一段空间都会重新计算剩余需求。隔离区仍完整保留成功回执、keeper、逐文件哈希、活动任务、缺失歌单和保留期保护。
- 达到目标后只删除本次回收涉及的空白父目录，不再为清理目录重新扫描整个缓存树。
- qBittorrent 连接失败细分为“明确拒绝连接”和“状态不明”：只有前者可视为客户端已停止；超时、重置或其他不确定错误会阻止缓存删除，避免误删正在做种的本地文件。
- torrent 下载的剩余字节会作为按任务持久的进程内缓存预留，与 qBittorrent 已写入的实际字节一起计入同一限额；并发加种不能再共同绕过 8 GiB 上限，下载完成或失败时自动释放。
- 修复超大缓存限额计算中的整数溢出边界，并新增按需停止、并发预留、隔离回执逐个回收、qBittorrent 错误分类和限额溢出的回归测试。完整 Go 测试与静态检查通过后发布。
MusicOps 0.4.150

- 进一步收紧隔离区回收的缺失行证明：0.4.149 已不再重复核验整张歌单，但每个匹配行仍会搜索整库同名候选，生产 557 个隔离文件仍产生约 102 GiB 读取。
- 现在直接使用合并回执中已通过 SHA-256 和 FilePresent 证明的 keeper，逐行验证该 keeper 是否仍满足对应歌单身份；keeper 不匹配时保留整张回执，匹配时不再扫描其他 75,000 个库文件。
- 保持逐回执路径边界、keeper、哈希、活动任务、sidecar 和保留期保护不变，并仅处理与当前隔离录音确实相关的歌单行。
- 新增回归继续覆盖成功回收、缺失行保留、keeper/哈希异常和活动任务保留；完整 Go 测试、静态检查与正式发布验收通过后发布。
MusicOps 0.4.149

- 修复 0.4.148 隔离区安全回收在生产歌单上的性能回退：旧实现为每个隔离候选重新核验全部 4082 首歌单，实际读取超过受管缓存总量近十倍的音频数据，触发 45 分钟无进度保护。
- 现在只为某个隔离录音匹配可能引用它的歌单行，再核验这些行的当前库内存在性；成功回执、keeper、逐文件 SHA-256、活动任务和缺失行保护规则保持不变。
- 新增回归继续覆盖成功回收、缺失歌单行保留、哈希/keeper 异常保留和活动任务保留；完整 Go 测试、静态检查和正式发布验收通过后发布。
MusicOps 0.4.148

- 修复 AI 名称研究绕过正式 AI 客户端的问题。现在使用保存的模型、Bearer 鉴权、Responses API 请求格式、超时和结构化输出；网关不支持严格 schema 时会安全降级，并由本机再次校验字段长度与数量。AI 生成结果仍只作为新搜索词，不能确认录音或消耗 FL 令牌。
- 自动 AI 核对把可安全重试的令牌余额不足、限流和读取失败从人工待核对队列移入持久化后台冷却；冷却到期后自动领取，进程重启也不会提前执行。临时 FL 余额不足但无流媒体兜底时按小时继续检查安全预消费路径，不再永久停在待核对。
- 单项与全部 AI 核对共用同一状态机；页面明确区分自动核对运行、等待和停止，并显示冷却截止时间、确认推进、真正仍待核对和失败数量。健康检查与任务计数接口新增自动核对健康快照。
- 去重新增歌单身份约束：同组文件支撑的歌单记录不一致时整组转人工核对，不移动任何文件；安全合并后保留热歌单索引，已入库曲目不会因保留另一个同录音版本而从歌单消失。
- 隔离路径改用来源任务、音乐库根和相对路径的稳定指纹；三份以上同相对路径副本不再冲突，回滚、恢复和失败路径会清理空目录。现场被误隔离的 5 首歌单曲目已按原回执恢复并校验文件存在。
- SSD 缓存 8 GiB 改为所有旧版与当前工作目录中 incoming、downloads、seeds、quarantine 以及其他受管暂存目录的全局总量，并继续保留 2 GiB 磁盘余量。下载、上传、转码、流媒体和去重隔离写入统一经过同一配额；页面显示实际占用和是否暂停新写入。
- 自动缓存回收会清理过期且可重现的 NetEase/转码暂存；对于完整 torrent 专辑、下载副本和流媒体缓存，只有 SHA-256 已由当前库内另一个存在的文件证明、路径未被真实截断后的活动任务名引用、且未被 qBittorrent 当前做种路径占用时才删除；删除前再次核对文件大小与修改时间。非空隔离区只有成功合并回执、keeper、活动任务、逐文件哈希和缺失歌单关系均通过证明并超过保留期后才回收。
- 新增 AI 鉴权协议、延迟重试持久化、自动核对状态、歌单绑定去重、三副本隔离、全目录配额、活动任务保护、torrent 专辑回收和缓存展示回归测试；完整 Go 测试、静态检查与发布验收通过后发布。
MusicOps 0.4.147

- 重复项扫描改用轻量索引列表，并且缓存命中的文件不再被重复标记为“已更新”；整库维护不再每 100 组重写数十万条缓存记录。
- 新版会显著缩短重复项页面和自动去重进入实际比对前的等待时间，同时保留缺失/变化文件的候选内校验，不会把未验证文件当作可合并项。
- 新增未变化缓存零检查点写入的回归测试；完整 Go 测试与静态检查通过后发布。
MusicOps 0.4.146

- 修复网易云专辑已确认、但专辑清单中的目标曲目没有任何可用音频时仍提前结束的问题。网易云优先但非独占模式下，现在会真正把控制权交回外层回退，继续咪咕、千千、JOOX 等来源；显式“仅网易云”仍会按用户选择结束。
- 新增该失败路径的回归覆盖，并使用真实歌单中 ThimLife《Home (Blaze U Remix Edit)》的网易云无音源场景复测。
- 全 Go 测试和静态检查通过后发布。
MusicOps 0.4.145

- 网易云歌单在网易云接口确认无音源后，现在会真正继续咪咕、千千、JOOX 等安全回退，而不是提前把任务标记为跳过；显式“仅网易云”模式仍然独占。
- 为 Gelato《兔子舞》增加同艺人、同专辑、3 秒时长内的窄范围 Remix 标注兼容；歌手或时长不符的同名 Remix 仍会拒绝。奶小深的“DJ”和“DJ奶小深”别名继续按精确歌手身份处理。
- 整库自动去重和手动“重复项”页面共用持久化指纹缓存并互斥扫描，不再每页都用 ffmpeg 重解码同一批文件；未由本程序 torrent 下载通道管理的流媒体/本地文件，不再因为 qBittorrent 未运行而被无关阻塞。
- 去重错误保留最新诊断，并为 qBittorrent 做种保护提供独立阻断状态，避免真正的阻断原因被较早的刮削错误淹没。
- 音质升级只自动替换已损音频、损坏音频或明确标记的 lossy-FLAC；APE、ALAC、WAV/PCM 等无损源不会再被低规格 FLAC 直接替换。
- 整专辑补全现在检查 1 至 3 首的小目录，以及文件名已经显示缺号的较大目录；两首存在而专辑仍缺曲时也会自动排入补全任务。
- 大型歌单核验会响应 HTTP 请求取消；首次文件校验、标签/大专辑映射和重复存在性检查在后续查询中复用缓存。
- 新增已入库流媒体缓存回收：只有缓存文件与当前库内文件的 SHA-256 一致、文件满一小时且没有并发写入时才会删除，避免缓存永久顶满 8 GiB 上限。
- 新增网易云继续回退、Gelato 窄别名、去重缓存、本地导入 qBittorrent 解耦、无损防降级、多曲目录补全、请求取消和缓存回收回归测试；全 Go 回归、静态检查和发布资产验收通过后发布。
MusicOps 0.4.144

- 令牌站点详情读取遇到 HTTP 429、超时、连接中断或 5xx 时，现在记录为可安全重试的临时读取失败；自动 AI/确定性核对会按退避重试，旧版留下的“detail + HTTP 429”任务也能兼容恢复，不再永久停在待核对。
- 大型歌单预览会复用完整的 7.5 万级曲库名称索引、文件存在性校验、嵌入标签、统一大专辑和缺轨结果；4 路校对与单次读取去重避免同一首音频在多行、多线程和连续预览中重复读取。
- 新增临时站点读取分类、旧任务限流兼容、索引缓存失效和并行歌单存在性回归测试；全 Go 回归和静态检查通过后才发布。
MusicOps 0.4.143

- 修复网易云来源歌单在网易云无音源时过早终止的问题。网易云仍排在其他来源之前，但失败后会继续尝试 QQ、咪咕、千千、JOOX 等已启用回退；只有用户显式选择“仅网易云”时才保持独占。
- 新增“网易云优先但不独占”和显式独占两条回归测试，避免该路由在后续升级中再次退化为单源。

MusicOps 0.4.142

- 流媒体自动回退在网易云之后新增咪咕、千千和 JOOX；三家继续使用安装包内置引擎，无需另跑服务。旧七项回退顺序升级时保留原相对顺序并自动补齐新来源。
- 歌单任务现在把每首的实测时长持久化到搜索计划。备用来源必须同时满足曲名/版本、歌手和时长；跨专辑可接受同一录音，但现场、伴奏、卡拉 OK、翻唱、混音漂移和时长不符不会冒充原曲。
- 音频下载后再次解码核对歌单时长；可信来源仅提供有损流时会转成带来源标记的 FLAC，后续整库音质升级仍会替换它，不会被标成无损。
- 新增传统字“觸/電/搖”、艺人空格差异、Gelato 双语曲名、JOOX/咪咕精确命中和不安全时长拒绝的回归测试。

MusicOps 0.4.141

- 修复“最新热歌慢摇”统一大专辑在 Unicode 曲名规范化后使用混合旧/新键的问题。已存在的日文曲名会继续按每首歌自己的歌手、标题和封面命中，不会因专辑编号或字符变体重新进入待核对。
- 新增热歌慢摇 Unicode 曲名与歌手隔离回归测试；一般音频存在性、版本词、专辑和时长约束保持不变。

MusicOps 0.4.140

- 歌单本地存在性核对会折叠有界的中日文规范差异（如 願/愿、後/后、間/间）、波浪线、点号与省略号，并在玩家明确列出多位歌手时兼容逗号/斜杠差异；真实同一录音不再被误报缺歌，TV 版、现场版、混音版等版本限定词仍保持严格区分。
- 大型歌单在一次核对写入索引快照后会立即丢弃旧的内存列表，下一次入队直接使用大小/时间快照，不再在同一个两分钟窗口重复哈希数千首音频。
- torrent 已取得但没有可发布音频、库目标冲突、音频被拒或无损升级身份不成立时，会继续进入已启用的流媒体/网易云安全回退；不会再次消费令牌，也不会把失败候选写成成功。
- 显式重建索引后会扫描旧失败根；仅当实际音库中存在同曲名且同歌手的有效录音时，才关闭音频拒绝、无音频、库冲突等获取失败。音质升级、待核对、令牌欠账和身份不明不会因此被误标完成。

MusicOps 0.4.139

- 整库去重指纹从 4 路提升到 8 路，在具备多逻辑核心的机器上充分利用 CPU；继续沿用增量缓存和每 100 组检查点，升级或停止后不必从头解码。
- 歌单存在性按完整曲名、版本词、歌手与时长匹配同一录音，不再仅因单曲和专辑版位于不同专辑，或音频为 MP3/DSF 等非 FLAC 格式就误报缺歌；跨专辑匹配使用更严格的时长容差。
- 损坏 FLAC 的自动修复改用版本化任务键：旧版留下的“已跳过/无精确命中”记录不再把新修复尝试压进 24 小时冷却；普通无源任务的冷却策略保持不变，且同一轮不会重复创建普通升级任务。

MusicOps 0.4.138

- 歌单曲目存在性核对改为有界并行验证，并缓存同一轮内的专辑缺轨判断；慢速机械/外置音乐库不会因为过多并发而抖动，大型歌单的重复检查也有界。
- 无完整标签的音频会先按规范的“艺人/专辑/曲目”路径补齐刮削身份，再进入歌词与封面查询；损坏或标签缺失不再阻碍本可恢复的刮削。
- 歌词/封面服务返回 429、5xx 或超时时立即停止本轮剩余请求并保存重试时间，避免上千个连续失败淹没诊断；恢复后下一轮自动继续，已写入的封面和歌词保留。
- 新增路径身份兜底和服务熔断回归测试；发布前重新执行全 Go 测试、静态检查、跨平台竞态测试和安装器验收。

MusicOps 0.4.137

- 修复任务列表只显示根任务自身状态、从而把已失败的检索或下载子任务显示成“已完成”的问题。根任务现在汇总整棵工作流：运行、待核对、失败、取消和跳过都会显示真实状态与诊断，详情里的 AI 核对、继续下载、重试和种子操作会指向实际需要处理的子任务。已入库但仍有缺项时明确显示“部分入库”，不再把部分成功伪装成全量完成。
- 整库去重在扫描过程中每 100 组持久化一次文件与 PCM 指纹；正常停止、升级或异常退出后可从最近检查点继续，不再依赖整轮 14,000 多个候选全部结束才保存进度。
- qBittorrent 未运行、登录失效、缺少凭据、加种状态不明、归属校验失败或下载无进度时，任务会自动转入已启用的流媒体回退，不再把整批任务永久留在失败状态；全程不会重复使用站点令牌或再次发起普通站内下载。
- 升级后会对旧版同类下载失败执行一次有界自动恢复；使用稳定请求标识避免每次启动重复重排。音频被拒绝、库冲突和真实无音源仍保留明确终态，不会伪造成功。
- 网易云歌单的目标录音、网易云内置下载引擎和网易云安全替代录音都无可用音频时，最后增加 QQ 音乐、酷狗、酷我精确备用流媒体。先接受曲名和重叠歌手匹配；对原声带/合辑中以专辑名作为上传者的结果，再使用曲名、版本词和 5 秒时长容差做最后安全匹配。所有文件发布前都会恢复网易云歌单中的原专辑、歌手信息与专辑封面。
- 新增失败根聚合、部分入库、下载基础设施回退、网易云二次流媒体恢复及界面操作目标的回归测试，并完成整个 Go 仓库测试、静态检查和发布资产验收。
MusicOps 0.4.136

- 修复旧订阅任务的身份恢复入口只在单曲拥有 `PlaylistTrack` 时才执行的问题。现在所有 `sub-netease-*` 任务都会先读取自身持久化的 M3U，按专辑分组恢复歌曲 ID、专辑 ID、歌手、曲名和确认身份，再继续网易云搜索或下载；同专辑多曲任务也会自动恢复，不再永久停在“身份未确认”。

MusicOps 0.4.135

- 订阅补缺创建的网易云任务现在会直接携带歌单中的持久歌曲 ID、专辑 ID、曲名和已确认身份，并标记为网易云源优先；不再先落入“身份未确认”核对。单曲任务继续使用网易云精确 ID 兜底，同专辑多曲任务继续走网易云专辑路径，其他平台新增曲目保持原有策略。
- 歌单订阅现在不再把“尝试过”永久等同于“已入库”。每轮检查会重新核对真实库内文件，已记录但仍在缺失的曲目会按分组重新排队；刚排队的曲目有 7 天冷却，手动检查也会遵守该冷却。检测到文件重新可用或已入库时会清除缺失冷却标记。
- 启动时自动收敛旧账目异常：根任务即使残留 `VERIFY_FAILED`，只要同一根任务已在本地音频目录中存在独立验证通过的发布记录，且失败状态已超过十分钟，就会改为“已入库并完成发布校验”。该修复只更新工作流状态，不复制、删除或重写音乐文件。
- 整库自动去重改为 4 路并发读取音频技术信息，并把文件哈希、解码结果、位深、采样率、声道和时长保存在本地增量缓存中。只有文件大小或修改时间变化时才重新解码；缓存异常不会让文件获得合并资格。
- 自动去重单轮从最多 5 组合并提高到 1000 组；扫描会覆盖全部候选，不会再被旧版前 1000 组限制永久截断。仍有积压时继续走短间隔自动调度，旧副本继续只进入可恢复隔离区。
- 每次去重写入前都会重新校验目标文件与生成该组时的指纹是否一致；同分辨率无损但 PCM 内容不同、时长或声道不一致时继续保留人工核对，不会为了清零而误删或覆盖。
- 手动“扫描重复”现在明确提示结果是否被界面安全截断；完整处理由自动维护继续执行。新增缓存恢复、元数据重扫后保留指纹、并发扫描上限和截断提示回归测试。
- 本版同时包含 0.4.131 的整库 FLAC 歌词/封面直取修复，以及刮削写入计数修复。
- 流媒体所有来源在最终重试后仍未取得音频、且没有可导入的曲目清单时，任务现在会保存完整证据并自动结束为“已跳过”，由下一轮库维护重新尝试；不会再永久停在待核对，也不会让自动 AI 核对反复处理同一个无解状态。

MusicOps 0.4.131

- 修复整库刮削在 MusicBrainz 返回 503 时会跳过所有 FLAC 歌词/封面候选、只处理其它格式的问题。自动维护现在让所有格式统一走不依赖目录身份的 LrcApi 直取路径，并经现有 6 路限额并发写入可整体回滚的 `.lrc` 与 `.jpg` 侧车；目录恢复后仍可继续补齐标签。
- 修复整库刮削结束时最终汇总没有写回“已写入歌词/封面”计数，导致界面显示已处理但写入数仍为 0 的问题。

MusicOps 0.4.130

- 修复 MusicBrainz 未确认专辑时整批刮削直接跳过、连 LrcApi 已能匹配的歌词和封面也不写入的问题。标签目录不可用时，仍会按现有艺人、专辑和曲名独立补写并校验 `.lrc` 与 `.jpg`；音频本体不会被改动。
- 整库歌词封面改为 6 路受控并发，单个刮削轮次设置为 45 分钟安全切片；没有匹配项会记为“跳过”，不再伪装成服务失败，也不会长期阻塞后续去重、升级和整专补全。
- 修复有损或损坏文件在四站无精确命中后直接结束、没有进入流媒体回退的问题。`upgrade` 场景现在与歌单/补齐场景一样进入安全流媒体回退，仍只有在下载、解码、身份和时长校验通过后才替换旧文件。
- 单曲目录不再被无条件当作“缺整张专辑”。自动补专会先确认本地曲目身份，并确认目录发行确实至少包含两首；合法单曲、未确认发行和疑似错版不会生成批量空任务。
- 自动维护任务增加策略版本和 24 小时跳过冷却：本版会重新尝试旧策略遗留的可修复任务，但确定无音源的结果不会每轮无限重排；单曲升级与整专补全也不会在同一轮争抢同一目标。
- 自动维护状态现在明确显示跳过和失败数量、当前说明与实时阶段，便于区分“没有资料”“服务异常”和真实写入。
- 修复 Windows 核心重启时 `core.json` 正被原子替换、桌面状态轮询偶发读到文件占用而误报启动失败的问题；rendezvous 读取现在做有界重试，状态轮询也容忍超时窗口内的瞬时 I/O 错误。

MusicOps 0.4.129

- 修复已确认网易云歌曲/专辑 ID 的播放列表任务在库内同名文件冲突时会反复重试并重新进入待核对的问题。此类冲突现在保留库内文件、记录明确终态并自动结束；无持久 ID 的旧任务也在三轮有界检索后同样收敛。
- 自动核对不再把确定性冲突误当成可继续尝试的候选问题；不会为了消除审核项而覆盖现有音频。
MusicOps 0.4.128

- 修复超长曲名在写入 FLAC 前被截到 80 字节，导致文件已经真实下载、带封面和歌词入库，却仍被网易云逐曲审计判为缺失的问题。现在只对有长度限制的文件名和目录名做截短，`TITLE`、`ARTIST`、`ALBUM`、`ALBUMARTIST` 标签保留完整发行版元数据。
- 同一修复覆盖网易云替代录音、压缩包/种子下载和刮削阶段；长曲名、长艺人、长专辑名不再因为文件系统限制而破坏索引匹配和后续去重。
- 新增“超长完整标签仍可满足歌单存在校验”的回归测试，并保留文件名边界检查。
MusicOps 0.4.127

- 修复整库自动音质升级遇到库内 MP3 时把 FLAC 写入 `.mp3` 目标、发布接口返回笼统 `invalid data request` 并反复进入待核对的问题。现在保留原文件名主干，发布为同目录 `.flac`；新文件完成解码、发布和索引后才清理旧有损文件，任务中断或已清理后的重试保持幂等。
- 单曲专辑补全在四站失败后不再进入无法补全专辑的单曲流媒体替换，也不会因再次发布本地已有曲目而反复停在 `library_conflict`；任务会在下载前明确自动结束，并由下一轮整专检索继续尝试。
- 发布参数错误现在会带上音轨号和目标路径，便于直接定位扩展名、目标目录或元数据问题，不再只显示 `invalid data request`。
- 修复 Linux/macOS 高精度时钟下令牌释放回归偶发失败：余额观测时间和账本推进必须使用同一时间点，避免被误判为 `balance_stale`。Linux 已连续 100 次通过该回归，主线多平台 CI 恢复可重复。
- 新增 MP3→FLAC 升级、旧源索引清理和幂等重试测试；完整 Windows Go 测试、`go vet` 与发布资产验收继续执行。

MusicOps 0.4.126

- 网易云 JSON 播放接口全部返回空 URL 时，最后尝试官方网页播放器使用的 `song/media/outer/url` 302 跳转；只接受网易云自有媒体主机或测试 origin，跳转到 `/404` 时按无音源处理。
- outer 返回的 MP3 继续走现有有损来源转换、时长、FLAC 结构和发布校验，不把网页错误页或不受信跳转写入音乐库。
- 不同发行版的候选省略结构化客串艺人时，如果候选曲名明确写出该艺人（例如 `Just The Two Of Us (with Grover Washington Jr.)`），且主演、版本与时长仍匹配，可以作为替代录音证据；没有曲名或同专辑证据的子集仍被拒绝。
- 这补上 `Bill Withers - Just the Two of Us` 等“JSON URL 为空但官方 outer 可播放”的真实缺口；已明确跳转到 404 的版权受限候选仍不会被伪造为成功。
- 新增官方 outer 跳转、恶意/404 目标拒绝和标题客串艺人匹配回归，并通过 Windows 高负载下稳定的 Roon 注册连接测试。
- 库内音质升级现在把经过授权的原文件路径固定为发布目标；即使新音频纠正后的艺人、专辑或曲名会算出不同目录，也只原子替换原文件，不会在别处复制出第二份。
- 这修复了 16 个整库升级任务反复停在 `library_conflict` 并重回待核对的问题；替换仍先验证新 FLAC、保留回滚备份并在提交后清理，非升级场景不能借这个路径覆盖任意文件。
- 扫描遇到 0 字节、全零头、损坏 STREAMINFO 或后缀为 `.flac` 但实际是 E-AC-3 等异常文件时，不再只记录错误后每轮重复扫描。路径中的“歌手 - 专辑”或“歌手/专辑/曲名”可恢复出修复身份，并自动创建单曲升级任务；修复来源没有可信时长时不拿时长做伪匹配。
- 损坏文件只在下载候选通过 FLAC、艺人、专辑、曲名与可用时长校验后，才原子替换原路径；失败则原文件保持不动并获得明确终态，不会先删除旧文件。

MusicOps 0.4.125

- 网易云缺失录音的替代发行版检索先使用完整艺人加曲名；没有合格候选时自动再用纯曲名搜索，避免长艺人串让精确录音排在结果之外。搜索最多读取 100 个候选，并在两次查询间限速。
- 艺人比较不再把 `Grover Washington, Jr.` 这类逗号属于姓名本身的艺人拆开，同时继续识别 `/`、`;`、`；` 和 `、` 等多艺人分隔符，并忽略姓名中的句点、逗号等标点差异。
- 曲名允许保留同一录音的电影插曲、主题曲等说明性后缀，但混音、现场、伴奏、纯音乐、重制、变速等版本词必须与歌单录音一致；`Monsters (Remix)` 等错误版本仍会被拒绝。
- `Various Artists`、`群星` 等合辑艺人标签可按曲名、版本和两秒内时长寻找真实录音，普通艺人仍要求主演存在且不引入未知客串。
- 新增艺名标点、纯标题回退、电影插曲、错误 remix/现场/伴奏和多艺人分隔符回归测试。

MusicOps 0.4.124

- 网易云搜索统一走 `/api/search/get`，并在临时限流、空结构或端点异常时自动回退 `/api/search/get/web`。当前网易云 Web 搜索频繁返回 `code=405 操作频繁`，此前被误判成“没有 result”，导致可用替代录音被跳过。
- 搜索响应现在先读取真实应用码，再检查 `result/songs`；405 会按临时限流进入有限重试，只有明确空数组才视为真正无结果。主搜索、原发行版封面搜索和缺失曲目替代搜索共用同一逻辑。
- `BABYMETAL - Yava!`、`Bill Withers - Just the Two of Us` 等精确录音无地址时，可通过旧接口找到同曲、同主演、时长匹配且可播放的替代发行版；仍保留原有艺人集合、时长、封面和下载后音频校验。
MusicOps 0.4.123

- 修复旧进程退出后遗留的 `process_release + interrupted` 库维护任务无法进入自动核对的问题。此类任务不会重放追踪器或令牌请求：配置了流媒体时自动转入回退，没有可用回退时自动结束并记录原因。
- 增加中断任务的原子恢复/放弃路径和相关测试，确保普通 `REQUEST_UNKNOWN`、已消费或可能已发送的令牌请求仍不会被自动重复。

MusicOps 0.4.122

- 令牌待核对任务现在会自动收敛：未发令牌的安全故障最多重试三次，余额不明时只读对账，已发出、未知或已消费的请求绝不重复扣费；之后自动切换流媒体回退，没有安全回退时明确结束。`lib-*` 库维护任务和网易云歌单共用同一规则。
- “AI 核对单项/全部”可处理所有令牌状态，余额对账中的任务显示为正常等待，不再计入调用失败；单项界面会区分自动重试、自动回退和自动结束。
- 四站检索会持久化同一发行的完整候选顺序，详情不可用、缺少 FL 按钮、余额读取失败或预算不足时自动尝试下一合格种子。`dicmusic`、`orpheus` 继续严格使用已验证的个人/全站免费或 FL 令牌，不进行普通下载。
- 同一站点的不同候选使用独立令牌账本键；已确认未扣费的候选可在人工或自动核对重试后重新预留，而请求中、结果不明或已消费的资源由全局资源索引继续阻止二次扣费。
- 同一任务存在多份种子回执时按获取时间选择最新成功回执；个人免费、全站免费与 FL 令牌免费分别记录，旧的合法免费回执继续兼容。
- 网易云精确歌曲 ID 没有可用音源时，会按曲名、主演艺人、完整艺人集合和五秒时长上限寻找安全的替代发行版，并在下载后再次验证真实时长。允许平台省略客串艺人的情况进一步限制为同专辑且近同时长；额外艺人、混音冒名和不安全专辑匹配会被拒绝。
- 替代录音入库前会恢复歌单中的原曲名、完整歌手、专辑和对应歌曲封面，不再写回替代发行版的错误身份；“最新热歌慢摇”等合辑的稳定归一化继续生效。
- 获取失败现在保留脱敏、限长的真实 HTTP 状态、挑战页、空响应、HTML 伪装种子和解析原因，便于定位站点问题。
- Windows 原子文件替换统一处理杀毒扫描、索引器和共享冲突造成的短暂占用，覆盖订阅状态、标签、音源输出、歌词、自动封面和缓存等安全单文件写入；跨目录移动和事务回滚不进行延迟重试。
- 新增完整回归覆盖令牌账本迁移与候选轮换、Released/Unknown/Consumed 防重扣、普通候选有界重试、网易云艺人集合、种子回执选择、免费方式和 Windows 原子替换。

MusicOps 0.4.121

- 整库自动维护产生的识别、搜索、下载和发布任务现在使用独立低优先级，并在每个后续阶段继承该优先级。新歌单、新搜索和用户明确操作保持正常优先级，不再被数百个维护任务长期占住执行通道。
- 已经在旧版本中创建的维护任务保留原优先级，升级后仍会继续；本版之后新建的自动维护任务会主动让出 `identify`、`aux`、`download` 和 `publish` 通道。
- 新增回归覆盖工作流起始、后续搜索阶段、发布、下载和自动维护任务优先级传播，避免以后重新引入批量维护阻塞新歌单的问题。
- 整库刮削的歌词/封面失败不再只显示通用提示，会保留脱敏后的真实 HTTP、证书或服务错误，方便区分“暂无资料”和“认证/连接故障”。
- FLAC 标签原子替换在 Windows 遇到杀毒扫描或短暂文件占用时会有限重试，避免仅在并发全量测试和真实扫描高峰出现的 `Access is denied` 写标签失败。
- 曲库页在自动维护空闲时仍会低频刷新状态，调度器自行启动后无需手动刷新即可显示“运行中”、实时阶段和停止按钮状态。

MusicOps 0.4.120

- 修复 Windows 窗口标题栏、任务栏和 Alt-Tab 中运行图标为空的问题。原生窗口现在与 EXE、快捷方式、安装器和托盘共用同一品牌图标，开发构建也有内嵌 ICO 后备。
- 曲库去重改为同一专辑的同一录音按真实技术参数比较：先使用可完整解码的版本，再按无损、位深、采样率、有损码率和技术格式排序。FLAC Hi-Res、CD 无损、APE/WAV 与 MP3 不再因 PCM 编码差异长期停在核对。
- 现场、混音、伴奏、Demo、TV size、重录、不同母带和不同声道继续保留。损坏或无法完整解码的文件不能成为“最佳版本”；旧版本移入可恢复隔离区。
- 四站候选按曲目身份合格后，再比较真实 FLAC/Hi-Res、位深、采样率、码率、FL 免费状态和做种数。DicMusic 与 Orpheus 继续只允许已验证免费或 FL 令牌下载，并跳过明确没有令牌按钮、零做种或不可获取的候选。
- 桌面和容器 WebUI 采用更紧凑的 Linear 风格上下布局，重做导航、间距、状态层级和批量操作；运行中的整库维护会显示实时阶段、计数、当前文件和停止状态。
- 曲库页新增“选择本页”“全选全部”和“清空”，可用于重新刮削与音质升级。全选全部会启动独立后台刮削或升级任务，不再把数万条路径塞进浏览器。
- 核对页的候选按精确身份、可获取性、音质和政策状态排序，并直接显示位深、采样率、码率、FL 免费与做种数。

MusicOps 0.4.119

- 歌单曲目文件名省略标点时仍可找到候选，最终按内嵌曲名、艺人及专辑核对。网易云歌单缺少专辑名时，可使用已索引 FLAC 的曲名、艺人和时长核对。

MusicOps 0.4.118

- 同一专辑的不同流媒体曲目使用独立暂存文件；重试仅复用同一来源和内容对应的刮削文件。已确认入库的流媒体暂存副本自动清理。
- 停止或暂停后，音乐目录查询可以取消网络请求、限流等待和重试，不再阻塞执行器退出。

MusicOps 0.4.117

- 网易云歌单对账考虑旧 M3U 曲目时长向下取整造成的精度差。保留原来的录音匹配容差，弥补旧歌单丢掉的不到一秒时长。

MusicOps 0.4.116

- 使用随软件启动的本机备用引擎下载网易云曲目时，同步加密库中的网易云凭证到引擎内存。请求限本机并校验服务令牌，不跟随重定向。

MusicOps 0.4.115

- 内部音频暂存的单文件上限提高到 320 MiB。转码提前为输入、输出和封装开销预留空间，只转换音轨，整盘缓存上限及剩余空间保护继续生效。

MusicOps 0.4.114

- 网易云歌单对账复用入库前的录音校验。托管专辑目录中，已索引的 FLAC 即使文件名截断或专辑标签本地化，也可用曲名、艺人和时长确认。

MusicOps 0.4.113

- 歌单标题重复标注 feat. 嘉宾时，可用完整艺人标签和专辑标签确认已有录音。保留混音等版本差异，避免重复下载或误判已入库。

MusicOps 0.4.112

- 网易云歌单已核实的原始歌曲 ID 直接用于备用下载引擎，避免关键词搜索遗漏相同 ID。下载后的音频仍通过格式和时长校验。

MusicOps 0.4.111

- 同优先级的失败重试按重新排队的时间领取，保留原任务和创建时间，避免整库维护的重复重试挡住新歌单任务。

MusicOps 0.4.110

- 歌单对账可识别“艺人 - 专辑”目录及“艺人 - 曲名”文件名，并按内嵌曲名、艺人和专辑校验候选，减少重复下载。
- 网易云回退区分空结果和异常响应。请求取消或超时保留原状态，响应结构异常进入有界重试，转码临时文件纳入缓存上限。
- 音频替换按目标路径串行。刮削时通过临时文件写入封面与歌词，失败时恢复原文件，恢复失败时保留备份。

MusicOps 0.4.109

- AI 核对候选池限制为最多 64 项，并按曲名、别名、艺人及 FLAC 格式优先排序，避免大型搜索结果触发网关 502；精确匹配位于原始结果末尾时仍会保留。
- AI 服务的瞬时传输失败会自动重试一次；兼容网关拒绝严格 JSON Schema 时，会去掉可选结构化输出字段重试一次，返回内容仍必须通过本机严格字段、候选 ID 和证据校验。
- 这些修复减少了候选核对长期停在 400/502、自动核对无法收敛的问题；无法确认的结果仍不会绕过本地身份与令牌安全边界。
MusicOps 0.4.108

- WebUI 现在提供品牌 favicon、Apple touch icon、PWA manifest 和主题色；同一枚 MusicOps 图标由 Go 核心内嵌并以带缓存的静态资源提供，不再在每个页面重复内联大段 base64。
- Windows EXE、安装器、桌面托盘与 macOS 应用继续使用同一品牌图标；浏览器标签、添加到主屏幕和桌面壳现在保持一致。
MusicOps 0.4.107

- 所有任务中“已确认没有发出令牌下载请求”的账号 hold、站点限流和未成立预留，现在都由自动核对安全重试，不再只限网易云歌单批次。
- 每次自动重试只会重新读取账本和余额；已消费、已确认消费及 `REQUEST_UNKNOWN` 仍保留后台令牌对账与显式安全边界，不会重复花令牌。
- 网易云内置网页接口确认曲目但不再返回音源地址时，自动改用已配置或安装包内置的网易云下载引擎；网易云专辑直取、逐轨补全和明确仅用网易云的无 Cookie 歌单也走同一回退。请求始终限定为 `netease`，不会转向四站或其他流媒体平台。
- 网易云内置引擎的网络错误、HTTP 429 和 5xx 现在保留为可重试分类，不再被降级成“没有音源”的永久空结果。
- 网易云歌单的专辑计划现在按歌单曲名匹配引擎结果并单独校验专辑，不再错误要求“曲名等于专辑名”；同一套规则也会正确识别编号不同的“最新热歌慢摇”合辑。网易云引擎只提供 MP3 时会转成 FLAC、保留有损来源标记，并继续进入后续音质升级。
- 引擎转码会跟随任务取消立即停止；校验后写盘或写标签失败会保留实际系统错误并按有限缓存失败重试，不再只显示“没有写入”或误记为永久无音源。

- 库维护与补专任务在流媒体音频已通过校验后，会直接按目标曲名、原专辑和艺人执行刮削、发布与索引，不再因为“曲名不等于专辑名”而停在待核对。自动音质升级改为逐首建立有界维护任务，避免一批 32 首中只升级第一首。
- 网易云下载引擎的响应卡片必须与本次请求平台一致；请求网易云时若引擎返回 Tidal 等其他平台卡片，会直接丢弃且不会发起下载。转码 FFmpeg 现在绑定任务取消上下文，关闭程序时可终止残留转码。

- 网易云回退优先使用歌单持久化的歌曲 ID，ID 存在时不会因发行版名称或合辑标签变化而接受另一首录音。内置接口和网易云引擎都明确无音源时直接进入可重试的跳过终态，不再制造待核对循环。
- 库维护升级会从原文件序号派生发布轨号，例如 `08 Song.mp3` 升级后保持第 8 轨，不再统一写成第 1 轨。
- 原文件本身也是 `.flac` 容器但带有损标记时，音质升级只允许替换计划中精确授权的原文件：旧文件先原子移入同目录回滚位，再发布新无损文件并更新索引；授权路径不匹配时不会覆盖其他文件，发布失败或进程中断会恢复旧文件并清理残留备份。

MusicOps 0.4.106

- 流媒体回退在全部来源明确无结果时直接以带原因的终态结束，不再让自动核对反复重放同一空结果。缓存容量、网络、HTML 风控页或限流等暂时性问题保留最多三轮有界重试；认证失败和未知令牌会进入自动核对，不会被误报成“平台没有音频”或静默跳过。
- 兼容网易云当前搜索接口省略顶层 `code` 的响应，并让含多个艺人、以分号或斜杠分隔的标签按完整艺人集合匹配。此前这类正常响应会被误判为“搜索被拒绝”，是库维护和自动核对堆积的主要原因之一。
- 歌单存在性检查会把文件系统保存时替换成下划线的 `:`、`?`、引号等标点折叠为同一身份，并用未变更文件的完整内嵌专辑/艺人标签复核被截断或改写过的长目录名；仍严格区分不同艺人和不同专辑，只有标点的专辑名也具有稳定身份。
- DicMusic 与 Orpheus 的所有任务现在都禁止普通下载扣除分享率；站点已证明个人/全站免费时可直接下载，其余只允许 FL 令牌路径。已发出的令牌请求仍按账本结果安全收敛。
- 音频缓存超过 75% 时提前回收一小时以上的可重建暂存；缓存满、磁盘写入、网络超时、HTTP 429/5xx 和网易云限流不再被记成“平台没有音频”，而会按有限次数自动重试。
- 自动 AI 核对会在模型明确判定没有可确认匹配时，将对应候选安全收敛为未下载终态。站点调用失败、AI 服务失败和令牌结果不明仍保留核对。
MusicOps 0.4.105

- 网易云专辑补全会复用目录、艺人、曲名和时长均核验过的本地曲目。目录已确认的录音允许 3 秒以内的时差，避免片头片尾的差异引发同名文件冲突。
- 网易云暂时无法提供完整专辑清单时，先用回退源核验库内的目标曲目，存在时保留原文件并如实提示专辑清单仍待验证。

MusicOps 0.4.104

- 批量任务共用站点的只读请求节流，分散 DicMusic、Orpheus 和 Redacted 的检索、详情及令牌余额查询。站点拒绝后，后续读请求遵守共享的 Retry-After，较短的响应不会覆盖更长的等待。
- 重新索引会刷新本地文件改标签后的旧快照，避免现有文件被当成缺失并再次下载。已验证下载的发布校验值保留。

MusicOps 0.4.103

- 统一合辑按歌曲标签中的艺人和曲名核对已入库文件，避免把不同歌手的同名曲误判为已入库。
- 合辑的新网易云入库文件在文件名中加入歌曲 ID，避免同名录音冲突，保留原曲名标签。
- 歌单源没有提供专辑名时按单曲入库，入库后按相同目录核对，避免永远显示缺失或重复下载。
- 自动 AI 核对分批扫描时从上次检查的位置继续，扫到末尾后回到起点，历史任务较多时仍能找到后面的待核对项。
- 待核对列表会搜索后续历史分页，避免后台还有任务时首页误显示为空。
- 移动合辑时保留两种歌词侧车命名，发现目标冲突会提前中止。索引更新失败时先恢复文件位置，再恢复已更新的索引，并报告回滚错误。

MusicOps 0.4.102

- 任务统计把终态失败从“待核对”中分离，并让正在运行或排队的新链路优先于旧失败分支；任务页现在分别显示执行中、待执行、待核对、失败和已完成，避免计数与可操作列表不一致。
- 已阻塞、但没有活动执行器的核对节点现在可以直接取消并收敛为终态。取消只放弃未完成工作，不会重放检索、令牌、下载或发布，因此重新添加歌单时可以真正清掉旧核对链，不再和新任务并存。
- AI 核对对“账本已证明未发送请求”的令牌账户 hold 会走安全重试，重新检查余额并在需要时进入网易云回退；未知已发送或已消费的令牌仍保持显式核对。
- 未显式选择平台时，完整歌单分享链接现在由域名推断平台；链接平台与显式选择冲突时会明确拒绝，避免把 QQ 等链接按网易云 ID 请求。
- 自定义 SSD 临时目录中的歌单清单现在能被后续预览、入队和流媒体回退正确读取，同时兼容旧状态目录中的清单。
- qBittorrent 的默认下载目录现在与临时下载与处理目录一致；四站下载不会再在设置自定义临时目录后仍回落到状态目录。
- 修复“最新热歌慢摇”统一到“群星”目录后无法按逐曲原名识别已入库文件的问题；存在性检查仍验证文件未变更，但不再错误创建重复任务和同名文件冲突。
- 入库、受控发布、流媒体回退、本地索引、转码、去重恢复和目录整理后会立即失效歌单存在性缓存，消除发布后短时间仍被判为缺失、再次入队的窗口。
- 同一次歌单选择中的完全相同歌曲按网易云歌曲 ID 去重；缺少 ID 时按艺人、统一专辑和曲名去重，避免同曲双投。
- 合辑整理移动音频时会同步移动歌词侧车并更新库记录；更新失败会回滚文件位置，不再留下索引与磁盘路径不一致。
- 0.4.101 的已中断任务直接取消修复，以及 0.4.100 的只读搜索自动重排、0.4.99 的原子启动、令牌/网易云回退、热歌慢摇逐曲处理、缓存上限和关闭顺序修复全部保留。
MusicOps 0.4.101

- 修复已进入 `RECOVERY_REQUIRED`、执行器已退出但此前没有取消意图的任务无法直接从批量操作取消的问题。没有执行器时，取消现在只会放弃未完成工作，不会重放外部操作。
- 这让旧歌单重排前可以先清理不再需要的待核对链，再按 0.4.100 的自动重排规则重新建立干净任务。
- 0.4.100 的只读搜索有限次自动重排、0.4.99 的原子启动与令牌/网易云回退修复全部保留。

MusicOps 0.4.100

- 修复 0.4.99 在真实歌单运行中仍把局部的只读搜索 CAS 冲突转成 `RECOVERY_REQUIRED` 的问题：同一个 workflow 仍持有当前搜索任务时，任务会在同一原子事务内重新排队，最多自动重排 3 次；不会重放令牌、下载、获取或发布。
- 搜索检查点、完成提交和自动重排现在保留具体失败来源，只有 workflow 真的易主、已取消或超过重排预算时才进入核对。
- 修复快速退出时后台协程可能在停止通道被置空后才启动、从而永久等待的问题；后台任务使用启动时捕获的停止通道，关闭时可在超时内结束并安全关闭数据库。
- 0.4.99 的原子 Claim→Begin、令牌核对自动回退、网易云来源固定兜底、热歌慢摇逐曲下载、单曲补专、代理误报降噪、索引格式和关闭顺序修复全部保留。

MusicOps 0.4.99

- 修复同一 workflow 的良性版本变化被误判为任务失效：完成提交仍以当前 ActiveTaskID 和阶段为所有权条件，不再因为消息、恢复计数等并发更新而把成功检索抛成 `RECOVERY_REQUIRED`。
- Claim 到 Begin 增加数据库内原子门禁：任务启动时同时校验 workflow 的当前任务和版本条件，旧任务不能再穿过检查后抢跑执行器。
- 令牌核对现在会自动收敛：余额确认扣费、确认未扣费或超时仍未知的网易云歌单任务，均转为网易云源平台回退，不重复发送 `usetoken`，也不改用普通下载链接，避免永久停在待核对和重复扣费。
- 中断的网易云 `process_release` 任务也走无令牌回退；DicMusic、Orpheus 的 FL 专用边界保持不变。
- 修复“最新热歌慢摇”带不同网易云专辑 ID 时仍会按整卷扩张的问题；这些曲目始终按歌单选中曲目下载，统一落入一个专辑，同时保留逐曲艺人和原曲封面。
- 网易云来源歌单的最终兜底固定为网易云；四个真实站点仍在前面正常检索，只有站点失败或核对确认后才进入源平台。
- 单曲目录即使是有损格式也会进入整张专辑补全；有损来源的自动转 FLAC 音质升级继续独立执行。
- 修复关闭顺序：先停后台任务与执行器，再停媒体/浏览器子进程并关闭 Pebble，避免仍在写进度时数据库先关闭；后台核对退出时会主动取消在途 AI 请求。
- 批量索引在调用方未填写格式时从文件扩展名补全，避免新索引记录丢失格式。
- 代理连接检查改用中性的请求标识和返回字段，保留 HTTP CONNECT/HTTP2 默认传输修复，降低杀毒软件按“proxy probe”特征误报的概率。
- 0.4.98 的 AI 核对新检索周期，以及 0.4.95–0.4.97 的恢复、暂停、缓存、去重、补专、音质升级和发布状态修复全部保留。

MusicOps 0.4.98

- 修复 AI 单项/全部核对在自动恢复预算已满时只返回 `WORKFLOW_REJECTED` 的问题。对于已中断的只读搜索，AI 核对现在会显式开启一个新的有界检索周期，而不是让任务永久停在待核对。
- 令牌、下载、获取和发布阶段仍不会由 AI 自动重放；只有不产生外部影响的搜索可以重置恢复预算。
- 0.4.97 的 Claim 前校验、恢复前队列清理、publishing 当前任务修正和 FFmpeg 流哈希兼容全部保留。

MusicOps 0.4.97

- 在每次 Claim 之后、Begin 之前校验任务是否仍是 workflow 的当前任务。旧的 retry 链、重复队列和已被评审推进的任务会在没有执行器启动时直接取消，不再先执行后报 `task ownership or state changed`。
- 恢复后台前会再次清理 superseded 队列；运行时 worker 与预览/评审产生的旧任务不再并发争抢同一 workflow。
- 修复本地入库把 Job 推进到 `publishing` 后仍指向旧识别任务的问题。发布任务现在同步成为 `ActiveTaskID`，任务页、恢复校验和完成提交看到的是同一个当前任务。
- AI 单项/全部核对遇到连续 3 次中断恢复预算耗尽的只读检索时，会自动开启一个新的显式检索周期；令牌、下载和获取阶段仍不会自动重放。
- 修复不同 FFmpeg 版本 `streamhash` 输出格式差异导致的 MP3 标签写后音频流指纹失败；现在同时兼容带 `SHA256=`、纯哈希和 `0x` 前缀的输出。
- 0.4.96 的已取消中断任务终态修复、0.4.95 的恢复/暂停/缓存/去重修复全部保留。

MusicOps 0.4.96

- 修复“用户已请求取消、但进程恰好在确认阶段退出”的中断任务永久停留在 `RECOVERY_REQUIRED` 的问题。执行器安全终止后，已无可执行进程的取消请求现在会直接提交 `cancelled` 终态，不再等待下一次人工核对。
- 启动恢复会自动完成旧版本遗留的同类取消任务；对仍在运行的任务仍保留取消请求，等待执行器到达安全边界，不会把可能已发生外部影响的操作误恢复。
- 0.4.95 的启动恢复串行化、独立恢复预算、网易云 AI 核对兜底、全局暂停门禁、实际执行/待执行拆分、缓存安全限额、单次全库去重和失败维护任务重试全部保留。

MusicOps 0.4.95

- 修复启动恢复与调度器竞争：旧孤儿任务先同步核对和恢复，再清理已过期队列，最后才启动 worker，避免旧 retry/normalize 链被重新领取后制造大量 `RECOVERY_REQUIRED` 待核对项。
- 自动恢复使用独立的有界预算，不再消耗真实站点检索次数；任意阶段成功提交后会重置连续中断计数，只读搜索中断仍可单项或批量 AI 恢复。
- 修复“暂停全部后台”只暂停部分任务的问题：暂停期间所有 lane 都不再领取新任务，自动订阅、后台 AI 核对和定时整库维护同时停止，当前库维护会进入安全停止；页面实时区分执行中、待执行、待核对和已完成，不再把未来重试显示成数百个运行中任务。
- 修复自动升级、单曲补整专和库维护失败后永久不重试：现在会沿 search/process 子任务链核验真实终态，只有已完全结束且存在失败/取消边时才以新修订任务重试，运行中和待核对任务仍保持幂等。
- 修复 AI 核对无法选出非精确候选时仍无限待核对：网易云来源在 AI/人工证据核对后明确确认原平台兜底，保留四站正常自动匹配与重试规则，但候选不精确、站点限流或模型无法安全选择时可继续进入网易云整专/单曲入库。
- 修复音频缓存限额口径与安全清理：限额覆盖 `incoming` 内所有待入库音频，手动上传也受约束；只自动回收可复现的网易云暂存、失败临时文件和引擎转码残留，下载/流媒体恢复副本与用户文件不会仅因超时被删除。
- 整库自动去重改为每轮只做一次全库比对，并显示 checked/total 进度；每轮最多安全合并 5 组，剩余积压留到下一轮，避免每次合并都重新扫描约 7 万条记录。
- 启动恢复、队列扫描和分页维护增加可见进度日志；安装包继续内置 Go 核心与媒体工具，正式发布仍执行 Windows 安装/升级、macOS Apple Silicon 和 Linux 容器完整门禁。

MusicOps 0.4.94

- 修复出站代理“测试连接”在部分 HTTP 代理上返回 `EOF` 的兼容问题。测试请求现在复用普通外部请求的默认传输配置，不再用可能触发不同 CONNECT/HTTP2 协商的零值传输。
- 代理本身、实际站点请求和持久化逻辑不变；0.4.93 的代理设置与管理功能全部保留。

MusicOps 0.4.93

- 设置页新增“出站代理”：可填写完整 HTTP/HTTPS 代理 URL，也可直接填写 `主机:端口`；保存时规范化、持久化并立即测试，重启后自动恢复。
- 核心检索、MusicBrainz、AI、流媒体下载、种子读取、作品信息与目录查询、内置 `go-music-dl`、FlareSolverr 浏览器挑战及桌面更新检查统一遵循该代理；`localhost`、`127.0.0.0/8`、`::1` 上的 qBittorrent、FlareSolverr、内置引擎和本机 API 始终直连。
- 代理切换时，在途的内置下载请求会先完成，空闲后自动重建引擎；下一次请求使用新配置。
- 新增代理规范化、无效端口/路径/凭据拒绝、真实转发、回环绕过、FlareSolverr 请求代理、重启恢复和桌面更新同步回归测试。

MusicOps 0.4.92

- 修复网易云来源的歌单在流媒体阶段被强制截成“只试网易云”的问题。歌单来源只负责保留歌曲/专辑 ID、原艺人、逐曲封面和整专补全能力；实际下载严格按设置页保存的 Tidal、Apple Music、QQ 音乐、网易云顺序逐站尝试。只有任务明确带 `netease_only` 时才走网易云专用路径。
- 安装包已内置 `go-music-dl`，设置页现在会正确显示 Tidal、Apple Music 和 QQ 音乐已接入，不再误报“无凭证与引擎”；轮到对应源时自动启动内置引擎，返回文件仍须通过无损音频与身份校验。
- 新增按证据自动处理检索核对：限流、网络和接口契约错误耗尽一次 10/30/60 分钟周期后，自动核对会开启新的有界周期，不再永远停在“已达 3 次重试上限”；人工重试也具备同样的自动恢复能力。
- 一个站点登录过期、但其他已启用站点已完成检索且没有候选时，不再阻塞整项任务；缺少候选的检索会依据持久化证据自动进入已配置的流媒体回退，不需要模型凭空选择发行版。
- 单个 AI 核对、AI 核对全部、后台自动核对共用同一套证据决策；没有候选时先按站点结果决定重试或回退，有候选时才交给模型比较，避免“AI 已核对但推进 0 项”。
- 新增网易云来源不再独占流媒体、内置引擎状态、自动重试周期重置、登录过期后自动回退等回归测试，并通过原生核心全包测试。

MusicOps 0.4.91

- 修复大量站点限流时，10/30/60 分钟重试等待占用调度 worker 的问题。重试任务现在把“最早可执行时间”持久化在任务里，到期前留在队列中，worker 可以继续处理其他任务。
- 调度器按持久化时间跳过尚未到期的任务，并在到期后自动运行；应用重启后等待时间仍然保留。
- 新增“未来重试不阻塞后续任务”和 workflow 重试截止时间的回归测试。
- 0.4.90 的四站错误判定、长群星查询、网易云候选回退、中断恢复和 APE 修复全部保留。

MusicOps 0.4.90

- 修复一个站点登录失效会抢先压过其他站点限流/接口错误的问题：只要仍有可恢复的 `RATE_LIMITED`、网络或契约错误，任务会优先按 10/30/60 分钟退避重试，不再立即堆进待核对。
- 登录失效本身仍不会被视为“无资源”，因此不会恢复错误的网易云统一回退；可恢复错误耗尽后仍进入带具体站点原因的核对状态。
- 新增“AUTH_FAILED + RATE_LIMITED”组合回归测试，验证首次延迟重试、耗尽后真实阻塞，以及四站全部无资源才自动回退的边界。
- 修复超长群星署名导致检索在访问任何站点前报 `invalid data request`：旧任务在重试时自动改用首位艺人 + 发行/歌曲标题作为检索提示，完整艺人名单仍参与身份核对。
- 浏览器验证失败和输入契约错误现在进入同一条有界重试/核对流程，不再绕过搜索决策器形成 `RECOVERY_REQUIRED`。
- 修复网易云整专任务在 `netease_album` 阶段因应用重启/上下文取消后永久卡在无可用操作的状态；启动恢复以及单项/批量 AI 核对都可以直接回到网易云整专阶段，既补齐缺失曲目，也不会重复消耗四站 FL 令牌。
- 修复网易云候选任务“AI 已核对但推进 0 项”：AI/人工确认回退现在可以在已完成的检索只剩非精确候选时进入网易云整专；只要还有精确候选，或仍存在鉴权、限流、网络、契约、截断结果、未检索站点，就不会执行回退。
- 修复核对报告把“已启用但缺少观察证据”的站点误标为“已禁用”；这类站点现在明确保持未检索，必须完成检索后才允许自动/确认回退。
- 0.4.89 的歌单列表 2 分钟缓存、终态任务重入队修订、0.4.88 文件状态快照和 0.4.86 的目录/APE 修复全部保留。

MusicOps 0.4.89

- 大歌单“预览 → 入库”在同一个进程内共享一次不可变的库条目列表，缓存有效期 2 分钟；第二次操作不再重新遍历几十万条索引记录。
- 共用缓存只复用数据库列表，每首歌仍独立核对文件大小、修改时间、文件存在性和旧版 SHA-256 状态，不会把缓存直接当作“已在库”。
- 并发预览和入库由互斥锁串行获取列表，缓存过期后自动刷新；读取失败且已有旧列表时保留旧列表作为只读兜底。
- 修复重复“全部入库”仍命中旧任务的问题：活跃任务继续复用；已取消、失败、跳过或待核对的旧任务会生成新的修订任务 ID，从而真正重新进入自动检索，而不是返回一个永远不会继续的旧状态。
- 0.4.88 的发布时状态快照、旧记录批量补写、0.4.87 的单次列目录以及 0.4.86 的四站 fail-closed 回退全部保留。

MusicOps 0.4.88

- 继续修复大歌单性能：新入库记录在发布时直接保存文件大小和修改时间快照，后续歌单存在性检查只做文件状态比较，不再重新计算整首音频 SHA-256。
- 对旧版没有状态快照的已发布记录，歌单第一次核验仍会用原 SHA-256 证明内容未变；证明完成后批量补写状态快照，后续请求直接走快速路径。一次批量写入最多处理 200 条，避免长事务。
- 旧记录的已发布状态、原始 SHA-256 和发行身份证据保持不变；文件被改动或删除时仍会判定为不在库。
- 保留 0.4.87 的“一次列出、复用条目状态”，以及 0.4.86 的四站 fail-closed 回退、MusicBrainz 503 退避和 APE 4.11 支持。

MusicOps 0.4.87

- 修复大歌单选择/入库前检查的性能问题：候选文件状态直接复用一次库索引读取的快照，不再为每一首命中歌曲重新打开一次 Pebble 读取；4099 首歌单不会再为几千个已知文件逐条重复查询数据库。
- 文件大小、修改时间和旧版 SHA-256 校验规则保持不变，文件被删除或改变后仍不会被误判为已在库。
- 新增数据库关闭后仍可完成歌单存在性判断的回归测试，确保这条快速路径没有偷偷回退到逐曲数据库读取。
- 0.4.86 的四站 fail-closed 回退、MusicBrainz 限速/503 退避、共享目录客户端和 APE 4.11 元数据支持全部保留。

MusicOps 0.4.86

- 修复网易云歌单被错误统一回退的问题：只有所有已启用站点都实际完成检索并返回 `NO_RESOURCE` 时才自动进入流媒体兜底；`AUTH_FAILED`、接口契约错误、限流、网络错误和未检索不再被当作“四站无资源”，重试耗尽后会保留具体站点原因并进入核对。
- 人工或 AI 明确确认的流媒体回退保持可用；单曲任务、专辑补全和已有候选不会被这次收紧误伤。
- MusicBrainz 目录服务遇到 HTTP 429 或 5xx 时立即暂停当前整库刮削，按服务器等待时间或 15 分钟退避，并保留未完成积压自动续跑；搜索结果成功但发行详情全部 503 时也会正确暂停，不再把一张专辑的故障放大成数千个逐曲失败。
- 批量刮削、自动维护和单文件元数据补齐共用同一个 MusicBrainz 限速客户端，跨批次持续遵守 1 请求/秒限制；显式指定本机测试目录时仍使用隔离客户端。
- 修复 FFmpeg 无法解码的旧版 Monkey's Audio 4.11 APE：从合法 `MAC ` 帧头读取精确时长，并有界解析 APEv2 艺人、专辑艺人、专辑、曲名、日期、流派、音轨和碟号。此类文件现在可以进入索引、刮削分组和歌单存在性判断，并为后续去重与升级决策提供时长和基础标签，不再每轮扫描都失败。
- 对 FFmpeg 暂时不能重写的旧 APE 采用只读元数据模式，避免无效标签重写循环；歌词与封面侧车文件仍可正常处理。
- 本机真实音乐库中 381 个 APE 已完成元数据兜底验收，失败 0 个；全量 Go 测试、静态检查及正式多平台发布门禁为准。

MusicOps 0.4.85

- 修复网易云歌单在四站出现接口契约错误、限流、登录失败时过早统一回退网易云的问题。接口错误现在先按 10/30/60 分钟退避重试；真实候选、候选冲突和搜索结果不完整不会再被源平台回退覆盖。
- 网易云歌单先按“艺人 + 歌单曲名”检索，不再只用专辑名；专辑补全仍在选中资源后完成，降低冷门专辑名导致四站全空、过早回退的概率。
- DicMusic/Orpheus 返回 JSON 限流时自动识别并冷却该站 60 秒；核对页同时显示站点安全错误原因，区分为无资源、限流、鉴权或接口异常。
- 修复 ID3v2 头在前的合法 FLAC 被误判为“not a FLAC file”：流式扫描、标签读取、标签写入、封面替换和 PCM 校验现在都保留原 ID3v2 前缀。
- 已确认专辑下若单曲因时长漂移被标为未确认，仍可在曲名精确一致时使用目录轨道；目录辅助匹配不会再仅凭相近时长把一个文件写成另一首歌。
- 0.4.84 的整库索引格式修复、索引进度、异步刮削，以及 0.4.83 的扫描缓存和自动维护功能全部保留。

MusicOps 0.4.84

- 修复整库增量索引遇到 OPUS、WMA、WV、MKA、DSF、DFF 等 0.4.83 新纳入格式时被音频记录层以 `invalid data request` 拒绝，导致全库维护在索引阶段退出的 P0。
- 索引格式校验改为单一能力表，批量索引与逐文件回退使用同一白名单；错误现在包含具体文件路径与格式，不再只显示笼统的数据请求错误。
- 自动维护索引阶段新增已检查数量、当前路径和最近进度时间，并每 250 个音频项目刷新一次；大库不再长时间只显示“索引中”。
- 0.4.83 的整库异步刮削、可停止/断点续跑、无模型网易云兜底、合辑 album ID 去重和扫描缓存优化全部保留。

MusicOps 0.4.83

- 整库刮削改为可观察、可停止、可断点续跑的后台任务：音乐库页新增“异步整库刮削”和“停止当前维护”，实时显示扫描总数、缓存复用数、当前文件、标签与歌词封面处理进度及最近进度时间。
- FLAC 扫描改用流式元数据读取，遇到内嵌封面按块长度跳过，不再为判断封面把每首音频整文件读入内存；扫描使用 8 路受控并发并定期保存 Pebble 检查点，失败文件不写负缓存。
- 移除整库标签、歌词封面、去重和库任务每轮固定 200/90/5/20 的硬截断；候选批次会持续排空，跨 12 张专辑的大目录自动拆批，后台仍有积压时一分钟内自动续跑。
- 扫描缓存新增音乐库根目录与规则版本，并缓存编码、时长和艺人/专辑/曲名；后续音质升级和单曲补整专复用扫描结果，不再对全库重复 `ffprobe`。
- 非 FLAC 刮削按每首自己的艺人和专辑分组，不再用目录第一首代表整批；补充 OPUS、WMA、WV、MKA、DSF、DFF 等常见格式的索引与自动处理入口。
- 网易云旧任务只有 song ID、没有 album ID 时也能从 M3U、原歌单和身份证据链自动推进，不再反复回到“身份未确认”；新增对应端到端回归测试。
- 未配置 AI 模型时，网易云歌单的候选核对仍可自动转入原平台流媒体兜底；合辑按网易云 album ID 或统一合辑键只创建一个整专任务，同时保留每首歌自己的艺人和封面。
- 自动维护增加 45 分钟无进度看门狗、内部 panic 收敛和退出等待，避免任务永久显示运行中或在数据库关闭后继续写缓存。
- 本轮以仓库全量 Go 测试、静态检查、正式 Windows/macOS/Linux 发布门禁和安装包本机验收为准。

MusicOps 0.4.82

- 新增“全库自动维护”：启动后周期增量索引，自动处理缺失标签、歌词与封面，执行安全的 PCM 去重，并为有损曲目和单曲专辑创建音质升级或补整专任务。
- 音乐库页面新增自动维护状态、启停开关、模块开关、执行周期和“立即整库维护”按钮；运行状态会持续轮询显示。
- 批量刮削不再只接受 FLAC。FLAC 使用原有事务标签写入，MP3、M4A、AAC、OGG、APE 等格式通过 ffmpeg 原子重写，并在替换前校验音频流 SHA-256 未变化。
- 标签缺失时可从艺人/专辑目录和文件名推断检索身份，再通过目录的曲名、艺人和时长确认；不会仅凭路径直接写库。
- 库内升级、补缺和单曲补整专不再强制依赖 MusicBrainz。目录未收录时可使用已重新核验的本地艺人、专辑、曲名和时长作为搜索证据，继续尝试站点或流媒体。
- 现有文件的增量索引改为同时按请求 ID 和真实路径去重，修复再次索引后同一文件生成多条记录、进而造成虚假重复的问题。
- 歌单“全部入库”即使少数行无法创建子任务，根任务也会完成并保存失败明细；创建成功后立即触发一轮全库维护。
- 已证明未发送请求的网易云 FL 令牌账号暂停可自动重放，并在仍暂停时转入网易云兜底；已消费或状态不确定的令牌仍保留人工核对。

MusicOps 0.4.81

- 网易云旧任务只有歌曲 ID 时保留核对记录，避免写入不完整的专辑证据而中断。
- 专辑补齐遇到单轨文件冲突或音频校验失败时，继续处理其余曲目并报告缺轨。
- 跨平台封面必须匹配艺人、曲名和时长。

MusicOps 0.4.80

- 启用 AI 后，核心会在后台持续扫描可安全重放的待核对项，自动尝试证据恢复、网易云原曲回退和模型候选核对；单项与全部按钮保留，仍可手动加跑。
- 旧网易云歌单任务在“身份未确认”阶段会先读取持久化 M3U 中的 song/album ID，或用同一登录凭证刷新原歌单，自动生成已确认的平台证据并继续，不再要求用户逐项点 AI。
- 自动核对不会处理 DicMusic/Orpheus 的未确认令牌：这些任务继续遵守真实 FL 令牌约束，不会因为后台重试产生普通下载量或擅自消费令牌。
- 自动重试带 15 分钟冷却，元数据回退若再次停在同一检查点不会形成每 30 秒一次的请求循环。
- 0.4.79 已正式发布；本版同步推进主线、桌面安装包和本机更新后继续真实歌单任务。

MusicOps 0.4.79

- 合辑继续只统一专辑身份，逐曲 `ARTIST`、内嵌封面与同名 `.jpg` 都按歌曲保留；“最新热歌慢摇”不再因为某个任务或文件夹级封面覆盖歌曲艺人。
- 网易云合辑优先寻找该曲的原始发行版封面；网易云没有原版图时继续用 Apple Music 与 Deezer 的公开目录按曲名、艺人和时长交叉匹配，封面完整解码后才写入，最后才回退到网易云所选歌曲封面。
- 已核实的网易云 song id 和 album track id 现在允许正常的数秒时长漂移，同时仍拒绝超过 30 秒的试听片段；不会因为发行版列表取整而反复进入待核对。
- 网易云音源会依次尝试无损、Hi-Res、极高、较高和标准质量；某级不可用时继续下一级，不再把一次空地址直接当成整首失败。
- 专辑补全先处理目标歌单曲目，并在每首写入后立即发布和清理暂存文件，不再把整张 100 首专辑先堆进 8 GiB 缓存；这解决了缓存满导致的连锁待核对。
- 歌单中的 FL 令牌账号处于读取暂停、余额不明或账本拒绝状态时，会自动转到该歌单的原生网易云兜底；DicMusic/Orpheus 仍只允许真实 FL 令牌下载，不会偷用普通下载量。

MusicOps 0.4.64

- 音频缓存达到上限时自动回收超过 4 小时、可重新下载的网易云 `netease-*.flac` 与 `scraped-netease-*.flac`，并为新写入预留 256 MiB。
- 自动清理不会删除最近文件、歌单 M3U、种子、用户上传或其他下载文件；没有可回收文件时仍会按 8 GiB 上限和 2 GiB 磁盘余量拒绝写入，避免无限占盘。

MusicOps 0.4.65

- 修复无损 FLAC 携带损坏封面时，ffmpeg 仅产生可恢复元数据警告却被误判为音频解码失败的问题。
- 只有 `-xerror`/`-err_detect explode` 下的真实解码错误才会拒绝入库；封面告警不再阻止音乐发布。
- 流媒体刮削、发布校验、歌词位置和歌词写入失败现在会保留具体底层原因、发布校验分类和可重试诊断，不再只显示笼统失败。
- 新增带损坏 PNG 封面但音频帧完整的回归测试，覆盖网易云曲目实际出现的失败场景。

MusicOps 0.4.66

- 启动后自动扫描上一进程遗留的 `running` 任务；只读检索、可续传 qBittorrent 下载、识别和本地发布任务会自动恢复排队，不再永久显示“运行中”但执行器为空。
- 自动恢复下载时会从已保存的 qBittorrent 设置重新绑定凭据；未配置凭据的任务保持明确的中断状态，不会盲重试。
- 可能产生令牌副作用的获取任务仍保留安全核对，避免重启时重复消耗 FL 令牌。

MusicOps 0.4.67

- 同一录音已经由另一个根任务写入音乐库时，后续任务会按 SHA-256 复用已存在文件并登记自己的发布记录，不再误报 `library_conflict`。
- 目标文件内容不同时仍严格拒绝覆盖，不会把不同录音当成重复项。
- 增加并发同内容发布与不同内容冲突的回归覆盖。

MusicOps 0.4.68

- 启动恢复现在同时扫描旧进程遗留的 `running` 任务和正常关机产生的 `recovery_required` 任务。
- 只读检索、可续传 qBittorrent 下载和本地可重放任务会在启动后自动排队；带令牌副作用的任务继续保留安全核对。
- 下载续传仍从已保存的 qBittorrent 设置重新绑定凭据，不会持久化明文密码。

MusicOps 0.4.69

- 整张专辑补全按用户实际专辑目录识别曲目；本地标签使用日文译名、罗马字译名或英文译名时，不再误判为缺失并重复下载。
- 曲名、艺人和时长仍与网易云发行版逐轨核对；只有目录、标题和录音证据一致时才用库内文件补全专辑。
- 流媒体发布的文件会立即登记为本地索引，后续同专辑任务无需等待手动重扫即可识别为已在库。
- 新增日文专辑名与本地罗马字标签不一致的回归测试。

MusicOps 0.4.78

- “最新热歌慢摇”只合并专辑身份：统一写入 `ALBUM=最新热歌慢摇` 和 `ALBUMARTIST=群星`，同时保留每首自己的 `ARTIST`，不再把单曲艺人覆盖成合辑艺人。
- 网易云流媒体入库会从所选歌曲对应的发行版读取封面并完整解码；每首保留自己的发行版封面，不再让整套合辑共用一个 cover.jpg，也会拒绝截断图。
- 合辑标签现在会强制修正源文件里冲突的专辑艺人，避免新歌仍以个人艺人出现在统一专辑中。
- 0.4.78 取代尚未完成桌面发布的 0.4.77；0.4.77 的容器标签未推进为 latest，桌面、主线与安装包统一使用 0.4.78。

MusicOps 0.4.76

- 修复旧歌单 ID 回填仍把私密网易云歌单当成“不存在或未公开”的缺陷：歌单来源没有单独 Cookie，或其中的旧 Cookie 读取失败时，会复用已保存的网易云登录 Cookie 重试并读取原歌单。
- 登录歌单刷新、ID 合并、AI/手动重试与单曲无损或有损兜底现在使用同一条凭据链；不会把匿名响应误当成曲目缺失。

MusicOps 0.4.75

- 修复旧歌单任务在重试时丢失网易云歌曲与专辑 ID 的问题：新版先读原 M3U；旧文件没有 ID 时，用已保存凭证从原网易云歌单只刷新一次，并按曲名、艺人和专辑将 ID 合并回原顺序，再执行专辑补全或原曲兜底。
- 之后创建的歌单任务会把网易云 song/album ID 一并写入不可变证据，不再依赖再次模糊搜索；艺人或专辑不一致时不会误用别的录音。
- 对当前大量“网易云发行版未确认”的遗留待核对任务，AI 单项核对、AI 全部核对和手动重试都会走同一条回填路径。
- Windows 主线开发的整包测试超时从 3 分钟提高到 15 分钟，避免慢 runner 把正常全量回归误判为失败。

MusicOps 0.4.74

- “最新热歌慢摇”始终使用音乐库中唯一的合辑封面，单曲下载携带的原始专辑图不会再混入；库里还没有统一封面时会移除错图，绝不写入半张或与歌曲无关的封面。
- 封面仍会完整解码后才写入；截断 JPEG/PNG、只有文件头的图片和第三方错配图都不能进入合辑。

MusicOps 0.4.73

- 旧歌单任务只要保存了网易云歌曲 ID，即使缺少专辑 ID，也会直接按原曲 ID 取源，不再重新搜索并误报“未核实发行版”。
- 专辑 ID 与歌曲 ID 分离兜底，修复大量同歌重复待核对；取源后仍执行时长、解码、刮削和发布校验。
- “最新热歌慢摇”的流媒体专辑编号会统一为同一专辑名“最新热歌慢摇”，并以“群星”作为合辑艺人归档，避免每一期形成一张新专辑。
- 封面写入前现在会完整解码 JPEG/PNG，截断或只下载半张的图片不再进入 FLAC；该合辑不会再用可能错配到其他歌手的第三方封面覆盖源站合辑封面。
MusicOps 0.4.72

- AI 核对单项和全部现在也能自动重跑身份资料核对任务；过去这些任务只提供跳过，批量核对会稳定出现 37 个 WORKFLOW_REJECTED。
- 元数据重试回到识别阶段，仍由真实目录、曲目和时长验证身份；不会把待确认资料直接当成已确认发行版。
- 网易云发行版无法确认、清单不完整或专辑接口暂时不可用时，自动改用原曲 ID／曲名和艺人做单曲兜底，不再把已经能定位的网易云歌曲留在待核对。
MusicOps 0.4.71

- 网易云歌单在四站和其他流媒体都没有可用结果时，会把网易云账号仅提供的有损音源转换为带“有损来源”标记的 FLAC 完成最后兜底；后续音质升级仍会继续寻找真正无损版本。
- AI 核对单项和全部现在覆盖专辑补齐、元数据核对与中断恢复任务，自动使用原网易云身份和当前来源策略重跑；能推进的任务不再因为没有站点候选而永久停在待核对。
- DicMusic 与 Orpheus 的令牌占用仍要求明确人工确认，AI 自动核对不会重试或消费 FL 令牌。
- 本地高速索引识别 APE，并把 APE→WAV/FLAC 等同曲目换格式视为同一版本的新映射，重扫会替换旧映射并清理已不存在的文件记录。
- 启动时自动核对已真正入库但长期停留在发布中的旧根任务；只有验证过的库记录和超过 10 分钟的旧状态才会收尾，并同步修正任务运行计数。

MusicOps 0.4.70

- qBittorrent 零进度 `stalledDL` 不再占用下载槽位直到两小时超时；网易云歌单任务会自动切换到原曲兜底。
- 非歌单任务长时间无进度时明确失败并释放槽位，避免无种子任务阻塞后续下载。
- 新增下载阶段直接转到网易云兜底任务的工作流回归测试。

MusicOps 0.4.63

- 网易云歌单批次以批次本身识别，不再依赖早期任务中可能缺失的 `PlaylistTrack` 字段。旧任务若有网易云歌曲与专辑 ID，会按 ID 核验专辑并自动补回曲名、艺人；身份 JSON 中的旧曲名也可恢复。
- AI 核对旧歌单任务后会直接进入网易云原曲兜底；DicMusic 和 Orpheus 的普通下载/FL 令牌限制保持原样。

MusicOps 0.4.62

- 旧版网易云歌单任务即使缺少后期的流媒体/身份字段，也会按原曲行自动进入网易云源兜底；AI 不再因为站点候选模糊而把整批任务永久留在待核对。
- Pebble 启动增加分阶段日志；启动等待改为 120 秒，超时输出最后阶段和诊断。`/healthz` 现在真实读取数据库并检查调度器状态，容器与桌面可据此自动重启。
- 本地库索引改为安全的映射更新：同目录同文件主体的 WAV/APE→FLAC 等换格式视为同一曲目版本，不产生并列旧映射；两个无编号文件仍各自保留。重扫会清理磁盘上已不存在的旧元数据映射，不删除音乐文件，也不清理已验证下载历史。
- 失败任务 API、任务详情和 WebUI 增加结构化失败诊断，包含任务状态、执行阶段、错误类别和脱敏原因；不再只返回空结果。

MusicOps 0.4.61

- 桌面和容器界面在宽屏保持上方导航及纵向任务列表。
- 任务总数来自完整任务库，并随进度刷新；任务列表支持翻页。
- AI 核对无法确认站点候选时，可使用已有网易云发行版证据兜底。已处理任务与实际失败分别统计，失败显示错误码。

MusicOps 0.4.60

- 任务页直接显示运行、排队、暂停和中断。待核对页支持 AI 核对单项和全部。
- 网易云歌单可按原曲 ID 逐曲补跑，后续入库校验使用入库队列。
- 音频暂存默认上限 8 GiB，写入时保留至少 2 GiB 可用空间，校验入库后清理对应临时副本。可通过 MUSICOPS_AUDIO_CACHE_BYTES 调整暂存上限。

MusicOps 0.4.59

- 歌单查缺使用批量 Pebble 索引，并核验匹配的本地音频。网易云保留歌曲与发行版 ID，流媒体回退只用网易云无损，并按发行版补齐缺轨。
- 改进双语标题与多人署名匹配、FL 令牌对账、qBittorrent 续传、刮削及入库校验。DicMusic 和 Orpheus 的自动歌单下载必须走已确认的 FL 令牌。
- 库内有损转无损会核验所选录音并保留原文件；去重按原采样规格核对内容，只隔离经过验证的副本，支持跨盘恢复。
MusicOps 0.4.58

- 移除旧 Python 应用、依赖和旧打包入口；正式产品只从 Go 源码构建，版本统一读取 `VERSION`。
- 歌单按艺人、专辑和曲名匹配，只有文件内容仍符合入库记录才标记「已有」。修复同一批次的目录证据 ID 冲突，并修复选择部分曲目时列表被刷新清掉的问题。
- 令牌对账和超时清理只更新它们核对过的请求版本，避免覆盖刚写入的状态。

MusicOps 0.4.44：歌单可以全部或部分入库，按专辑补全，逐首自动跑完。

- 歌单拉取后可选择「全部入库」或「选择部分曲目」；选择部分会列出曲目，库里已有的标「已有」且默认不勾选。
- 按专辑补全：同一张专辑的多首合并成一个任务，库里缺的其他曲目会一起下载；关闭后逐首处理。
- 歌曲去重：库里已有同名曲目直接跳过，不会重复下载。
- 逐曲任务走完整流水线：身份 → 四站检索 → 选片（配了 AI 时先由 AI 判断）→ 下载 → 校验 → 刮削 → 入库。
- 身份来源：先查 MusicBrainz；查不到时以歌单平台给出的 艺人/专辑/曲名 作为身份证据，不再因为目录无应答就卡在人工核对。

MusicOps 0.4.43：流媒体引擎全部用内嵌的；站点状态按当前启用显示。

- 流媒体引擎：设置页不再要地址，下载与检索一律用随程序启动的内嵌引擎（go-music-dl）。需要连别的机器时用环境变量 `MUSICOPS_ENGINE_URL`，界面不再暴露这个输入。
- 已保存的旧地址在保存设置时清空，不会再出现"填了地址但引擎没跑"的失败。
- 站点状态：任务创建时没选站点（空快照）现在按「站点页当前启用」解析，不再把每个站都标成 DISABLED；真没检索过的站显示为「未检索」，重试后才会有结果。

MusicOps 0.4.42：窗口、任务栏与页面都带上图标。

- 页面左上角：标题前加了 24px 应用图标（内嵌 data URI，不额外发请求）。
- Windows 可执行文件：补上 PE 图标资源，任务栏、窗口标题和任务管理器不再是系统默认图标；核心进程同样带图标。
- 0.4.41 的功能修复全部包含：任务/队列分工、歌单拉取进度并自动跳转、内置 FlareSolverr 随程序启动、qBittorrent 5.x 的 204 登录、陈旧 PID 不再阻塞启动。

MusicOps 0.4.41：qBittorrent 5 能连上了，队列和任务分开，内置求解器默认随程序启动。

- **qBittorrent 5.x**：登录成功的响应是 204 且会话 cookie 叫 `QBT_SID_<端口>`，之前只认 200 `Ok.` 加 `SID`，于是密码正确也报“用户名或密码不对”。现在两者都支持，实测 5.2.2 连接成功并读到 147 个种子。
- **内置 FlareSolverr**：托管模式之前仍然要求填可执行程序路径，导致安装包里自带的求解器从不启动，设置页一直显示“未由本程序启动”。现在托管模式走引擎监督器（随机回环端口 + 服务令牌），随程序启动，状态显示可用。
- **任务与队列分开**：任务页显示全部任务与“进行中 / 待核对 / 已完成”计数，带新建任务与批量操作；队列页只显示正在执行的任务，每 3 秒刷新，不再和任务页长得一样。
- **歌单入库的反馈**：拉取时显示已用秒数（四千首通常 10–20 秒），成功后自动切到任务页并高亮新任务；不会再出现“卡一会儿什么都没发生”。
- **图标与 README**：新图标（渐变 + 唱片 + 波形，含 16–256 多尺寸 ICO），README 重写为安装、配置、工作流与接口的结构化文档。

MusicOps 0.4.40：给整库补写同名 lrc，播放器终于读得到歌词。

- 新增「补写同名 lrc」：扫描整个音乐库，把旧的 `xxx.flac.lrc` 改名成 `xxx.lrc`，
  把只有 LYRICS 标签的曲目按标签补写 `.lrc`；已有的同名 `.lrc` 一律不动。
  不动音频文件、不删任何东西，可以先「先看会改多少」再执行。
- 后台执行 + 进度轮询：整库扫描在真机上要几分钟，请求不会一直挂着。
- 只读文件头取标签（1 MiB 前缀，失败才整文件读），实测扫描速度从约 5 首/秒
  提升到约 77 首/秒。
- 单曲补齐与批量刮削同步写 `.lrc` 的行为沿用 0.4.39。

MusicOps 0.4.39：Roon 扩展随本体自动连接，并在 Roon 里保持可见。

- 启动时如果已有 Roon 注册码，会自动连上（不再需要每次手动点「连接 Roon」），Roon 重启或连接断开后每分钟重试一次。
- 注册请求在等待「启用」期间保持打开（最长一天），这也是 MusicOps 出现在 Roon「设置 → 扩展」列表里的前提；不会每隔几分钟消失一次。
- 连接成功后仍然可以在设置页断开；断开后本次运行不再自动重连，避免和手动操作打架。
- 歌词兼容 Roon / Plex / Navidrome：写标签的同时一定写同名 `.lrc`（`01 - Song.flac` → `01 - Song.lrc`）。此前用的是 `01 - Song.flac.lrc`，三家播放器都不认；旧的命名文件在读取时仍然兼容，搬移归位时会一并带走。
- 已有歌词标签但没有 `.lrc` 的曲目，在补齐时会把标签内容补写成 `.lrc`；已有 `.lrc` 视为「已有歌词」，不勾选覆盖不会替换。

MusicOps 0.4.38：Roon 从"能读信息"做到"能列播放区、能控制"。

- Roon 扩展内嵌在本体里：连接后自动注册（`com.musicops.desktop`），注册码存加密库，之后连接不再需要授权。
- 协议层修正三处真问题：Roon 只接受 WebSocket **二进制帧**（文本帧被静默丢弃）；注册回包是 `CONTINUE Registered` 而不是 `COMPLETE`；`subscribe_zones` 的 `subscription_key` 必须是**整数**，写成字符串会得到 `InvalidRequest`。
- 能力：列出播放区与正在播放的曲目（曲名/艺人/专辑）、播放/暂停/切歌、按输出调音量（页面 0-100 会换算成 Roon 的输出单位）。
- 页面：设置页的 Roon 卡片可以连接/断开，显示每个播放区的状态与当前曲目，按钮直接控制。
- 对外接口：`/v1/roon/status|connect|control|disconnect`，并在 `/v1/open/roon/*` 暴露同一组（配合 `X-API-Key` 给外部软件用）。
- 说明：注册用的服务清单保持 Roon 已授权的组合，所以升级后**不需要**再去 Roon 里点一次"启用"；若将来 Roon 停止提供 `transport:1`，会在状态里如实报订阅失败。
- 已知：Roon 只做播放区与传输控制，不扫描音乐库、不注册浏览（browse）功能。

MusicOps 0.4.37：Roon 能读到 core 信息，流媒体目录成为额外信息来源。

- Roon：只读探测用合法的 16 字节 WebSocket 密钥（RFC 6455）。此前把固定字符串
  base64 当密钥，Roon Core 直接回 404，界面只能显示"端口可连接"；实测本机
  Roon 2.70 (build 1671) 现在能读到 core 名称与版本。
- 信息来源：新增 `POST /v1/sources/lookup`，一次查询内置网易云与内置
  go-music-dl 的 QQ / 酷狗 / 酷我，返回曲名、艺人、专辑、时长并标注是否对得上。
  它只给候选：不写标签、不建任务，写文件仍走补齐流程。
- 库页"标签、封面和歌词"卡片新增"查其它来源"：候选列表可以一键填进艺人/专辑/
  曲名输入框，方便处理 MusicBrainz 没有收录的专辑。
- 沿用 0.4.36 的内置引擎、歌单入库与界面归位。

MusicOps 0.4.36：安装包里的引擎真正会启动，歌单入库会建任务。

- 内置服务：安装包里的 FlareSolverr 与 go-music-dl 之前只是文件，没人启动。现在由本体按包装层的契约启动（随机回环端口、服务令牌、`MUSICOPS_ENGINE_DATA`、headless），健康检查带令牌，退出时只杀自己启动的进程。
- FlareSolverr：每个请求带 `X-MusicOps-Service`，检索、详情、余额、预检、设置页测试都生效；实测 3.5.2 连通。
- 流媒体引擎：没有自定义地址时自动启动内置 go-music-dl；`/music/search` 返回的是渲染页，改为解析歌曲卡，兼容旧的 JSON 桥接；下载回来的有损音频用内置 ffmpeg 转成 FLAC 并写入标签，提示里注明来源有损。
- 歌单：拉取时接受完整分享链接，平台留空默认网易云；勾选"创建入库任务"会写 M3U 并真的建任务，识别阶段读完名单后停在待核对，不会偷偷下载。
- 界面：歌单入库与订阅移到任务页的"新建任务"；站点 Cookie、流媒体回退、内置网易云移到检索页的站点勾选区域；设置页不再显示保管库的写入版本号。
- qBittorrent：区分"密码错"与"IP 被临时封禁"，提示改成可操作的中文。

MusicOps 0.4.35：令牌与去重两条线收尾，界面换成设计系统，歌词封面与网易云接入本体。

令牌与下载

- RED 与 DicMusic / Orpheus 共用同一套令牌账本：余额解析、观察提交、复核、迁移导入、获取判定都走同一个 `IsTokenSite`。
- 未对账的令牌请求 30 分钟后自动到期，不再永久占住整个站点；同资源仍然拒绝第二次 `usetoken`。
- 后台每 30 秒对账：余额下降判为已扣费，余额 5 分钟不变判为未扣费；只用已保存 Cookie，每站读余额至少间隔 60 秒。
- 账户余额在渲染页上按账号绑定（同页必须出现 `user.php?id=<账号>`）：DicMusic 的接口文档没有令牌字段，此前它的余额永远读不到。
- 令牌待核对的种子已保存时可以直接继续下载；下载只读本地种子，不会再发 `usetoken`。
- 下载中可暂停 / 恢复 / 重新校验 / 删除种子（保留文件）；取消落在执行器启动前也不会再卡死。

音乐库与刮削

- 批量刮削按专辑只查一次目录，可选同时取歌词与封面（一次最多 30 首）：先取后写，取不到就整首不动，封面写失败会恢复备份。
- 字段锁与去重抑制：按专辑目录保存，字段锁让自动写入跳过指定字段（勾选覆盖也不改），抑制让该专辑不参与重复扫描与合并。
- 合并重复时先用副本补齐保留文件的空字段并同步摘要，文件仍被 qBittorrent 做种则拒绝合并。
- 去重前的做种检查在 qBittorrent 不可达时保守拒绝，而不是当作安全。

歌词、封面与网易云

- 歌词与封面按 LrcApi 契约接入：地址、路径、鉴权取自「歌词与封面服务」设置，404 视为没有这一首并继续写标签，网络失败整单拒绝。
- 非回环只允许 HTTPS；带凭据时不跟随跳转，不带凭据最多 3 跳（公开服务的封面会 301 到 CDN）。
- 网易云歌单：详情只给少量曲目 + 全部 trackIds，其余按 100 一批补全，6000 首以内不再截断；分享链接带 `uct2` 参数也能解析。
- 内置网易云：保存账号 Cookie 后自行搜索并只取无损 FLAC，不依赖外部引擎；账号没有无损权限时如实报「只有有损音频」，不把 mp3 存成 FLAC。

界面

- 样式改为令牌化设计系统：颜色/字号/间距/圆角/阴影全部走变量，深色跟随系统；宽屏左侧栏、窄屏横向导航；补焦点环与「减少动效」。
- 修掉两处真实缺陷：卡片内所有按钮被一条通配规则压平成纯文本；种子控制按钮渲染了却从不显示。
- 待核对列表改为服务端筛选 + 游标分页，「加载更多」按游标追加，队列超过一页不再丢任务。

稳定性与接口

- 执行器 panic 的完整栈脱敏后写入 `panic.log`（1 MiB 轮换），任务行只保留首帧；`core.log` 在下次启动时轮换。
- `/v1/open/*` 是给外部软件的稳定面（解析歌单、检索、任务、核对、下载、种子控制、目录识别、入库、标签），配 OpenAPI 3.1 契约与 `X-API-Key`；独立入库不依赖工作流任务。
- 任务列表只对当前页出现的 root 做前缀查询，不再每次全量扫描专辑索引。

已知缺口（未完成，不当作已完成）

- 令牌 `in-flight` 上限仍为 1（文档写 2），提高需要真实未知扣费同时发生的验证。
- TIDAL / Apple Music / QQ 音乐仍依赖用户自行安装的 go-music-dl（AGPL，不随包分发）；Roon 需要用户的 Roon Core 才能验证。
- 桌面壳未在真实 Windows/macOS 硬件上跑过（以 CI 构建为准）；更新完整流程未在真机上走完。
- 迁移（旧 Python 配置/任务库）已完成备份与失败不阻断，但没有分段进度与半导入清理。

---

MusicOps 0.4.34：0.4.33 的干净重发（tag、资产、Docker latest 三者一致）+ 补齐设置入口。

本版取代 0.4.33：0.4.33 的 tag 指向的是有 bug 的旧代码，而 Release 里的 Windows 资产是后来两次替换的构建，Docker latest 也仍指向 0.4.32。0.4.34 全程走桌面发版工作流：tag、Release 资产与 latest 均由 publish 流程一次生成并校验，不再手工替换资产。

新增设置入口（按旧 Python 版 SetupWizard 7 页复刻，WebUI 与桌面壳同一套界面）：

- 四站 Cookie：可持久保存（存 Vault，永不回显，留空保留原值）；搜索、预检、下载优先用本次 Cookie，已存值只作回退。
- AI 设置：启用、地址、模型、API Key、测试连接；启用后接通生产核对模型。
- qBittorrent：地址与登录可保存 + 连接测试；下载时空白字段用已存设置补齐。
- 流媒体回退顺序：可编辑保存，回退按保存顺序走。
- FlareSolverr：设置 + 连接测试；启用的服务只接管遇到浏览器挑战的只读请求，直连仍是首选；managed 模式可随程序启动并停止。
- 音乐库：库目录可配置，新发布写入保存目录；Plex / Navidrome 设置 + 测试，入库后通知，失败只记说明不阻断发布。
- 歌单：上传 / 粘贴 / 挂接（incoming/playlist-<jobID>.m3u）+ 已存歌单库，搜索时可直接选歌单。

其余与 0.4.33 相同：全量迁移到 Go（桌面壳、核心、打包与 Docker 入口全部改为 Go 实现，安装包与镜像内不再有 Python 运行时，不再解压 Python DLL）；桌面壳为 Go 原生（Wails v2.17.1），窗口直接渲染与 Docker 相同的 WebUI；凭证库为 Go 实现的三平台 Vault（Windows DPAPI、macOS Keychain、Linux AES-GCM），与旧 Python 版格式互通，升级保留已有凭据；自动更新为 Go 实现（GitHub Releases 检查 + SHA-256 校验 + 交接安装）；配置迁移（旧 Python 配置可迁移到 Go 核心，只读读取，幂等，留有收据）；命令行工具 version / status / jobs / job / control / stop / migrate；执行器：真实下载（qBittorrent）、转码（WAV→FLAC）、流媒体回退与歌单导入、目录接线（真实 MusicBrainz 查询）、媒体处理（NCM 解密、FLAC 标签、LRC、去重、艺人文件夹）；Docker 镜像入口改为 Go 二进制，无 Python 运行时；健康检查走 `musicops healthcheck`；冒烟测试与发版门禁均为 Go 实现；许可证由 `go list -m` 收集进包内 `licenses/`。

已知缺口（未完成，不当作已完成）：托盘图标装不上（Wails v2.17.1 无公开 API），`--minimized` 只能最小化到任务栏/Dock；桌面壳未在真实 Windows/macOS 硬件上跑过（以 CI 构建为准）；更新完整流程未在真机上走完；`core.log` 只在下次启动时轮换（单次运行内仍会增长，超过 8 MB 时保留为 `core.previous.log`）；任务级 retry 仍被核心拒绝；取消只在检查点被观察。musicdl 尚未接线（Roon 已接线：注册、播放区、传输控制与 /v1/open/roon/*）；内置网易云已接线（保存账号 Cookie 后自行搜索并只取无损 FLAC，不依赖外部引擎）；真实 AI 调用需用户填入自己的地址与 Key，线上逐笔扣费格式、真实四站凭证与 qBittorrent 端到端、OpenCC 仍未接入。

注意：Docker 容器里，之前用 12–15 字符密码的用户升级后会看到明文启动错误而非静默复用（有意为之，否则核心会无明确原因退出）。本版 tag 的源码树仍包含旧 Python 源码（构建时仍需用到其中的图标与版本文件），删除放在同步到 main 时进行；安装包与镜像内已无 Python 运行时。

提供 Windows 安装版与便携版、macOS Apple Silicon PKG/DMG/ZIP，以及 Linux amd64 原生 HTML WebUI 镜像 `wsdbb72/muiscops:latest`。macOS 使用 ad-hoc 签名，尚无 Developer ID 公证。详见[性能与临时目录](docs/性能与临时目录.md)。
