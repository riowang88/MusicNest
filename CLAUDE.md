# MusicNest

MusicBot-Go 的分支，改成 NAS 上的音乐库（Web UI + REST API，Telegram 可选）。进度、决策、已知问题见 `docs/musicnest-progress.md`，接口契约见 `docs/api.md`。

- Go module 路径保持 `github.com/liuran001/MusicBot-Go`，不改（改了以后合并上游会在几乎所有文件上冲突）。插件不用就在配置里 `enabled = false`，不删代码。
- NAS 部署参数（目录、端口、用户、代理）见进度文档的「NAS 部署」一节。

## 发版

1. 改动经 PR 合进 `main`，main 的 CI 全绿。
2. 在 main 的那个提交上打 `vX.Y.Z` 注释 tag 并推送。tag 触发 CI：5 个平台的二进制包、`ghcr.io/riowang88/musicnest:vX.Y.Z` 镜像（**标签带 v**，linux/amd64 + arm64）、GitHub Release。
3. CI 自动生成的 Release 正文会列出大量上游提交，必须用整理过的发版说明替换（`gh release edit vX.Y.Z --notes-file`）。正文结构：开头一段 → 新增 → 变化 → 已知情况 → 源码（GPL-3.0，基于 liuran001/MusicBot-Go）→ 校验（每个资产的 SHA-256）→ 安装。
4. 核对：Release 不是草稿；tag 指向冻结的提交；5 个资产齐全且非空；下载任意一个包运行后 `/api/health` 的 version 是 `vX.Y.Z`；GHCR 上 `vX.Y.Z` 的 manifest 有两个架构；`gh.acmsz.top`、`gh.monlor.com` 两个中转线路对 Linux 包返回 206 或 200。
5. 写文章和发版说明（见下节），Obsidian 存一份，wtblog 发一份，两边都要有。

## 文章与发版说明

写法参照 `xztv` skill（实测复盘文体：先条件和结果，没验证的写没验证），本项目的差异如下：

- 目录：`/Users/rio/Documents/Obsidian Vault/公众号文章/MusicNest/`。文章 `NN-标题.md`（编号接着目录里最大的往下排），发版说明 `MusicNest <版本> 发版说明.md`，图片放 `attachments/`，命名 `musicnest-<版本号去点>-<内容>.<扩展名>`。
- 发版说明：Release 正文原样，去掉「安装」，开头加 `# MusicNest <版本>`、发布时间、`下载：见文末“下载”` 和封面图，后面接「下载」段，最末尾两行固定为博客地址 `https://wtblog.wang/` 和 `备用公众号：![[qrcode_for_gh_adae7d1a6428_258.jpg]]`。
- 博客：`~/Documents/wtblog/src/content/posts/musicnest-<版本号用连字符>.md`，`category: "MusicNest"`、`series: "MusicNest"` 加 `seriesOrder`，图片放 `src/content/posts/images/<文件名>/`，`![[x]]` 改成 `![x](./images/<文件名>/x)`。推 `main` 约 3 分钟上线，上线后核对页面和图片。只提交自己的文件，仓库里别人未提交的改动不要带上。
- 截图只用真实运行的截图（本机测试实例或 NAS），注明来源。不能出现：内网 IP、家庭公网 IP（哪怕只打码最后一段）、管理员密码、平台账号名或 UID、Cookie 值、歌词原文。
- 不加交流群和 `go.riowang.win`。

### 封面（每个版本都要）

- 每次发版说明都配一张 **2.35:1 横版封面**，匹配公众号封面比例。导出 PNG，尺寸 2350×1000。
- 文件：`attachments/musicnest-<版本号去点>-cover.png`。发版说明标题下方、文章标题下方各放一次；博客文章用 frontmatter 的 `image:` 引用同一张图。
- 视觉沿用项目的玻璃风黑肤：底色 `#070B12`，左上 `#2F5D92`、右下 `#1F6F6B` 的径向光晕，强调色 `#6DB4FF`，用 `web/static/assets/icon.svg` 作 logo。
- 主体（logo、`MusicNest <版本>`、一句话主题）放在正中间 1000×1000 的区域内：微信转发时会把封面裁成正方形。两侧只放装饰性的玻璃卡片，内容是这一版的亮点关键词。
- 模板：`docs/cover/cover.html`。改版本号、副标题和两侧卡片后，用 Chrome 无头模式出图：
  `"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new --hide-scrollbars --window-size=2350,1000 --screenshot=cover.png "file://$PWD/docs/cover/cover.html"`
- 出图后看一眼：文字没有折行或被截断，主体没有超出中间区域，图上没有歌词原文。
