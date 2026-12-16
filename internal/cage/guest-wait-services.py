import json
import time
import urllib.error
import urllib.request
from pathlib import Path


# A cold Debian guest (notably under Windows hosts) can need 80-90 seconds
# after the systemd restart before Chromium and its controller report ready.
# Keep a bounded budget with headroom; a ready browser still returns at once.
COLD_START_TIMEOUT = 180


def wait(config_path='/etc/workbench/browser-control.json', browser_url='http://127.0.0.1:18500/health', timeout=COLD_START_TIMEOUT):
    token = json.loads(Path(config_path).read_text())['token']
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    request = urllib.request.Request(browser_url, headers={'Authorization': 'Bearer ' + token})
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            with opener.open(request, timeout=2) as response:
                if json.loads(response.read(1024)).get('ready') is True:
                    return
        except (OSError, ValueError, urllib.error.URLError):
            pass
        time.sleep(1)
    raise SystemExit('Cage browser did not become ready within %d seconds. Inspect the guest service logs and retry.' % timeout)


if __name__ == '__main__':
    wait()
