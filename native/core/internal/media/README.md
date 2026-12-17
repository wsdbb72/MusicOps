# internal/media

MusicOps 的媒体资料、解析、音频分析与整理内部包，不依赖数据库。

- `metadata/`、`textnorm/`、`classical/`：元数据规则、简繁/搜索键归一化、古典作品拆分。
- `catalog/fieldresolve/`：按人工/模型/扫描/外部/程序层序解析字段取值与显示行。
- `catalog/ingest/`：曲库整理核心（分组、碟号/曲号、字段决定）。
- `catalog/artwork/`：内容寻址封面存储（校验、尺寸、MIME、原子写入）。
- `sources/` 及子包：MusicBrainz、LRCLIB、Cover Art Archive、Fanart.tv、TheAudioDB、Wikidata、Wikipedia、Commons、AcoustID 客户端，含限流、来源冷却队列、磁盘缓存与重试。
- `library/`、`library/parser/`：目录列表、路径过滤、侧车歌词；音频容器/标签解析（FLAC、MP3、M4A、AIFF、APE、OGG、DSD、DFF、CUE）。
- `similar/`：纯内存声学向量与标签索引（1280 维嵌入、505 维标签、相似/种子/每日混合选择、标签统计）。
- `scrobble/`：Last.fm 与 ListenBrainz 听歌记录/正在播放客户端。
- `listening/`：播放次数门槛与 `played_seconds` 校验。
- `playlist/`：歌单草稿保序去重与时长汇总。
- `curation/`：名称近似判定与错字修正。
- `playback/dsdio/`、`playback/sonic/`、`playback/analysis/`、`playback/fingerprint/`：DSD/DFF 解析、声学标签编解码、ffmpeg 响度/峰值/静音/波形分析与 Chromaprint 指纹。
- `dsp/`：PEQ、卷积、重采样、抖动、下混、淡入淡出、响度归一等音频处理；`dsp/opra/` 内置 OPRA 耳机参数均衡目录、文本导入与映射。
- `platform/`：出站代理/地址策略、版本信息、UUID、i18n 小工具。
