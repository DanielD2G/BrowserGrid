"""
StealthGrid — RAM consumption measurement per browser type.

Restarts the container between each browser to get clean baselines.
Creates 3 instances per browser and reports per-instance RAM delta.

Usage:
    python3 tests/test_ram.py                  # run measurement
    python3 tests/test_ram.py --label before   # tag output as "before"
"""

import argparse
import os
import subprocess
import sys
import time

import httpx

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
CONTAINER = os.environ.get("GRID_CONTAINER", "camoufoxgrid-grid-1")
BROWSERS = ["camoufox", "chromium", "firefox"]
INSTANCES = 5
SETTLE_SECS = 8


def get_mem_mib() -> float:
    out = subprocess.check_output(
        ["docker", "stats", CONTAINER, "--no-stream", "--format", "{{.MemUsage}}"],
        text=True,
        timeout=10,
    ).strip()
    raw = out.split("/")[0].strip()
    if "GiB" in raw:
        return float(raw.replace("GiB", "").strip()) * 1024
    if "MiB" in raw:
        return float(raw.replace("MiB", "").strip())
    return 0


def restart_container():
    subprocess.run(
        ["docker", "restart", CONTAINER],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    # Wait for health
    for _ in range(30):
        time.sleep(1)
        try:
            r = httpx.get(f"{GRID_URL}/api/health", timeout=3)
            if r.status_code == 200:
                return
        except Exception:
            pass
    raise RuntimeError("Container did not become healthy after restart")


def kill_all():
    data = httpx.get(f"{GRID_URL}/api/sessions", timeout=10).json()
    for s in data.get("sessions", []):
        httpx.delete(f"{GRID_URL}/api/sessions/{s['id']}", timeout=10)


def measure_browser(browser: str) -> dict:
    restart_container()
    time.sleep(SETTLE_SECS)
    baseline = get_mem_mib()

    sids = []
    for _ in range(INSTANCES):
        resp = httpx.post(
            f"{GRID_URL}/api/sessions",
            json={"browser_type": browser, "os": "windows"},
            timeout=120,
        )
        resp.raise_for_status()
        sids.append(resp.json()["id"])

    time.sleep(SETTLE_SECS)
    after = get_mem_mib()
    delta = after - baseline
    per_instance = delta / INSTANCES

    # Cleanup
    for sid in sids:
        httpx.delete(f"{GRID_URL}/api/sessions/{sid}", timeout=10)

    return {
        "browser": browser,
        "baseline": baseline,
        "after": after,
        "total_delta": delta,
        "per_instance": per_instance,
    }


def main():
    parser = argparse.ArgumentParser(description="Measure RAM per browser instance")
    parser.add_argument("--label", default="", help="Tag for the output (e.g. before/after)")
    args = parser.parse_args()

    header = "RAM Measurement"
    if args.label:
        header += f" [{args.label.upper()}]"
    print(f"\n{'=' * 60}")
    print(f"  {header}")
    print(f"  Container: {CONTAINER}")
    print(f"  Instances per browser: {INSTANCES}")
    print(f"{'=' * 60}\n")

    results = []
    for browser in BROWSERS:
        r = measure_browser(browser)
        results.append(r)
        print(
            f"  {r['browser']:12s}  "
            f"baseline={r['baseline']:.0f} MiB  "
            f"after={r['after']:.0f} MiB  "
            f"per_instance={r['per_instance']:.0f} MiB"
        )

    print(f"\n{'-' * 60}")
    print(f"  {'Browser':<12s}  {'Per Instance':>13s}")
    print(f"  {'-'*12}  {'-'*13}")
    for r in results:
        print(f"  {r['browser']:<12s}  {r['per_instance']:>10.0f} MiB")
    print(f"{'=' * 60}\n")


if __name__ == "__main__":
    main()
