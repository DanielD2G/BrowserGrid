"""
BrowserGrid — Concurrent session stress test.

Spawns N sessions simultaneously and measures resource usage.
"""

import sys, os, time, json
import httpx
from concurrent.futures import ThreadPoolExecutor, as_completed

GRID_URL = "http://localhost:9090"
BROWSERS = ["camoufox", "chromium", "firefox"]


def create_session(browser_type: str, idx: int) -> dict:
    """Create a single session and return timing info."""
    t0 = time.time()
    try:
        resp = httpx.post(
            f"{GRID_URL}/api/sessions",
            json={"browser_type": browser_type, "os": "windows"},
            timeout=120,
        )
        resp.raise_for_status()
        elapsed = time.time() - t0
        data = resp.json()
        return {
            "idx": idx,
            "browser_type": browser_type,
            "session_id": data["id"],
            "elapsed": round(elapsed, 2),
            "status": "ok",
        }
    except Exception as e:
        elapsed = time.time() - t0
        return {
            "idx": idx,
            "browser_type": browser_type,
            "elapsed": round(elapsed, 2),
            "status": f"error: {e}",
        }


def get_stats():
    return httpx.get(f"{GRID_URL}/api/stats", timeout=10).json()


def get_container_mem():
    """Read container memory from Docker stats API."""
    try:
        import subprocess
        out = subprocess.check_output(
            ["docker", "stats", "camoufoxgrid-grid-1", "--no-stream", "--format", "{{.MemUsage}}"],
            text=True, timeout=10,
        ).strip()
        return out
    except Exception:
        return "N/A"


def main():
    n = int(sys.argv[1]) if len(sys.argv) > 1 else 10

    # Distribute browsers evenly
    sessions_plan = []
    for i in range(n):
        bt = BROWSERS[i % len(BROWSERS)]
        sessions_plan.append((bt, i))

    print(f"BrowserGrid Stress Test")
    print(f"  Target: {n} concurrent sessions")
    print(f"  Distribution: {', '.join(bt for bt, _ in sessions_plan)}")
    print(f"  Container memory before: {get_container_mem()}")
    print()

    # Spawn all sessions concurrently
    print(f"Spawning {n} sessions in parallel...")
    t_start = time.time()
    results = []

    with ThreadPoolExecutor(max_workers=n) as pool:
        futures = {
            pool.submit(create_session, bt, idx): (bt, idx)
            for bt, idx in sessions_plan
        }
        for future in as_completed(futures):
            result = future.result()
            status_icon = "OK" if result["status"] == "ok" else "FAIL"
            print(f"  [{status_icon}] #{result['idx']:2d} {result['browser_type']:10s} {result['elapsed']:.1f}s  {result['status']}")
            results.append(result)

    t_total = time.time() - t_start

    # Summary
    ok = [r for r in results if r["status"] == "ok"]
    fail = [r for r in results if r["status"] != "ok"]

    print(f"\n{'='*60}")
    print(f"  Results: {len(ok)}/{n} sessions created successfully")
    print(f"  Total time: {t_total:.1f}s")
    if ok:
        avg = sum(r["elapsed"] for r in ok) / len(ok)
        print(f"  Avg session create time: {avg:.1f}s")
    if fail:
        print(f"\n  Failures:")
        for r in fail:
            print(f"    #{r['idx']} {r['browser_type']}: {r['status']}")

    print(f"\n  Container memory after: {get_container_mem()}")
    stats = get_stats()
    print(f"  Pool stats: {json.dumps(stats)}")
    print(f"{'='*60}")

    # Cleanup
    print(f"\nCleaning up {len(ok)} sessions...")
    for r in ok:
        httpx.delete(f"{GRID_URL}/api/sessions/{r['session_id']}", timeout=10)
    print("Done.")


if __name__ == "__main__":
    main()
