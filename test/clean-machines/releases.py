#!/usr/bin/env python3
"""Serves a folder made by install/release the way a GitHub releases page does: releases.py FOLDER [PORT]"""
import http.server
import pathlib
import sys
import threading
import urllib.parse


def serve(dist, port=0):
    class Releases(http.server.SimpleHTTPRequestHandler):
        def translate_path(self, path):  # only the last part names a file
            return str(pathlib.Path(dist) / pathlib.PurePosixPath(urllib.parse.urlsplit(path).path).name)

        def log_message(self, *a):
            pass

    return http.server.ThreadingHTTPServer(("127.0.0.1", port), Releases)


def in_background(dist):
    s = serve(dist)
    threading.Thread(target=s.serve_forever, daemon=True).start()
    return f"http://127.0.0.1:{s.server_port}"


if __name__ == "__main__":
    serve(sys.argv[1], int(sys.argv[2]) if len(sys.argv) > 2 else 8765).serve_forever()
