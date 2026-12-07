#!/bin/bash
# 用真实 VLC 验证 RTSP 订阅
set -u
cd /d/workbuddy/wukx_ai/2026-12-04-13-13-59/rg
TEST=/d/workbuddy/wukx_ai/2026-12-04-13-13-59/rg/_test
VLC="/c/Program Files/VideoLAN/VLC/vlc.exe"
rm -rf "$TEST/data"
mkdir -p "$TEST/data"

export RG_DATA_DIR='D:\workbuddy\wukx_ai\2026-12-04-13-13-59\rg\_test\data'
export RG_LISTEN='127.0.0.1:18080'
export RG_RTSP_BIND='0.0.0.0'
export RG_RTSP_PORT='8554'
export RG_ANDMU_BRIDGE_ENABLED='0'
export RG_MASTER_PASSPHRASE='test-pass-123'

python -m http.server 9101 --bind 127.0.0.1 --directory "$TEST/hlsroot" > "$TEST/http.log" 2>&1 &
HTTP=$!
./rg.exe > "$TEST/rg.log" 2>&1 &
sleep 6

TOKEN=$(curl -s -m 5 -X POST http://127.0.0.1:18080/api/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"adminpass123"}' | python -c 'import sys,json;print(json.load(sys.stdin).get("token",""))')
curl -s -o /dev/null -m 5 -X POST http://127.0.0.1:18080/api/key/init -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' -d '{"passphrase":"master-1234"}'

echo "== 建流：修正后的源（http://...m3u8，去掉 hls://） =="
curl -s -m 10 -X POST http://127.0.0.1:18080/api/streams -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"hlsfix","plugin_type":"rtsp","enabled":true,"fields":{"url":"http://127.0.0.1:9101/AA/index.m3u8"}}' | head -c 160
echo
sleep 5
echo "-- 诊断 --"
curl -s -m 8 -X POST -H "X-RG-Token: $TOKEN" http://127.0.0.1:18080/api/streams/hlsfix/test; echo

echo
echo "== VLC 默认传输（先 UDP） =="
"$VLC" -I dummy --vout=dummy --aout=dummy --run-time=6 --play-and-exit -vv \
  "rtsp://127.0.0.1:8554/hlsfix" > "$TEST/vlc-udp.log" 2>&1
echo "exit=$?"
grep -aE "461|Transport|RTP/AVP|using demux|video decoder|no suitable|error|failed" "$TEST/vlc-udp.log" | head -12

echo
echo "== VLC 强制 TCP =="
"$VLC" -I dummy --vout=dummy --aout=dummy --rtsp-tcp --run-time=6 --play-and-exit -vv \
  "rtsp://127.0.0.1:8554/hlsfix" > "$TEST/vlc-tcp.log" 2>&1
echo "exit=$?"
grep -aE "461|Transport|RTP/AVP|using demux|video decoder|no suitable|error|failed" "$TEST/vlc-tcp.log" | head -12

echo
echo "== 不存在的流（模拟源没注册时的现象） =="
"$VLC" -I dummy --vout=dummy --aout=dummy --rtsp-tcp --run-time=4 --play-and-exit \
  "rtsp://127.0.0.1:8554/notexist" > "$TEST/vlc-404.log" 2>&1
echo "exit=$?"
grep -aE "404|error|failed|无法" "$TEST/vlc-404.log" | head -6

kill $HTTP 2>/dev/null
RGPID=$(tasklist //FI "IMAGENAME eq rg.exe" //FO CSV //NH | head -1 | cut -d, -f2 | tr -d '"')
taskkill //F //PID "$RGPID" >/dev/null 2>&1
echo "done"
