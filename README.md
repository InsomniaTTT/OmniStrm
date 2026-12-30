# OmniStrm

> 面向个人家庭影院（115 网盘 / 夸克网盘 / 本地 NAS + Emby / Jellyfin）的一站式 **影视发现、自动追更、在线中字、分流推送与多数据源 `.strm` 生成控制台**。
>
> 基于 [jinlin-teck/strm-gen](https://github.com/jinlin-teck/strm-gen) 深度扩展而来，保持 **单二进制、极低内存占用（适配 ARM64 软路由 / 飞牛 / 群晖 / 极空间 / 威联通 / Linux）** 的轻量架构，首次启动**自动初始化配置**，全程网页点选完成，零代码门槛。

---

## 相比原版新增了哪些核心功能？

### 1. 影视发现与近期 4K 电影雷达
- **三大 4K 资源实时聚合**：自动聚合 **115 秒存**（PanSou）、**中文磁力** 与 **海盗湾 TPB（4K 电影分类，内置 IPv4 + HTTP/1.1 抗卡顿传输）**，过滤枪版与非电影噪声。
- **豆瓣评分与海报自动补全**：自动匹配豆瓣评分、评价人数、规范片名与年份；内置白名单海报代理解决移动端浏览器防盗链破图问题。
- **智能筛选与本地查重**：默认筛选 **近 30 天 · 今年新片 · 隐藏本地已有影片**，支持按豆瓣评分、发布时间、做种热度排序，结果内关键词快筛。
- **卡片内独立选目录一键入库**：每条影片卡片直接内置目标存放目录选择器，点击「秒存 115 / 离线 115」即可精准入库。

### 2. 全网聚合搜种与 115 / 夸克全自动入库闭环
- **多源并发搜种**：支持按片名、剧名或 IMDB ID 并发检索 **PanSou（115 秒存 / 夸克 4K / 中文磁力）**、**海盗湾 TPB**、**EZTV**、**蜜柑动漫 RSS** 与可选 **Prowlarr / Jackett (Torznab)**，并支持手动直贴 `magnet:` / `ed2k:` / `115` / `pan.quark.cn` 链接。
- **115 分享 0 秒秒存 & 离线监控**：自动复用 Alist / OpenList 中的 115 登录态（也支持独立 Cookie），115 离线任务完成后自动刷新目录缓存、触发增量 `.strm` 扫描、匹配中文字幕并通知 Emby 刷新。
- **夸克网盘 4K 302 深度集成**：
  - WebUI 一键扫码激活 Alist QuarkTV 302 与夸克网页 Cookie（自动每 12 小时保活与滑动续期）；
  - 内置并发分片流加速代理，改善限速场景下的高码率 4K 播放体验；
  - 夸克分享链支持 **每 2 小时自动增量追更**，发现新集自动转存并刷新 Emby。

### 3. 高清美剧（TV Series）4K 定时追更
- **一键导入现有剧库**：自动扫描本地 `TV Series` 目录并解析各剧集已有集数（如 `S01E01–E08`），也可通过中文名 / 英文名 / IMDB ID 添加新剧，新集自动投递回该剧专属子目录，确保 Emby 分季归类整齐。
- **定时多源查新**：默认每 3 小时并发查询 **海盗湾 TPB（HD TV 分类）+ EZTV + PanSou（115 秒存）**，按 **4K 2160p 优先（可配置仅 4K 或 1080p）**、杜比视界/HDR、中字、高做种择优排序。
- **默认提醒手动 + 支持全自动开关**：全局默认发现新集后推送提醒、在页面选版本一键入库；支持全局或按单部剧集一键切换为 **全自动提交 115 离线/秒存入库**。

### 4. 国内综艺 / 真人秀追剧（内置 TVBox 去广告引擎）
- 内置免网盘 Token 苹果 CMS 采集源搜索与 **每 2 小时自动追更（严格只增不删）**。
- 内置 **M3U8 去广告播放代理**（HMAC 签名鉴权），支持在 WebUI 弹窗中直接在线 **试播测试**（含广告切片剔除计数与加密检测）后再加入追更。

### 5. 两段式分流推送 & 每日 4K 新片早报
- **发现提醒走 Bark（管理员个人 iPhone）**：支持换行/逗号配置多个 Bark 地址（自动清洗示例链接多余路径），推送 **每日定时 4K 新片早报**（默认 `09:00` · 近 30 天 · 今年新片 · 豆瓣 ≥ 6.0 · 自动去重不重复刷屏）与 **美剧更新提醒**，点击通知直达控制台。
- **入库可看后手动一键汇总播报（Server酱 / 企微群 / PushPlus）**：不自动逐条消耗免费额度，点顶栏右上角 **「推送上新」** 一键对比上次推送以来的全部新增电影与剧集/综艺更新，合并打包为 **1 条微信消息** 发给好友，且**绝不暴露后台管理地址**。
- **私密目录自动屏蔽**：自动跳过敏感/私密目录的入库播报，保护个人隐私。

### 6. 16-bit 复古像素风响应式 WebUI
- 全站重绘为清爽 **16-bit 像素风格**（点阵网格底纹、2px 硬边框与偏移投影、像素按压按钮与 RPG 分格进度条），手机端与桌面端自适应排版零溢出。
- 内置三套像素主题一键切换：**像素：明亮（默认）** / **像素：掌机绿（Game Boy）** / **像素：暗夜（高对比深灰蓝）**。
- 精简为四大核心视图：**影视发现**（默认首页）、**追剧追更**（美剧 4K + 综艺追剧）、**扫库任务**、**系统设置**。

### 7. 底层多数据源 `.strm` 扫库引擎增强
- **目录对比秒级增量（`dir_diff` + `dir_diff_depth`）**：记录 OpenList/Alist 子目录修改时间快照，未变动的老目录 **0 次 API 请求直接跳过**，大幅降低 115 风控并实现秒级入库。
- **自动在线匹配中文字幕**：基于 60KB 远程 Range 特征码（免配置迅雷源 + 可选 Assrt 兜底），新入库自动下载 UTF-8 中文字幕，支持一键补全存量无字幕片。
- **广告与小片过滤 + 净化片名**：自动过滤 `< min_video_size_mb` 的广告视频/Sample/蓝光菜单碎片，支持关键词/通配符黑名单及目录广告前缀净化。
- **三大数据源完整保留**：`openlist`（OpenList/Alist API）、`tree_115`（115 目录树流式解析）、`local_fs`（本地/NFS/SMB 防唤醒扫描）。

### 8. Emby / Jellyfin Webhook 删片同步 115（纯事件驱动，零扫盘风险）
- **纯认证 Webhook 回调（`POST /api/emby/webhook`）**：严格拒绝不安全的磁盘消失轮询，仅在收到带独立 Token 鉴权的 `library.deleted` / `ItemDeleted` Webhook 时触发，原生兼容 **Emby Premiere**、**Jellyfin** 与随仓开源的官方 SDK 插件 [`emby-plugin/OmniStrm.Webhook`](emby-plugin/OmniStrm.Webhook/README.md)（免费版 Emby 4.8/4.9 可用）。
- **多层防误删护栏**：
  - 默认 **「先入待删列表 + Bark 提醒」**，管理员在 WebUI 一键点「确认删 115」或「忽略」，也可按需切换为自动移入 **115 回收站（保留 30 天可找回）**；
  - **60 秒批量熔断上限**（默认 5 部，超出自动拦截转人工确认并推送告警）；
  - **防回环与路径边界校验**：自动识别 OmniStrm 自身 `sync_delete` 清理，严格限制在任务子目录内，绝不删除媒体库根目录，删完影片后可选清理无剩余视频的空影片子目录。

---

## 小白零门槛部署指南（任选一种）

> **无需下载源码、无需手动写 `config.yaml`！** 容器首次启动会自动生成默认配置，装好直接打开浏览器配置即可。
> 支持 **x86_64（PC / 飞牛 / 群晖 / 威联通 / Unraid）** 与 **ARM64（NanoPi R4S / 树莓派 / ARM NAS）** 双架构。

### 方式一：一条命令极速启动（最简单，推荐 Linux / 软路由 / SSH 用户）

打开你的 NAS 或服务器终端，**直接复制粘贴下面整段命令**（记得把 `my-setup-token-123456` 改成你自己的至少 16 位字符）：

```bash
docker run -d \
  --name omnistrm \
  --restart unless-stopped \
  -p 8080:8080 \
  -e TZ=Asia/Shanghai \
  -e STRM_GEN_SETUP_TOKEN=my-setup-token-123456 \
  -v /opt/omnistrm/config:/app/config \
  -v /opt/omnistrm/strm:/data/strm \
  ghcr.io/insomniattt/omnistrm:latest
```

> 路径说明：
> - `/opt/omnistrm/config`：存放配置文件与数据库（自动生成，更新容器不丢数据）；
> - `/opt/omnistrm/strm`：生成的 `.strm` 与字幕目录（把**同一个宿主机目录**挂进 Emby/Jellyfin 媒体库即可）。

---

### 方式二：NAS 图形界面部署（飞牛 fnOS / 群晖 / 威联通 / 极空间 / 1Panel）

不需要懂命令行！以 **飞牛 fnOS / 群晖 Container Manager / 1Panel** 的 Compose（项目/堆栈）为例：

1. 在 NAS 文件管理里新建一个文件夹（例如 `docker/omnistrm`）；
2. 打开 Docker → **Compose / 项目 → 新增项目**，粘贴下面配置，**只需改两处中文注释的地方**：

```yaml
services:
  omnistrm:
    image: ghcr.io/insomniattt/omnistrm:latest
    container_name: omnistrm
    restart: unless-stopped
    ports:
      - "8080:8080"                              # 左边 8080 若冲突可改成 15000 等任意端口
    environment:
      TZ: Asia/Shanghai                          # 北京时间（决定每天 09:00 早报时间）
      STRM_GEN_SETUP_TOKEN: my-setup-token-123456 # 改个至少16位字符，首次打开网页要用
    volumes:
      - ./config:/app/config                     # 配置文件持久化目录（自动初始化）
      - ./strm:/data/strm                        # .strm 产物目录（Emby 媒体库挂载此处）
```

3. 点 **创建 / 启动**，等镜像拉取完成即可！

> **不想用 Compose、想纯图形化点选镜像？**
> 在镜像仓库直接搜索/拉取 `ghcr.io/insomniattt/omnistrm:latest` → 映射端口 `8080 -> 8080` → 挂载两个文件夹到 `/app/config` 和 `/data/strm` → 添加环境变量 `TZ=Asia/Shanghai` 和 `STRM_GEN_SETUP_TOKEN=任意16位以上字符` → 启动！

---

### 方式三：不用 Docker，直接下载程序运行（Linux / ARM 软路由）

1. 打开右侧 **[Releases](https://github.com/InsomniaTTT/OmniStrm/releases)** 页面，下载对应架构压缩包：
   - 普通电脑 / 飞牛 / 群晖 x86：`omnistrm_x.x.x_linux_amd64.tar.gz`
   - 软路由（R4S / 树莓派 / ARM NAS）：`omnistrm_x.x.x_linux_arm64.tar.gz`
2. 解压并运行（首次会自动生成 `config.yaml`）：

```bash
tar -xzf omnistrm_*.tar.gz
STRM_GEN_SETUP_TOKEN="my-setup-token-123456" ./omnistrm --config ./config.yaml
```

---

## 新手 3 分钟上手配置向导

启动成功后，浏览器访问 **`http://你的设备IP:8080`**（如果你改了端口就用你改的端口）：

1. **第 1 步 · 设置管理员密码**
   - 输入刚才填的 `STRM_GEN_SETUP_TOKEN` 初始化令牌，设置你自己的登录用户名和密码（也可选择仅内网免登录）。
2. **第 2 步 · 连接你的网盘与 Emby（`系统设置`）**
   - **OpenList & Emby**：填你的 OpenList / Alist 地址和令牌、Emby 地址和 API Key，点「测试连接」确认绿色通过；
   - **115 & 夸克**：115 默认留空即可自动复用 Alist 登录态；如需夸克 4K，点「扫码 302 / 扫码秒存」手机扫码即可；
   - **搜种 & 字幕**：如需聚合 115 秒存与中文磁力，填入你的 PanSou 地址（不填也能直接用内置海盗湾 + EZTV + 蜜柑）；
   - **消息推送（可选）**：
     - 在 **① Bark** 填你的 iPhone Bark 地址 → 接收每天 09:00 4K 新片早报与美剧更新提醒；
     - 在 **② Server酱** 填自己或亲友的免费 SendKey → 确认入库 Emby 可看后自动推送微信（不含后台地址）；
   - 点右上角 **「保存配置」**，无需重启立即生效。
3. **第 3 步 · 添加扫库任务（`扫库任务`）**
   - 点 **「+ 新建任务」**，选择 `OpenList API`，源目录填 `/115/Movie`（按你网盘实际路径），本地输出目录填 `/data/strm/Movie`，勾选 **「启用目录对比增量（dir_diff）」** 与 **「自动在线匹配中文字幕」**，保存后点 **「增量运行」**。
   - 打开 **Emby 后台 → 媒体库**，将宿主机对应的 `strm/Movie` 文件夹添加进 Emby 即可秒出海报墙！
4. **第 4 步 · 开始逛片与追剧**
   - **影视发现**：首页直接刷近 30 天高分 4K 新片，或在搜索框搜任意片名/剧名，每条资源右侧选好目录点一下即自动入库 Emby；
   - **追剧追更**：点 **「从 TV Series 导入」** 一键纳管现有美剧定时查海盗湾更新，也可切到「综艺追剧」追国内热门综艺。

---

## 常见问题（FAQ）

<details>
<summary><strong>1. 国内拉取 <code>ghcr.io/insomniattt/omnistrm:latest</code> 很慢或超时怎么办？</strong></summary>

可在镜像地址前加上可用的 GHCR 加速前缀，或配置 Docker 代理；也可以直接用「方式三」从 Releases 下载预编译单文件，或克隆仓库本地构建：
```bash
git clone https://github.com/InsomniaTTT/OmniStrm.git && cd OmniStrm
docker build -t omnistrm:latest .
```
</details>

<details>
<summary><strong>2. 忘记管理员密码怎么重置？</strong></summary>

在启动环境变量中临时加上 `STRM_GEN_AUTH_PASSWORD=你的新密码` 重启容器即可登录修改；或者直接删除持久化目录中 `config.yaml` 里的 `server.auth` 整段并带上 `STRM_GEN_SETUP_TOKEN` 重启重新初始化。
</details>

<details>
<summary><strong>3. 如何更新到最新版本？</strong></summary>

```bash
docker pull ghcr.io/insomniattt/omnistrm:latest
docker compose up -d   # 或删除旧容器后重新执行 docker run（保留 -v 挂载数据不会丢失）
```
</details>

---

## 致谢

- 底层多数据源 `.strm` 生成与认证框架基于 [jinlin-teck/strm-gen](https://github.com/jinlin-teck/strm-gen)。
- 推荐搭配 Emby / Jellyfin 插件 [StrmTool](https://github.com/jinlin-teck/StrmTool) 预提取 `.strm` 媒体信息以加速起播。
