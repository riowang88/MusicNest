# MusicNest 进度与计划

> 最后更新：2026-11-29（已部署 NAS 并完成实际验收）。本文件记录从 MusicBot-Go（Telegram Bot）改造为 NAS 自用音乐库的决策、已完成项和后续计划，供后续会话或协作者接续。

## 目标

一个 Docker 服务部署在 NAS 上，提供：

1. Web UI（玻璃风，黑肤 / 白肤），go:embed 进二进制由 NAS 自托管。
2. 搜索 / 下载 REST API，后续接小爱音箱、快捷指令等。
3. 在线播放（未下载的歌也能听）与本地库播放。
4. 下载落盘即刮削正确：`<Artist>/<Album>/NN Title.ext` + 同名 `.lrc` + 专辑 `cover.jpg`，标签完整。

Telegram Bot 保留为可选功能：无 `BOT_TOKEN` 时为纯 Web/API 模式。

## 已定决策

| 议题 | 决定 | 原因 |
|---|---|---|
| 前端交付 | 嵌入 Go 二进制，NAS 自托管 | claude.ai 上的 Artifact 是 https 页面，调用 NAS 局域网 http 接口会被浏览器拦截（混合内容、私有网络访问），且依赖 claude.ai 在线。Artifact 只用于视觉预览 |
| 刮削 | 在 Go 内补齐，不接 music-tag-web | music-tag-web 是 Python/Django，无公开 API，许可证附加了禁止商用条款；它的数据源（网易/QQ/酷狗/酷我/咪咕）本项目已直接对接。下载时用源平台元数据写标签，比事后按标题模糊匹配更准 |
| Telegram | 保留，改为可选 | 改动最小，便于继续合并上游 |
| 目录结构 | `Artist/Album/NN Title` | Navidrome、Jellyfin、Plex、xiaomusic 都能直接识别 |
| 项目名 | MusicNest | GitHub 仓库已改为 `riowang88/MusicNest`（仍是 `liuran001/MusicBot-Go` 的 fork） |
| Go module 路径 | 保持 `github.com/liuran001/MusicBot-Go` | 改路径会让以后每次合并上游都在几乎所有文件上冲突 |
| 视觉 | ElderTV glass 黑白两肤 | 取值来自 `ElderTV/docs/DESIGN-eldertv-glass.md`。网页字号按桌面/手机尺度，不用电视的 44sp；顶栏和播放条用 99% 不透明面板，不用 blur |
| 权限 | 两级：listener / admin | 平台账号、cookie 属于敏感信息，只有 admin 会话能看能改；外部 API Key 只有 listener 权限 |
| Navidrome | 可选伴随服务，不作为主播放器 | Navidrome 只能播放本地已下载文件，播不了未下载的在线曲目；主播放器是自带 Web UI（PWA） |

## 已完成

- [x] **Phase 0 视觉预览**：6 个画板（搜索、音乐库、歌单、下载队列、管理员·平台账号、手机正在播放），每个画板可在 Tweaks 里切黑肤 / 白肤。预览地址（私有）：https://claude.ai/artifact/5Pu64T4pe9diEt8c4RhWcE
- [x] **改名 MusicNest**（commit `f64c1ea`，分支 `feat/musicnest`，PR [riowang88/MusicNest#1](https://github.com/riowang88/MusicNest/pull/1)）：二进制、Docker 镜像、compose 服务名、CI 产物、README、配置注释、4 种语言的 bot 名、Telegram inline 文案、酷狗验证页标题。
  - 有意未改：Go module 路径、`musicbot-wrapper` 镜像名（compose 拉的是上游预构建镜像）、`docs/` 里的历史实测记录、上游脚本插件仓库链接。
  - 验证：`go build ./...` 通过；i18n / config / telegram handler 测试通过；酷狗验证页前端测试 5/5；PR 上 CI 全部通过（test、5 个平台 build、docker 构建）。
- [x] PR 已开启 Auto-fix（CI 失败、冲突、评审意见会自动唤醒会话处理）。
- [x] **Phase 1 下载管线**（合并 `e28250c`）：新包 `bot/pipeline`，不依赖 telego。`Preparer.Prepare(ctx, plat, track, trackID, info, songInfo, progress)` 负责下载 → 归一化 → 封面 → 标签 → 完整性校验；`Resolver.ResolveQuery` 解析查询；`Fetcher` 承载 track / downloadInfo 的 singleflight，Telegram handler 通过 `MusicHandler.SharedFetcher()` 共享同一实例。`lyricPayloadFrom` 移为 `lyric.PayloadFrom`。handler 只保留 `pipeline_bridge.go` 里的薄转发和 Telegram 进度消息。验证：全量 `go test ./...` 通过，新增 11 个 pipeline 测试。
- [x] **id3 标签扩展**（合并 `eefb4b5`）：`TagData` 新增 `ISRC`、`TrackTotal`、`DiscTotal`；mp3 写 TSRC / TRCK `n/total`，flac/ogg/opus 写 ISRC / TRACKTOTAL / DISCTOTAL，m4a 写 iTunes ISRC 与 trkn/disk 总数。新增 `.ogg`（Vorbis）、`.opus` 支持，未加依赖（go-taglib 原生支持）；Ogg FLAC 等其他 Ogg 编码明确拒绝。验证：`go test ./bot/id3` 通过，五种格式 ffprobe 读回均有标签。尚未接入：管线还没填新字段（Phase 2 做）。
- [x] **Phase 5 代码 / 配置 / 部署部分**（合并 `fe10032`，修正 `df045d6`）：
  - 只有在 Telegram 不可用且未设 `WebListenAddr` 时才报错。示例占位值 `YOUR_BOT_TOKEN` 视同未配置；无 token 时 `app` 不初始化 Telegram，`Start` 直接返回。
  - 新配置项（默认值）：`WebListenAddr`(空) `AdminPasswordHash`(空) `ListenerPassword`(空) `ListenerAPIKey`(空) `OnlinePlayQuality`(high) `WebDefaultQuality`(lossless) `LibraryDir`(./music) `LibraryWriteLRC`(true) `LibraryLRCTranslation`(false) `LibraryConcurrency`(2)。均可用 `MUSICBOT_<KEY大写>` 覆盖，且优先于 ini。
  - `LibraryDir` 在 `CacheDir` 内（含符号链接）时拒绝启动。
  - Dockerfile `EXPOSE 8080`；compose 加 `8080` 端口、`./music:/music`、`user: ${PUID:-1000}:${PGID:-1000}`、可选 Navidrome（注释）。从 root 运行的旧版升级需先 `chown` 数据目录。
  - 验证：config / app 测试通过；合并后实跑二进制，无 token + `MUSICBOT_WEBLISTENADDR` 启动日志显示 Web/API-only，SIGTERM 正常退出。**未验证**：本机无 Docker，`docker build` 未跑，留给 CI 和 NAS 部署。
  - 遗留给 Phase 3：README 的 Web API / 小爱文档。（`downloadService` / `id3Service` 构建前移已在 Phase 2 完成。）
- [x] **Phase 2 音乐库服务**（合并 `8eaae56`）：新包 `bot/library`。
  - 接口：`New(Options)`、`Start`（重启恢复 queued/running 任务）、`Enqueue`、`Download`（同步）、`Subscribe` 事件流、`Job/Jobs/Cancel/Close`、`AbsPath`（拒绝越出库目录）。`Event` 含 job_id、state（queued/running/completed/failed/canceled）、outcome（downloaded/upgraded/existing）、进度字节、相对路径。
  - 落盘：`<AlbumArtist>/<Album>/NN Title.ext`，多碟 `D-NN`，`cover.jpg` + `.lrc`（优先带时间轴的行）；先写 `LibraryDir/.incoming` 再 rename。跨平台路径撞车加 ` (平台)` 后缀。
  - 去重与升级、补全（时长 ±3s 且标题归一化相等；曲号 / 碟号只从同名专辑候选取）。管线新增 `Preparer.TagHook`，填 ISRC / TrackTotal / DiscTotal，Telegram 不设该字段，行为不变。
  - DB：`library_tracks`（platform+track_id 唯一、rel_path 唯一）、`download_jobs`。`App.Library` 在 Web-only 模式也会构建。
  - 验证：全量测试通过；无 token 真实下载酷我 24610258，落到 `陈奕迅/精彩音乐汇/十年(Live).mp3`，ffprobe 标签齐全，`.lrc` 有时间轴，`cover.jpg` 500×500。
  - 已知缺口：多碟专辑平台不给碟总数时命名会不一致（`01 X` 和 `2-01 X`）；缺字段时补全最多多花约 20s；纯 Telegram 部署也会创建 `./music/.incoming`；带曲号的 `NN Title` 只有单测覆盖，真实下载未覆盖（酷我不给曲号）。
- [x] **Phase 3a Web 核心**（合并 `ac1dd0a`）：新包 `bot/web`，接口契约见 [`docs/api.md`](api.md)。
  - 已实现：health、auth（login / logout / me）、platforms、search、resolve、tracks、play（直链 302 / 代理带 Range / DRM 源返回 409 `drm_download_required` / `?proxy=1`）、admin accounts（cookie 只返回掩码，导入时清洗回显）/ settings（可读写的安全子集，环境变量锁定的 key 只读）/ audit。
  - 权限：bcrypt admin 密码 → HttpOnly SameSite=Lax 会话（DB 只存 token 的 SHA-256）+ CSRF；`ListenerPassword` 给 listener 会话；`ListenerAPIKey` 只给 listener 权限；登录失败限速返回 429。`-hash-password` 从 stdin 生成 bcrypt。
  - 合并时调整：先启动 library 再启动 web，便于 3b 的 handler 依赖 `App.Library`。
  - 验证：httptest 覆盖 401 / 403 / CSRF / 429 / cookie 不泄露 / 302 / 206；合并后实跑：无 token 启动，未登录 401，admin 登录返回 csrf_token，酷我搜索正常，酷我播放代理 206、首字节 `ID3`，SIGTERM 正常退出。会话分支另测过：酷狗 302 直链，Apple Music 409。
  - 已知缺口：网易匿名不可用（插件把占位 `YOUR_MUSIC_U_COOKIE` 当成真 cookie；清空后 song URL 接口解析报错）；千千 CDN 403；settings 热更新用 viper `Set`，有并发读竞争；不信任 `X-Forwarded-For`，反代后限速按反代 IP 共享。（web 自建 Fetcher 的问题已在 3b 修复。）
- [x] **Phase 3b 库 / 歌单 / SSE / quick**（合并于 `ac1dd0a` 之后的 merge commit）：
  - 下载任务 CRUD 和 retry；`/api/events` SSE（`Last-Event-ID` 回放最近 256 条，25s 心跳，`X-Accel-Buffering: no`）。
  - 库：list / get / stream / cover / lyrics，delete 仅 admin；全部经 `AbsPath`，`..`、绝对路径、`.incoming`、越界软链一律 403。
  - `/api/play` 优先返回本地文件；新增在线歌词 `/api/lyrics/{p}/{id}`。
  - 歌单：表在 `bot/db/playlist_models.go`；支持导入歌单 / 专辑链接、同步、整单下载、导出 m3u8 到 `LibraryDir/Playlists/`（相对路径）。分页取不全时标 `incomplete: true`，这种情况下同步不删条目。
  - `/api/quick`：play 返回带 `?key=` 的 302，或 `format=json`；download 加入队列。优先命中库内曲目，再取第一个能播的搜索结果。
  - library、web、Telegram 共用同一个 `pipeline.Fetcher`；README 新增「Web / API」章节。
  - 验证：httptest 全覆盖，web 测试 `-race` 连跑 5 次通过；无 token 实跑酷我：SSE 走完 queued → done → library.added，库内 206；导入 15 首专辑后整单下载，4 首成功、11 首是付费曲失败，m3u8 的 4 行都指向真实文件；挂着 SSE 时 SIGTERM，0.11s 退出。
  - 未验证：xiaomusic、真实音箱、快捷指令（xiaomusic 仓库已于 2026-06 归档，文档未提读 m3u8）。
- [x] **Phase 4 前端**（合并，`web/` + `bot/web/static.go`）：
  - 原生 ES modules，按内容哈希做版本化资源路径；SPA 回退，不吞 `/api/`；黑白两肤跟随系统，手动切换存 localStorage；PWA（SW 只缓存页面外壳）。
  - 验证：浏览器实测登录、酷我搜索、在线播放（currentTime 推进，NAS 代理模式）、两套皮肤、375px 宽度、admin 页面、listener 看不到管理入口、401 跳登录；headless Chrome 验证 SW 和离线外壳。截图在 `docs/screenshots/`。
  - 限制：局域网 http（非 localhost）下浏览器不开放 Service Worker，PWA 安装和离线外壳不可用，页面本身正常。
- [x] **集成收尾**（合并 `22aac51`、`9cb0d40`）：
  - 后端：`MUSICBOT_DEFAULTPLATFORM` / `MUSICBOT_SEARCHFALLBACKPLATFORM` 可覆盖，空值忽略；`play?resolve=1` 返回 `{mode: local|direct|proxy, url, proxy_url, …}`，不碰音频；429 响应体带 `retry_after_seconds`；`/api/library/artists`、`/api/library/albums` 聚合，tracks 的 limit 上限 500；下载 `error_code` 取值 unavailable / auth_required / drm / rate_limited / network / verify_failed / other / canceled；平台返回的 HTML 清洗后截断到 300 字。
  - 前端：浏览器对真实二进制跑通，依次是：搜索 → 下载（SSE 实时到「已入库」）→ 库中出现 → 本地播放（标识「本地」，拖动进度正常）→ 库内曲目和在线曲目的同步歌词都会滚动 → 建歌单、导入酷我专辑、整单下载 → 导出 m3u8（相对路径正确）→ admin 页面 → 375px 宽度。albums / artists / resolve 的字段名已核对，与后端一致。
  - compose 默认 `MUSICBOT_DEFAULTPLATFORM: kuwo`。
- [x] **体验打磨**（合并 `d719a34`）：SSE 下载进度节流推送；任务入队时标题 / 歌手写入数据库，重启后不丢；缺专辑 / 歌手时用 `未知专辑` / `未知歌手`；歌单导入补封面；下载完成发 `playlist.updated`；去掉 `retry_after` 别名。
- [x] **网易匿名修复**（合并 `fd7e6a6`）：
  - 根因：出口 IP 被网易风控（`-462`），接口本身没变。本机代理出口在新加坡，必触发；直连家宽一开始可用，连续请求约 18 次后也被封。
  - 修复：占位或空的 `music_u` 视为未配置；非 200 的 `code` 转成带类型的错误：`-462` / `-460` → `ErrRateLimited`（Web 返回 429），`301` → `ErrAuthRequired`（409）；这两类错误不再重试。
  - 匿名实测：搜索、详情、歌词可用；歌曲 URL 因 IP 一直被封**未验证**，留到 NAS 上测。
- [x] **合并后本地最终验收**（`d719a34`）：无 token 启动 → 登录 → `POST /api/downloads`（酷我 158975210）→ SSE 收到 queued、4 条 running 进度、done、library.added → 落盘 `文武贝/探清水河 (钢琴曲)/卡农(钢琴曲).mp3` + `.lrc` + `cover.jpg`，ffprobe 读出 title / artist / album / album_artist / date → 库内播放 206 → 前端首页 200 → SIGTERM 正常退出。全量 `go test ./...` 通过。

- [x] **合并 main**：PR [riowang88/MusicNest#1](https://github.com/riowang88/MusicNest/pull/1) 在 CI 全绿后合并（merge commit `27565b0`）；main 的 CI 全部通过（test、5 个平台 build、docker），推出 `ghcr.io/riowang88/musicnest:latest`。GHCR 包是公开的，NAS 匿名就能拉取。

## NAS 部署（2026-11-29）

- 位置：`/volume1/docker/musicnest/`（`compose.yaml`、`data/`、`music/`、`ADMIN_PASSWORD.txt`）。访问地址 `http://192.168.31.18:18088`（NAS 的 8080 已被占用）。
- 运行身份 `1026:100`（riowang:users，与 Navidrome 一致）；只开 Web/API（无 `BOT_TOKEN`）；默认平台酷我；`restart: unless-stopped`。
- admin 密码最初随机生成，存放在 NAS 的 `ADMIN_PASSWORD.txt`（权限 600）。**2026-12-01 起哈希改存在 `data/config.ini` 顶部的 `AdminPasswordHash`**，compose 里的 `MUSICBOT_ADMINPASSWORDHASH` 已删除，所以可以在网页「管理」里直接改密码（会写回 config.ini）。迁移前的备份是 `compose.yaml.bak-pwmigrate-20261201224649` 和 `data/config.ini.bak-pwmigrate-20261201224649`。注意：在网页改过密码之后，`ADMIN_PASSWORD.txt` 里的就是旧密码了。
- NAS 特有问题：Docker 默认地址池已满，compose 新建网络失败，所以 NAS 的 compose 用 `network_mode: bridge`。仓库里的 `docker-compose.yml` 保持通用写法，没改。
- 这台 NAS 不支持 scp（SFTP 关闭），传文件要用 `ssh … 'cat > file' < file`。
- 更新：`cd /volume1/docker/musicnest && docker compose pull musicnest && docker compose up -d --no-deps musicnest`。

### NAS 实际验收结果（镜像 `27565b0`）

| 项 | 结果 |
|---|---|
| 启动 | ✅ 无 token 启动，`/api/health` 返回 `telegram:false`、`version:27565b0`；日志显示 library ready（`/music`）、web listening |
| 权限 | ✅ 未登录 search / admin → 401；密码错误 → 401；admin 登录成功；PATCH settings 不带 CSRF → 403；accounts 响应里没有 cookie 明文或占位值 |
| 下载入库 | ✅ 酷我 24610258：SSE 收到 queued → 6 条 running 进度 → done；落盘 `陈奕迅/精彩音乐汇/十年(Live).mp3` + `.lrc`（带时间轴）+ `cover.jpg`；**属主 1026:100** |
| 标签 | ✅ ffprobe：title / artist / album / album_artist / date 齐全，内嵌 500×500 封面 |
| 库内播放 | ✅ stream Range 206；已入库曲目 `play?resolve=1` 返回 `mode: local` |
| 在线播放 | ✅ 酷我走代理，206、首字节 `ID3`；✅ 酷狗免费曲 302 跳 `sharefs.kugou.com`，CDN 返回 `ID3`；周杰伦等版权曲在酷狗返回 `unavailable`（平台限制） |
| 在线歌词 | ✅ 酷我 80403：44 行带时间 |
| 歌单 | ✅ 新建 → 加 2 首 → 导出 `Playlists/验收歌单.m3u8`：entries 1、missing 1（未下载的那首），路径 `../陈奕迅/…` 相对正确，属主 1026:100 |
| 前端 | ✅ 浏览器打开 `http://192.168.31.18:18088/` 显示登录页（玻璃风）。**登录后的操作留给用户自己做**：这是正式部署，不由 Claude 代填密码 |
| 网易匿名 | ❌ NAS 出口（家宽）同样返回 `-462` 风控，搜索和播放都返回明确的 `platform_rate_limited` 错误，不再出现解析报错。需要配置 MUSIC_U，或等 IP 解封 |

### Web 扫码登录（2026-11-29 补）
- 原因：插件早就支持扫码（网易 / B站 / 酷狗，Telegram 一直在用），但 Web 的平台账号页只做了导入 cookie。「跳转官网登录再回来」做不到：cookie 属于平台域名，平台也不给第三方 OAuth 回调。
- 接口：`POST /api/admin/accounts/{p}/qr` 开始（二维码在服务端渲染成 PNG data URL，浏览器不访问第三方）；`GET …/qr/{session_id}` 查状态（waiting / scanned / success / expired / canceled / failed）；`DELETE …/qr/{session_id}` 取消。accounts 列表新增 `supports_qr`。
  - 仅 admin，需 CSRF，写审计。每个平台同时只保留一个会话，最长 5 分钟，服务关闭时全部取消。响应里不含 cookie / token。网易被风控（-462）时给出中文提示。
- 前端：支持扫码的平台卡片上有「扫码登录」按钮，弹窗显示二维码和实时状态，成功后刷新卡片。
- 顺带修复：审计日志里失败的操作以前被记成成功（GORM 跳过了 false 零值）。
- 验证：httptest 用模拟的平台覆盖开始 → 已扫码 → 成功、过期、取消、listener 被拒（403）、缺 CSRF（403）、响应无凭据、goroutine 回收。实跑：三个平台都生成了真实二维码（会话分支里已解码，确认是平台登录链接），本地 B站 开始 / 查询 / 取消都正常。**真机扫码成功这条路径只有用户能验证。**
- QQ 音乐插件本身没有扫码，仍只能导入 cookie。
- 已上线 NAS：PR [riowang88/MusicNest#2](https://github.com/riowang88/MusicNest/pull/2) 合并（`1c58694`），main CI 出镜像后在 NAS 上只重建 musicnest，`/api/health` 显示 `version:1c58694`，重启策略仍是 unless-stopped，之前入库的曲目还在。NAS 上 B站 / 酷狗 / 网易都能生成二维码（状态 waiting），取消返回 200；网易生成二维码这一步没被风控拦。

### 平台账号页三项修复（2026-11-29）
- **网易扫码后页面卡在「等待扫码」**：根因是扫码状态检查接口被网易风控，返回 `-462`。插件把不认识的返回码当成 pending，又只在状态变化时才上报，所以页面一直停在等待、日志也是空的。修复：`-462` / `-460` / `301` 返回带类型的错误，页面在 1 秒内显示「登录失败 · 当前出口 IP 被网易风控」；去重同时看状态和消息，未知返回码至少显示一次；803 返回的 cookie 不再把 `Path` / `Max-Age` 等属性当成 cookie 存下来。B站、酷狗也有同样的过滤缺陷，一并修了。Web 层会记录扫码的每次状态变化和错误（已脱敏）。Telegram 扫码遇到非超时错误时，现在也会更新消息说明原因。**注意：只要 NAS 出口 IP 还在风控名单上，网易扫码仍然登不上，这次修复只是让失败看得见**；这时用智能粘贴导入浏览器里的 cookie。没能在 NAS 日志里证实当时确实是 -462（当时没有日志），但这是唯一能让页面一直停在等待的路径。
- **排序**：支持扫码的（B站、酷狗、网易、QQ 音乐）→ 导入 cookie 的（Apple Music、汽水）→ 只显示状态 / 检查的（Spotify、YouTube Music）→ 没有账号功能的平台。
- **更方便的登录**：
  - 智能粘贴，支持 `Cookie:` 头、cURL（bash / cmd）、Cookie-Editor / EditThisCookie JSON、Netscape cookies.txt。服务端只保留该平台域名下的 cookie，`POST …/cookie/parse` 返回识别到 / 缺少的 cookie 名，不返回值；凑齐必需的 cookie 才能导入。
  - 每个平台的导入框里有官网登录链接、所需 cookie 名和两三步操作说明。
  - **QQ 音乐扫码**（手机 QQ 扫码 → OAuth → QQ 音乐凭据），二维码可解码为 `txz.qq.com/p?k=…`。
  - 汽水 / 抖音扫码不可行：扫码接口返回 JS 反爬页面。
- **已上线 NAS**：PR [riowang88/MusicNest#3](https://github.com/riowang88/MusicNest/pull/3) 合并（`62376e4`），`/api/health` 显示 `version:62376e4`。NAS 上排序正确；QQ 音乐扫码生成二维码、状态「等待扫码」。**根因已在 NAS 上坐实**：网易扫码状态检查返回 `-462`，日志有 `netease qr poll blocked code=-462`，页面状态是 `failed` 并附中文提示。所以 NAS 当前出口下网易只能用智能粘贴导入 cookie。
- 验证：全量测试通过；用真实网易客户端加模拟服务器跑通 801 → 802 → 803 → web 状态 success → 卡片显示已登录；智能粘贴测试覆盖 5 平台 × 5 种格式；本地实跑确认排序和 cURL 识别，不泄露值。**真机扫码成功（QQ 音乐扫码后的步骤、B站 / 酷狗、换网络后的网易）待用户验证。**

### 平台账号页第三轮 + 下载到本地（2026-11-29）
- **卡片精简**：每张卡只显示状态标签（已登录 / 未登录 / 无法验证 / 检查超时）、账号、会员或音质、凭据状态一行；原始摘要、cookie 名单和掩码凭据收进「详情」。
- **加载慢**：原来每次打开都实时探测所有平台，等最慢的那个，NAS 上实测 10.02s，卡在单平台 10s 超时。现在状态缓存在内存里，后台按平台刷新，每张卡单独更新；单平台超时降到 6s，超时显示「检查超时」并保留上次结果；导入或扫码成功后强制刷新。本地实测：无缓存打开 1.4ms，有缓存 ≤0.8ms；单平台探测耗时 B站 1.6s、YouTube 1.0s、汽水 0.4s。
- **汽水**：music.douyin.com 实际是「汽水音乐合作平台」（创作者后台），指引已改为抖音网页版 www.douyin.com；粘贴到 music.douyin.com 的 cURL 会提示。用户从 www.douyin.com 导入后，核心 cookie 齐全，但仍显示「不可用」。会话判断是插件解析问题：passport 接口返回的字段是 `user_id` / `user_id_str`，插件读的是 `data.uid`；profile 接口用固定结构解码，类型一不匹配就整体丢弃；内容探测用的写死歌曲 ID 也已失效。三处都已修复，探测时会记一行日志（HTTP 状态、code、顶层字段名）。**这个结论要等部署后用用户的真实 cookie 才能确认**；如果仍拿不到账号信息，会显示「无法验证（可能需要签名 / 被风控）」，而不是「未登录」。汽水扫码仍不可行。
- **Spotify / YouTube Music 入口**：Spotify 改为导入 `sp_dc`（网页播放器 cookie，下载链路实际用的就是它），写入配置后立即生效；`-spotify-login` 的 OAuth 凭据运行时没有任何代码读取，所以没接到 Web。YouTube Music 支持导入 cookie，立即生效。
- **下载到本地**：每个下载入口都可选「下载到 NAS 音乐库」或「下载到本地」，记住上次的选择。
  - 库里已有的歌直接以附件下载（UTF-8 文件名，支持 Range）；专辑 / 歌单可流式打成 zip。
  - 库里没有的歌走同一条管线，写到 CacheDir 的临时区（不入库），再通过一次性短时链接交给浏览器。临时文件下载完或到 TTL 后删除，启动时也会清理。
  - 验证：本地真机下载酷我免费曲，浏览器拿到的文件 sha256 与服务端一致，LibraryDir 不变。
- **已上线 NAS**（PR [riowang88/MusicNest#4](https://github.com/riowang88/MusicNest/pull/4)，`bdf12c2`）。NAS 实测：
  - 账号页接口 0.019s / 0.036s（原 10.02s）。
  - 下载到本地：酷我 80403 `target: browser` → done → `/api/downloads/b_1/file` 200，`Content-Disposition` 带 UTF-8 文件名「陈奕迅 - 十年.mp3」，ffprobe 标签齐全；同一链接再取返回 410；LibraryDir 文件数前后都是 7。
  - **汽水用真实 cookie 的结果**：抖音两个接口都明确拒绝。profile/self 返回 `HTTP 200 code=8 用户未登录`，account/info 返回 `code=1011 用户不存在`。这次是抖音的明确答复，不是插件解析问题。推测：抖音网页登录态要配合签名参数（a_bogus / msToken）、设备指纹或同一 UA / IP 才认，纯 cookie 不签名的请求被当成未登录。**未解决**，要做就得实现抖音签名，代价高且容易失效。
  - **汽水已下架**（用户决定）：停用插件，不删代码，方便以后合并上游。仓库的 `config_example.ini` 改为 `[plugins.soda] enabled = false`；NAS 现有的 `data/config.ini` 也改成 false（备份为 `config.ini.bak-soda`），重启后日志显示 `plugin disabled by config plugin=soda`，平台列表和账号页都不再有汽水。要恢复，把 enabled 改回 true 并重启。
  - YouTube Music 状态检查从 NAS 发出会超过 6s 超时，卡片显示「检查超时」。NAS 宿主机访问 music.youtube.com 本身正常（0.7s），慢的是插件的检查调用，未深究。
- **顺带修复**：`bot/config` 插件配置的读写竞争。Web 导入会在运行中改配置，而后台状态探测同时在读；现在 `GetPluginConfig` 返回加锁拷贝，`GetPlugin{String,Int,Bool}` 也加了锁，`-race` 通过。

### 按平台代理 + YouTube Music 超时（2026-11-29）
- **YouTube 超时根因：DNS 污染**。路由器的 DNS（192.168.31.1）给 music.youtube.com / www.youtube.com / www.google.com 返回假地址（`157.240.7.20`、`2001::1`），直连时卡在 TCP 连 `[2001::1]:443`，直到 6s 超时。走 NAS 的 flclash `http://192.168.31.18:7777` 时 200 / 0.55s，出口 SG。之前在 NAS 宿主机上测到「直连 0.46s」，很可能宿主机流量被 flclash 接管，容器内并不是（推测，部署后用「测试连接」确认）。
- **按平台代理**：
  - 账号页顶部有全局代理；每张卡有可折叠的「网络」区，API 路由可选跟随全局 / 直连 / 自定义（http / https / socks5），存为插件配置 `proxy_mode`，由 `ResolveAPIProxyConfig` 统一解析。
  - 下载路由用新键 `download_proxy`：跟随全局 / 直连 / 与 API 相同 / 自定义 URL。下载服务按请求所属平台选代理，入库和 Telegram 都生效；不属于任何平台的请求（如封面）走全局 `DownloadProxy`，全局设置也会立即生效。
  - youtubemusic、spotify（含 Widevine 链路）改完立即生效，其他平台标「重启后生效」。代理密码只存不回传，审计里只记路由。
- **测试连接**：用该平台实际生效的路由请求平台首页和 `ipinfo.io/json`，显示状态码、延迟、实际连接的地址、出口国家 / 网络（IP 掩码）；失败时指出卡在 DNS / TCP / TLS / 等待响应哪一步。
- **YouTube 检查**：每次 HTTP 调用按阶段计时并写日志，状态探测上限 5s，失败原因显示在卡片上。
- **已上线 NAS**（PR [riowang88/MusicNest#6](https://github.com/riowang88/MusicNest/pull/6)，`35e0f7a`）。容器内「测试连接」实测（直连）：
  - youtubemusic：remote `[2001::1]:443`，卡在 TCP 连接，8s 超时，**DNS 污染坐实**；spotify：remote `[2001::a27d:2006]` / `108.160.170.44`，同样连不上。
  - netease 200 / 43ms，kuwo 200 / 473ms，applemusic 200 / 2.8s，joox 200 / 733ms，jamendo 200 / 832ms；直连出口都是 CN 中国移动。**netease 走的是国内出口**，所以 -462 不是被分到海外，而是网易对这个家宽 IP 或匿名请求做了风控（之前「被分到 SG」的推测不成立）。
  - 已把 youtubemusic、spotify 的 API 和下载路由都设为 `http://172.17.0.1:7777`（容器访问 NAS 上的 flclash），即时生效。测试结果：youtubemusic 200 / 476ms、spotify 200 / 534ms，出口都是 SG。youtubemusic 状态检查从 6000ms 超时降到 917ms，显示「InnerTube 搜索可访问（访客模式）」；spotify 能连通，但还没导入 `sp_dc`。
- 验证：全量测试通过，config / web / download 跑了 `-race`；会话从同一局域网的 Mac 复现了 DNS 污染，并验证走 flclash 后检查从超时（5000ms）降到 684ms。

### 搜索页改版 + 访问密码范围 + 咪咕超时（2026-11-29）
- **搜索按平台分页签**：每个平台单独请求 `/api/search?platform=x`，先返回的先显示，慢平台（最多 8s 预算）不再拖住整页。页签上标条数，出错的标「超时 / 未登录 / 限流 / 出错」，0 条的变淡。用户没点过页签时，如果第一个页签没结果，会自动切到第一个有结果的平台。
- **结果缓存**：上一次搜索（含勾选和滚动位置）存在内存里，切到别的页面再回来不重新搜；刷新页面后失效。离开时还没返回的平台，回来后会补搜。
- **搜索历史**：localStorage 存最近 20 条（显示 10 条），可清除，只在本浏览器。
- **多选和批量操作**：每行有复选框，吸顶工具栏有全选、已选 N 首、播放所选、加入歌单、下载所选。批量下载只问一次下载位置，前端 4 路并发提交 `POST /api/downloads`（没加新接口），结束后汇总「已加入 / 已在库 / 失败」。手机宽度下工具栏不吸顶（顶栏会折成两行）。
- **出错面板**：未登录给「去平台账号」（admin）或说明（listener）；超时说明可能是网络不通、提示设 API 代理；都有「重试」和「不再搜索这个平台」。平台、音质、下载位置收进「搜索选项」折叠区。
- **访问密码范围 `WebAuthMode`**（默认 `all`，行为不变）：设为 `admin` 时搜索、播放、下载、歌单免登录，只有管理需要管理员密码。可在配置、环境变量 `MUSICBOT_WEBAUTHMODE` 或管理 › 设置里改，立即生效。匿名请求改状态要带 `X-CSRF-Token: anonymous` 且同源；过期 Cookie 降级为匿名；无效 API Key 仍是 401。顶栏显示「登录」，退出登录后回到免登录的搜索页。**风险**：能访问端口的人都能下载、占磁盘，只在局域网用。
- **咪咕超时根因**：家里网络直连咪咕服务器（218.205.x）的 TCP 不通（80 / 443 都超时，网易正常），所以容器直连时搜索报 `migu: search: context deadline exceeded`。本机复现：直连 20s 超时，走代理 0.8s 返回 5 条。music-lib 用的是同一个接口，换实现没用。代码里把咪咕的 http 接口改成 https（curl 走代理时 http 不稳定，https 在所有测过的路径上都通），**真正的修复是在 NAS 上给咪咕设 API 代理**（平台账号 › 咪咕 › 网络 → `http://172.17.0.1:7777`；咪咕不在热更新名单里，改完要重启容器）。NAS 上还没做、没验证。
- **Spotify「需要登录」**是没导入 `sp_dc` 时的正常结果，现在显示在自己的页签里，不再混在结果中。
- 验证：全量 `go test ./...` 通过，web / config 跑了 `-race`；新增 `bot/web/authmode_test.go`（5 个用例）和配置校验用例。本机实跑（WebAuthMode=admin，直连）：免登录搜索，14 个平台页签逐个返回，咪咕显示超时面板；勾选「十年」批量下载到音乐库，落到 `陈奕迅/黑白灰/04 十年.flac` + `.lrc` + `cover.jpg`；切到音乐库再回来，`/api/search` 请求数 0、30 行、勾选和滚动位置都在；匿名访问 /admin 跳登录页，登录后进管理，退出后回到搜索页；375px 宽度黑肤无横向溢出。
- **已上线 NAS**（PR [riowang88/MusicNest#7](https://github.com/riowang88/MusicNest/pull/7)，合并提交 `762cc3d`）：main CI 全绿；GHCR `latest` 与 `sha-762cc3d` 是同一 digest（`sha256:dc5c2591…`，amd64 + arm64）；`compose pull` + `up -d --no-deps` 后容器镜像 digest 一致，`/api/health` 版本 `762cc3d`；compose 没配 healthcheck。NAS 上验收：酷我搜索正常，页面加载的是新前端，`WebAuthMode` 保持 `all`（匿名 `/api/auth/me` 返回 401）。
- **咪咕在 NAS 上仍不可用**：
  - 直连：容器内「测试连接」卡在 TCP（目标是 IPv6 `[2409:8c62:…]`，8s 超时）。NAS 宿主机 IPv4 的 TCP 7ms 就「连上」，然后 TLS 被立即关闭（curl 35），http 80 返回 502。7ms 不像真实远端，推测 NAS 或路由器上有透明代理在拦截咪咕的流量。
  - 已把咪咕的 API 和下载路由都设为 `http://172.17.0.1:7777`（flclash）并重启容器，结果 5s 后 `EOF`。宿主机直接 `curl -x 127.0.0.1:7777` 咪咕也失败，同一代理访问 YouTube Music 是 200。推测 flclash 的规则把 `migu.cn` 分到了直连，又落回不通的那条路。Mac 上走另一个代理（出口 SG）时咪咕正常，说明换个出口能通。
  - **已解决（同日）**：用户在 NAS 的 flclash 里改了咪咕的分流规则。之后宿主机走 flclash 访问咪咕 200 / 0.9s，宿主机直连也变成 200（说明宿主机流量本来就经过 flclash，之前拦截咪咕的就是它的规则）。容器内实测：咪咕搜索 1s 返回，「测试连接」API / 下载两条路由都是 200；下载到本地（不入库）的任务完成，拿到 8,230,558 字节、带 ID3 标签的「陈奕迅 - 十年.mp3」。咪咕的 API 和下载路由保持 `http://172.17.0.1:7777`。
- 本地顺带发现：Service Worker 在 localhost 上会继续提供旧的页面外壳，重新构建后要注销 SW 才能看到新前端（局域网 http 不注册 SW，NAS 不受影响）。

### AI 电台（2026-11-30，分支 `feat/ai-radio`）
- 播放记录表 `play_events`（play / complete / skip / like / dislike），全实例共用一份口味。
- AI：OpenAI 兼容接口（自写 HTTP，`json_object`，不支持时自动去掉重试）和 Anthropic（官方 Go SDK v2，结构化输出 + 服务端拒答回退，默认 `claude-opus-5-5`、effort low）。配置在「管理 › AI 电台」或 `AI*` 配置项。
- `/api/radio/next`：AI 建议逐首搜索校验。本机实测（假 AI 返回 7 首真实歌 + 1 首编造的，默认平台酷我）：编造的被丢弃；版本挑选改成打分后都拿到原版；周杰伦原版在酷我匿名不可播，会退到其他平台的 Live 版——这是平台版权限制。冷启动 5 首约 16 秒（不含真实 AI 耗时），凑够数量即返回。
- 前端：搜索结果每行、正在播放、歌单页、音乐库都有电台入口；正在播放显示 AI 推荐理由和 ♥ / 👎；队列剩 2 首时自动续，刷新后保留电台状态。
- **真实 AI 实测**（2026-11-30，本机，Claude `claude-opus-5-5`，经 Mac 代理 7892，默认平台酷我、回退酷狗，平台均未登录）：
  | 种子 | count | 耗时 | 建议 | 命中 |
  |---|---|---|---|---|
  | 单曲《晴天》 | 5 | 25 s | 9 | 5（提前返回） |
  | 测试歌单（8 首华语经典） | 5 | 23 s | 9 | 5（提前返回） |
  | 播放记录（不足 20 条，退回音乐库） | 5 | 23 s | 9 | 5（提前返回） |
  | 单曲《稻香》 | 15 | 64 s | 19 | 13（全部解析完，命中率 68%） |
  测试中发现并修复的问题：① 走代理时共用 transport 把等响应头限制在 10 秒，AI 一次推荐 20 首就超时 → AI 客户端改为只用 90 秒总超时；② 酷我搜索结果的歌名会去掉版本后缀，「小幸运(KARAOKE版)」「阳光宅男(伴奏)」在搜索里显示成原名 → 候选先取曲目详情，按完整歌名和专辑判断；伴奏 / KARAOKE / 纯音乐 / 铃声 / 片段 / DJ / 翻唱 / 倍速版直接排除，Live / 现场 / 3D 环绕只扣分；时长不足 90 秒丢弃；按 size×bitrate 估算音频长度，明显短于曲目时长的（试听片段）丢弃；③ 音乐库命中也按同一套打分，库里只有非原版时继续在线找。
  仍然存在：酷我 / 酷狗匿名时很多原版是 VIP 不可播，电台会退到同一歌手的 Live / 演唱会版本；登录平台账号后应能拿到原版（推测，未验证）。NAS 上未部署。

### PR #8 + #9 上线 NAS（2026-11-30）
- 合并：riowang88/MusicNest#8（`8f695e1`）、riowang88/MusicNest#9（合并提交 `39a21f9`），两次 main CI 全绿。GHCR `latest` 与 `sha-39a21f9` 同一 digest `sha256:49274c10…`（amd64 + arm64）。
- NAS（这次 LAN SSH 超时，走 WAN）：`compose pull musicnest` + `up -d --no-deps musicnest`；容器 running，重启策略仍是 unless-stopped，镜像 RepoDigest 与发布一致，`/api/health` 版本 `39a21f9`；compose 没配 healthcheck。新路由在位（`/api/radio/status` 200、`/api/admin/ai` 与 `/api/admin/password` 未登录 401），首页带 iOS 主屏幕 meta。
- NAS 当前 `WebAuthMode = admin`（data/config.ini），匿名可用电台、搜索和下载。**上 Cloudflare Tunnel 前必须改回 `all`**，否则公网任何人都能用你的 AI Key 开电台、往 NAS 下载。
- AI 电台在 NAS 上默认关闭；开启时代理填 `http://172.17.0.1:7777`。管理员密码哈希仍在 compose 环境变量里，网页改密码会返回 409，需要先迁移到 config.ini。

### AI 电台续播 + 预取下一首（2026-12-01）
- 起因：NAS 上用公网隧道开电台，快速跳过 5 首后没有新歌。播放记录显示 22:05:41–49 连跳 5 首后回到第 1 首。原因有三个：
  - 首批只有 5 首，剩 ≤2 首才补歌，补歌回来之前就到了队尾；
  - 手动「下一首」在队尾会绕回第 1 首；
  - 补歌连续失败 2 次后电台永久停止，而 `/api/radio/next` 的 150 s 上限超过 Cloudflare 的 100 s（超时返回 524）。
- 改动：
  - `radio.js`：首批到手后立即后台补一批；阈值改为剩 ≤4 首；失败或空批按 15 s / 30 s / 60 s 退避重试，不再永久停止。
  - 队尾处理：`player.js` 新增 `setQueueEndHandler`，电台进行中到队尾时等补歌（`awaitingMore`），补到后自动播第一首新歌。不在电台时行为不变。
  - 「正在播放」加了「退出电台」按钮和补歌状态文字（正在补歌 / 暂时补不到，稍后自动重试 / 已到队尾，正在补歌）。
  - 预取：当前曲目播到 10 s 后，先 `resolve` 预热下一首，再用第二个 `<audio>` 预缓冲，切歌时直接换元素。iOS 只做 resolve 预热，不换元素：在 `ended` 里让另一个元素 `play()` 可能被自动播放策略拦下。随机播放和单曲循环不预取。
  - 后端：`radioBudget` 85 s；剩余不足 30 s（`radioSecondRoundMin`）时不跑第二轮，直接返回已找到的。
- 验证：
  - `go vet`、`go test ./...` 通过；新增 `TestRadioNextStaysWithinBudget`。
  - 本机实测：本地假 OpenAI 接口返回真实歌名，默认平台酷我，内置浏览器。
    - 开电台后队列 5 → 11（后台补歌）。
    - 下一首预缓冲 204 s，`readyState` 4；切歌直接换元素，1.4 s 时已在播放，没有新的 `/api/play` 请求。
    - 假 AI 延迟 20 s：在队尾点下一首后停在原位等待（没有绕回），补到后自动播第一首新歌。
    - 假 AI 返回 500：重试间隔 15 s → 30 s，电台保持开启；恢复后在队尾点下一首会立即重试并接着播。
    - 「退出电台」清掉重试状态，按钮切回「以此开 AI 电台」。
    - 不在电台时，队尾手动下一首照旧绕回第 1 首。
- 未验证：iOS 真机 / 模拟器（包括锁屏后台连播）；公网隧道下的实际首字节改善；NAS 部署。

### PR #10 上线 NAS + 管理员密码迁移（2026-12-01）
- 合并 riowang88/MusicNest#10（`3b2c1c5`），main CI 全绿；GHCR `latest` 和 `sha-3b2c1c5` 是同一个 digest `sha256:e23df872…`。
- NAS：先备份 compose.yaml 和 config.ini，然后把哈希从 compose 移到 config.ini（`$$` 还原成 `$`；先在本地用 `config.Load` 验证过 INI 里的 `$` 会原样保留），删掉环境变量，执行 `compose pull` + `up -d --no-deps musicnest`。
- 验证：
  - 容器 running，镜像 RepoDigest 和 release 一致，`/api/health` 显示版本 `3b2c1c5`。
  - 容器环境变量里已经没有 AdminPasswordHash，config.ini 里的哈希和原来的一致（比对 SHA-256 前缀）。
  - 未登录访问 `/api/admin/settings` 返回 401，日志没有错误。
  - compose 没配 healthcheck，健康状态未验证。
  - 网页登录和改密码等用户自己确认。
- 公网 `music.wtblog.wang` 现在返回 Cloudflare 302（用户在加 IDaaS / Access），没在公网复测电台。

### 榜单页 + 电台页（2026-12-01，设计稿 https://claude.ai/artifact/PwD3ykoyggxGuxTSQCmsq7）
- 后端：
  - 新增 `platform.ToplistProvider` 和 `top:<id>` 集合 ID。
  - 酷我：榜单菜单解析抽出来，缓存 6 小时。上游单页超过 30 首就报 `invalid toplist total`，改成按 30 首分页拼接。原来酷我榜单链接导入第一页就要 50 首，所以一直会失败，这次一起修好了。
  - QQ：`musicToplist` 的 GetAll / GetDetail；`GetPlaylist("top:N")` 现在能取榜单。
  - `/api/charts` 列表和 `/api/charts/{platform}/{id}` 详情；电台新增 `chart` 种子。
- 前端：
  - `/charts`：平台标签、按平台分组的卡片、详情页。详情页支持全部播放、以此榜开电台、存为歌单、下载整个榜单（先拉全榜，弹确认框，按每首 10 MB 估算体积，已在库的跳过）。
  - `/radio`：种子选择（历史 / 音乐库 / 歌单 / 榜单 / 当前曲目）、正在播放卡片（喜欢 / 不喜欢 / 下一首 / 退出）、补歌状态条（倒计时，有「现在重试」按钮）、带 AI 理由的队列（显示已预取）。电台未开启时导航里不显示这一项。
  - 播放器：遇到不可播的曲目（404 / 409）自动跳下一首，连续 5 首后停止并提示。
- 验证：
  - `go vet`、`go test ./...` 通过；新增插件解析测试、`/api/charts` 测试、chart 种子测试。
  - 本机实测（开发机网络，平台都未登录）：
    - 酷我 5 组 36 个榜，QQ 4 组 30 个榜。
    - 酷我热歌榜 300 首，offset 0 / 100 / 280 分别返回 100 / 100 / 20 首，没有重复。
    - 两个平台的榜单链接导入歌单都拿到 100 首，同步结果 added 0、removed 0。
    - 浏览器里榜单列表、QQ 标签、详情、移动端布局都正常；整榜下载弹窗显示 300 首、约 2.9 GB，取消后没有提交任务。
    - QQ 热歌榜「全部播放」：第 1 首可播；从第 2 首起连续跳过 5 首后停止。
    - 电台页用酷我经典怀旧榜做种子，队列 11 首，状态条和「已预取」标记显示正确。
- 已知：两个平台匿名时，热门榜单前 8 首里各只有 1 首可播，其余返回 unavailable（多是会员歌）。要正常使用需要登录平台账号。NAS 上还没测。

### PR #11 上线 NAS（2026-12-01）
- 合并 riowang88/MusicNest#11（`96f3c3b`），main CI 全绿；GHCR `latest` 和 `sha-96f3c3b` 是同一个 digest `sha256:dd1ef013…`。
- NAS 上执行 `compose pull` + `up -d --no-deps musicnest`。容器 running，RepoDigest 一致，`/api/health` 显示版本 `96f3c3b`，日志没有 ERROR / WARN。
- NAS 上实测：
  - 酷我 36 个榜、QQ 30 个榜。
  - 酷我热歌榜 300 首、QQ 热歌榜 299 首、酷我经典怀旧榜 100 首，第一页都是 100 首。
  - 三个榜前 8 首的 `/api/play?resolve=1` 都是 8/8 可播。本机未登录时只有 1/8，NAS 好得多，原因没查（推测和 NAS 上的平台账号或出口有关）。
- 未验证：公网（Cloudflare 302 / IDaaS）下的页面；用户自己在浏览器里点的完整流程。

### 电台启动竞态修复 + PR #12 上线 NAS（2026-12-06）
- 现象：先「全部播放」榜单，再点「以此榜开电台」，听起来还是榜单在放，电台页显示「电台没在播放」，用户以为 AI 电台没起作用。
- 根因：`radio.js` 等第一批 AI 推荐时（10–60 s）旧队列还在放，播放器监听把每次切歌都当成用户切走，调用 `stopRadio()`。AI 的歌回来后照样替换了队列，但电台已经关了，不补歌，几首后绕回开头。只在开电台前已有歌在放时出现。
- 修复：加 `starting` 状态，准备期间忽略旧队列的切歌；加 start token，准备期间主动退出时丢弃晚到的那批，不抢占播放。
- 本机验证（假 OpenAI 接口延迟 12 s，酷我未登录）：修复前复现，`mn.radio` 在准备期间被清空；修复后电台进入播放并补歌；电台播放中手动点别的歌仍会退出电台。
- 上线：合并 riowang88/MusicNest#12（`86161cb`），main CI 全绿；GHCR `latest` 和 `sha-86161cb` 同一 digest `sha256:7a8d58c4…`（amd64 + arm64）。NAS 走 LAN，`compose pull` + `up -d --no-deps musicnest`；容器 running，RepoDigest 一致，`/api/health` 版本 `86161cb`，重启后日志无 ERROR / WARN；compose 没配 healthcheck。
- NAS 实测（真实 AI，provider anthropic）：经典怀旧榜「全部播放」后开电台，约 30 s 内进入电台，第一批 11 首都带 AI 理由，状态条正常。
- 已知：11 首里有 3 首（江南、十年、遇见）本来就在这个榜单里。prompt 只写了「不要只推荐榜单里的歌」，`exclude` 不含榜单曲目。2026-12-06 决定保持现状，不排除榜单曲目。

### 仍未验证 / 待办
- 网易：NAS 出口被风控时，用智能粘贴导入 MUSIC_U，然后验证搜索、302 直链和下载。
- 端到端第 5 项：带 `BOT_TOKEN` 启动，确认 Telegram 不回归。handler 测试全过，但没用真实 token 跑过。
- 小爱 / xiaomusic / 快捷指令：`/api/quick` 接口已实现并有测试，没有接真实设备（xiaomusic 仓库已于 2026-06 归档）。
- B站代理播放没有在 NAS 上实测。
- 局域网 http 下浏览器不开放 Service Worker，要 PWA 安装需 https：用户自己配 Cloudflare Tunnel。上线前在 NAS 配 `WebTrustedProxies`（cloudflared 的地址），确认审计日志显示真实 IP；`WebAuthMode` 必须保持 `all`；建议再加 CF Access。CF 条款对大量音频流量的限制是否适用于隧道，未核实。
- 网页改管理员密码：NAS 的哈希现在在 compose 环境变量里，网页修改会返回 409。要用网页改，先把哈希从 `MUSICBOT_ADMINPASSWORDHASH` 挪进 `/volume1/docker/musicnest` 下的 config.ini，然后重建容器。
- 可选：把 `/volume1/docker/musicnest/music` 只读挂进 Navidrome。
- 已知小缺口见上文各阶段的「已知缺口」（多碟命名不一致、补全耗时、settings 热更新竞争、反代后限速按反代 IP 共享已可用 `WebTrustedProxies` 解决等）。

## 发版记录

### v1.1.0（2026-12-01）
- tag `v1.1.0`（注释 tag）指向 main 上的 `96f3c3b`（PR #11 合并提交，已在 NAS 上部署验证）。tag 触发的 CI 全绿：test、5 个平台 build、docker、release。
- Release：https://github.com/riowang88/MusicNest/releases/tag/v1.1.0 ，非草稿。正文已换成整理过的发版说明，结构是：开头 / 新增 / 变化 / 已知情况 / 源码 / 校验 / 安装。
- 资产：5 个都在，每个约 38–43MB（比 1.0.0 大，主要是新增了 Anthropic SDK 依赖，推测）。用 darwin-arm64 包实跑，`/api/health` 显示 `version:v1.1.0`。
- 镜像：`ghcr.io/riowang88/musicnest:v1.1.0` 包含 linux/amd64 + linux/arm64。中转 gh.acmsz.top、gh.monlor.com 对 Linux 包都返回 206。
- 文章和发版说明：Obsidian `公众号文章/MusicNest/02-…` 和 `MusicNest 1.1.0 发版说明.md`，封面 `musicnest-110-cover.png`（2350×1000）；博客 `musicnest-1-1-0`。截图来自 NAS，电台截图用的是真实 AI，截图时往 NAS 写了 1 条播放记录。

### v1.0.0（2026-11-29）
- tag `v1.0.0` 指向 main 上的 `35e0f7a`（NAS 上实测验收的版本），tag 触发的 CI 全绿（test、5 个平台 build、docker、release）。
- Release：https://github.com/riowang88/MusicNest/releases/tag/v1.0.0 ，非草稿。CI 自动生成的正文因为没有上一个 tag 会列出全部上游提交，所以换成了整理过的发版说明，含校验和安装说明。
- 资产（SHA-256 见 Release）：musicnest-{darwin-amd64,darwin-arm64,linux-amd64,linux-arm64}.tar.gz、musicnest-windows-amd64.zip，各约 31–35MB。用 darwin-arm64 包实跑，`/api/health` 显示 `version:v1.0.0`。
- 镜像：`ghcr.io/riowang88/musicnest:v1.0.0`（**带 v**，`1.0.0` 不存在），linux/amd64 + linux/arm64；main 的 `latest` 同时存在。
- 两个中转线路（gh.acmsz.top、gh.monlor.com）对 linux-amd64 / linux-arm64 包都返回 206。
- 未签名：macOS 包未公证，Windows 包无 Authenticode，首次运行可能被系统拦截。
- 文章：Obsidian `公众号文章/MusicNest/01-MusicNest 1.0.0：NAS 上的音乐库，搜到就能听，下载自带标签和歌词.md`、`MusicNest 1.0.0 发版说明.md`（5 张图在 `attachments/`）；博客 https://wtblog.wang/posts/musicnest-1-0-0/ （wtblog `5bfea58`，分类 MusicNest）。
- 封面（2026-11-29 补充的规则）：每个版本配一张 2.35:1 横版封面（2350×1000 PNG，匹配公众号封面比例），1.0.0 的是 `attachments/musicnest-100-cover.png`，已放进发版说明、文章和博客（frontmatter `image:`）。模板 `docs/cover/cover.html`，完整规则见仓库根目录 `CLAUDE.md`。
- 以后发版的流程：PR 合进 main → CI 绿 → 在 main 提交上打 `vX.Y.Z` tag → CI 出 Release 和镜像 → 用整理过的发版说明替换 Release 正文 → 核对资产、SHA、镜像标签 → Obsidian 存一份、wtblog 发一份。

## 原计划（Phase 1–5 已全部完成，保留作对照）

### Phase 1 — 抽出无 Telegram 的下载管线 `bot/pipeline/`
- `Prepare(ctx, plat, track, trackID, info, progress)`：从 `downloadAndPrepareFromPlatform`（`bot/telegram/handler/music.go` 约 2031 行）搬出下载 → 归一化 → 封面（`prepareCoverFiles`）→ 标签（`embedTrackTags` / `buildFallbackTagData`）→ `download.VerifyFullAudio`。
- `ResolveQuery`：从 `resolveTrackFromQuery` + `buildSearchOrder` 抽出，去掉 `*telego.Message` 依赖。
- 复用 `getTrackSingleflight` / `getDownloadInfoSingleflight`；`lyricPayloadFrom` 移到 `bot/lyric`。
- 只做“搬出 + 调用”，不重写逻辑；现有 handler 测试全过即为不回归。

### Phase 2 — 音乐库服务 `bot/library/`
- 从 CacheDir 移到 `LibraryDir`，按 `Artist/Album/NN Title.ext` 落盘，多碟 `D-NN`；写 `cover.jpg` 和 `.lrc`。
- `bot/id3` 补 ISRC、TRACKTOTAL，支持 `.ogg/.opus`（需实测）。
- 缺字段补全：album/year/trackNo 为空时跨平台搜，时长 ±3s 且标题归一化相等才采纳，只填空字段。
- 去重与升级：同 platform+trackID 已有不低于请求的音质就直接返回，更高音质替换旧文件。
- 新表 `LibraryTrackModel`、`DownloadJobModel`；任务队列复用 `bot/worker`，进度走 SSE。
- 校验 `LibraryDir` 不在 `CacheDir` 内（缓存清理会删 CacheDir）。

### Phase 3 — HTTP API `bot/web/` + 权限 / 歌单 / 在线播放
- 标准库 `net/http`，生命周期照 `bot/app/debug.go`。
- 接口：search、resolve、downloads、events(SSE)、library（stream/cover/lyrics，支持 Range）、play、quick（给小爱用）、playlists、admin/accounts、admin/settings、auth。
- 权限：admin 密码（bcrypt）+ HttpOnly session + CSRF；`ListenerAPIKey` 只能访问 listener 接口；cookie 永不回传明文；登录失败限速；admin 操作审计。
- 歌单：本地歌单表，条目不要求已下载；导入平台歌单 / 专辑、重新同步、整单下载；导出 `.m3u8` 到 `LibraryDir/Playlists/`。
- 在线播放：已在库 → 本地文件；无特殊请求头、无自定义解密下载器、不强制分片 → 302 跳官方 CDN 直链；需要 Referer 等 → NAS 代理；Apple Music / Spotify（Widevine）→ 先下载再播；直链失败自动带 `?proxy=1` 重试。

### Phase 4 — 前端 `web/`（go:embed）
- 原生 ES modules + CSS 变量，按预览画板移植；黑白两肤跟随系统并可手动切换。
- listener 页面：搜索、链接导入、歌单、下载队列、音乐库；admin 页面：平台账号、设置、API Key、审计日志。
- 底部播放条：队列、同步歌词、来源标识、Media Session；PWA。

### Phase 5 — Telegram 可选 + 配置 + 部署
- `config.Validate` 仅在未配 `WebListenAddr` 时要求 `BOT_TOKEN`；`app` 对 Telegram 判空。
- 新配置项：`WebListenAddr`、`AdminPasswordHash`、`ListenerPassword`、`ListenerAPIKey`、`OnlinePlayQuality`、`LibraryDir`、`LibraryWriteLRC`、`LibraryLRCTranslation`、`LibraryConcurrency`、`WebDefaultQuality`；新 key 支持 `MUSICBOT_*` 环境变量覆盖。
- Dockerfile `EXPOSE 8080`；compose 加端口、`/music` 卷、`user: PUID:PGID`，附可选 Navidrome。
- README 补 Web/API 文档和小爱接入说明（建议与 xiaomusic 共用 `/music`，具体接法实施时再核实）。

### 端到端验证
1. 无 `BOT_TOKEN` 启动，搜索 → 下载 → 文件落到正确路径，`ffprobe` 核对标签，`.lrc` 与 `cover.jpg` 存在。
2. 浏览器：在线播放（网易/酷我应为 302 直链，B站走代理）、库中播放拖动进度、歌词滚动、两套皮肤、手机宽度。
3. 歌单导入 → 在线播放 → 整单下载 → `.m3u8` 生成。
4. 权限：未登录或 listener key 访问 admin 接口被拒；账号接口无明文 cookie；登录限速生效。
5. 带 `BOT_TOKEN` 启动，Telegram 功能不回归。
6. 多架构镜像构建成功，NAS 上文件属主为 PUID。

## 发布与镜像

- CI（`.github/workflows/ci.yml`）只推 **GHCR**，不推 Docker Hub：`ghcr.io/riowang88/musicnest`。
- PR 只构建不推送；push 到 `main` 推 `latest`、分支名、`sha-xxxx` 标签；打 tag 推同名标签并创建 Release（附 5 个平台的二进制包）。
- 架构：`linux/amd64`、`linux/arm64`。
- 已确认：GHCR 包 `ghcr.io/riowang88/musicnest` 是公开的，NAS 匿名拉取成功。

## 其他待处理

- 本地目录仍叫 `~/Documents/MusicBot-Go`，可在当前会话结束后改名。
- [x] GitHub 仓库描述已改为 MusicNest（2026-11-29）。原指向上游 Telegram bot 的 homepage 已清空。
- 酷狗风控验证目前依赖 Cloudflare Worker 中转，本期不改。
