# OmniStrm

> 面向个人家庭影院（115 网盘 / 夸克网盘 / 本地 NAS + Emby / Jellyfin）的一站式 **影视发现、自动追更、在线中字、分流推送与多数据源 `.strm` 生成控制台**。
>
> 基于 [jinlin-teck/strm-gen](https://github.com/jinlin-teck/strm-gen) 深度扩展而来，保持 **单二进制、CGO 关闭、极低内存占用（适配 ARM64 软路由/NAS）** 的轻量架构，把“找片 → 入库 → 扫库生成 STRM → 匹配中文字幕 → 刷新 Emby → 微信/iPhone 播报”打通为完整闭环。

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
- **入库可看后走微信播报（Server酱 / 企微群 / PushPlus）**：当手动或自动入库真正完成扫库、补字幕并刷新 Emby 后，自动向 **Server酱（支持填多个免费 SendKey 发给多位微信好友）**、企业微信内部群机器人或 PushPlus 发送上新可看播报。
- **私密目录自动屏蔽**：自动跳过敏感/私密目录的入库播报，保护个人隐私。

### 6. 16-bit 复古像素风响应式 WebUI
- 全站重绘为清爽 **16-bit 像素风格**（点阵网格底纹、2px 硬边框与偏移投影、像素按压按钮与 RPG 分格进度条），手机端与桌面端自适应排版零溢出。
- 内置三套像素主题一键切换：**像素：明亮（默认）** / **像素：掌机绿（Game Boy）** / **像素：暗夜（高对比深灰蓝）**。
- 精简为四大核心视图：**影视发现**（默认首页）、**追剧追更**（美剧 4K + 综艺追剧）、**扫库任务**、**系统设置**。

### 7. 底层多数据源 `.strm` 扫库引擎增强
- **目录对比秒级增量（`dir_diff` + `dir_diff_depth`）**：记录 OpenList/Alist 子目录修改时间快照，未变动的老目录 **0 次 API 请求直接跳过**，大幅降低 115 风控并实现秒级入库。
- **自动在线匹配中文字幕**：基于 60KB 远程 Range 特征码（免配置迅雷源 + 可选 Assrt 兜底），新入库自动下载 UTF-8 中文字幕，支持一键补全存量无字幕片。
- **广告与小片过滤 + 净化片名**：自动过滤 `< min_video_size_mb` 的广告视频/Sample/蓝光菜单碎片，支持关键词/通配符黑名单及目录广告前缀净化。
- **实时扫描明细弹窗**：实时展示当前扫描目录、统计胶囊与按事件类型筛选的更新日志。
- **三大数据源完整保留**：`openlist`（OpenList/Alist API）、`tree_115`（115 目录树流式解析）、`local_fs`（本地/NFS/SMB 防唤醒扫描）。

---

## 快速开始

### 方式一：Docker Compose（推荐）

```bash
mkdir -p ./config && cp config.example.yaml ./config/config.yaml
# 生成首次初始化令牌写入 .env：
echo "STRM_GEN_SETUP_TOKEN=$(openssl rand -hex 32)" > .env
docker compose up -d
```

启动后访问 `http://<你的设备IP>:8080`，使用 `.env` 中的 `STRM_GEN_SETUP_TOKEN` 完成管理员初始化，后续所有数据源、推送渠道与追更策略均可直接在 WebUI 中配置并热加载。

### 方式二：源码构建

需要 Go 1.24+：

```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o omnistrm .
cp config.example.yaml config.yaml
./omnistrm --config config.yaml
```

ARM64 交叉编译（适用于 NanoPi R4S / 树莓派 / ARM NAS）：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o omnistrm-linux-arm64 .
```

---

## 安全与认证说明

- 内置管理员账号密码登录（PBKDF2-SHA256）、IP 滑动窗口防爆破限流、修改密码自动吊销旧会话、`HttpOnly + SameSite=Lax` Cookie 与可选 Bearer API Key。
- 位于 Nginx / Caddy 等反向代理后时，请配置 `STRM_GEN_TRUSTED_PROXIES`（例如 `127.0.0.1,172.16.0.0/12`）。
- 完整配置字段说明请参阅 [config.example.yaml](./config.example.yaml)。

---

## 致谢

- 底层多数据源 `.strm` 生成与认证框架基于 [jinlin-teck/strm-gen](https://github.com/jinlin-teck/strm-gen)。
- 推荐搭配 Emby/Jellyfin 插件 [StrmTool](https://github.com/jinlin-teck/StrmTool) 预提取 `.strm` 媒体信息以加速起播。
