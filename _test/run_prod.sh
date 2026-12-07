#!/bin/bash
# 生产路径端到端：cmcc-v1 流 -> 插件 HLS 地址 -> go2rtc -> RTSP -> VLC
set -u
cd "$(dirname "$0")/.."

export RG_DATA_DIR='D:\temp\rgprod'
export RG_LISTEN='127.0.0.1:18097'
export RG_RTSP_PORT='8554'
export RG_RTSP_BIND='127.0.0.1'
export RG_MASTER_PASSPHRASE='test-pass-123'
export RG_ANDMU_BRIDGE_ENABLED='false'

rm -rf /d/temp/rgprod
mkdir -p /d/temp/rgprod

# 假插件：1985 端口提供 /hls/<key>/index.m3u8
python _test/fake_bridge.py 1985 > /tmp/fakebridge.log 2>&1 &
FB=$!
sleep 2
curl -s -o /dev/null -w "fake-bridge=%{http_code}\n" http://127.0.0.1:1985/hls/whatever/index.m3u8

./rg.exe > /tmp/rgprod.log 2>&1 &
RG=$!
sleep 8

TOKEN=$(curl -s -m 5 -X POST http://127.0.0.1:18097/api/login \
  -H 'Content-Type: application/json' -d '{"username":"admin","password":"adminpass123"}' \
  | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
curl -s -o /dev/null -m 5 -X POST http://127.0.0.1:18097/api/key/init \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' -d '{"passphrase":"master-1234"}'

echo "== 建 cmcc-v1 流（走内置模板）=="
curl -s -m 10 -X POST http://127.0.0.1:18097/api/streams \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"cam1","plugin_type":"cmcc-v1","enabled":true,"fields":{"mac":"AA:BB:CC:DD:EE:01","account":"13800000000","password":"pw123456"}}' \
  | python -c 'import sys,json;d=json.load(sys.stdin);print("source =",d.get("source_template"))'

sleep 5
echo "== go2rtc 流状态 =="
curl -s -m 5 http://127.0.0.1:1984/api/streams | python -c "
import sys,json
d=json.load(sys.stdin)
for name,info in d.items():
    if name!='cam1': continue
    for p in info.get('producers') or []:
        print('  state', p.get('state'), '| codec', p.get('codec'), '| recv', p.get('bytes_recv'), '| err', p.get('error'))
"

USER=$(python -c "import re;s=open(r'D:\temp\rgprod\go2rtc.yaml',encoding='utf-8').read();print(re.search(r'\"username\": \"([^\"]+)\"',s).group(1))")
PASS=$(python -c "import re;s=open(r'D:\temp\rgprod\go2rtc.yaml',encoding='utf-8').read();print(re.search(r'\"password\": \"([^\"]+)\"',s).group(1))")

echo "== RTSP 探测 =="
python _test/rtsp_probe.py 127.0.0.1 8554 cam1 "$USER" "$PASS" ${PROBE_SECS:-4} 2>&1 | tail -12

echo "== go2rtc 流状态（拉流后）=="
curl -s -m 5 http://127.0.0.1:1984/api/streams | python -c "
import sys,json
d=json.load(sys.stdin)
for name,info in d.items():
    if name!='cam1': continue
    for p in info.get('producers') or []:
        print('  state', p.get('state'), '| codec', p.get('codec'), '| recv', p.get('bytes_recv'))
"

echo "== VLC 订阅 =="
if [ "${SKIP_VLC:-0}" != "1" ]; then
  "/c/Program Files/VideoLAN/VLC/vlc.exe" -I dummy --vout=dummy --aout=dummy --run-time=8 \
    --play-and-exit -vv --rtsp-tcp "rtsp://$USER:$PASS@127.0.0.1:8554/cam1" > _test/vlc-prod.log 2>&1 || true
fi

echo "== 日志 =="
grep -aE "注册|hlstest|cam1|go2rtc" /tmp/rgprod.log | tail -5

kill $RG $FB 2>/dev/null
sleep 1
