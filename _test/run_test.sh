#!/bin/bash
# 本地端到端验证：rg.exe -> go2rtc -> RTSP 订阅
set -u
cd /d/workbuddy/wukx_ai/2026-12-04-13-13-59/rg
TEST=/d/workbuddy/wukx_ai/2026-12-04-13-13-59/rg/_test
rm -rf "$TEST/data"
mkdir -p "$TEST/data"

export RG_DATA_DIR='D:\workbuddy\wukx_ai\2026-12-04-13-13-59\rg\_test\data'
export RG_LISTEN='127.0.0.1:18080'
export RG_RTSP_BIND='0.0.0.0'
export RG_RTSP_PORT='8554'
export RG_ANDMU_BRIDGE_ENABLED='0'
export RG_MASTER_PASSPHRASE='test-pass-123'

python "$TEST/serve_h264.py" 9100 > "$TEST/serve.log" 2>&1 &
SERVE=$!
./rg.exe > "$TEST/rg.log" 2>&1 &
RG=$!
sleep 6

echo "== 1. 健康检查 =="
curl -s -m 5 http://127.0.0.1:18080/api/health; echo

TOKEN=$(curl -s -m 5 -X POST http://127.0.0.1:18080/api/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"adminpass123"}' | python -c 'import sys,json;print(json.load(sys.stdin).get("token",""))')
echo "token=${TOKEN:0:8}..."
curl -s -o /dev/null -m 5 -X POST http://127.0.0.1:18080/api/key/init -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' -d '{"passphrase":"master-1234"}'

echo "== 2. 建一路测试流（源=本地 H.264） =="
curl -s -m 10 -X POST http://127.0.0.1:18080/api/streams -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"camtest","plugin_type":"rtsp","enabled":true,"fields":{"url":"http://127.0.0.1:9100/test.h264"}}' | head -c 300
echo
sleep 4
echo "-- 流状态 --"
curl -s -m 5 -X POST -H "X-RG-Token: $TOKEN" http://127.0.0.1:18080/api/streams/camtest/test; echo

echo "== 3. 本机 RTSP（127.0.0.1，免鉴权） =="
python "$TEST/rtsp_probe.py" 127.0.0.1 8554 camtest "" "" 3

CRED=$(curl -s -m 5 -H "X-RG-Token: $TOKEN" http://127.0.0.1:18080/api/streams/camtest/credentials)
U=$(echo "$CRED" | python -c 'import sys,json;print(json.load(sys.stdin).get("username",""))')
P=$(echo "$CRED" | python -c 'import sys,json;print(json.load(sys.stdin).get("password",""))')
LAN=$(python -c "import socket;s=socket.socket();s.connect(('223.5.5.5',53));print(s.getsockname()[0])")
echo "== 4. 局域网地址 $LAN:8554，无凭据 =="
python "$TEST/rtsp_probe.py" "$LAN" 8554 camtest "" "" 2
echo "== 5. 局域网地址 $LAN:8554，带凭据 =="
python "$TEST/rtsp_probe.py" "$LAN" 8554 camtest "$U" "$P" 3

echo "== 6. cmcc-v1 模板（hls:// 源）是否能被 go2rtc 接受 =="
curl -s -m 10 -X POST http://127.0.0.1:18080/api/streams -H "X-RG-Token: $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"camcmcc","plugin_type":"cmcc-v1","enabled":true,"fields":{"mac":"AA:BB:CC:DD:EE:99","account":"13800000000","password":"pw123456"}}' | head -c 200
echo
sleep 3
curl -s -m 8 -X POST -H "X-RG-Token: $TOKEN" http://127.0.0.1:18080/api/streams/camcmcc/test; echo

echo "== 7. 清理 =="
kill $SERVE 2>/dev/null
RGPID=$(tasklist //FI "IMAGENAME eq rg.exe" //FO CSV //NH | head -1 | cut -d, -f2 | tr -d '"')
taskkill //F //PID "$RGPID" >/dev/null 2>&1
echo "done"
