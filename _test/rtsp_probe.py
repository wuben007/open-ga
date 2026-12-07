"""最小 RTSP 客户端，行为尽量贴近 VLC：OPTIONS -> DESCRIBE -> SETUP -> PLAY，
然后统计 RTP 包。用来验证 go2rtc 的 RTSP 输出到底能不能订上。

用法: python rtsp_probe.py <host> <port> <stream> [user] [pass] [seconds]
"""
import base64
import socket
import sys
import time


class RTSP:
    def __init__(self, host, port, timeout=8):
        self.sock = socket.create_connection((host, port), timeout=timeout)
        self.sock.settimeout(timeout)
        self.cseq = 0
        self.buf = b""

    def _next_cseq(self):
        self.cseq += 1
        return self.cseq

    def request(self, method, url, headers=None):
        self.cseq += 1
        lines = ["%s %s RTSP/1.0" % (method, url), "CSeq: %d" % self.cseq]
        for k, v in (headers or {}).items():
            lines.append("%s: %s" % (k, v))
        data = ("\r\n".join(lines) + "\r\n\r\n").encode()
        self.sock.sendall(data)
        return self.read_response()

    def read_response(self):
        while b"\r\n\r\n" not in self.buf:
            chunk = self.sock.recv(65536)
            if not chunk:
                raise RuntimeError("连接被关闭")
            self.buf += chunk
        head, self.buf = self.buf.split(b"\r\n\r\n", 1)
        text = head.decode("latin1")
        lines = text.split("\r\n")
        status = lines[0]
        hdrs = {}
        for line in lines[1:]:
            if ":" in line:
                k, v = line.split(":", 1)
                hdrs[k.strip().lower()] = v.strip()
        body = b""
        if "content-length" in hdrs:
            need = int(hdrs["content-length"])
            while len(self.buf) < need:
                chunk = self.sock.recv(65536)
                if not chunk:
                    break
                self.buf += chunk
            body, self.buf = self.buf[:need], self.buf[need:]
        return status, hdrs, body

    def read_interleaved(self, seconds):
        """统计 RTP 包数量；$ 后面是 channel(1) + length(2) + payload。"""
        packets = 0
        payload_bytes = 0
        deadline = time.time() + seconds
        self.sock.settimeout(1.0)
        while time.time() < deadline:
            if self.buf[:1] == b"$" and len(self.buf) >= 4:
                ch = self.buf[1]
                ln = int.from_bytes(self.buf[2:4], "big")
                if len(self.buf) < 4 + ln:
                    try:
                        self.buf += self.sock.recv(65536)
                    except socket.timeout:
                        continue
                    continue
                pkt, self.buf = self.buf[4:4 + ln], self.buf[4 + ln:]
                if ch % 2 == 0:
                    packets += 1
                    payload_bytes += ln
                continue
            try:
                chunk = self.sock.recv(65536)
            except socket.timeout:
                continue
            if not chunk:
                break
            self.buf += chunk
        return packets, payload_bytes


def main():
    host = sys.argv[1]
    port = int(sys.argv[2])
    stream = sys.argv[3]
    user = sys.argv[4] if len(sys.argv) > 4 else ""
    password = sys.argv[5] if len(sys.argv) > 5 else ""
    seconds = float(sys.argv[6]) if len(sys.argv) > 6 else 3.0

    url = "rtsp://%s:%d/%s" % (host, port, stream)
    print("== 目标 %s" % url)
    rtsp = RTSP(host, port)

    st, hdrs, _ = rtsp.request("OPTIONS", url)
    print("OPTIONS ->", st, "| Public:", hdrs.get("public", "-"))

    auth = {}
    if user:
        token = base64.b64encode(("%s:%s" % (user, password)).encode()).decode()
        auth["Authorization"] = "Basic " + token

    st, hdrs, sdp = rtsp.request("DESCRIBE", url, dict(auth, Accept="application/sdp"))
    print("DESCRIBE ->", st)
    if st.startswith("RTSP/1.0 401"):
        print("  需要鉴权（WWW-Authenticate: %s）" % hdrs.get("www-authenticate", "-"))
        if not user:
            print("  ✗ 未提供账号密码，VLC 在这里就会放弃")
            return 2
        st, hdrs, sdp = rtsp.request("DESCRIBE", url, dict(auth, Accept="application/sdp"))
        print("DESCRIBE(带凭据) ->", st)
    if not st.startswith("RTSP/1.0 200"):
        print("  ✗ DESCRIBE 失败：", sdp[:200].decode("latin1", "ignore"))
        return 3

    text = sdp.decode("latin1", "ignore")
    for line in text.splitlines():
        if line.startswith(("m=", "a=rtpmap", "a=control", "a=fmtp")):
            print("  SDP", line)

    ctrl = None
    for line in text.splitlines():
        if line.startswith("a=control:"):
            ctrl = line.split(":", 1)[1]
            break
    track = ctrl if ctrl and ctrl.startswith("rtsp://") else url + "/" + (ctrl or "track1")

    st, hdrs, _ = rtsp.request("SETUP", track,
                               dict(auth, Transport="RTP/AVP/TCP;unicast;interleaved=0-1"))
    print("SETUP ->", st, "| Transport:", hdrs.get("transport", "-"))
    if not st.startswith("RTSP/1.0 200"):
        return 4

    st, hdrs, _ = rtsp.request("PLAY", url, dict(auth, Range="npt=0.000-"))
    print("PLAY ->", st)
    if not st.startswith("RTSP/1.0 200"):
        return 5

    packets, size = rtsp.read_interleaved(seconds)
    print("RTP: %d 个包 / %.1f KB（%.1f 秒）" % (packets, size / 1024.0, seconds))
    if packets == 0:
        print("  ✗ 一个包都没收到")
        return 6
    print("  ✓ 收到媒体数据，RTSP 订阅成功")
    return 0


if __name__ == "__main__":
    sys.exit(main())
