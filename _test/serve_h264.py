"""循环输出 Annex-B H.264 的极简 HTTP 服务，用来给 go2rtc 当测试源。"""
import http.server
import os
import socketserver
import sys
import time

FILE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "test.h264")
DATA = open(FILE, "rb").read()


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "video/h264")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()
        try:
            while True:
                # 分块发送，块前 4 字节长度（十六进制）
                for i in range(0, len(DATA), 8192):
                    chunk = DATA[i:i + 8192]
                    self.wfile.write(b"%x\r\n" % len(chunk) + chunk + b"\r\n")
                self.wfile.flush()
                time.sleep(0.04)  # 约等于 25fps 的发送节奏
        except (BrokenPipeError, ConnectionResetError):
            pass

    def log_message(self, *args):
        pass


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 9100
    print("serving h264 on 127.0.0.1:%d" % port, flush=True)
    Server(("127.0.0.1", port), Handler).serve_forever()
