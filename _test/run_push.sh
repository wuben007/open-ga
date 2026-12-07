#!/bin/bash
# 端到端验证：cmcc-v1 流 -> 界面 API 配置推流 -> 本地 RTMP 接收端
# 全程单进程内完成（沙箱会回收跨 shell 的后台子进程）
set -u
cd "$(dirname "$0")/.."

export RG_DATA_DIR='D:\temp\rgpush'
export RG_LISTEN='127.0.0.1:18098'
export RG_RTSP_PORT='8554'
export RG_RTSP_BIND='127.0.0.1'
export RG_MASTER_PASSPHRASE='test-pass-123'
export RG_ANDMU_BRIDGE_ENABLED='false'

rm -rf /d/temp/rgpush
mkdir -p /d/temp/rgpush

API=http://127.0.0.1:18098

# 1) 假插件：持续生成直播 HLS（模拟和目 bridge）
node _test/live_hls.js > /tmp/livehls.log 2>&1 &
LH=$!
python _test/fake_bridge.py 1985 > /tmp/fakebridge.log 2>&1 &
FB=$!
# 2) RTMP 接收端
node /d/temp/rtmpsink/sink.js > /tmp/sink.log 2>&1 &
SK=$!
sleep 4

./rg.exe > /tmp/rgpush.log 2>&1 &
RG=$!
sleep 8

TOKEN=$(curl -s -m 5 -X POST $API/api/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"adminpass123"}' | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
curl -s -o /dev/null -m 5 -X POST $API/api/key/init -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' -d '{"passphrase":"master-1234"}'

echo "== 建流 =="
curl -s -m 10 -X POST $API/api/streams -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"cam1","plugin_type":"cmcc-v1","enabled":true,"fields":{"mac":"AA:BB:CC:DD:EE:01","account":"13800000000","password":"pw123456"}}' \
  | python -c 'import sys,json;print("source =",json.load(sys.stdin).get("source_template"))'
sleep 4

echo "== 通过界面同款接口添加推流目标 =="
curl -s -m 10 -X POST $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"url":"rtmp://127.0.0.1:1935/live/testkey"}'
echo

for i in 1 2 3 4 5 6 7 8; do
  sleep 2
  curl -s -m 5 $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN" \
    | python -c 'import sys,json;d=json.load(sys.stdin);print("  status:",[(t["state"],t.get("last_error","")) for t in d["targets"]])'
done

echo "== RTMP 接收端日志 =="
cat /tmp/sink.log | tail -5
echo "== 拉一下接收端的 FLV，确认真的收到数据 =="
curl -s -m 3 -o /d/temp/rtmpsink/pulled.flv -w "http=%{http_code} bytes=%{size_download}\n" http://127.0.0.1:8011/live/testkey.flv
python - <<'EOF'
import os
p='/d/temp/rtmpsink/pulled.flv'
n=os.path.getsize(p) if os.path.exists(p) else 0
head=open(p,'rb').read(3) if n else b''
print('flv header:', head, 'size:', n)
EOF

echo "== 停止推流 =="
ID=$(curl -s -m 5 $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN" | python -c 'import sys,json;print(json.load(sys.stdin)["targets"][0]["id"])')
curl -s -m 10 -X PUT $API/api/push/$ID -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' -d '{"enabled":false}' | head -c 300
echo
sleep 3
curl -s -m 5 $API/api/streams/cam1/push -H "X-RG-Token: $TOKEN" | python -c 'import sys,json;print("  after stop:",[(t["state"],t["enabled"]) for t in json.load(sys.stdin)["targets"]])'
echo "== 接收端日志（应有 DONE_PUBLISH）=="
tail -3 /tmp/sink.log

echo "== rg 日志中的推流记录 =="
grep -i "推流" /tmp/rgpush.log | tail -6

kill $RG $SK $FB $LH 2>/dev/null
wait 2>/dev/null
echo DONE
