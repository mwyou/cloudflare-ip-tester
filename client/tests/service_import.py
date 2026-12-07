"""Exercise the client against the repository's CDN service on loopback."""

from concurrent.futures import ThreadPoolExecutor
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
from urllib.parse import parse_qs, urlsplit
from urllib.request import Request, urlopen

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "app"))
from automation import Settings, Status, make_dashboard


def check(executable):
    status = Status(None, Settings(domain="example.org"))
    status.update(ranked_results=[
        {"ip": "192.0.2.1", "latency_ms": 10, "bandwidth_mbps": 5, "received": 4},
        {"ip": "192.0.2.2", "latency_ms": 20, "bandwidth_mbps": 9, "received": 4},
        {"ip": "192.0.2.3", "received": 0},
    ])
    with ThreadingHTTPServer(("127.0.0.1", 0), make_dashboard(status)) as upstream:
        threading.Thread(target=upstream.serve_forever, daemon=True).start()
        try:
            with tempfile.TemporaryDirectory() as data, ThreadPoolExecutor(1) as reader:
                env = dict(os.environ, CDN_SERVICE_URL=f"http://127.0.0.1:{upstream.server_port}",
                           WARP_LISTEN="127.0.0.1:0", WARP_ACCESS_TOKEN="", WARP_DATA_DIR=data,
                           LOCALAPPDATA=data)
                args = [executable, "--serve"] if os.name == "nt" else [executable]
                with subprocess.Popen(args, env=env, stdout=subprocess.PIPE, text=True) as client:
                    try:
                        url = urlsplit(reader.submit(client.stdout.readline).result(timeout=15).strip())
                        assert url.hostname == "127.0.0.1"
                        token = parse_qs(url.fragment)["key"][0]
                        request = Request(f"http://{url.netloc}/api/cdn-service", data=b"{}",
                                          headers={"Authorization": f"Bearer {token}",
                                                   "Content-Type": "application/json"})
                        with urlopen(request, timeout=10) as response:
                            rows = json.load(response)
                        assert [(r["ip"], r["bandwidth_mbps"]) for r in rows] == [
                            ("192.0.2.2", 9), ("192.0.2.1", 5)]
                    finally:
                        client.kill()
        finally:
            upstream.shutdown()


if __name__ == "__main__":
    check(str(Path(sys.argv[1]).resolve()))
    print("CDN service import passed")
