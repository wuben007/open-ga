# RG 取流网关

基于 go2rtc 的家庭视频监控取流网关，对应《RG取流平台 PRD v1.1》。

## 已实现功能

| 模块 | 说明 |
|---|---|
| 数据层 | SQLite + WAL，10 张表，纯 Go 驱动（无 CGO） |
| 凭据加密 | AES-256-GCM，独立 IV，Argon2id 主密码派生，key_version 轮转 |
| **数据导入导出** | **全量加密归档 `.rgbak`：流、凭据、插件、告警规则/事件、用户、设置、操作日志。支持预览(dry-run)、三种冲突策略、原子导入** |
| **go2rtc 内嵌** | **go2rtc v1.9.12 源码随仓库分发、编译进单一 exe；进程内直连 streams API，无需外部二进制与 REST 回环；自动恢复已注册流** |
| **和目 CMCC-V1 接入** | **andmu-bridge：自动登录并发现一个账号下的全部摄像头，逐路转成 HLS 供 go2rtc 读取；支持自动重连与播放器票据刷新** |
| **推流到外部平台** | **界面上给任意一路流配置 rtmp:// 目标，内嵌 go2rtc 直推（不转码、不依赖 ffmpeg），断线自动重连、重启自动恢复** |
| 告警引擎 | 30s 采样，4 条规则（离线/无数据/低码率/频繁重连），静默期，邮件+Webhook |
| 管理面 API | 流 CRUD、诊断、健康检查、事件、日志、设置、SP 凭据接口 |
| Web 界面 | 内嵌单页应用，含导入导出 UI、诊断、密钥管理 |
| 兼容性校验 | 普通 P2P 设备添加时前置拒绝；`cmcc-v1` 插件走 andmu-bridge 放行 |

## 快速开始

### Windows（解压即用，无需安装任何东西）

1. 下载 Release 中的 `rg-<ver>-windows-amd64.zip`，解压到任意目录
2. 双击 `start-rg.bat`，自动打开 `http://localhost:8080`
3. 首次登录：设置管理员账号 → 设置凭据主密码（**务必记住，丢失不可恢复**）

#### 关于凭据主密码

摄像头密码用主密码派生的密钥加密，主密码本身不落盘。

- **首次使用**：进入后会看到「设置凭据主密码」，设一个至少 8 位的密码。
- **重启之后**：凭据库会自动上锁，界面会弹出「解锁凭据库」，输入同一个密码即可，设备不用重新导入。
- **Windows**：主密钥会额外用 DPAPI 包装后存在数据目录，重启后**自动解锁**，不用每次输密码；把数据目录拷到别的机器上依然解不开。
- **Linux / Docker**：不落盘包装密钥。需要重启后自动解锁就设置 `RG_MASTER_PASSPHRASE`，否则每次启动在 Web 界面解锁一次。
- **忘记主密码**：凭据无法恢复。若还没导入过设备（`credentials` 表为空），删掉数据目录下的 `key.meta` 与 `key.meta.wrap` 重启，即可重新设置。

包内已含 `rg.exe`（go2rtc 已编译进去）、`runtime/node.exe`（Node 运行时）、
`bridge/andmu-bridge`、启动脚本与许可文件。**不需要另外安装 Node.js，也不需要配置环境变量。**

和目插件（andmu-bridge）的启动与巡检：

- **按需启动**：只有配置了和目账号（存在启用的 cmcc-v1 流）才会拉起插件；没配账号时不占内存、不弹浏览器。
- **巡检自愈**：每 30 秒检查一次，进程不在或健康检查失败就自动重新拉起，间隔可用 `RG_ANDMU_BRIDGE_WATCH_SECONDS` 调整。
- **连续失败会退避**：插件起不来（账号错、profile 被占）时按 2/4/8/16 分钟递增重试，不会每 30 秒弹一次浏览器窗口。
- **凭据库锁定时不重启**：重启也拿不到摄像头密码，等你在 Web 界面解锁后巡检自动恢复。
- **随 RG 退出**：插件进程绑定在 RG 的 Job Object 上，RG 正常退出或被强杀都会连带结束，不会留下占着 1985 端口和浏览器 profile 的孤儿进程。
- 插件状态（是否配置账号、重启次数、上次错误）可在「和目接入」页的 `/api/andmu/status` 看到。

排障日志（都在数据目录 `%ProgramData%\rg` 下）：

| 文件 | 内容 |
|---|---|
| `rg.log` | RG 主进程日志（含 bridge 输出的转发） |
| `andmu-bridge.log` | 和目桥接子进程的原始输出，接入报错先看这里 |
| `go2rtc.log` | go2rtc 自身日志（监听失败、流状态） |

关于浏览器：

- 发布包**不再内置 Chromium**（省掉约 200 MB）。取流时按「包内 `chromium/` > 系统 Edge > Chrome」查找。
- Win10/11 自带 Edge，正常情况下不需要安装任何东西。
- 系统被精简掉 Edge 的机器，把任意 Chromium 内核浏览器解压到包内 `chromium/` 目录即可（`chrome.exe` 直接在 `chromium/` 下）。
- 默认会弹出一个 Edge 窗口（独立 profile，不碰你自己的 Edge 账号与标签页）。不想看到窗口就把
  `config.json` 里的 `andmu_bridge_headless` 设为 `true`，见[无头模式](#无头模式不弹浏览器窗口)。

> 和目 CMCC-V1 的码流是私有 P2P + H.265，没有 RTSP/HLS/FLV/WebRTC 地址，也没有可直接下载的流地址。
> 必须由浏览器里的播放器（wasm 解 H.265 + WebCodecs 编 H.264）转出标准流，这一步无法用 HTTP 请求替代。

### Linux（Docker）

一条命令启动（镜像已由 CI 推送到 Docker Hub 与 GHCR）：

```bash
cd deploy && docker compose up -d
```

也可以手工运行或本地构建：

```bash
# 直接拉取已发布镜像（amd64 / arm64 多架构）
docker run -d --name rg --restart unless-stopped --network host \
  -v /data/rg:/data <dockerhub账号>/open-ga:latest

# 本地构建
cd deploy
docker buildx build --platform linux/amd64,linux/arm64 -t rg:latest .
docker run -d --name rg --network host -v /data/rg:/data rg:latest
```

> 使用 host 网络是为了 go2rtc 的 RTSP 输出与 ONVIF 组播发现。
> 镜像内 `RG_RTSP_BIND=0.0.0.0`：RTSP 8554/tcp、WebRTC 8555/udp 对局域网开放（带随机 Basic 鉴权），
> 流媒体平台可直接按 `rtsp://<宿主机IP>:8554/<流名>` 拉流；go2rtc 的 1984 API 仍只绑 127.0.0.1。
> 镜像内置 Node 22、Chromium 与 go2rtc（已编译进 rg），并默认开启 andmu-bridge（headless 模式），
> 开箱即可导入和目设备；首次使用仍需在 Web 界面设置凭据主密码。

## 导入导出详解

**导出**：Web → 数据导入导出 → 设置归档密码 → 导出。得到 `.rgbak` 文件。
文件格式：`magic + 明文头 + Argon2id 派生密钥加密的 JSON`。归档密码与主密码是两个独立的密码。

**导入**：支持先「预览变更」再执行。Web 界面使用 `POST /api/backup/import`（带 `dry_run=true`）；也可用 `POST /api/backup/preview`，该接口会强制 dry-run，即使请求未带该参数。三种冲突策略：

| 策略 | 行为 |
|---|---|
| `skip` | 跳过已存在的流（默认，最安全） |
| `overwrite` | 覆盖已存在的流（保留 ID，凭据外键不断） |
| `fail` | 遇到冲突即失败，事务回滚 |

凭据在导入时会用**当前实例的主密钥重新加密**，因此可以跨机器恢复。

**命令行测试**：
```bash
go test ./...                     # 全部测试
go test ./internal/backup/ -v     # 导入导出专项
go test ./internal/crypto/ -v     # 加密专项
go test ./internal/alert/ -v      # 告警专项（含 consumers=0 场景）
```

## 接入和目 CMCC-V1（多设备）

CMCC-V1 是 P2P 云设备，局域网不开放 RTSP/ONVIF。RG 通过 `andmu-bridge` 间接接入：

1. 用 Edge/Chrome CDP 登录和目，调用设备列表接口发现**账号下全部在线摄像头**
2. 每台设备打开独立播放器标签页，用 WebCodecs 编码 H.264 Annex-B
3. 封装为 MPEG-TS/HLS，由 go2rtc 以普通 `http://…/index.m3u8` 源读取并输出 RTSP/WebRTC

> go2rtc 的源协议里**没有 `hls`**。HLS 源要写成普通的 `http://` 地址，go2rtc 按
> `.m3u8` 扩展名或 `Content-Type: application/vnd.apple.mpegurl` 自动走 HLS 解复用。
> 早期模板写成 `hls://http://…` 会让注册静默失败——RTSP 地址能连上、但永远没有画面。

启用方式（Windows 需安装 Node.js 22+ 与 Edge）：

```bat
set RG_ANDMU_BRIDGE_ENABLED=1
set RG_ANDMU_BRIDGE_PORT=1985
set RG_ANDMU_BRIDGE_SCRIPT=C:\path\to\rg\bridge\andmu-bridge\index.js
rg.exe
```

然后在 Web 界面打开「和目接入」→ 输入账号密码 → 「发现并导入全部设备」。账号下的每一台在线摄像头会自动生成一条名为 `andmu_<mac小写>` 的流。

也可直接调用 API：

```bash
curl -X POST http://localhost:8080/api/andmu/import \
  -H 'X-RG-Token: <token>' -H 'Content-Type: application/json' \
  -d '{"account":"手机号","password":"密码"}'
```

`GET /api/andmu/status` 可查看 bridge 与每路采集状态；`GET /api/andmu/devices` 可查看当前设备列表。详细配置见 `bridge/andmu-bridge/README.md`。

> 注意：这套方案依赖浏览器解码，CPU 占用与摄像头路数正相关；`RG_ANDMU_BRIDGE_MAX_STREAMS` 默认限制 8 路。

## 用 VLC / ffplay 拉流

流列表里每条流都有「复制地址」，给的是**带账号密码的完整地址**，直接粘进 VLC 即可：

```
rtsp://sp_1a2b3c4d5e6f:9f3c...@192.168.1.20:8554/andmu_abcdef123456
```

拉流失败的五个常见原因，按出现频率排：

1. **地址里没有账号密码**。go2rtc 对非本机访问强制鉴权（本机 `127.0.0.1` 豁免），
   只写 `rtsp://192.168.1.20:8554/流名` 会拿到 401，VLC 的表现就是「无法打开 MRL」。
   凭据首次启动随机生成，界面上会自动拼进地址；也可用
   `GET /api/streams/{name}/credentials` 取。
2. **能连上但完全没有画面（黑屏 / 一直缓冲）**。检查该流的源是否真的在产流：
   ```bash
   curl -s http://127.0.0.1:1984/api/streams | python -m json.tool
   curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:1985/hls/<key>/index.m3u8
   ```
   源地址里出现 `hls://` 前缀、或 `/hls/<key>/index.m3u8` 返回 404，
   都说明插件没在出流（v0.4.2 之前的版本会把源地址写成 `hls://http://…`，
   go2rtc 不认识这个协议，注册会静默失败，升级后自动修正）。
3. **`rtsp_bind` 还是 `127.0.0.1`**。此时只有同一台电脑能拉流，手机/其他电脑连接被拒绝。
   默认已改为 `0.0.0.0`；老版本生成的 `config.json` 需要手动改一行后重启。
4. **Windows 防火墙**拦了 8554/tcp。首次监听时弹的提示要允许「专用网络」。
5. **VLC 默认走 UDP 收 RTP**。go2rtc 的 RTSP 服务只支持 TCP，VLC 会先发 UDP 的 SETUP
   收到 `461 Unsupported transport`，正常情况下会自动回退到 TCP；不会回退时在
   VLC 里 工具 → 首选项 → 输入/编解码器 → 勾选「RTP over RTSP (TCP)」，
   或命令行 `vlc --rtsp-tcp rtsp://...`。

不依赖 VLC 的快速自检：

```bash
# 本机（免鉴权）
ffplay -rtsp_transport tcp rtsp://127.0.0.1:8554/流名
# 其他设备（带账号密码）
ffplay -rtsp_transport tcp "rtsp://sp_xxx:密码@192.168.1.20:8554/流名"
```

输出是 H.264 Baseline（和目 H.265 在浏览器里转码后的结果），VLC、ffplay、
绝大多数 NVR/流媒体平台都能直接播，不需要再转码。

## 推流到其他平台（RTMP）

「流管理」表格里每条流都有「推流」按钮：填平台给的推流地址即可，一个流可以同时推多个目标。
推流由内嵌 go2rtc 完成（FLV 封装 + 纯 Go RTMP 客户端），**不依赖 ffmpeg、不做转码**。

- 地址格式：`rtmp://` / `rtmps://`（也接受 `rtsp://`，用于推给另一台 RTSP 服务器）。
  平台一般给「推流地址」和「推流码」两段，拼成 `rtmp://host/app/推流码`。
- 源编码必须是 H.264。和目的 H.265 在浏览器侧已经转成 H.264，所以可以直接推；
  平台要求的分辨率/码率请在平台侧设置，本地不转码。
- 状态：`连接中` → `已推流`；对端断开后进入 `重连中`，每 5 秒重试一次；
  失败时把最后一次错误显示在地址下方（鉴权失败、域名解析不了都能看出来）。
- 「停止」只断开这一个目标，正在用 RTSP/HLS 看同一路流的播放器不受影响；
  rg 重启后会自动恢复所有启用中的目标。
- 推流地址里含推流码（等同密码）：界面列表做了打码，悬停可看全量；
  操作日志只记录目标 id，不落地址。推流目标**不参与**数据导入导出，换机后重新添加。

对应 API（鉴权同管理面，`X-RG-Token`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/streams/{name}/push` | 列出目标与运行态 |
| POST | `/api/streams/{name}/push` | 新增，body `{"url":"rtmp://..."}` |
| PUT | `/api/push/{id}` | 启停，body `{"enabled":true/false}` |
| DELETE | `/api/push/{id}` | 删除并立即断开 |

```bash
TOKEN=...   # POST /api/login 拿到
curl -X POST http://127.0.0.1:18080/api/streams/cam1/push \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"url":"rtmp://push.example.com/live/你的推流码"}'
```

## 配置

### 配置文件（推荐）

首次启动会在数据目录自动生成 `config.json`，**改文件重启即可生效，不必记环境变量**：

```
%ProgramData%\rg\config.json      # Windows
/var/lib/rg/config.json           # Linux（容器内是 /data/config.json）
```

生成的内容就是全部可配置项，含默认值：

```json
{
  "listen": "0.0.0.0:8080",
  "data_dir": "C:\\ProgramData\\rg",
  "rtsp_port": 8554,
  "rtsp_bind": "0.0.0.0",
  "always_on": true,
  "sample_every": 30,
  "log_level": "info",
  "andmu_bridge_enabled": true,
  "andmu_bridge_node": "node",
  "andmu_bridge_script": "",
  "andmu_bridge_port": 1985,
  "andmu_bridge_profile": "",
  "andmu_bridge_edge_bin": "",
  "andmu_bridge_max_streams": 8,
  "andmu_bridge_headless": false,
  "andmu_bridge_watch_seconds": 30
}
```

优先级：**环境变量 > `config.json` > 内置默认值**。用 `RG_CONFIG` 可以指定别的配置文件路径。

### 无头模式（不弹浏览器窗口）

把 `andmu_bridge_headless` 设为 `true`，取流时浏览器在后台运行，不出现窗口：

```json
"andmu_bridge_headless": true
```

> 首次登录和目时如果遇到**图形验证码**，需要临时改回 `false` 手动过一次验证（登录态会存进
> profile，之后可以再打开无头模式）。Docker 镜像默认就是无头（容器里没有桌面）。

### 环境变量

环境变量仍然全部可用，主要用于 Docker 与临时覆盖：

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `RG_LISTEN` | `0.0.0.0:8080` | 管理面监听 |
| `RG_DATA_DIR` | `%ProgramData%\rg` / `/var/lib/rg` | 数据目录 |
| ~~`RG_GO2RTC_API`~~ | 已废弃 | go2rtc 已内嵌，进程内直连（保留仅为兼容旧配置） |
| ~~`RG_GO2RTC_BIN`~~ | 已废弃 | go2rtc 已编译进 exe，无需外部二进制 |
| `RG_CONFIG` | 空 | 指定 JSON 配置文件路径，留空则用数据目录下的 `config.json` |
| `RG_MASTER_PASSPHRASE` | 空 | 启动时用该主密码解锁凭据库（Linux/Docker 自动解锁用）。**只支持环境变量，不写进配置文件**，避免主密码明文落盘 |
| `RG_RTSP_PORT` | `8554` | RTSP 输出端口 |
| `RG_RTSP_BIND` | `0.0.0.0` | RTSP/WebRTC 监听地址；只想本机拉流时设为 `127.0.0.1` |
| `RG_ANDMU_BRIDGE_ENABLED` | `true` | 启用和目 bridge |
| `RG_ANDMU_BRIDGE_PORT` | `1985` | bridge HTTP/HLS 端口 |
| `RG_ANDMU_BRIDGE_NODE` | 包内 `runtime/node.exe` | Node 运行时；留空时按「包内 > PATH」顺序查找 |
| `RG_ANDMU_BRIDGE_SCRIPT` | exe 同目录 `bridge/andmu-bridge/index.js` | bridge 脚本路径 |
| `RG_ANDMU_BRIDGE_PROFILE` | 数据目录下 `edge-bridge-profile` | 浏览器 profile |
| `RG_ANDMU_BRIDGE_EDGE_BIN` | 自动查找 | 浏览器路径；顺序为 包内 `chromium/` > 系统 Edge > Chrome |
| `RG_ANDMU_BRIDGE_MAX_STREAMS` | `8` | 最大并发采集路数 |
| `RG_ANDMU_BRIDGE_HEADLESS` | `false` | 无头模式，不弹浏览器窗口 |
| `RG_ANDMU_BRIDGE_WATCH_SECONDS` | `30` | 插件巡检间隔（秒） |

## 项目结构

```
rg/
  cmd/rg/main.go          入口
  internal/
    config/               JSON + env 覆盖
    store/                SQLite + 迁移 + CRUD
    crypto/               AES-GCM + Argon2id + 轮转
    backup/               全量导入导出
    go2rtc/               内嵌 go2rtc 客户端（进程内直连 + 兼容 HTTP 模式）
    bridge/               andmu-bridge 子进程管理与配置生成
    push/                 推流目标管理（重连、状态、启停）
  third_party/go2rtc/     go2rtc v1.9.12 完整源码（MIT），含 rgbridge 桥接包
    alert/                采样 + 规则 + 通知
    api/                  HTTP handler + 鉴权 + 静态资源
    model/                领域模型
  bridge/andmu-bridge/    和目多路采集桥（Node 22，无第三方依赖）
  web/                    内嵌前端（embed.FS）
  deploy/Dockerfile
  scripts/build-windows.bat
  scripts/start-rg.bat    Windows 发布包一键启动
```

## 开发与测试

```bash
go test ./...                                  # Go 全量测试
cd bridge/andmu-bridge && npm test             # bridge 单元测试（node --test）
go build -o rg.exe ./cmd/rg                    # Windows 构建
```

## CI / 发布流水线

| 工作流 | 触发 | 产物 |
|---|---|---|
| `ci.yml` | 每次 push / PR | `go vet`、`go test`、Windows+Linux 交叉编译检查、bridge 测试 |
| `release.yml` | 推送 `v*` 标签（或手动触发） | Windows `amd64` / `arm64` 生产版 zip、Linux `amd64` / `arm64` tar.gz、`checksums.txt`，自动创建 GitHub Release |
| `docker.yml` | push 到 `main`、推送 `v*` 标签 | `linux/amd64,linux/arm64` 多架构镜像，推送 GHCR 与 Docker Hub |

**Docker Hub 首次配置**（一次性）：

1. Docker Hub 仓库默认取「`DOCKERHUB_USERNAME`/open-ga」，工作流首次推送时会自动创建；
   如需固定仓库名，在仓库 Variables 中设置 `DOCKERHUB_IMAGE`
2. Docker Hub → Account settings → Security → New Access Token
3. GitHub 仓库 → Settings → Secrets and variables → Actions，添加：
   - `DOCKERHUB_USERNAME`：Docker Hub 用户名
   - `DOCKERHUB_TOKEN`：上一步生成的访问令牌（不要用登录密码）

未配置 Secrets 时，镜像仍会推送到 GHCR（`ghcr.io/wuben007/open-ga`），Docker Hub 步骤自动跳过。
Token 需具备 **Read & Write** 权限，否则推送会报 `insufficient_scope`。

**发行新版本**：

```bash
git tag v0.1.0
git push origin v0.1.0
```

推送标签后自动编译生产版、创建 Release 并推送镜像标签 `0.1.0` / `0.1`。

## 许可证

MIT，见 [LICENSE](LICENSE)。

