# andmu-bridge

把和目（andmu）CMCC-V1 等 P2P 摄像头转换成 go2rtc 可读取的 HLS 流。

## 为什么需要它

CMCC-V1 不开放 LAN RTSP/ONVIF，只走和目云 P2P 中继 + 私有协议 + H.265。go2rtc 没有对应 source，因此先由浏览器解码，再通过 WebCodecs 重新编码为 H.264 Annex-B，封装成 MPEG-TS/HLS 供 go2rtc 拉取。

## 依赖

- Node.js 22+（使用内置 `WebSocket`/`fetch`，无需 npm 安装）
- Microsoft Edge 或 Chrome
- 一个已登录或可提供账号密码的和目账号

## 配置（JSON）

```json
{
  "listen": "127.0.0.1:1985",
  "edge_bin": "",
  "user_data_dir": "./edge-bridge-profile",
  "debug_port": 9223,
  "hls_dir": "./hls",
  "max_streams": 8,
  "fps": 12,
  "keyframe_every": 24,
  "refresh_seconds": 240,
  "headless": false,
  "account": "",
  "password": "",
  "streams": [
    { "name": "andmu_aabbccddeeff", "mac": "AABBCCDDEEFF", "cam_id": "12345678", "account": "xxx", "password": "xxx" }
  ]
}
```

`streams` 为空时会采集该账号下全部在线设备。`account/password` 为空时使用浏览器 profile 中保存的凭据。

`headless: true`（或环境变量 `ANDMU_BRIDGE_HEADLESS=1`）以无头模式启动浏览器，容器内必须开启。
启动时会固定带上 `--no-sandbox` 与 `--disable-dev-shm-usage`，以便在 Docker 中以 root 运行。

启动：

```bash
node index.js --config=./bridge.json
```

## HTTP 接口

- `GET /health`：运行状态与每路帧数
- `GET /devices`：当前账号下发现的摄像头
- `POST /discover`：`{"account":"...","password":"..."}`，重新登录并发现全部设备
- `GET /hls/<mac>/index.m3u8`：HLS 播放列表
- `GET /hls/<mac>/seg-000001.ts`：TS 分片

## 多设备处理

1. 调用 `/v3/dhap/cms/queryUserCameraList` 自动分页拉取账号下全部设备。
2. 按 `mac`/`cam_id` 匹配配置中的 `streams`；未配置则采集全部在线设备。
3. 每台设备独立打开一个播放器标签页，独立编码、独立 HLS 目录。
4. 播放器 URL 有效期 5 分钟，`refresh_seconds` 到期自动重建标签页。
5. 并发上限由 `max_streams` 控制，避免打开过多标签页导致机器过载。

## 安全说明

账号密码只存在于进程内存与 RG 的加密凭据库中；浏览器保存的密码由 CryptoJS AES192 加密存储，bridge 仅在内存中解密。日志只输出脱敏手机号。
