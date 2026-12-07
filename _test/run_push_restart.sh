#!/bin/bash
# 验证推流目标在 rg 重启后自动恢复
set -u
cd "$(dirname "$0")/.."

export RG_DATA_DIR='D:\temp\rgpush3'
export RG_LISTEN='127.0.0.1:18099'
export RG_RTSP_PORT='8554'
export RG_RTSP_BIND='127.0.0.1'
export RG_MASTER_PASSPHRASE='test-pass-123'
export RG_ANDMU_BRIDGE_ENABLED='false'

rm -rf /d/temp/rgpush3
mkdir -p /d/temp/rgpush3
API=http://127.0.0.1:18099

node _test/live_hls.js > /tmp/livehls3.log 2>&1 &
LH=$!
python _test/fake_bridge.py 1985 > /tmp/fakebridge3.log 2>&1 &
FB=$!
node /d/temp/rtmpsink/sink.js > /tmp/sink3.log 2>&1 &
SK=$!
sleep 4

./rg.exe > /tmp/rgpush3a.log 2>&1 &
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
  -d '{"url":"rtmp://127.0.0.1:1935/live/persist"}'
sleep 6
echo "重启前："
curl -s -m 5 $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN" | python -c 'import sys,json;print(" ", [(t["state"]) for t in json.load(sys.stdin)["targets"]])'

echo "== 重启 rg =="
kill $RG 2>/dev/null
sleep 3
./rg.exe > /tmp/rgpush3b.log 2>&1 &
RG2=$!
sleep 10
TOKEN2=$(curl -s -m 5 -X POST $API/api/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"adminpass123"}' | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
echo "重启后："
for i in 1 2 3; do
  sleep 3
  curl -s -m 5 $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN2" | python -c 'import sys,json;print(" ", [(t["state"],t.get("last_error","")) for t in json.load(sys.stdin)["targets"]])'
done
echo "== 接收端日志（重启后应再次 POST_PUBLISH）=="
grep -c POST_PUBLISH /tmp/sink3.log
grep "推流" /tmp/rgpush3b.log | tail -3

kill $RG2 $SK $FB $LH 2>/dev/null
wait 2>/dev/null
echo DONE
