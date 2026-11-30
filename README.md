# MusicNest

自托管的多平台音乐库：搜索、下载、刮削与在线播放，可部署在 NAS 上（REST API 已可用，Web UI 开发中），同时保留 Telegram Bot。

> Fork 自 [liuran001/MusicBot-Go](https://github.com/liuran001/MusicBot-Go)。原项目是多平台音乐下载与分享的 Telegram Bot。支持发送链接自动解析或关键词搜索下载歌曲、歌词与专辑封面，具备完整的音质匹配、试听拦截、限流调度与插件化扩展能力。

---

## 目录
- [项目介绍](#项目介绍)
- [平台支持](#平台支持)
- [部署说明](#部署说明)
- [开发说明](#开发说明)

---

## 项目介绍

MusicNest 的上游 MusicBot-Go 是一个专为 Telegram 设计的高性能多平台音乐机器人，基于 [XiaoMengXinX/Music163bot-Go](https://github.com/XiaoMengXinX/Music163bot-Go) 进行插件化架构重构，支持对接国内外主流音乐流媒体及开放音乐平台。

### 核心特性
- **多平台聚合**：集成 15+ 主流音乐与音频平台，覆盖检索、直链解析、歌词同步与封面提取。
- **高保真音质**：支持 Standard、High、Lossless (FLAC)、Hi-Res 以及 Dolby Atmos 等规格，智能按平台最优能力提供。
- **音频严格校验**：内置全平台防试听拦截与真实数据包时长/哈希校验机制，彻底杜绝片头试听文件混入。
- **听歌识曲**：基于纯 Go（wazero + WebAssembly）实现音频指纹编码，无需额外依赖 Node.js 运行时即可提供识别服务。
- **完善的并发与流控**：内置令牌桶限流、任务优先级队列与 Telegram 发送队列，防止 API 触发风控或超时。
- **多语言与本地化**：支持简体中文、English、日本語、Русский 等多语言交互，并可根据语言偏好回退歌曲元数据。
- **双层插件化架构**：支持编译期注入的静态核心插件，以及免重启、热重载的动态脚本插件。

---

## 平台支持

| 平台 | 下载 | 搜索 | 歌词 | Hi-Res / 无损 | 识曲 | 说明 |
|:---|:---:|:---:|:---:|:---:|:---:|:---|
| **网易云音乐** | ✓ | ✓ | ✓ | ✓ | ✓ | 支持 VIP 无损、听歌识曲 |
| **QQ 音乐** | ✓ | ✓ | ✓ | ✓ | — | 支持 Cookie 鉴权及 Hi-Res 解析 |
| **酷狗音乐** | ✓ | ✓ | ✓ | ✓ | — | 支持移动端备用无会话降级与扫码登录 |
| **酷我音乐** | ✓ | ✓ | ✓ | ✓ | — | 自动支持移动端无损备用入口 |
| **汽水音乐** | ✓ | ✓ | ✓ | ✓ | — | 支持匿名访问与完整解析 |
| **咪咕音乐** | ✓ | ✓ | ✓ | 依音源 | — | 移植自 music-lib，增加 PC v2/H5 备用入口 |
| **千千音乐** | ✓ | ✓ | ✓ | 依音源 | — | 移植自 music-lib |
| **5sing 原创** | ✓ | ✓ | ✓ | — | — | 移植自 music-lib |
| **Jamendo** | ✓ | ✓ | — | 依音源 | — | 移植自 music-lib（上游无独立歌词） |
| **JOOX** | 受限 | ✓ | ✓ | — | — | 仅在官方页面提供完整音频时允许下载，杜绝片段 |
| **哔哩哔哩** | ✓ | ✓ | ✓ | ✓ | — | 提取 Dash 流的 FLAC / Dolby 优质音轨 |
| **Apple Music** | ✓ | ✓ | ✓ | ✓ | — | AAC 256k 开箱即用；Hi-Res/Atmos 需搭配解密服务 |
| **YouTube Music** | ✓ | ✓ | ✓ | — | — | 支持匿名解析；配置 Cookie 可解锁 256k 并降低风控 |
| **Spotify** | ✓ | ✓ | ✓ | — | — | 需配置 `sp_dc` 与 Widevine L3 设备文件（`.wvd`） |
| **抖音原声** | ✓ | — | — | — | — | 支持原声与分享短链，提供 128k MP3（过滤片段） |

> **说明事项**：
> 1. **试听拦截**：所有平台均内置试听特征识别与数据包解包校验。若音源仅提供试听切片或时长异常，将自动终止发送，不会将试听片段作为降级结果。
> 2. **账号与音质**：部分平台（如酷我、汽水、B站、YouTube Music）支持匿名访问；配置账号凭证（Cookie/Token）后可解锁高规格音质并提升解析成功率。
> 3. **第三方组件许可**：部分平台适配器移植自 [guohuiyuan/music-lib](https://github.com/guohuiyuan/music-lib)，`plugins/musiclib/internal` 遵循 AGPL-3.0 协议，其余已有代码遵循 GPL-3.0。

---

## 部署说明

### 1. 运行环境准备

- **Docker 部署（推荐）**：仅需安装 Docker 与 Docker Compose。官方镜像已预装精简版 `ffmpeg` 与 `ffprobe`。
- **裸机部署**：
  - Go 1.26.7+
  - `ffprobe`（必选，用于音频时长与完整性硬校验）
  - `ffmpeg`（可选，使用 `/recognize` 识曲功能时必需）

---

### 2. 部署方式

#### 方式 A：Docker 快速启动（推荐）

拉取预构建镜像运行（以挂载外部数据目录为例）：

```bash
mkdir -p docker-data
cp config_example.ini docker-data/config.ini
# 编辑 docker-data/config.ini，填写 BOT_TOKEN 等必要参数

docker run -d \
  --name musicbot-go \
  --restart unless-stopped \
  -w /app/workdir \
  -v "$(pwd)/docker-data:/app/workdir" \
  -e TZ=Asia/Shanghai \
  ghcr.io/liuran001/musicbot-go:latest -c /app/workdir/config.ini
```

#### 方式 B：Docker Compose 编排

使用仓库自带的 `docker-compose.yml` 运行：

```bash
# 1. 准备目录与配置文件（目录需预先创建，否则 Docker 会以 root 创建导致容器无写权限）
mkdir -p docker-data music
cp config_example.ini docker-data/config.ini
# 编辑 docker-data/config.ini

# 2. 启动服务
docker compose up -d
```

Compose 默认：

- 以 `PUID:PGID`（默认 `1000:1000`，可在 `.env` 中设置）运行，音乐库文件属主即为该用户。从旧版本（root 运行）升级时先执行 `sudo chown -R 1000:1000 ./docker-data ./music`。
- 映射 `8080` 端口，并通过 `MUSICBOT_WEBLISTENADDR=:8080` 开启 Web/API 监听。
- 挂载 `./music` 到容器内 `/music` 作为音乐库（`MUSICBOT_LIBRARYDIR=/music`）。
- 文件末尾附有注释掉的 Navidrome 服务，只读共享同一个 `/music`，按需取消注释即可。

#### 方式 C：裸机编译运行

```bash
# 1. 克隆代码并编译
git clone https://github.com/liuran001/MusicBot-Go.git
cd MusicNest
go build -o MusicNest

# 2. 准备配置并运行
cp config_example.ini config.ini
# 编辑 config.ini
./MusicNest -c config.ini
```

---

### 3. 配置说明

复制 `config_example.ini` 为 `config.ini`，核心配置项如下：

```ini
BOT_TOKEN = YOUR_BOT_TOKEN        # 启用 Telegram 时必填，从 @BotFather 获取；仅 Web/API 模式可留空
BotAdmin  = 123456789             # 管理员 Telegram 账号 ID（多个用英文逗号分隔）
EnableRecognize = true            # 是否启用听歌识曲功能（不需要可设为 false）
```

各平台凭据在 `[plugins.<平台名>]` 节点下按需配置，例如：

```ini
[plugins.netease]
music_u = YOUR_MUSIC_U_COOKIE     # 网易云无损音质凭证

[plugins.qqmusic]
cookie = YOUR_QQMUSIC_COOKIE      # QQ 音乐高音质 / Hi-Res 凭证

[plugins.applemusic]
media_user_token = YOUR_TOKEN     # Apple Music Web 凭证（AAC 256k 即开即用）

[plugins.spotify]
sp_dc    = YOUR_SP_DC_COOKIE      # Spotify 账号 Cookie
wvd_path = /path/to/device.wvd    # Widevine L3 设备私钥文件路径
```

#### 仅 Web/API 模式（不使用 Telegram）

Telegram 是可选的：`BOT_TOKEN` 留空（或保留模板占位值 `YOUR_BOT_TOKEN`）并设置 `WebListenAddr` 时，程序只运行 Web/API，不创建任何 Telegram 连接。两者都未配置时启动会报错。首次启动未找到配置文件时，如果已通过环境变量设置了 `MUSICBOT_WEBLISTENADDR`，程序会生成默认配置后直接继续启动。

#### MusicNest 新增配置项

下列配置项均可写在 `config.ini` 顶层，也可用环境变量 `MUSICBOT_<KEY 全大写>` 覆盖；**环境变量优先于配置文件**，设置为空字符串可清空文件中的值。

| 配置项 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `WebListenAddr` | `MUSICBOT_WEBLISTENADDR` | 空（关闭） | Web/API 监听地址，`host:port` 格式，如 `:8080`；设置后 `BOT_TOKEN` 可选 |
| `AdminPasswordHash` | `MUSICBOT_ADMINPASSWORDHASH` | 空 | 管理员密码的 bcrypt 哈希，不要填明文 |
| `ListenerPassword` | `MUSICBOT_LISTENERPASSWORD` | 空 | 听众登录密码 |
| `WebAuthMode` | `MUSICBOT_WEBAUTHMODE` | `all` | `all` 打开页面就要登录；`admin` 搜索、播放、下载免登录，只有管理要密码（只建议局域网） |
| `WebTrustedProxies` | `MUSICBOT_WEBTRUSTEDPROXIES` | 空 | 可信反向代理 / 隧道地址（IP 或 CIDR，逗号分隔）。只有来自这些地址的请求才读 `CF-Connecting-IP` / `X-Forwarded-For` 作为真实 IP，用于登录限速和审计 |
| `AIProvider` | `MUSICBOT_AIPROVIDER` | `off` | AI 电台接口：`off` / `openai`（任何 OpenAI 兼容接口）/ `anthropic` |
| `AIBaseURL` | `MUSICBOT_AIBASEURL` | 空 | 接口地址；`openai` 默认 `https://api.openai.com/v1`，`anthropic` 留空为官方地址 |
| `AIAPIKey` | `MUSICBOT_AIAPIKEY` | 空 | API Key，也可在「管理 › AI 电台」填写 |
| `AIModel` | `MUSICBOT_AIMODEL` | 空 | 模型名；`openai` 必填，`anthropic` 留空默认 `claude-opus-5-5` |
| `AIProxy` | `MUSICBOT_AIPROXY` | 空 | 留空跟随全局 API 代理；`direct` 直连；或代理 URL |
| `ListenerAPIKey` | `MUSICBOT_LISTENERAPIKEY` | 空 | 听众 API Key，只能访问听众接口 |
| `OnlinePlayQuality` | `MUSICBOT_ONLINEPLAYQUALITY` | `high` | 在线播放音质：`standard` / `high` / `lossless` / `hires` |
| `WebDefaultQuality` | `MUSICBOT_WEBDEFAULTQUALITY` | `lossless` | Web 端下载入库的默认音质，取值同上 |
| `LibraryDir` | `MUSICBOT_LIBRARYDIR` | `./music` | 音乐库目录；**不能位于 `CacheDir` 之内**（缓存清理会删除整个 `CacheDir`），否则启动失败 |
| `LibraryWriteLRC` | `MUSICBOT_LIBRARYWRITELRC` | `true` | 入库时是否写 `.lrc` 歌词文件 |
| `LibraryLRCTranslation` | `MUSICBOT_LIBRARYLRCTRANSLATION` | `false` | `.lrc` 是否合并翻译歌词 |
| `LibraryConcurrency` | `MUSICBOT_LIBRARYCONCURRENCY` | `2` | 入库下载任务并发数，必须大于 0 |
| `DefaultPlatform` | `MUSICBOT_DEFAULTPLATFORM` | `netease` | 默认搜索/解析平台。网易云未登录时搜索不可用，NAS 部署建议设 `kuwo`；环境变量为空时忽略（不会清空文件值） |
| `SearchFallbackPlatform` | `MUSICBOT_SEARCHFALLBACKPLATFORM` | `netease` | 默认平台搜不到时的回退平台，同上 |

> 注：旧有配置项仍沿用 `MUSIC163BOT_<KEY>` 环境变量（仅在配置文件未设置该项时生效）。

> **提示**：
> - 完整配置字段（并发度、缓存周期、限流阈值、网络代理等）请参阅 `config_example.ini` 中的详细注释。
> - 若需要启用 Apple Music 的 Hi-Res / Dolby Atmos 无损规格，可在 `docker-compose.yml` 中启动 `wrapper` 服务，并将配置中的 `wrapper_host` 指向该服务（普通 AAC 256k 音质无需外部 wrapper，内置原生解密）。

---

### 4. Web / API

设置 `WebListenAddr`（Docker 里 `MUSICBOT_WEBLISTENADDR=:8080`）后启用。完整接口契约见 [`docs/api.md`](docs/api.md)，下面只讲上手。

#### 登录与权限

两级权限：**listener**（搜索、播放、下载、音乐库、歌单）和 **admin**（另含平台账号、设置、审计日志）。

1. 生成管理员密码哈希（从标准输入读，不进 shell 历史）：

   ```bash
   ./MusicNest -hash-password
   ```

   Docker：`docker run --rm -i ghcr.io/riowang88/musicnest -hash-password`（镜像 ENTRYPOINT 就是 `/app/MusicNest`），或对运行中的容器 `docker exec -i musicnest /app/MusicNest -hash-password`。把输出填到 `AdminPasswordHash`（或 `MUSICBOT_ADMINPASSWORDHASH`）。之后可以在「管理 › 设置」里直接改密码；但哈希若写在环境变量里，网页修改会被拒绝（环境变量优先于配置文件），要在网页改就把哈希放进配置文件。
2. 可选：`ListenerPassword` 给家人用的听众密码；`ListenerAPIKey` 给音箱、快捷指令、脚本用（建议 32 位以上随机串，例如 `openssl rand -hex 24`）。
3. 浏览器登录：`POST /api/auth/login {"password": "..."}`，得到 HttpOnly 会话 Cookie 和 `csrf_token`；之后改状态的请求带 `X-CSRF-Token`。

#### API Key 用法

```bash
curl -H "X-API-Key: $KEY" "http://nas:8080/api/search?q=晴天&platform=kuwo"
curl -X POST -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"query":"https://www.kuwo.cn/play_detail/24610258","quality":"high"}' http://nas:8080/api/downloads
curl -N -H "X-API-Key: $KEY" http://nas:8080/api/events     # SSE，下载进度实时推送
```

- 也可用 `Authorization: Bearer $KEY`。API Key **永远只有 listener 权限**，访问 `/api/admin/*` 返回 403。
- 播放类地址（`/api/play/...`、`/api/quick`、`/api/library/tracks/{id}/stream|cover`）还接受 `?key=$KEY`，因为 `<audio>`、音箱无法加请求头。key 会出现在访问日志和音箱的请求里，只在局域网用；放到公网时务必走 HTTPS 反代并换一个只给音箱用的 key。
- 反代（nginx、群晖反代）后面使用 SSE 时，服务端已发 `X-Accel-Buffering: no`；若仍有延迟，在反代里关闭响应缓冲并把读超时调到 60 秒以上（服务端每 25 秒发一次心跳）。

#### 音乐库与歌单

- 下载落到 `LibraryDir/<专辑艺人>/<专辑>/NN 标题.ext`，带 `cover.jpg` 和 `.lrc`；`/api/library/tracks` 列出、`/stream` 支持拖动（Range）。
- `/api/play/{platform}/{id}` 对已入库的歌直接放本地文件，否则在线播放（直链 302 或 NAS 代理）。
- 歌单：`POST /api/playlists/import {"url": "歌单或专辑链接"}` 导入 → `POST /api/playlists/{id}/download` 整单下载 → `POST /api/playlists/{id}/export` 写出 `LibraryDir/Playlists/<歌单名>.m3u8`（路径相对歌单文件，如 `../艺人/专辑/01 标题.mp3`，Navidrome 等可直接识别）。导入拉不全时响应里 `incomplete: true`，此时同步（sync）不会删除条目。

#### 小爱音箱 / 快捷指令：`/api/quick`

```
http://nas:8080/api/quick?q=十年%20陈奕迅&key=$KEY              # 302 到可直接播放的音频地址
http://nas:8080/api/quick?q=十年%20陈奕迅&format=json&key=$KEY  # 返回 {"url": "...", "track": ...}
http://nas:8080/api/quick?q=十年%20陈奕迅&action=download&key=$KEY  # 加入下载队列
```

`action=play` 的取歌顺序：音乐库里标题/艺人都命中的曲目（瞬时）→ 平台解析结果 → 若该结果不能在线播放（付费、下架、DRM），换第一个真能拿到播放地址的搜索结果。可加 `platform=kuwo` 限定平台、`quality=` 指定音质。

**已验证**（2026-11-29，本机无 `BOT_TOKEN` 实跑）：

- `curl -L` 跟随 `/api/quick` 的 302 不带任何请求头即可拉到音频：库内曲目走本地文件（`206 audio/mpeg`），未入库曲目走 NAS 代理（酷我）。
- 在线关键词取歌实测 9–22 秒（要逐个确认搜索结果能否播放；周杰伦这类全平台付费的歌会落到翻唱版）；库内命中不到 1 秒。所以**常听的歌先下载入库**，音箱体验最好。

**未验证**（没有小爱设备和 xiaomusic 实例，以下是对接思路，不是实测结论）：

- 推荐与 [xiaomusic](https://github.com/hanxi/xiaomusic) 共用音乐目录：把同一个宿主机目录同时挂到 MusicNest 的 `/music` 和 xiaomusic 的 `/app/music`（xiaomusic README 给出的容器内路径），xiaomusic 扫描本地文件即可点播已下载的歌。是否自动重新扫描新文件，其文档未写明，可能需要在 xiaomusic 里手动刷新。
- xiaomusic 的歌单是"网络歌单" JSON（`[{"name": ..., "musics": [{"name": ..., "url": ...}]}]`），文档未提到读取 `.m3u8`；理论上可把 `/api/quick?...&key=` 或 `/api/library/tracks/{id}/stream?key=` 当作 `url` 填进去，未实测。
- xiaomusic 仓库已于 2026-06 归档、不再维护，接入前请自行评估。
- 苹果快捷指令：用"获取 URL 内容"请求 `format=json` 拿到 `url` 再播放，或直接把 302 地址交给播放动作；同样未在真机上验证。

---

### 5. 常用交互命令

**通用命令**：
- `/music <链接/关键词>`：下载单曲或指定搜索词音乐（直接发送平台链接亦可自动解析）。
- `/search <关键词>`：在默认或指定平台中搜索并呈现选择列表。
- `/lyric <链接>`：提取并返回指定歌曲歌词。
- `/recognize`：引用回复一条语音或音频消息执行听歌识曲。
- `/fav`：收藏当前歌曲或管理个人收藏列表。
- `/settings`：配置个人或群组的默认首选平台、音质偏好与歌词格式。
- `/queue`：查看当前等待下载、转码与发送的任务队列。
- `/cancel`：取消当前正在为自己处理中的下载或发送任务。
- `/status`：查看系统负载、统计数据及各平台账号连通状态。

**管理员命令**（仅 `BotAdmin` 授权用户可用）：
- `/login <平台> cookie <cookie>`：动态导入并持久化更新指定平台的 Cookie。
- `/login kugou qr`：扫码登录酷狗概念版。
- `/login <平台> check`：检查各平台账号登录与凭证有效状态。
- `/login <平台> renew`：手动续期平台会话。
- `/login <平台> auto on|off|status`：设置平台自动续期开关。
- `/login applemusic lang [语言]`：查看或设置 Apple Music 回退语言。
- `/reload`：平滑重载配置文件与动态脚本插件。
- `/rmcache <平台|all>`：清理 Telegram File ID 缓存。
- `/wl add|del|list <chatID>`：白名单使用权限管理（需启用 `EnableWhitelist`）。

---

## 开发说明

MusicNest 提供了高度解耦的插件体系，开发者可以方便地添加新平台支持或扩展解析功能：

### 1. 动态脚本插件（免编译）
适用于轻量扩展、第三方解析接入或快速实验：
- 编写脚本文件放置于 `plugins/scripts/<插件名>/` 目录下。
- 在 `config.ini` 中追加 `[plugins.<插件名>]` 配置段。
- 发送管理员指令 `/reload` 即可实时热加载生效，无需停止或重新编译主程序。
- 脚本接口规范与最小示例请参阅 [`plugins/scripts/README.md`](plugins/scripts/README.md)。

### 2. 静态核心插件（原生 Go）
适用于高性能、具备复杂鉴权或原生音视频流处理的平台：
- 在 `plugins/` 下新建模块，实现 `platform.Platform` 接口并调用注册方法注册至核心引擎。
- 支持完整参与生命周期管理、配置映射、会话持久化与状态检测。
- 详细接口定义与适配指引请参阅 [`plugins/README.md`](plugins/README.md)。

### 3. 架构设计与深入开发
- 项目整体架构、并发模型、队列与缓存分层机制请参阅 [`ARCHITECTURE.md`](ARCHITECTURE.md)。
