#!/bin/bash
# 用真实 VLC 订阅 RTSP，分别验证默认(UDP 优先)与强制 TCP 两种方式
set -u
cd "$(dirname "$0")/.."

export RG_DATA_DIR='D:\temp\rgvlc'
export RG_LISTEN='127.0.0.1:18098'
export RG_RTSP_PORT='8554'
export RG_RTSP_BIND='127.0.0.1'
export RG_MASTER_PASSPHRASE='test-pass-123'
export RG_ANDMU_BRIDGE_ENABLED='false'

rm -rf /d/temp/rgvlc
mkdir -p /d/temp/rgvlc

./rg.exe > /tmp/rgvlc.log 2>&1 &
RG_PID=$!
sleep 8

TOKEN=$(curl -s -m 5 -X POST http://127.0.0.1:18098/api/login \
  -H 'Content-Type: application/json' -d '{"username":"admin","password":"adminpass123"}' \
  | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
curl -s -o /dev/null -m 5 -X POST http://127.0.0.1:18098/api/key/init \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' -d '{"passphrase":"master-1234"}'
curl -s -o /dev/null -m 10 -X POST http://127.0.0.1:18098/api/streams \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"hlstest","plugin_type":"rtsp","enabled":true,"fields":{"url":"http://127.0.0.1:9108/AA/index.m3u8"}}'
sleep 3

USER=$(python -c "import re;s=open(r'D:\temp\rgvlc\go2rtc.yaml',encoding='utf-8').read();print(re.search(r'\"username\": \"([^\"]+)\"',s).group(1))")
PASS=$(python -c "import re;s=open(r'D:\temp\rgvlc\go2rtc.yaml',encoding='utf-8').read();print(re.search(r'\"password\": \"([^\"]+)\"',s).group(1))")
URL="rtsp://$USER:$PASS@127.0.0.1:8554/hlstest"
echo "URL=${URL/$PASS/***}"

VLC="/c/Program Files/VideoLAN/VLC/vlc.exe"

echo "===== A. VLC 默认方式（UDP 优先）====="
"$VLC" -I dummy --vout=dummy --aout=dummy --run-time=8 --play-and-exit -vv "$URL" > _test/vlc-rtsp-a.log 2>&1 || true
echo "exit=$?"

echo "===== B. VLC 强制 TCP ====="
"$VLC" -I dummy --vout=dummy --aout=dummy --run-time=8 --play-and-exit -vv --rtsp-tcp "$URL" > _test/vlc-rtsp-b.log 2>&1 || true
echo "exit=$?"

echo "===== C. VLC 录制成文件（验证真有媒体）====="
rm -f _test/rec.ts
"$VLC" -I dummy --vout=dummy --aout=dummy --run-time=8 --play-and-exit --rtsp-tcp \
  --sout='#std{access=file,mux=ts,dst=_test/rec.ts}' "$URL" > _test/vlc-rtsp-c.log 2>&1 || true
ls -lh _test/rec.ts 2>/dev/null || echo "无录制文件"

kill $RG_PID 2>/dev/null
sleep 1
