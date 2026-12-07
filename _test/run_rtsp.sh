#!/bin/bash
# 端到端验证：直播 HLS -> go2rtc -> RTSP
set -u
cd "$(dirname "$0")/.."

export RG_DATA_DIR='D:\temp\rgrtsp'
export RG_LISTEN='127.0.0.1:18099'
export RG_RTSP_PORT='8554'
export RG_RTSP_BIND='127.0.0.1'
export RG_MASTER_PASSPHRASE='test-pass-123'
export RG_ANDMU_BRIDGE_ENABLED='false'

rm -rf /d/temp/rgrtsp
mkdir -p /d/temp/rgrtsp

./rg.exe > /tmp/rgrtsp.log 2>&1 &
RG_PID=$!
sleep 8

echo "== 1. 登录 =="
TOKEN=$(curl -s -m 5 -X POST http://127.0.0.1:18099/api/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"adminpass123"}' \
  | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
echo "token=${TOKEN:0:8}..."

echo "== 2. 初始化凭据库 =="
curl -s -o /dev/null -m 5 -X POST http://127.0.0.1:18099/api/key/init \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"passphrase":"master-1234"}'

echo "== 3. 建流（源指向本地直播 HLS）=="
curl -s -m 10 -X POST http://127.0.0.1:18099/api/streams \
  -H "X-RG-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"hlstest","plugin_type":"rtsp","enabled":true,"fields":{"url":"http://127.0.0.1:9108/AA/index.m3u8"}}' \
  | head -c 300
echo

sleep 6
echo "== 4. go2rtc 里的流状态 =="
curl -s -m 5 http://127.0.0.1:1984/api/streams | python -c "
import sys,json
d=json.load(sys.stdin)
for name,info in d.items():
    if name!='hlstest': continue
    ps=info.get('producers') or []
    print('stream', name, 'producers', len(ps))
    for p in ps:
        print('   state', p.get('state'), 'codec', p.get('codec'), 'bytes', p.get('bytes_recv'), 'err', p.get('error'))
"

echo "== 5. RTSP 凭据 =="
grep -A3 'rtsp' /d/temp/rgrtsp/go2rtc.yaml | head -8

echo "== 6. RTSP 协议探测 =="
USER=$(python -c "
import re
s=open(r'D:\temp\rgrtsp\go2rtc.yaml',encoding='utf-8').read()
m=re.search(r'\"username\": \"([^\"]+)\"',s) or re.search(r'username: (\S+)',s)
print(m.group(1) if m else '')
")
PASS=$(python -c "
import re
s=open(r'D:\temp\rgrtsp\go2rtc.yaml',encoding='utf-8').read()
m=re.search(r'\"password\": \"([^\"]+)\"',s) or re.search(r'password: (\S+)',s)
print(m.group(1) if m else '')
")
echo "user=$USER pass=${PASS:0:6}..."
python _test/rtsp_probe.py 127.0.0.1 8554 hlstest "$USER" "$PASS" 4 2>&1 | tail -30

echo "== 7. rg 日志（注册/错误）=="
grep -a "hlstest\|注册\|go2rtc" /tmp/rgrtsp.log | tail -8

echo "== 8. 清理 =="
kill $RG_PID 2>/dev/null
sleep 1
