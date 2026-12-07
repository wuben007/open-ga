#!/bin/bash
# 起服务 + 造流 + 推流目标，然后用真实浏览器截图确认界面
set -u
cd "$(dirname "$0")/.."

export RG_DATA_DIR='D:\temp\rgpush2'
export RG_LISTEN='127.0.0.1:18098'
export RG_RTSP_PORT='8554'
export RG_RTSP_BIND='127.0.0.1'
export RG_MASTER_PASSPHRASE='test-pass-123'
export RG_ANDMU_BRIDGE_ENABLED='false'

rm -rf /d/temp/rgpush2 /d/temp/edge-profile-push
mkdir -p /d/temp/rgpush2
API=http://127.0.0.1:18098

node _test/live_hls.js > /tmp/livehls2.log 2>&1 &
LH=$!
python _test/fake_bridge.py 1985 > /tmp/fakebridge2.log 2>&1 &
FB=$!
node /d/temp/rtmpsink/sink.js > /tmp/sink2.log 2>&1 &
SK=$!
sleep 4

./rg.exe > /tmp/rgpush2.log 2>&1 &
RG=$!
sleep 8

TOKEN=$(curl -s -m 5 -X POST $API/api/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"adminpass123"}' | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
curl -s -o /dev/null -m 5 -X POST $API/api/key/init -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' -d '{"passphrase":"master-1234"}'
curl -s -o /dev/null -m 10 -X POST $API/api/streams -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"cam1","plugin_type":"cmcc-v1","enabled":true,"fields":{"mac":"AA:BB:CC:DD:EE:01","account":"13800000000","password":"pw123456"}}'
sleep 3
curl -s -o /dev/null -m 10 -X POST $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"url":"rtmp://127.0.0.1:1935/live/testkey"}'
sleep 3

node /d/temp/rtmpsink/ui_check.js
RC=$?

kill $RG $SK $FB $LH 2>/dev/null
wait 2>/dev/null
exit $RC
