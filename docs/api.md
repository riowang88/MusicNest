# MusicNest HTTP API

本文是 MusicNest Web/API（`bot/web`）的接口契约，前端（`web/`）、小爱音箱、快捷指令都按本文对接。

- **状态列**：`3a` = 已在 Phase 3a 实现；`3b` = 计划在 Phase 3b 实现（依赖 `bot/library`），形状已定，实现时如需调整会同步改本文。
- 服务只在设置了 `WebListenAddr`（或 `MUSICBOT_WEBLISTENADDR`）时启动，例如 `:8080`。
- 所有接口前缀 `/api`。请求、响应体都是 `application/json; charset=utf-8`，除非另有说明（音频流、SSE、m3u8）。
- 字段名一律 snake_case；时间是 RFC 3339 UTC 字符串；时长单位毫秒（`duration_ms`）。

## 1. 权限模型

三个级别，高级别包含低级别：

| 级别 | 如何获得 | 能访问 |
|---|---|---|
| `public` | 无需凭据 | `/api/health`、`/api/auth/login` |
| `listener` | listener 会话（`ListenerPassword` 登录），或 API Key，或 admin 会话 | 搜索、解析、播放、下载、音乐库、歌单 |
| `admin` | 只有 admin 会话（`AdminPasswordHash` 登录） | `/api/admin/*`：平台账号、设置、审计日志 |

规则：

- **API Key 永远只有 listener 权限**。带 API Key 访问 admin 接口返回 `403 forbidden`，即使同时带了别的凭据也一样（请求里出现 API Key 就按 API Key 鉴权）。
- listener 会话访问 admin 接口返回 `403 forbidden`；无凭据访问非 public 接口返回 `401 unauthorized`。
- `AdminPasswordHash` 为空时 admin 登录被禁用；`ListenerPassword` 为空时 listener 密码登录被禁用；`ListenerAPIKey` 为空时 API Key 鉴权被禁用。
- 生成 `AdminPasswordHash`：`./MusicNest -hash-password`，从标准输入读入密码（不经命令行参数，避免进 shell 历史），打印 bcrypt 哈希。

### 1.1 会话 Cookie

- 登录成功设置 `mn_session`：`HttpOnly`、`SameSite=Lax`、`Path=/`；请求经 TLS 或带 `X-Forwarded-Proto: https` 时加 `Secure`。
- 服务端只保存 token 的 SHA-256；token 本身只出现在 Cookie 里。
- 有效期：admin 12 小时，listener 30 天（固定期限，不滑动）。过期后需重新登录。

### 1.2 CSRF

- 用会话 Cookie 鉴权时，所有改状态的请求（`POST` `PUT` `PATCH` `DELETE`）必须带请求头 `X-CSRF-Token: <csrf_token>`，值来自登录响应或 `GET /api/auth/me`。缺失或不匹配返回 `403 csrf_failed`。
- 带 `Origin` 头且与 `Host` 不一致的改状态请求同样返回 `403 csrf_failed`。
- API Key 请求不需要 CSRF（没有浏览器自动携带的凭据）。
- `POST /api/auth/login` 不需要 CSRF（还没有会话）。

### 1.3 API Key

- 请求头 `X-API-Key: <key>` 或 `Authorization: Bearer <key>`。
- 播放类 GET 接口（`/api/play/...`、`/api/quick`、`/api/library/tracks/{id}/stream`）额外接受查询参数 `?key=<key>`，因为 `<audio src>`、小爱音箱、快捷指令无法加请求头。注意它会出现在访问日志里，只在局域网使用。

### 1.4 登录限速

- 按客户端 IP（`RemoteAddr`，不信任 `X-Forwarded-For`）计数：15 分钟内失败 5 次后，该 IP 的登录请求在窗口结束前一律返回 `429 rate_limited`，带 `Retry-After`（秒）。成功登录清零该 IP 的计数。
- 放在反向代理后时所有客户端共用代理 IP 的计数，限速会更严，这是有意的保守行为。

### 1.5 审计

以下 admin 动作写入审计表 `web_audit_logs`，可用 `GET /api/admin/audit` 查看：admin 登录成功/失败、登出、导入平台 cookie、检查 cookie、修改设置。审计详情不含 cookie、密码等明文。

## 2. 错误格式

所有非 2xx/3xx 响应：

```json
{ "error": { "code": "unauthorized", "message": "login required" } }
```

| HTTP | code | 含义 |
|---|---|---|
| 400 | `bad_request` | 参数缺失或格式错误 |
| 401 | `unauthorized` | 未登录 / 凭据无效 |
| 401 | `invalid_credentials` | 登录密码错误 |
| 403 | `forbidden` | 权限不足（listener 访问 admin、API Key 访问 admin） |
| 403 | `csrf_failed` | CSRF token 缺失/不匹配，或跨站 Origin |
| 404 | `not_found` | 平台、曲目或资源不存在 |
| 409 | `drm_download_required` | Widevine 源（Apple Music、Spotify）不能在线播放，需先下载 |
| 409 | `download_required` | 源只能经自定义下载器（解密/拼接）获取，不能在线播放，需先下载 |
| 409 | `setting_env_locked` | 该设置被 `MUSICBOT_*` 环境变量覆盖，改配置文件无效 |
| 409 | `not_supported` | 平台不支持该操作（如不支持导入 cookie） |
| 429 | `rate_limited` | 登录失败过多 |
| 502 | `upstream_error` | 平台接口或 CDN 出错 |
| 503 | `login_disabled` | 对应密码未配置 |
| 500 | `internal` | 服务器内部错误 |

平台错误映射：`platform.ErrNotFound` → 404 `not_found`；`ErrUnavailable` → 404 `unavailable`；`ErrAuthRequired` → 409 `platform_auth_required`；`ErrRateLimited` → 429 `platform_rate_limited`；`ErrInvalidQuality` → 409 `quality_unavailable`；`ErrUnsupported` → 409 `not_supported`；其余 → 502 `upstream_error`。

## 3. 公共数据结构

### Track

```json
{
  "platform": "netease",
  "id": "1824020871",
  "title": "Song",
  "artists": [{ "id": "12345", "name": "Artist" }],
  "album": { "id": "678", "title": "Album" },
  "duration_ms": 215000,
  "cover_url": "https://...",
  "url": "https://music.163.com/song?id=1824020871",
  "year": 2021,
  "track_number": 3,
  "disc_number": 1,
  "isrc": "CNxxx"
}
```

`album`、`year`、`track_number`、`disc_number`、`isrc`、`cover_url`、`url` 可能缺省。

### Quality

字符串：`standard` | `high` | `lossless` | `hires`。

---

## 4. 接口一览

| 状态 | 方法 | 路径 | 级别 |
|---|---|---|---|
| 3a | GET | `/api/health` | public |
| 3a | POST | `/api/auth/login` | public |
| 3a | POST | `/api/auth/logout` | listener（会话） |
| 3a | GET | `/api/auth/me` | listener |
| 3a | GET | `/api/platforms` | listener |
| 3a | GET | `/api/search` | listener |
| 3a | GET | `/api/resolve` | listener |
| 3a | GET | `/api/tracks/{platform}/{id}` | listener |
| 3a | GET | `/api/play/{platform}/{id}` | listener |
| 3b | GET | `/api/quick` | listener |
| 3b | POST | `/api/downloads` | listener |
| 3b | GET | `/api/downloads` | listener |
| 3b | GET | `/api/downloads/{id}` | listener |
| 3b | DELETE | `/api/downloads/{id}` | listener |
| 3b | POST | `/api/downloads/{id}/retry` | listener |
| 3b | GET | `/api/events` (SSE) | listener |
| 3b | GET | `/api/library/tracks` | listener |
| 3b | GET | `/api/library/tracks/{id}` | listener |
| 3b | GET | `/api/library/tracks/{id}/stream` | listener |
| 3b | GET | `/api/library/tracks/{id}/cover` | listener |
| 3b | GET | `/api/library/tracks/{id}/lyrics` | listener |
| 3b | DELETE | `/api/library/tracks/{id}` | admin |
| 3b | GET/POST | `/api/playlists` | listener |
| 3b | GET/PATCH/DELETE | `/api/playlists/{id}` | listener |
| 3b | POST | `/api/playlists/{id}/items` | listener |
| 3b | DELETE | `/api/playlists/{id}/items/{item_id}` | listener |
| 3b | PUT | `/api/playlists/{id}/items/order` | listener |
| 3b | POST | `/api/playlists/import` | listener |
| 3b | POST | `/api/playlists/{id}/sync` | listener |
| 3b | POST | `/api/playlists/{id}/download` | listener |
| 3b | GET | `/api/playlists/{id}/m3u8` | listener |
| 3b | POST | `/api/playlists/{id}/export` | listener |
| 3a | GET | `/api/admin/accounts` | admin |
| 3a | POST | `/api/admin/accounts/{platform}/cookie` | admin |
| 3a | POST | `/api/admin/accounts/{platform}/check` | admin |
| 3a | GET | `/api/admin/settings` | admin |
| 3a | PATCH | `/api/admin/settings` | admin |
| 3a | GET | `/api/admin/audit` | admin |

---

## 5. 认证 `3a`

### `GET /api/health` — public

```json
{ "ok": true, "version": "v1.2.3", "telegram": false }
```

### `POST /api/auth/login` — public

请求：

```json
{ "password": "..." }
```

服务端先用 bcrypt 比对 `AdminPasswordHash`，不匹配再比对 `ListenerPassword`（常量时间比较）。两者都未配置 → `503 login_disabled`。

响应 `200`，并设置 `mn_session` Cookie：

```json
{ "role": "admin", "csrf_token": "b64url...", "expires_at": "2026-11-30T00:00:00Z" }
```

失败 → `401 invalid_credentials`；限速 → `429 rate_limited`。

### `POST /api/auth/logout` — 会话 + CSRF

删除服务端会话并清除 Cookie。响应 `204`。

### `GET /api/auth/me` — listener

```json
{ "role": "listener", "auth": "session", "csrf_token": "b64url...", "expires_at": "..." }
```

`auth` 为 `session` 或 `api_key`；API Key 鉴权时没有 `csrf_token` / `expires_at`。未登录 → `401`。

---

## 6. 搜索与解析 `3a`

### `GET /api/platforms` — listener

```json
{
  "platforms": [
    { "name": "netease", "display_name": "网易云音乐", "emoji": "🎵",
      "search": true, "download": true, "lyrics": true,
      "online_play": "direct_or_proxy" }
  ],
  "default_platform": "netease"
}
```

`online_play`：`direct_or_proxy`（可在线播放）| `download_required`（Apple Music / Spotify 等 Widevine 源）。

### `GET /api/search?q=&platform=&limit=` — listener

- `q` 必填。
- `platform` 可选，逗号分隔的平台名或别名；缺省时并发搜索所有支持搜索的平台。
- `limit` 每个平台的结果数，默认 20，上限 50。
- 每个平台单独 8 秒超时，单个平台失败不影响其它平台。

```json
{
  "query": "晴天",
  "results": [
    { "platform": "netease", "tracks": [ Track, ... ] },
    { "platform": "kuwo", "tracks": [], "error": { "code": "upstream_error", "message": "..." } }
  ]
}
```

`results` 顺序：默认平台、回退平台、其余按名称排序。

### `GET /api/resolve?q=` — listener

把链接、"平台 ID"、或关键词解析成一首曲目（`pipeline.Resolver.ResolveQuery`）。歌单链接不解析（返回 `404 not_found`，歌单走 `/api/playlists/import`）。

```json
{ "platform": "netease", "track_id": "1824020871", "track": Track }
```

`track` 取元数据失败时为 `null`（解析本身成功）。

### `GET /api/tracks/{platform}/{id}` — listener

```json
{ "track": Track }
```

`{id}` 可以含 `/`（路径剩余部分都算 ID）。

---

## 7. 在线播放 `3a`（库内命中为 3b）

### `GET /api/play/{platform}/{id}?quality=&proxy=1` — listener（可用 `?key=`）

- `quality` 缺省用 `OnlinePlayQuality`（默认 `high`）。
- 决策顺序：
  1. *(3b)* 该曲目已在音乐库 → 本地文件，等价于 `/api/library/tracks/{id}/stream`。
  2. 平台为 Widevine 源（`applemusic`、`spotify`）→ `409 drm_download_required`。
  3. 平台返回的下载信息需要自定义下载器（解密/拼接，如汽水音乐）→ `409 download_required`。
  4. 无特殊请求头、无强制分片、未带 `proxy=1` → **`302`**，`Location` 为官方 CDN 直链，`Cache-Control: no-store`。
  5. 否则 **NAS 代理**：服务端带上平台要求的请求头（Referer、User-Agent 等）请求 CDN，透传客户端 `Range`，返回 `200` 或 `206`，透传 `Content-Type`、`Content-Length`、`Content-Range`、`Accept-Ranges`。要求有界分片的源（YouTube Music）由服务端拆成多个有界请求拼接返回。
- 响应头 `X-MusicNest-Play-Mode: direct | proxy` 标明走了哪条路。
- 前端约定：直链播放失败（`<audio>` error）时自动用 `?proxy=1` 重试一次。
- 409 响应体额外带 `platform`、`track_id`，前端据此提示"先下载"并可直接调 `POST /api/downloads`。

```json
{ "error": { "code": "drm_download_required", "message": "applemusic streams are DRM-protected; download the track to the library first" },
  "platform": "applemusic", "track_id": "123" }
```

### `GET /api/quick?q=&action=play|download&quality=` — listener（可用 `?key=`）`3b`

给小爱音箱 / 快捷指令用的一步接口。

- `action=play`（默认）：解析 `q` → `302` 到 `/api/play/{platform}/{id}?key=...`（若用会话鉴权则不带 key）。
- `action=download`：解析 `q` → 建下载任务，返回 `202` + DownloadJob。
- 解析失败 → `404 not_found`。

---

## 8. 下载任务 `3b`

### DownloadJob

```json
{
  "id": "j_01H...",
  "platform": "netease",
  "track_id": "1824020871",
  "quality": "lossless",
  "status": "queued",
  "progress": { "written": 1048576, "total": 31457280 },
  "title": "Song",
  "artist": "Artist",
  "album": "Album",
  "library_track_id": null,
  "error": null,
  "created_at": "...",
  "updated_at": "..."
}
```

`status`：`queued` | `running` | `done` | `failed` | `canceled` | `skipped`（库里已有不低于请求音质的同一曲目）。`error` 失败时为 `{ "code", "message" }`。

### `POST /api/downloads` — listener + CSRF

```json
{ "platform": "netease", "track_id": "1824020871", "quality": "lossless" }
```

或 `{ "query": "链接或关键词", "quality": "..." }`。`quality` 缺省用 `WebDefaultQuality`。响应 `202` + DownloadJob。

### `GET /api/downloads?status=&limit=&before=` — listener

```json
{ "jobs": [ DownloadJob, ... ], "next_before": "j_..." }
```

### `GET /api/downloads/{id}` — listener → DownloadJob

### `DELETE /api/downloads/{id}` — listener + CSRF

取消排队或运行中的任务，响应 `204`。已完成的任务从列表中移除，不删文件。

### `POST /api/downloads/{id}/retry` — listener + CSRF → `202` + DownloadJob

---

## 9. 事件流 SSE `3b`

### `GET /api/events` — listener

`Content-Type: text/event-stream`。每 25 秒发一条注释行 `: ping` 保活。支持 `Last-Event-ID` 断线续传（服务端保留最近 256 条）。

```
id: 42
event: job
data: {"type":"job.progress","job":{...DownloadJob...}}

id: 43
event: library
data: {"type":"library.added","track":{...LibraryTrack...}}
```

| event | data.type | 说明 |
|---|---|---|
| `job` | `job.queued` `job.started` `job.progress` `job.done` `job.failed` `job.canceled` | 下载任务状态变化；`job.progress` 最多每 500ms 一条 |
| `library` | `library.added` `library.updated` `library.removed` | 音乐库变化 |
| `playlist` | `playlist.updated` | 歌单同步/下载进度 |

---

## 10. 音乐库 `3b`

### LibraryTrack

```json
{
  "id": 123,
  "platform": "netease",
  "track_id": "1824020871",
  "title": "Song",
  "artist": "Artist",
  "album_artist": "Artist",
  "album": "Album",
  "year": 2021,
  "track_number": 3,
  "disc_number": 1,
  "duration_ms": 215000,
  "quality": "lossless",
  "format": "flac",
  "size": 31457280,
  "path": "Artist/Album/03 Song.flac",
  "has_lyrics": true,
  "has_cover": true,
  "added_at": "..."
}
```

`path` 相对 `LibraryDir`。

### `GET /api/library/tracks?q=&artist=&album=&sort=added|title|artist&limit=&offset=` — listener

```json
{ "tracks": [ LibraryTrack, ... ], "total": 1024 }
```

### `GET /api/library/tracks/{id}` — listener → LibraryTrack

### `GET /api/library/tracks/{id}/stream` — listener（可用 `?key=`）

音频文件，支持 `Range`（`200` / `206` / `416`），`Content-Type` 按扩展名，带 `ETag`、`Last-Modified`。

### `GET /api/library/tracks/{id}/cover` — listener

`image/jpeg`（或 png），无封面 → `404`。支持 `If-None-Match`。

### `GET /api/library/tracks/{id}/lyrics?format=lrc|json` — listener

- `lrc`（默认）：`text/plain; charset=utf-8`，同名 `.lrc` 内容。
- `json`：`{ "lines": [ { "time_ms": 1234, "text": "...", "translation": "..." } ] }`。
- 无歌词 → `404`。

### `DELETE /api/library/tracks/{id}?delete_file=true` — admin + CSRF → `204`

---

## 11. 歌单 `3b`

本地歌单，条目不要求已下载。

### Playlist / PlaylistItem

```json
{
  "id": 7,
  "name": "通勤",
  "description": "",
  "source": { "platform": "netease", "playlist_id": "123", "url": "https://..." },
  "item_count": 42,
  "downloaded_count": 30,
  "created_at": "...",
  "updated_at": "...",
  "synced_at": "..."
}
```

```json
{
  "id": 501,
  "position": 0,
  "platform": "netease",
  "track_id": "1824020871",
  "track": Track,
  "library_track_id": 123
}
```

`source` 为 `null` 表示纯本地歌单（不可 sync）；`library_track_id` 为 `null` 表示未下载。

### `GET /api/playlists` — listener → `{ "playlists": [ Playlist, ... ] }`

### `POST /api/playlists` — listener + CSRF

`{ "name": "...", "description": "" }` → `201` + Playlist。

### `GET /api/playlists/{id}` — listener → `{ "playlist": Playlist, "items": [ PlaylistItem, ... ] }`

### `PATCH /api/playlists/{id}` — listener + CSRF

`{ "name"?, "description"? }` → Playlist。

### `DELETE /api/playlists/{id}` — listener + CSRF → `204`（不删已下载文件）

### `POST /api/playlists/{id}/items` — listener + CSRF

`{ "items": [ { "platform": "netease", "track_id": "..." } ], "position": null }` → `{ "items": [ PlaylistItem, ... ] }`。`position` 为 `null` 追加到末尾。

### `DELETE /api/playlists/{id}/items/{item_id}` — listener + CSRF → `204`

### `PUT /api/playlists/{id}/items/order` — listener + CSRF

`{ "item_ids": [503, 501, 502] }`（必须是该歌单全部条目的一个排列）→ `204`。

### `POST /api/playlists/import` — listener + CSRF

`{ "url": "平台歌单或专辑链接", "name": null }` → `201` + `{ "playlist": Playlist, "items": [...] }`。

### `POST /api/playlists/{id}/sync` — listener + CSRF

按 `source` 重新拉取，新增追加、源中已删除的条目移除（本地手动添加的保留）。→ `{ "added": 3, "removed": 1, "playlist": Playlist }`。

### `POST /api/playlists/{id}/download` — listener + CSRF

`{ "quality": "lossless" }` → `202` + `{ "jobs": [ DownloadJob, ... ], "skipped": 30 }`。

### `GET /api/playlists/{id}/m3u8` — listener

`audio/x-mpegurl; charset=utf-8`，只含已下载条目，路径相对 `LibraryDir/Playlists/`（即 `../Artist/Album/NN Title.ext`）。

### `POST /api/playlists/{id}/export` — listener + CSRF

把上面的 m3u8 写到 `LibraryDir/Playlists/<name>.m3u8`（供 Navidrome / xiaomusic 读取）→ `{ "path": "Playlists/通勤.m3u8", "entries": 30, "missing": 12 }`。

---

## 12. 管理：平台账号 `3a`

### `GET /api/admin/accounts` — admin

```json
{
  "accounts": [
    {
      "platform": "netease",
      "display_name": "网易云音乐",
      "status": {
        "logged_in": true, "user_id": "123", "nickname": "rio",
        "summary": "VIP", "auth_mode": "cookie", "session_source": "config",
        "expires_at": null
      },
      "status_error": null,
      "credentials": [
        { "key": "music_u", "configured": true, "masked": "••••a1b2", "length": 312 }
      ],
      "can_import_cookie": true,
      "can_check_cookie": true,
      "supported_logins": ["cookie", "qr"]
    }
  ]
}
```

- **cookie、token 等凭据永不明文返回**。`credentials` 只列配置文件里看起来是凭据的键（名字含 `cookie`、`token`、`music_u`、`sp_dc`、`key`、`secret`、`password`），`masked` 在长度 ≥ 16 时为 `••••` + 末 4 位，否则只有 `••••`；示例占位值（`YOUR_...`）算未配置。
- `status` 来自平台的 `AccountStatus`，不支持的平台为 `null`；查询失败写在 `status_error`。

### `POST /api/admin/accounts/{platform}/cookie` — admin + CSRF

```json
{ "cookie": "MUSIC_U=...; __csrf=..." }
```

调用平台的 cookie 导入（同 Telegram `/login <platform> cookie`），会持久化到配置文件。响应：

```json
{ "updated": true, "message": "...", "account": { ...同上单条... } }
```

平台不支持 → `409 not_supported`。响应和审计都不含 cookie 原文。

### `POST /api/admin/accounts/{platform}/check` — admin + CSRF

```json
{ "ok": true, "message": "cookie valid" }
```

---

## 13. 管理：设置 `3a`

### `GET /api/admin/settings` — admin

```json
{
  "values": {
    "DefaultPlatform": "netease",
    "SearchFallbackPlatform": "netease",
    "OnlinePlayQuality": "high",
    "WebDefaultQuality": "lossless",
    "LibraryWriteLRC": true,
    "LibraryLRCTranslation": false,
    "LibraryConcurrency": 2
  },
  "meta": {
    "OnlinePlayQuality": { "type": "enum", "options": ["standard","high","lossless","hires"], "env_locked": false, "restart_required": false },
    "LibraryConcurrency": { "type": "int", "min": 1, "max": 16, "env_locked": false, "restart_required": true }
  },
  "readonly": {
    "web_listen_addr": ":8080",
    "library_dir": "./music",
    "telegram_enabled": false,
    "admin_password_set": true,
    "listener_password_set": true,
    "listener_api_key": { "configured": true, "masked": "••••9f3c", "length": 32 }
  }
}
```

只开放上面 `values` 里这一组安全设置。密码、API Key、监听地址、库路径只读（在配置文件或环境变量里改）。

### `PATCH /api/admin/settings` — admin + CSRF

```json
{ "values": { "OnlinePlayQuality": "lossless" } }
```

- 全部校验通过才写入（原子），写回配置文件顶层并立即在内存生效；`restart_required` 的键需重启后完全生效。
- 未知键或非法值 → `400 bad_request`（`message` 指明键名）；被 `MUSICBOT_*` 环境变量覆盖的键 → `409 setting_env_locked`。
- 响应同 `GET`。

---

## 14. 管理：审计日志 `3a`

### `GET /api/admin/audit?limit=50&before=<id>` — admin

```json
{
  "entries": [
    { "id": 12, "created_at": "...", "actor": "admin", "action": "settings.update",
      "target": "OnlinePlayQuality", "detail": "{\"OnlinePlayQuality\":\"lossless\"}",
      "ip": "192.168.1.10", "success": true }
  ],
  "next_before": 11
}
```

`limit` 默认 50、上限 200；按 `id` 倒序。`next_before` 为 `null` 表示没有更早的记录。

`action` 取值：`auth.login`、`auth.login_failed`、`auth.logout`、`account.cookie_import`、`account.cookie_check`、`settings.update`。
