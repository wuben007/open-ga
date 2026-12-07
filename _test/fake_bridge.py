#!/usr/bin/env python
"""模拟 andmu-bridge 的 HLS 服务：把 /hls/<任意key>/<文件> 映射到本地直播 HLS 目录。

用途：在没接真实摄像头的情况下，验证 rg 生成的 cmcc-v1 源地址
(http://127.0.0.1:1985/hls/{mac}/index.m3u8) 能否被 go2rtc 正常消费。
"""
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'hlslive', 'AA')
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 1985


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        path = self.path.split('?')[0]
        name = os.path.basename(path)
        full = os.path.join(ROOT, name)
        if not path.startswith('/hls/') or not os.path.isfile(full):
            self.send_response(404)
            self.end_headers()
            return
        data = open(full, 'rb').read()
        ctype = 'application/vnd.apple.mpegurl' if name.endswith('.m3u8') else 'video/mp2t'
        self.send_response(200)
        self.send_header('Content-Type', ctype)
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


if __name__ == '__main__':
    ThreadingHTTPServer(('127.0.0.1', PORT), Handler).serve_forever()
