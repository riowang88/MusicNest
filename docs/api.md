# MusicNest HTTP API

本文是 MusicNest Web/API（`bot/web`）的接口契约，前端（`web/`）、小爱音箱、快捷指令都按本文对接。

- **状态列**：`3a` = Phase 3a 实现；`3b` = Phase 3b 实现（依赖 `bot/library`）。两者均已实现，形状以本文为准。
- 音乐库未启用（`LibraryDir` 不可用）时，下载、事件、音乐库、歌单接口一律返回 `503 library_disabled`；`/api/play` 跳过库内命中，`/api/quick?action=download` 返回 503。
- 服务只在设置了 `WebListenAddr`（或 `MUSICBOT_WEBLISTENADDR`）时启动，例如 `:8080`。
- 所有接口前缀 `/api`。请求、响应体都是 `application/json; charset=utf-8`，除非另有说明（音频流、SSE、m3u8）。
- 字段名一律 snake_case；时间是 RFC 3339 UTC 字符串；时长单位毫秒（`duration_ms`）。

## 1. 权限模型

三个级别，高级别包含低级别：

| 级别 | 如何获得 | 能访问 |
|---|---|---|
| `public` | 无需凭据 | `/api/health`、`/api/auth/login` |
| `listener` | listener 会话（`ListenerPassword` 登录），或 API Key，或 admin 会话；`WebAuthMode=admin` 时无凭据也算（匿名） | 搜索、解析、播放、下载、音乐库、歌单 |
| `admin` | 只有 admin 会话（`AdminPasswordHash` 登录） | `/api/admin/*`：平台账号、设置、审计日志 |

规则：

- **API Key 永远只有 listener 权限**。带 API Key 访问 admin 接口返回 `403 forbidden`，即使同时带了别的凭据也一样（请求里出现 API Key 就按 API Key 鉴权）。
- listener 会话访问 admin 接口返回 `403 forbidden`；无凭据访问非 public 接口返回 `401 unauthorized`。
- `AdminPasswordHash` 为空时 admin 登录被禁用；`ListenerPassword` 为空时 listener 密码登录被禁用；`ListenerAPIKey` 为空时 API Key 鉴权被禁用。
- `WebAuthMode`（默认 `all`）：`all` 时上表照旧；`admin` 时无凭据的请求按匿名 listener 处理（`auth: "anonymous"`），过期或无效的会话 Cookie 也降级为匿名，admin 接口对匿名返回 `401 unauthorized`（前端据此跳登录页）。无效的 API Key 仍返回 `401`，不会降级。能访问端口的人都能下载、占用磁盘，只建议局域网使用。可在 `PATCH /api/admin/settings` 修改，立即生效。
- 生成 `AdminPasswordHash`：`./MusicNest -hash-password`，从标准输入读入密码（不经命令行参数，避免进 shell 历史），打印 bcrypt 哈希。

### 1.1 会话 Cookie

- 登录成功设置 `mn_session`：`HttpOnly`、`SameSite=Lax`、`Path=/`；请求经 TLS 或带 `X-Forwarded-Proto: https` 时加 `Secure`。
- 服务端只保存 token 的 SHA-256；token 本身只出现在 Cookie 里。
- 有效期：admin 12 小时，listener 30 天（固定期限，不滑动）。过期后需重新登录。

### 1.2 CSRF

- 用会话 Cookie 鉴权时，所有改状态的请求（`POST` `PUT` `PATCH` `DELETE`）必须带请求头 `X-CSRF-Token: <csrf_token>`，值来自登录响应或 `GET /api/auth/me`。缺失或不匹配返回 `403 csrf_failed`。
- 带 `Origin` 头且与 `Host` 不一致的改状态请求同样返回 `403 csrf_failed`。
- API Key 请求不需要 CSRF（没有浏览器自动携带的凭据）。
- 匿名请求（`WebAuthMode=admin`）改状态时必须带 `X-CSRF-Token: anonymous` 且同源，否则 `403 csrf_failed`。这个值不保密：跨站页面不经 CORS 预检加不了自定义请求头，而服务端从不放行预检。
- `POST /api/auth/login` 不需要 CSRF（还没有会话）。

### 1.3 API Key

- 请求头 `X-API-Key: <key>` 或 `Authorization: Bearer <key>`。
- 播放类 GET 接口（`/api/play/...`、`/api/quick`、`/api/library/tracks/{id}/stream`、`/api/library/tracks/{id}/cover`）额外接受查询参数 `?key=<key>`，因为 `<audio src>`、小爱音箱、快捷指令无法加请求头。注意它会出现在访问日志里，只在局域网使用。

### 1.4 登录限速

- 按客户端 IP 计数。默认取 `RemoteAddr`，不信任转发头；只有直连地址在 `WebTrustedProxies`（IP 或 CIDR，逗号分隔）里时，才依次读 `CF-Connecting-IP`、`X-Forwarded-For`（从右往左第一个不可信的地址）、`X-Real-IP`。15 分钟内失败 5 次后，该 IP 的登录请求在窗口结束前一律返回 `429 rate_limited`，带 `Retry-After`（秒）；响应体顶层同时带 `retry_after_seconds`（整数秒，与头一致）。成功登录清零该 IP 的计数。
- 放在反向代理或 Cloudflare Tunnel 后面却没配 `WebTrustedProxies` 时，所有客户端共用代理 IP 的计数，一人输错 5 次全家都被锁 15 分钟。审计日志里的 IP 用同一套规则。

### 1.5 审计

以下 admin 动作写入审计表 `web_audit_logs`，可用 `GET /api/admin/audit` 查看：admin 登录成功/失败、登出、导入平台 cookie、检查 cookie、扫码登录（生成 / 结果 / 取消）、修改设置、修改管理员密码、删除音乐库曲目。审计详情不含 cookie、密码等明文。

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
| 403 | `forbidden` | 也用于库文件路径越出 `LibraryDir`、指向 `.incoming` 或指向库外的符号链接 |
| 404 | `not_found` | 平台、曲目或资源不存在 |
| 409 | `drm_download_required` | Widevine 源（Apple Music、Spotify）不能在线播放，需先下载 |
| 409 | `download_required` | 源只能经自定义下载器（解密/拼接）获取，不能在线播放，需先下载 |
| 409 | `setting_env_locked` | 该设置被 `MUSICBOT_*` 环境变量覆盖，改配置文件无效 |
| 409 | `not_supported` | 平台不支持该操作（如不支持导入 cookie、平台无歌词、本地歌单无来源可同步） |
| 409 | `job_active` | 重试一个仍在排队/运行的下载任务 |
| 429 | `rate_limited` | 登录失败过多 |
| 502 | `upstream_error` | 平台接口或 CDN 出错 |
| 503 | `login_disabled` | 对应密码未配置 |
| 503 | `library_disabled` | 音乐库未启用（`LibraryDir` 不可用） |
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
| 3a/3b | GET | `/api/play/{platform}/{id}` | listener |
| 3b | GET | `/api/lyrics/{platform}/{id}` | listener |
| 3b | GET | `/api/quick` | listener |
| 3b | POST | `/api/downloads` | listener |
| 3b | GET | `/api/downloads` | listener |
| 3b | GET | `/api/downloads/{id}` | listener |
| 3b | DELETE | `/api/downloads/{id}` | listener |
| 3b | POST | `/api/downloads/{id}/retry` | listener |
| local | GET | `/api/downloads/{id}/file?token=` | listener + 一次性 token |
| 3b | GET | `/api/events` (SSE) | listener |
| 3b | GET | `/api/library/tracks` | listener |
| 3b | GET | `/api/library/tracks/{id}` | listener |
| 3b | GET | `/api/library/tracks/{id}/stream` | listener |
| 3b | GET | `/api/library/tracks/{id}/cover` | listener |
| 3b | GET | `/api/library/tracks/{id}/lyrics` | listener |
| local | GET | `/api/library/tracks/{id}/download` | listener |
| local | GET | `/api/library/zip?album=&artist=` | listener |
| 3b | DELETE | `/api/library/tracks/{id}` | admin |
| 3b | GET | `/api/library/artists` | listener |
| 3b | GET | `/api/library/albums` | listener |
| 3b | GET/POST | `/api/playlists` | listener |
| 3b | GET/PATCH/DELETE | `/api/playlists/{id}` | listener |
| 3b | POST | `/api/playlists/{id}/items` | listener |
| 3b | DELETE | `/api/playlists/{id}/items/{item_id}` | listener |
| 3b | PUT | `/api/playlists/{id}/items/order` | listener |
| 3b | POST | `/api/playlists/import` | listener |
| 3b | POST | `/api/playlists/{id}/sync` | listener |
| 3b | POST | `/api/playlists/{id}/download` | listener |
| 3b | GET | `/api/playlists/{id}/m3u8` | listener |
| local | GET | `/api/playlists/{id}/zip` | listener |
| 3b | POST | `/api/playlists/{id}/export` | listener |
| 3a | GET | `/api/admin/accounts` | admin |
| cache | GET | `/api/admin/accounts/{platform}` | admin |
| net | GET/PUT | `/api/admin/accounts/{platform}/proxy` | admin |
| net | POST | `/api/admin/accounts/{platform}/proxy/test?route=api\|download` | admin |
| net | GET/PUT | `/api/admin/proxy` | admin |
| 3a | POST | `/api/admin/accounts/{platform}/cookie` | admin |
| cookie | POST | `/api/admin/accounts/{platform}/cookie/parse` | admin |
| 3a | POST | `/api/admin/accounts/{platform}/check` | admin |
| qr | POST | `/api/admin/accounts/{platform}/qr` | admin |
| qr | GET | `/api/admin/accounts/{platform}/qr/{session_id}` | admin |
| qr | DELETE | `/api/admin/accounts/{platform}/qr/{session_id}` | admin |
| 3a | GET | `/api/admin/settings` | admin |
| 3a | PATCH | `/api/admin/settings` | admin |
| 3a | GET | `/api/admin/audit` | admin |
| pw | POST | `/api/admin/password` | admin |
| ai | GET / PUT | `/api/admin/ai` | admin |
| ai | POST | `/api/admin/ai/test` | admin |
| ai | POST / GET | `/api/history` | listener（需音乐库） |
| ai | GET | `/api/radio/status` | listener（需音乐库） |
| ai | POST | `/api/radio/next` | listener（需音乐库） |
| chart | GET | `/api/charts` | listener |
| chart | GET | `/api/charts/{platform}/{id}` | listener |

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

失败 → `401 invalid_credentials`；限速 → `429 rate_limited`：

```json
{ "error": { "code": "rate_limited", "message": "..." }, "retry_after_seconds": 840 }
```

### `POST /api/auth/logout` — 会话 + CSRF

删除服务端会话并清除 Cookie。响应 `204`。匿名访问者调用时什么也不做，同样返回 `204`。

### `POST /api/admin/password` — admin + CSRF

请求 `{"current": "当前密码", "new": "新密码"}`。新密码至少 8 个字符、不超过 72 字节（bcrypt 只看前 72 字节，超出直接拒绝，不截断）。成功后把新的 bcrypt 哈希写进配置文件的 `AdminPasswordHash`，删除除当前会话外的所有 admin 会话（listener 会话不动），返回 `{"ok": true, "revoked_sessions": 1}`。

| 情况 | 返回 |
|---|---|
| 当前密码错误 | `401 invalid_credentials`，计入登录限速 |
| 新密码太短 / 太长 / 与当前相同 | `400 weak_password`，`message` 为中文原因 |
| `AdminPasswordHash` 来自环境变量 `MUSICBOT_ADMINPASSWORDHASH` | `409 setting_env_locked`：环境变量优先，写配置文件不会生效，所以拒绝 |
| 限速中 | `429 rate_limited` |

### `GET /api/auth/me` — listener

```json
{ "role": "listener", "auth": "session", "auth_mode": "all", "csrf_token": "b64url...", "expires_at": "..." }
```

`auth` 为 `session`、`api_key` 或 `anonymous`；API Key 鉴权时没有 `csrf_token` / `expires_at`。`auth_mode` 为服务端当前的 `WebAuthMode`。匿名时 `csrf_token` 固定为 `anonymous`，另有 `admin_login_available`（是否配置了管理员密码）。`WebAuthMode=all` 且未登录 → `401`。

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

## 7. 在线播放 `3a`（库内命中 `3b`）

### `GET /api/play/{platform}/{id}?quality=&proxy=1` — listener（可用 `?key=`）

- `quality` 缺省用 `OnlinePlayQuality`（默认 `high`）。
- 决策顺序：
  1. 该曲目（同 platform + track_id）已在音乐库且文件存在 → 本地文件，等价于 `/api/library/tracks/{id}/stream`（`200`/`206`，带 `ETag`）。文件丢失时回退到下面的在线逻辑。
  2. 平台为 Widevine 源（`applemusic`、`spotify`）→ `409 drm_download_required`。
  3. 平台返回的下载信息需要自定义下载器（解密/拼接，如汽水音乐）→ `409 download_required`。
  4. 无特殊请求头、无强制分片、未带 `proxy=1` → **`302`**，`Location` 为官方 CDN 直链，`Cache-Control: no-store`。
  5. 否则 **NAS 代理**：服务端带上平台要求的请求头（Referer、User-Agent 等）请求 CDN，透传客户端 `Range`，返回 `200` 或 `206`，透传 `Content-Type`、`Content-Length`、`Content-Range`、`Accept-Ranges`。要求有界分片的源（YouTube Music）由服务端拆成多个有界请求拼接返回。
- 响应头 `X-MusicNest-Play-Mode: library | direct | proxy` 标明走了哪条路。
- 前端约定：直链播放失败（`<audio>` error）时自动用 `?proxy=1` 重试一次。
- 409 响应体额外带 `platform`、`track_id`，前端据此提示"先下载"并可直接调 `POST /api/downloads`。

#### `?resolve=1`：只问决策，不拉音频

同一接口加 `resolve=1` 时不返回音频、不请求 CDN，只返回 `200` JSON，前端据此一次设好 `<audio src>`，不必先探测再播：

```json
{ "mode": "direct", "platform": "kugou", "track_id": "123",
  "url": "https://cdn.example/x.mp3",
  "proxy_url": "/api/play/kugou/123?proxy=1&quality=high",
  "quality": "high", "format": "mp3", "size": 4194304 }
```

| `mode` | `url` 指向 | 说明 |
|---|---|---|
| `local` | `/api/library/tracks/{id}/stream` | 已在库；另带 `library_track_id`，`quality`/`format` 为库内文件的 |
| `direct` | 官方 CDN 直链 | 直链有时效，拿到后尽快用；失败时改用 `proxy_url` |
| `proxy` | `/api/play/...?proxy=1&quality=...`（同 `proxy_url`） | 需要 NAS 代理（带 Referer 等或强制分片） |

- 用 API Key 鉴权时，返回的站内 URL 带上同一个 `?key=`；会话鉴权不带。
- 错误与不带 `resolve` 时完全一样（DRM → `409 drm_download_required`，自定义下载器 → `409 download_required`，平台错误按 §2）。这一步仍会调平台接口拿下载信息（拿到播放地址必须如此），只是不碰音频本身。
- `quality` 是平台实际给出的音质，可能低于请求。`size` 平台给出时才有。

```json
{ "error": { "code": "drm_download_required", "message": "applemusic streams are DRM-protected; download the track to the library first" },
  "platform": "applemusic", "track_id": "123" }
```

### `GET /api/lyrics/{platform}/{id}?format=lrc|json&translation=1` — listener `3b`

给在线播放（未下载）的曲目显示同步歌词。

- 已在库且有 `.lrc` → 返回库内歌词；否则调平台歌词接口并转成 LRC。
- 响应头 `X-MusicNest-Lyrics-Source: library | online`。
- `format=lrc`（默认）：`text/plain; charset=utf-8`。在线歌词默认不合并翻译，`translation=1` 时合并。
- `format=json`：同 `/api/library/tracks/{id}/lyrics?format=json`，`{ "lines": [ { "time_ms", "text", "translation"? } ] }`；在线歌词总是带翻译（有的话）。
- 平台不提供歌词 → `409 not_supported`；无带时间轴的歌词 → `404 not_found`；平台错误按 §2 映射。

### `GET /api/quick?q=&action=play|download&quality=&platform=&format=json` — listener（可用 `?key=`）`3b`

给小爱音箱 / 快捷指令用的一步接口。

- `q`：链接、"平台 ID" 或关键词。`platform` 可选，限定只在该平台解析/搜索（未知平台 → `400`）。
- `action=play`（默认）：
  1. `q` 是关键词时，先在音乐库里找（每个空格分隔的词都要命中标题/艺人/专辑），命中直接用库内曲目（瞬时）。
  2. 否则按 `/api/resolve` 的规则解析；如果解析结果不能在线播放（Widevine 源、付费/下架、需要自定义下载器），按搜索顺序在非 DRM 平台里取第一个**确实能拿到播放地址**的搜索结果。这一步要逐个询问平台，实测 9–22 秒（酷我付费曲较多时更慢），且可能挑中翻唱/DJ 版；常听的歌建议先下载入库。
  3. 返回 **`302`** 到 `/api/play/{platform}/{id}?key=...`（用 API Key 鉴权时带上同一个 key，音箱可直接拉取；用会话鉴权时不带 key）。`quality` 会透传给 play。
  4. `format=json` 时不跳转，返回 `200`：`{ "platform", "track_id", "url": "http://host/api/play/...?key=...", "track": Track|null, "in_library": bool }`，`url` 是按请求 Host 拼的绝对地址。
- `action=download`：解析 `q` → 建下载任务，返回 `202` + DownloadJob（不做"可播放"筛选，DRM 源也能下载）。
- 解析失败 → `404 not_found`。

---

## 8. 下载任务 `3b`

### DownloadJob

```json
{
  "id": "j_01H...",
  "target": "library",
  "platform": "netease",
  "track_id": "1824020871",
  "quality": "lossless",
  "status": "queued",
  "progress": { "written": 1048576, "total": 31457280 },
  "title": "Song",
  "artist": "Artist",
  "album": "Album",
  "library_track_id": null,
  "path": "Artist/Album/03 Song.flac",
  "error": null,
  "error_code": null,
  "created_at": "...",
  "updated_at": "..."
}
```

- `id` 形如 `j_<数字>`；路径参数和 `before` 也接受纯数字。
- `status`：`queued` | `running` | `done` | `failed` | `canceled` | `skipped`（库里已有不低于请求音质的同一曲目）。
- 服务端实际发出的 `status` 就是上面这六个值（`completed` 是库内部状态，对外一律映射为 `done` 或 `skipped`）。
- `error` 失败时为 `{ "code": <error_code>, "message": "<原因>" }`，取消时为 `{ "code": "canceled", "message": "canceled" }`，否则 `null`。顶层 `error_code` 与 `error.code` 相同（无错误时 `null`），方便直接分支。
- `error_code` 取值（由错误文本归类，识别不了的为 `other`）：

  | error_code | 含义 | 前端建议 |
  |---|---|---|
  | `unavailable` | 付费、下架、地区限制、找不到 | 提示换平台或换版本 |
  | `auth_required` | 需要登录 / cookie / VIP / 人机验证 | 提示管理员检查平台账号 |
  | `drm` | Widevine / 解密失败 | 提示该源暂不可下 |
  | `rate_limited` | 平台限流 | 稍后重试 |
  | `network` | 超时、连接失败、上游 5xx | 可直接重试 |
  | `verify_failed` | 下载到的音频时长与目录不符（试听片段、截断） | 换音质或换平台 |
  | `other` | 其它 | 显示 `message` |
  | `canceled` | 用户取消 | — |

  （此前所有失败都是 `download_failed`；该值不再出现。）
- `title` / `artist` 在建任务时就写入任务记录（来自搜索/歌单快照缓存，没有则同步查一次平台，最多 5 秒；仍拿不到时由下载线程开始前补查），因此排队、失败的任务重启后也有标题；完成后改用库内记录。`album` 来自缓存或库内记录，可能为空串；`path`（相对 `LibraryDir`）只在完成后出现。
- `progress.total` 未知时为 0。
- `target`：`library`（下载进 NAS 音乐库，本节其余说明都指它）或 `browser`（下载到本地设备，见 §8.1）。

### `POST /api/downloads` — listener + CSRF

```json
{ "platform": "netease", "track_id": "1824020871", "quality": "lossless", "target": "library" }
```

或 `{ "query": "链接或关键词", "quality": "..." }`。`quality` 缺省用 `WebDefaultQuality`；`target` 缺省 `library`，`browser` 见 §8.1，其它值 → `400`。响应 `202` + DownloadJob。未知平台 → `404`；平台不支持下载 → `409 not_supported`；解析失败 → `404`。

### `GET /api/downloads?status=&limit=&before=&target=` — listener

```json
{ "jobs": [ DownloadJob, ... ], "next_before": "j_..." }
```

`status` 可逗号分隔多个值；`limit` 默认 50、上限 200；按 id 倒序；`next_before` 为 `null` 表示没有更多。混合 `done`/`skipped` 与其它状态时，某页可能少于 `limit` 条。

### `GET /api/downloads/{id}` — listener → DownloadJob

### `DELETE /api/downloads/{id}` — listener + CSRF

取消排队或运行中的任务（任务变为 `canceled`，仍留在列表里），响应 `204`。对已结束的任务（done/skipped/failed/canceled）调用则把它从列表中删除，不删文件。

### `POST /api/downloads/{id}/retry` — listener + CSRF → `202` + DownloadJob

用原任务的平台、曲目、音质新建一个任务（新 id），原任务保留。任务仍在排队/运行 → `409 job_active`。

### 8.1 下载到本地（`target: "browser"`）

曲目走与入库完全相同的流水线（下载 → 容器规整 → 封面 → 标签 → 完整性校验，元数据补全也相同），但结果放在 `CacheDir/web-downloads/<id>/` 临时区，**不进 LibraryDir、不写音乐库记录**，然后由浏览器取走一次。

- 任务只存在内存里（`id` 形如 `b_<数字>`），不进 `download_jobs` 表：临时文件在取走后、TTL 到期后、服务启动和关闭时都会被删除，重启后任务也无从恢复。它们复用 `/api/downloads` 路由和 SSE `job` 事件（`job.target = "browser"`），所以客户端一套模型。
- `GET /api/downloads` 默认只列 `library` 任务（行为不变）；`?target=browser` 列本地任务（全部、按 id 倒序、无分页，`status` 过滤可用）。`GET`/`DELETE /api/downloads/b_N` 和 `.../retry` 同样可用：DELETE 取消运行中的任务或删除已结束任务及其文件；retry 新建一个本地任务。
- 本地任务的 `status`：`queued` | `running` | `done`（文件已就绪，等待取走）| `served`（已完整下载一次，文件已删）| `expired`（TTL 到期未取，文件已删）| `failed` | `canceled`。`library_track_id`/`path` 恒为空。
- `done` 时多出字段：

  ```json
  { "file_url": "/api/downloads/b_3/file?token=…", "expires_at": "…", "file_name": "陈奕迅 - 十年(Live).mp3", "size": 7980617 }
  ```
  `file_name` 为 `歌手 - 标题.扩展名`（文件名非法字符替换为空格）。`quality` 改为平台实际给出的音质。
- 限额：同时下载 2 个；排队 + 运行 + 等待取走的任务合计最多 16 个（超出 → `429 too_many_downloads`）；等待取走的文件合计最多 4 GiB（超出时该任务 `failed`，message 含 `temp area full`）；文件 30 分钟内不取即删（`job.expired`），结束的任务记录 2 小时后从列表消失。
- DRM 源的行为与入库下载相同（同一插件下载器 / 解密路径）。

#### `GET /api/downloads/{id}/file?token=` — listener（可用 `?key=`）+ 一次性 token

- 同时需要 listener 身份（会话 Cookie 会随 `<a download>`/页面跳转一起发送，所以前端直接用 `file_url` 即可）和任务的 `token`：无身份 → `401`；token 错/缺 → `403`；任务未完成 → `409 not_ready`；已用过或已过期 → `410 gone`；正被另一请求下载中 → `409 busy`；非 `b_` id → `404`。
- 响应：`Content-Disposition: attachment; filename="<ASCII 回退>"; filename*=UTF-8''<RFC 5987 编码的原名>`，`Content-Type` 按格式，`Cache-Control: private, no-store`，支持 `Range`/`HEAD`。
- **一次性**：一个完整的 `GET`（200 且发完全部字节）用掉链接并删除文件（`job.served`）；`HEAD`、`206` 部分请求和中途断开的传输不消耗，可在 TTL 内重试。
- iOS Safari 对 `download` 属性支持有限：前端在 iOS 上直接 `location.href = file_url`，由系统下载面板接管。

---

## 9. 事件流 SSE `3b`

### `GET /api/events` — listener

`Content-Type: text/event-stream; charset=utf-8`，带 `Cache-Control: no-cache, no-transform` 和 `X-Accel-Buffering: no`（避免 nginx 类反代缓冲事件）。

- 连接后先发 `retry: 3000` 和注释 `: connected`；之后每 25 秒发一条注释行 `: ping` 保活。
- 断线续传：请求头 `Last-Event-ID`（浏览器 `EventSource` 自动带）或查询参数 `?last_event_id=`，补发该 id 之后、仍在服务端缓冲（最近 256 条）里的事件。id 是进程内递增计数，服务重启后从 1 重来，客户端带的 id 大于当前最大值时不补发；重连后应以 REST 列表为准刷新一次。
- 客户端处理太慢（缓冲 256 条满）时会丢事件，不会阻塞服务端；同样靠 REST 刷新补齐。
- 客户端断开或服务关闭时连接立即结束。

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
| `job` | `job.queued` `job.started` `job.progress` `job.done` `job.failed` `job.canceled`（本地任务另有 `job.served` `job.expired`） | 下载任务状态变化，按 `data.job.target` 区分入库 / 本地任务，`data.job` 为 DownloadJob；`job.progress` 每任务每 250ms 或每多下载 2% 发一条（取先到者，首条和 100% 那条总会发；底层下载器单线程模式本身每 500ms 才回调一次，所以慢速单线程下载约 2 条/秒）；`job.done` 也用于 `skipped` |
| `library` | `library.added` `library.updated` `library.removed` | 音乐库变化，`data.track` 为 LibraryTrack；`updated` = 音质升级替换 |
| `playlist` | `playlist.updated` | 歌单改名、增删条目、排序、同步后发；某曲目下载完成（新下载或升级）时，对包含它的每个歌单各发一条（`downloaded_count` 已更新）。`data.playlist` 为 Playlist |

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

- `q`：空格分隔的多个词，每个词都要命中标题、艺人、专辑或专辑艺人之一（子串、不分大小写仅限 ASCII）。
- `artist`：精确匹配艺人或专辑艺人；`album`：精确匹配专辑。
- `sort`：`added`（默认，新的在前）| `title` | `artist`（专辑艺人、专辑、碟号、曲号）。
- `limit` 默认 100、上限 500（超过按 500 截断）；`offset` 默认 0。

### `GET /api/library/artists?q=&sort=name|added&limit=&offset=` — listener

按专辑艺人聚合（没有专辑艺人的曲目按曲目艺人归类，与磁盘目录一致）：

```json
{ "artists": [ { "name": "陈奕迅", "track_count": 3, "album_count": 2,
                 "cover_track_id": 2, "cover_url": "/api/library/tracks/2/cover" } ],
  "total": 2 }
```

- `q`：空格分隔多个词，每个都要是艺人名的子串。`sort`：`name`（默认）| `added`（最近入库的在前）。`limit` 默认 100、上限 500。
- `cover_track_id` 是该艺人某首带封面曲目的 id（无则 `null`），`cover_url` 为对应封面地址（API Key 鉴权时带 `?key=`）。
- 列该艺人的曲目：`/api/library/tracks?artist=<name>`；专辑：`/api/library/albums?artist=<name>`。

### `GET /api/library/albums?artist=&q=&sort=name|added&limit=&offset=` — listener

按（专辑，专辑艺人）聚合：

```json
{ "albums": [ { "album": "U87", "album_artist": "陈奕迅", "year": 2005, "track_count": 2,
                "duration_ms": 200000, "cover_track_id": 2, "cover_url": "/api/library/tracks/2/cover" } ],
  "total": 1 }
```

- `artist` 精确匹配专辑艺人；`q` 每个词须命中专辑名或专辑艺人。`sort`：`name`（默认，按专辑艺人、专辑）| `added`。`limit` 默认 100、上限 500。`year` 无则省略。
- 列专辑曲目：`/api/library/tracks?album=<album>&artist=<album_artist>&sort=artist`。

### `GET /api/library/tracks/{id}` — listener → LibraryTrack

### `GET /api/library/tracks/{id}/stream` — listener（可用 `?key=`）

音频文件，支持 `Range`（`200` / `206` / `416`），`Content-Type` 按扩展名，带 `ETag`、`Last-Modified`。

### `GET /api/library/tracks/{id}/download` — listener（可用 `?key=`）

把库内文件作为附件下载到本地：`Content-Disposition: attachment; filename="<ASCII 回退>"; filename*=UTF-8''<歌手 - 标题.扩展名>`，其余同 `stream`（`Range`、`ETag`），可重复下载。路径越界 / 指向 `.incoming` 的记录 → `403`，文件不存在 → `404`（错误响应不带 `Content-Disposition`）。

### `GET /api/library/zip?album=&artist=` — listener（可用 `?key=`）

匹配的库内曲目打成一个 zip 流式下载（不落临时文件）：`album`/`artist` 语义同 `/api/library/tracks`，至少给一个（否则 `400`）；无匹配 → `404`；超过 2000 首 → `413 too_large`。条目为 `<歌手 - 专辑>/<库内文件名>`，附带同名 `.lrc` 和专辑 `cover.jpg`；只给 `artist` 时每张专辑一个子目录。zip 用 store（音频不再压缩），每个文件先读一遍算 CRC，本地头里就有真实大小和 CRC（不用 data descriptor，兼容性最好）；不发 `Content-Length`。

### `GET /api/library/tracks/{id}/cover` — listener（可用 `?key=`）

`image/jpeg`（或 png），无封面 → `404`。支持 `If-None-Match`。

### `GET /api/library/tracks/{id}/lyrics?format=lrc|json` — listener

- `lrc`（默认）：`text/plain; charset=utf-8`，同名 `.lrc` 内容。
- `json`：`{ "lines": [ { "time_ms": 1234, "text": "...", "translation": "..." } ] }`。
- 无歌词 → `404`。
- `json` 的解析规则：同一时间戳的第二行视为翻译；`[ar:]` 等标签行和无时间轴的行忽略；按时间排序。

stream / cover / lyrics 都经 `library.AbsPath` 解析库内相对路径：`..`、绝对路径、`.incoming` 下的半成品、指向库外的符号链接一律 `403 forbidden`，不存在 → `404`。

### `DELETE /api/library/tracks/{id}?delete_file=true` — admin + CSRF → `204`

删除库记录；`delete_file=true` 时同时删音频和同名 `.lrc`，并清理因此变空的专辑/艺人目录（只剩 `cover.jpg` 也算空）。写审计 `library.delete`，发 `library.removed` 事件。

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

`{ "items": [ { "platform": "netease", "track_id": "..." } ], "position": null }` → `{ "items": [ PlaylistItem, ... ] }`。`position` 为 `null`（或超出范围）追加到末尾。一次 1–500 条；服务端尽量取一次元数据做快照，取不到也照样加入。手动加入的条目不会被 sync 删除。

### `DELETE /api/playlists/{id}/items/{item_id}` — listener + CSRF → `204`

### `PUT /api/playlists/{id}/items/order` — listener + CSRF

`{ "item_ids": [503, 501, 502] }`（必须是该歌单全部条目的一个排列）→ `204`。

### `POST /api/playlists/import` — listener + CSRF

`{ "url": "平台歌单或专辑链接", "name": null }` → `201` + `{ "playlist": Playlist, "items": [...], "incomplete": false, "source_track_count": 15 }`。

- 链接识别用各平台的歌单匹配器（`pipeline.MatchPlaylistURL`）；酷我等平台的专辑链接也走这里。不认识的链接 → `404 not_found`。
- 按平台给的总数分页拉全（每页大小取第一页的条数，最多 2000 首，总耗时上限 2 分钟，每页失败重试 3 次）。仍拉不全时照样建歌单，`incomplete: true`，`source_track_count` 为平台报的总数。实测：酷我 464 首的专辑在第 238 首处持续返回 HTTP 504。
- `name` 缺省用平台歌单名。
- 条目快照里缺封面的曲目会补 `cover_url`：专辑型合集（如酷我 `album:` 链接，或所有曲目同属一张专辑）用合集封面；普通歌单按曲目所属专辑查一次专辑封面（每次最多 30 张专辑、总共 20 秒）。sync 时同样补，旧歌单同步一次即可补齐。

### `POST /api/playlists/{id}/sync` — listener + CSRF

按 `source` 重新拉取，新增追加、源中已删除的条目移除（本地手动添加的保留），已有条目刷新元数据快照。→ `{ "added": 3, "removed": 1, "playlist": Playlist, "incomplete": false, "source_track_count": 42 }`。**拉取不完整时不删除任何条目**（只追加），避免一次接口失败清掉半张歌单。本地歌单 → `409 not_supported`。

### `POST /api/playlists/{id}/download` — listener + CSRF

`{ "quality": "lossless" }`（可省略 body，缺省 `WebDefaultQuality`）→ `202` + `{ "jobs": [ DownloadJob, ... ], "skipped": 30 }`。已在库的条目计入 `skipped` 不建任务；同一曲目只建一个任务。个别条目建任务失败时多一个 `failed: [ { platform, track_id, error } ]`。付费/下架曲目会在任务执行时失败（`job.failed`），不在这里报。

### `GET /api/playlists/{id}/m3u8` — listener

`audio/x-mpegurl; charset=utf-8`，只含已下载且文件存在的条目，路径相对 `LibraryDir/Playlists/`（即 `../Artist/Album/NN Title.ext`）：

```
#EXTM3U
#PLAYLIST:第二天堂
#EXTINF:68,林俊杰 - 一开始(Demo)
../林俊杰/第二天堂/01 一开始(Demo).mp3
```

### `GET /api/playlists/{id}/zip` — listener（可用 `?key=`）

歌单中**已在音乐库**的条目按歌单顺序打包：`<歌单名>/NN 歌手 - 标题.ext` + 同名 `.lrc`，格式同 `/api/library/zip`。未下载的条目跳过，数量在响应头 `X-MusicNest-Missing`；一首都没下载 → `404`。（未入库条目要下到本地，需逐首用 `target: "browser"`。）

### `POST /api/playlists/{id}/export` — listener + CSRF

把上面的 m3u8 写到 `LibraryDir/Playlists/<name>.m3u8`（供 Navidrome 等读取）→ `{ "path": "Playlists/通勤.m3u8", "entries": 30, "missing": 12 }`。文件名按库内的文件名清洗规则处理；同名歌单会互相覆盖。原子写入（先写 `.part` 再 rename）。

---

## 12. 管理：平台账号 `3a`

### `GET /api/admin/accounts` — admin

**状态缓存**：各平台的 `AccountStatus` 大多要请求上游（汽水要连续请求两次），以前每次打开都要等最慢的平台（NAS 上实测 10 s）。现在服务器在内存里缓存每个平台的状态：

- 列表默认**不等待**任何上游：有缓存就直接返回（附 `checked_at`、`check_ms`），没有缓存的平台 `view.state` 为 `loading`（“查询中”）。缓存缺失、超过 2 分钟或上次超时，会在后台刷新（每个平台同时只跑一次），此时 `refreshing: true`。
- 前端对 `refreshing` 或 `loading` 的卡片逐个请求 `GET /api/admin/accounts/{platform}`，各自填充。
- 单个平台的状态查询最多 6 秒；超时 `view.state` 为 `timeout`（“检查超时”），保留上次结果；插件迟到的结果仍会写回缓存。
- 导入 Cookie、扫码成功后返回的 `account` 一定是重新查询的；“检查”会让该平台缓存失效。
- `?fresh=1`：旧行为，等待各平台（单个最多 6 秒）。
- 服务器日志每个平台一行 `account status platform=… duration_ms=…`，超时为 `account status timed out`。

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
      "supported_logins": ["cookie", "qr"],
      "supports_qr": true,
      "cookie_guide": {
        "login_url": "https://music.163.com/",
        "needed": ["MUSIC_U"],
        "steps": ["电脑浏览器打开 music.163.com 并登录…", "…"]
      },
      "view": {
        "state": "logged_in",
        "label": "已登录",
        "account": "rio · 12****78",
        "tier": "年度大会员",
        "expiry": "VIP到期 2027-01-01",
        "health": "凭据有效 · 已开启自动续期",
        "details": [ { "key": "状态", "value": "已登录" }, { "key": "会员", "value": "年度大会员" } ]
      }
    }
  ]
}
```

- 平台返回的文字（`status.summary`、`status_error`、导入/检查的 `message`）先脱敏，再去掉 HTML（整页错误页只保留 `<title>` 和可见文字）、合并空白、截到 300 字符。
- **cookie、token 等凭据永不明文返回**。`credentials` 只列配置文件里看起来是凭据的键（名字含 `cookie`、`token`、`music_u`、`sp_dc`、`key`、`secret`、`password`），`masked` 在长度 ≥ 16 时为 `••••` + 末 4 位，否则只有 `••••`；示例占位值（`YOUR_...`）算未配置。
- `status` 来自平台的 `AccountStatus`，不支持的平台为 `null`；查询失败写在 `status_error`。
- `supports_qr`：插件实现了 `QRLoginProvider`，且（若声明了登录方式）`supported_logins` 含 `"qr"`。目前为 netease、bilibili、kugou、qqmusic（手机 QQ 扫码，ptlogin2）。汽水（soda）不支持：抖音 SSO 取码接口返回 JS 反爬挑战页。
- `cookie_guide`：支持导入 Cookie 且有内置说明的平台（netease、bilibili、qqmusic、soda、applemusic、spotify、youtubemusic）给出官方网页登录地址、需要的 Cookie 名和 2–3 步获取方法；其他为 `null`。
- `view`：给卡片用的精简视图，服务器从 `status` 的结构化字段（`logged_in`、`nickname`、`user_id`、`expires_at`）推导，必要时再解析 `summary` 文本：
  - `state` / `label`：`logged_in` 已登录、`logged_out` 未登录、`expired` 已过期（`expires_at` 已过，或配置了凭据但平台说不可用/失效/用户未登录）、`unverified` 无法验证（凭据已导入，但平台接口没有返回账号信息，如抖音要求签名/风控）、`timeout` 检查超时、`loading` 查询中、`error` 异常（`status_error` 非空）、`unsupported` 不支持查询。
  - `account`：昵称 + 掩码 UID（首尾各 2 位），无昵称时 `UID 12****78`。
  - `tier` / `expiry`：从摘要里名字含 VIP/会员/等级/音质、到期/有效期的行取值；`expires_at` 优先。
  - `health`：凭据健康一句话，如“凭据有效 · 已开启自动续期”“凭据已失效，请重新登录或导入”，汽水会给出抖音返回的原因。
  - `details`：`summary` 按行解析成 `{key, value}`（非 `key: value` 的行 `key` 为空），前端放进折叠的“详情”，连同 `status_error` 和掩码凭据。
- **排序**：先支持扫码的平台，再支持导入 Cookie 的，再只能查状态/检查的（spotify、youtubemusic），最后没有账号功能的；组内按平台名。

### `GET /api/admin/accounts/{platform}` — admin

返回 `{ "account": {…同上单条…} }`。缓存 15 秒内的直接返回，否则重新查询（并发请求合并为一次），最多等 6 秒，超时为 `timeout` 状态。

### 网络路线（代理）

每个平台有两条路线：**API 请求**（插件访问上游接口）和**音频下载**（最终媒体文件）。配置写回 `config.ini`，插件启动时也按同样规则读取：

| 键 | 位置 | 含义 |
|---|---|---|
| `ApiProxyEnabled/Type/Host/Port/Auth` | 全局 | 全局 API 代理 |
| `DownloadProxy` | 全局 | 全局下载代理（URL） |
| `proxy_mode` | `[plugins.X]` | `global` 跟随全局 / `direct` 直连 / `custom` 用下面的 `api_proxy_*`；缺省时沿用旧的逐键覆盖规则 |
| `api_proxy_type/host/port/auth` | `[plugins.X]` | 自定义 API 代理，`type` 支持 `http`、`https`、`socks5`、`socks5h` |
| `download_proxy` | `[plugins.X]` | 空/`global` 跟随全局 `DownloadProxy`；`direct` 直连；`api` 同该平台 API 路线；其它为代理 URL |

- **哪些下载会走平台下载路线**：经 `DownloadService` 下载的音频（音乐库下载、Telegram 发送）按平台选择代理；请求没带平台（封面等）用全局 `DownloadProxy`。插件自己下载的（Spotify Widevine、Apple Music 等自定义下载器）用该平台的 API 客户端，即 API 路线。全局下载代理改动立即生效。
- **立即生效**：youtubemusic、spotify 支持运行时切换（`runtime_apply: true`）；其它平台保存后需重启（`restart_required: true`）。
- “直连”指不走应用层代理；容器若设置了 `HTTP(S)_PROXY` 环境变量，Go 的默认客户端仍会用它（测试结果会标出）。
- **代理密码是秘密**：只写入配置文件，响应只给 `auth_set`；URL 不带密码且主机端口不变时保留原密码，换主机端口则需重新填写。审计只记录路线（不含密码）。

#### `GET /api/admin/accounts/{platform}/proxy` — admin

```json
{ "mode": "custom", "custom": { "url": "http://192.168.31.18:7777", "auth_set": false },
  "download_mode": "global", "download_custom": { "url": "", "auth_set": false },
  "effective_api": "http://192.168.31.18:7777", "effective_download": "直连", "runtime_apply": true }
```

#### `PUT /api/admin/accounts/{platform}/proxy` — admin + CSRF

`{ "mode": "global|direct|custom", "url": "http://user:pass@host:port", "download_mode": "global|direct|api|custom", "download_url": "socks5://…" }` → `{ "proxy": {…同上…}, "applied": true, "restart_required": false }`。会使该平台状态缓存失效。

#### `POST /api/admin/accounts/{platform}/proxy/test?route=api|download` — admin + CSRF

用该平台当前生效的路线请求一次平台公开首页和 `https://ipinfo.io/json`（不发送任何用户数据）：

```json
{ "route": "http://192.168.31.18:7777", "route_kind": "api",
  "target": { "url": "https://music.youtube.com/", "status": 200, "ms": 704, "remote": "192.168.31.18:7777" },
  "egress": { "status": 200, "ms": 812, "country": "SG", "region": "Singapore", "org": "AS63949 Akamai Connected Cloud", "ip": "139.162.1.*" } }
```

失败时 `error` 给出原因，`stuck_at` 指出卡在哪一步（DNS 解析 / TCP 连接 / TLS 握手 / 等待响应），`remote` 是实际连上的地址——可直接看出 DNS 污染（如 YouTube 解析到 `2001::1`）。

#### `GET/PUT /api/admin/proxy` — admin（PUT 需 CSRF）

`{ "api": {url, auth_set}, "download": {url, auth_set}, "env_locked": [...] }`；PUT `{ "api_url"?: "...", "download_url"?: "..." }`，空字符串表示关闭。被环境变量锁定的键返回 `409 env_locked`。保存后对跟随全局且支持运行时切换的平台立即应用（`applied` 列出）。

### `POST /api/admin/accounts/{platform}/cookie` — admin + CSRF

```json
{ "cookie": "MUSIC_U=...; __csrf=..." }
```

调用平台的 cookie 导入（同 Telegram `/login <platform> cookie`），会持久化到配置文件。响应：

```json
{ "updated": true, "message": "...", "account": { ...同上单条... } }
```

`cookie` 字段是**智能粘贴**：可以是 `Cookie:` 请求头（或带其它请求头的整段）、开发者工具「复制为 cURL」（bash 或 cmd）、Cookie-Editor / EditThisCookie 导出的 JSON、Netscape `cookies.txt`；Apple Music 也可直接粘 `media-user-token` 的值。服务器解析后只保留该平台域名下的 Cookie（JSON / cookies.txt 带域名时过滤其它网站），拼成 `name=value; …` 交给插件（Apple Music 只交 token 值）。缺少必需的 Cookie → `400 bad_request`，`message` 如“缺少 bili_jct、DedeUserID”，并附顶层 `analysis`（同下）。成功响应额外带 `analysis`。

平台不支持 → `409 not_supported`。响应和审计都不含 cookie 值（审计只记格式和识别到的名字）。

### `POST /api/admin/accounts/{platform}/cookie/parse` — admin + CSRF

请求同上，只解析不保存，供导入框实时提示。响应只含**名字**：

```json
{
  "format": "curl",
  "recognized": ["SESSDATA", "bili_jct", "DedeUserID", "buvid3"],
  "missing": [],
  "others": ["b_lsid", "..."],
  "ignored_other_domains": 0,
  "ok": true
}
```

- `format`：`header` / `curl` / `json` / `netscape` / `raw`（无 `name=value` 结构的纯文本）。
- `missing` 里一组可替代的名字用“或”连接，如 `"qqmusic_key 或 qm_keyst"`。
- `others` 最多 40 个；`ok` 为 false 时 `POST …/cookie` 会拒绝。
- 各平台必需项：netease `MUSIC_U`；bilibili `SESSDATA`+`bili_jct`+`DedeUserID`；qqmusic `uin`（或 `wxuin`/`p_uin`）+`qqmusic_key`（或 `qm_keyst`）；soda `sessionid`/`sessionid_ss`/`sid_tt`/`sid_guard` 之一（**只收 douyin.com 的 Cookie**，应来自抖音网页版 www.douyin.com；从 music.douyin.com——汽水音乐合作平台——复制的 cURL 会收下但给出警告）；applemusic `media-user-token`（只交值）；spotify `sp_dc`（只交值，写入插件配置 `sp_dc` 并立即生效）；youtubemusic `SID`/`__Secure-3PSID`/`__Secure-1PSID` 之一 + `SAPISID`/`__Secure-3PAPISID`/`__Secure-1PAPISID` 之一（写入插件配置 `cookie` 并立即生效）。未内置说明的平台原样透传（旧行为）。
- `ignored_domains`：被丢弃的其它网站域名（最多 10 个）；`warnings`：给人看的提示。汽水只粘了 qishui.com 的 Cookie 时 `ok=false`，提示在抖音网页版 www.douyin.com 扫码登录后复制。
- Spotify 网页 OAuth（`-spotify-login` 那套）**没有**接到 Web：它保存的 AP 凭据文件运行时没有任何代码读取，下载走的是 `sp_dc` + Widevine，所以 Web 上提供的是 `sp_dc` 导入。

### `POST /api/admin/accounts/{platform}/check` — admin + CSRF

```json
{ "ok": true, "message": "cookie valid" }
```

### 扫码登录（`supports_qr` 为 true 的平台）

复用插件的 `QRLoginProvider`（与 Telegram `/login <platform> qr` 同一套逻辑），登录成功后由插件按原方式持久化凭据。服务器每个会话起一个 goroutine 驱动插件 `Poll`，**浏览器短轮询**状态（建议每 1.5 秒一次）。

- **每个平台同时只有一个会话**：再次 `POST` 会先取消旧会话（旧 `session_id` 随即 `404`）。最近一个已结束的会话保留到下次 `POST`，便于读取终态。
- **生命周期**：插件给的超时（netease/bilibili 3 分钟，kugou 2 分钟；未给为 3 分钟），服务器上限 5 分钟；到点为 `expired`。取消、服务器关闭（`Shutdown`）都会结束 goroutine 并调用插件 `CancelQRLogin`。
- 所有响应、审计都**不含 cookie / token**；平台文字先脱敏再返回。
- **日志**：服务器日志记录 `qr login started` / `qr login state`（每次状态变化：platform、session 前 8 位、state、插件原始 state、脱敏后的 message）/ `qr login poll error` / `qr login finished`；插件另有 debug 级原始状态码（netease `code`，qqmusic `ptuiCB` 码）和 warn 级风控日志。
- 平台风控：网易扫码状态接口在风控出口 IP 上返回 `-462`，现在直接以 `failed` 结束并给出风控说明（以前被当作“等待扫码”吞掉，页面一直停在等待）。

#### `POST /api/admin/accounts/{platform}/qr` — admin + CSRF

无请求体（或 `{}`）。响应：

```json
{
  "session_id": "ZhReRTge…（43 字符随机 base64url）",
  "image": "data:image/png;base64,iVBOR…",
  "caption": "已生成 B站扫码二维码\n链接: https://…",
  "expires_at": "2026-11-29T12:03:00Z",
  "state": "waiting",
  "message": "等待扫码"
}
```

- `image` 永远是 `data:` URL：插件给 PNG/base64 就直接用；只给登录 URL 时服务器本地生成二维码 PNG，浏览器不访问任何第三方域名。
- 错误：未知平台 `404 not_found`；不支持 `409 not_supported`；网易风控（`-462`）或平台限流 `429 platform_rate_limited`，`message` 如“当前出口 IP 被网易风控（-462），暂时无法生成/轮询二维码…”；其他插件错误 `502 upstream_error`（已脱敏）。

#### `GET /api/admin/accounts/{platform}/qr/{session_id}` — admin

```json
{ "state": "scanned", "message": "B站二维码已扫码，等待确认", "expires_at": "…" }
```

| state | 含义 | 终态 |
|---|---|---|
| `waiting` | 等待扫码（平台返回未知状态码时 `message` 带上状态码/原文，前端显示在状态下方） | |
| `scanned` | 已扫码，等待手机确认 | |
| `confirmed` | 已确认，正在登录（插件若上报） | |
| `success` | 登录成功；响应额外带 `account`（同 `GET /api/admin/accounts` 单条） | ✓ |
| `expired` | 二维码过期 / 会话到时 | ✓ |
| `canceled` | 已取消（`DELETE` 或被新会话替换） | ✓ |
| `failed` | 插件报错，`message` 为原因（如网易风控） | ✓ |

`session_id` 不匹配当前会话 → `404 not_found`（前端按过期处理）。

#### `DELETE /api/admin/accounts/{platform}/qr/{session_id}` — admin + CSRF

调用插件 `CancelQRLogin` 并结束轮询，响应 `{ "state": "canceled", "message": "已取消" }`（若已登录成功则仍返回 `success`）。

审计动作：`account.qr_start`、`account.qr_login`（goroutine 结束时写终态，`success` 字段即是否登录成功）、`account.qr_cancel`。

---

## 13. 管理：设置 `3a`

### `GET /api/admin/settings` — admin

```json
{
  "values": {
    "WebAuthMode": "all",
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

`action` 取值：`auth.login`、`auth.login_failed`、`auth.logout`、`account.cookie_import`、`account.cookie_check`、`settings.update`、`library.delete`。

## 12. AI 电台 `ai`

### 播放记录 `POST /api/history` — listener + CSRF → `204`

`{"platform","id","title","artist","album","event","position_sec","duration_sec","source"}`。`event` ∈ `play`（开始播放）/ `complete`（听到 80% 以上或播完）/ `skip`（30 秒内切走）/ `like` / `dislike`；`source` 为 `radio` 表示由电台加入。MusicNest 没有多用户，记录全实例共用。`GET /api/history?limit=&before=` 倒序返回 `{"events": [...]}`。

### `POST /api/radio/next` — listener + CSRF

请求 `{"seed": {"type": "track|playlist|chart|library|history", "title", "artist", "id", "platform"}, "count": 8, "exclude": [{"title","artist"}]}`。

- `track` 需要 `title`（`artist` 建议带上）；`playlist` 的 `id` 是本地歌单 id；`chart` 需要 `platform` 和榜单 `id`，取榜单前 50 首随机 15 首作为口味样本；`history` 播放记录不足 20 条时退化为 `library`（音乐库随机 15 首）。
- 服务端把种子、近 60 天的口味（喜欢 / 听完加分，跳过 / 不喜欢减分，14 天半衰）和要避开的歌发给 AI，要求返回 `{"songs":[{"title","artist","reason"}]}`。
- 每首建议先查音乐库，再按 `searchOrder()` 搜最多 3 个平台；标题和歌手都对上才算命中，原版优先于 Live / DJ / 翻唱 / 串烧，最后要 `/api/play` 能直接播放（跳过 DRM、付费不可播）。编造的歌搜不到会被丢弃。凑够 `count` 就返回；命中不到一半时再请求一轮（最多 2 轮）。
- 单次请求总预算 85 秒（低于 Cloudflare 的 100 秒）；剩余不足 30 秒时不跑第二轮，返回已找到的。
- 返回 `{"seed_type","tracks":[{"track": Track, "reason", "source": "library|online"}],"suggested","matched","rounds"}`。
- 错误：`503 ai_disabled`（未开启或配置不完整）、`502 ai_upstream_error`（AI 接口报错，`message` 为中文原因）、`400 bad_request`（种子无效、歌单为空、没有记录也没有音乐库）。

### `GET /api/radio/status` — listener

`{"enabled", "provider", "history_events"}`，前端据此显示电台入口。

### `GET|PUT /api/admin/ai`、`POST /api/admin/ai/test` — admin

GET 返回 `{"provider","base_url","model","proxy","api_key": {"configured","masked","length"},"env_locked":{...},"defaults":{...}}`，不返回 Key 明文和代理密码。PUT 接受同名字段；`api_key` 为空或不传则保留原值，`clear_api_key: true` 清除；代理 URL 不带密码且主机不变时保留原密码。被环境变量锁定的字段返回 `409 setting_env_locked`。test 用已保存的设置请求一次 AI，返回 `{"ok","elapsed_ms","songs"}`。审计只记录改了哪些字段名。

## 13. 榜单 `chart`

数据来自实现了 `platform.ToplistProvider` 的平台（目前是酷我和 QQ 音乐）。榜单曲目通过 `GetPlaylist("top:<id>")` 获取，因此榜单链接也能用 `POST /api/playlists/import` 存成歌单，并且可以同步。

### `GET /api/charts?platform=` — listener

`platform` 不传时用默认平台；默认平台没有榜单时，用第一个有榜单的平台。返回 `{"platform","platforms":[{"name","display_name"}],"groups":[{"name","charts":[{"id","title","intro","updated","cover_url","track_count","url","top":[{"title","artist"}]}]}],"cached_at"}`。

- `top` 是前三名，只有平台的榜单列表接口带这个数据时才有（QQ 有，酷我没有）。
- 列表按平台缓存 6 小时。
- 平台没有榜单时返回 `404 not_found`，平台本身出错按 §2 的平台错误返回。

### `GET /api/charts/{platform}/{id}?offset=0&limit=100` — listener

返回 `{"platform","id","title","intro","cover_url","url","total","offset","tracks":[{"rank","track": Track,"in_library"}],"cached_at"}`。

- `limit` 最大 100。
- 每页缓存 30 分钟，但 `in_library` 每次请求都重新判断。
- 酷我上游单页最多 30 首，服务端会把多页拼成请求的大小。
- 榜单里的付费曲目照常列出；能否播放由 `/api/play` 决定。前端的整榜播放和电台遇到不可播的曲目会自动跳过，连续 5 首不可播时停止。

