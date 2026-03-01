"""
StealthGrid — Reliability Audit: Concurrent Browser Tests.

Tests browser sessions against anti-detection sites at increasing concurrency:
  Phase 1: 1 session per browser (sequential)
  Phase 2: 3 concurrent sessions (one per browser)
  Phase 3: 10 concurrent sessions
  Phase 4: 20 concurrent sessions

Each session navigates to CreepJS, Browserleaks, and BrowserScan,
takes screenshots, and reports timing + errors.
"""

import sys
import os
import time
import json
import traceback
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import dataclass, field
from typing import Optional

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))

from stealth_grid import StealthGrid

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
TESTS_DIR = os.path.dirname(os.path.abspath(__file__))
OUTPUT_DIR = os.path.join(TESTS_DIR, "reliability_audit")

SITES = [
    ("creepjs", "https://abrahamjuliot.github.io/creepjs/", 45),
    ("browserleaks", "https://browserleaks.com/javascript", 15),
    ("browserscan", "https://www.browserscan.net/", 20),
]

ALL_BROWSERS = ["camoufox", "chromium", "firefox"]


@dataclass
class SessionResult:
    idx: int
    browser_type: str
    status: str = "ok"
    user_agent: str = ""
    screenshots: dict = field(default_factory=dict)
    errors: list = field(default_factory=list)
    elapsed: float = 0.0
    session_id: Optional[str] = None


def get_stats():
    """Fetch pool stats from the grid."""
    import httpx
    try:
        return httpx.get(f"{GRID_URL}/api/stats", timeout=10).json()
    except Exception:
        return {}


def get_container_mem():
    """Read container memory from Docker stats."""
    try:
        import subprocess
        out = subprocess.check_output(
            ["docker", "stats", "camoufoxgrid-grid-1", "--no-stream", "--format", "{{.MemUsage}}"],
            text=True, timeout=10,
        ).strip()
        return out
    except Exception:
        return "N/A"


def run_session(browser_type: str, idx: int, phase_dir: str) -> SessionResult:
    """Create a session, navigate to all sites, take screenshots."""
    result = SessionResult(idx=idx, browser_type=browser_type)
    t0 = time.time()

    session_dir = os.path.join(phase_dir, f"s{idx:02d}_{browser_type}")
    os.makedirs(session_dir, exist_ok=True)

    try:
        grid = StealthGrid(GRID_URL).configure(
            browser_type=browser_type,
            os="windows",
            wait=True,
            wait_timeout=180,
        )

        with grid as ctx:
            result.session_id = grid._session_id
            page = ctx.new_page()

            for name, url, wait_secs in SITES:
                try:
                    page.goto(url, wait_until="domcontentloaded", timeout=60000)
                    time.sleep(wait_secs)

                    path = os.path.join(session_dir, f"{name}.png")
                    page.screenshot(path=path, full_page=True)
                    result.screenshots[name] = path
                except Exception as e:
                    err_msg = f"{name}: {e}"
                    result.errors.append(err_msg)

            # Capture user agent
            try:
                result.user_agent = page.evaluate("navigator.userAgent")
            except Exception:
                pass

            page.close()

    except Exception as e:
        result.status = f"error: {e}"
        result.errors.append(traceback.format_exc())

    result.elapsed = round(time.time() - t0, 1)
    return result


def run_phase(phase_name: str, sessions_plan: list[tuple[str, int]], max_workers: int):
    """Run a test phase with the given concurrency level."""
    phase_dir = os.path.join(OUTPUT_DIR, phase_name)
    os.makedirs(phase_dir, exist_ok=True)
    n = len(sessions_plan)

    print(f"\n{'='*70}")
    print(f"  PHASE: {phase_name}")
    print(f"  Sessions: {n} | Max parallel: {max_workers}")
    print(f"  Browsers: {', '.join(bt for bt, _ in sessions_plan)}")
    print(f"  Memory before: {get_container_mem()}")
    print(f"  Pool stats: {json.dumps(get_stats())}")
    print(f"{'='*70}")

    t_start = time.time()
    results: list[SessionResult] = []

    with ThreadPoolExecutor(max_workers=max_workers) as pool:
        futures = {
            pool.submit(run_session, bt, idx, phase_dir): (bt, idx)
            for bt, idx in sessions_plan
        }
        for future in as_completed(futures):
            r = future.result()
            icon = "OK" if r.status == "ok" else "FAIL"
            sites_ok = len(r.screenshots)
            sites_fail = len([e for e in r.errors if any(s in e for s in ["creepjs", "browserleaks", "browserscan"])])
            print(f"  [{icon}] #{r.idx:2d} {r.browser_type:10s} {r.elapsed:6.1f}s  sites={sites_ok}/3  {r.status if r.status != 'ok' else ''}")
            results.append(r)

    t_total = time.time() - t_start

    # Summary
    ok = [r for r in results if r.status == "ok"]
    fail = [r for r in results if r.status != "ok"]
    all_screenshots = sum(len(r.screenshots) for r in results)
    all_site_errors = sum(len(r.errors) for r in results)

    print(f"\n  --- {phase_name} Summary ---")
    print(f"  Sessions: {len(ok)}/{n} OK")
    print(f"  Screenshots: {all_screenshots}/{n*3}")
    print(f"  Site errors: {all_site_errors}")
    print(f"  Total time: {t_total:.1f}s")
    if ok:
        avg = sum(r.elapsed for r in ok) / len(ok)
        print(f"  Avg session time: {avg:.1f}s")
    print(f"  Memory after: {get_container_mem()}")
    print(f"  Pool stats: {json.dumps(get_stats())}")

    if fail:
        print(f"\n  Failures:")
        for r in fail:
            print(f"    #{r.idx} {r.browser_type}: {r.status}")
            for e in r.errors:
                # Print just first line of traceback
                print(f"      {e.split(chr(10))[0]}")

    # Write results JSON
    results_data = []
    for r in results:
        results_data.append({
            "idx": r.idx,
            "browser_type": r.browser_type,
            "status": r.status,
            "user_agent": r.user_agent,
            "screenshots": r.screenshots,
            "errors": r.errors,
            "elapsed": r.elapsed,
            "session_id": r.session_id,
        })
    results_path = os.path.join(phase_dir, "results.json")
    with open(results_path, "w") as f:
        json.dump({"phase": phase_name, "total_time": round(t_total, 1), "results": results_data}, f, indent=2)
    print(f"  Results saved to: {results_path}")

    return results


def wait_for_grid(timeout=120):
    """Wait for the grid to be healthy."""
    import httpx
    print(f"Waiting for grid at {GRID_URL}...")
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            resp = httpx.get(f"{GRID_URL}/api/health", timeout=5)
            data = resp.json()
            if data.get("status") in ("healthy", "degraded"):
                print(f"  Grid is {data['status']}: {json.dumps(data)}")
                return True
        except Exception:
            pass
        time.sleep(2)
    print("  ERROR: Grid did not become healthy in time")
    return False


def detect_browsers():
    """Detect available browsers from the grid health check."""
    import httpx
    try:
        resp = httpx.get(f"{GRID_URL}/api/health", timeout=10)
        data = resp.json()
        checks = data.get("checks", {})
        browsers = []
        for key, val in checks.items():
            if key.startswith("browser_") and val.get("status") == "healthy":
                browsers.append(key.replace("browser_", ""))
        return browsers if browsers else ["camoufox"]
    except Exception:
        return ["camoufox"]


def wait_for_pool_empty(timeout=60):
    """Wait until all sessions are cleaned up."""
    import httpx
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            stats = httpx.get(f"{GRID_URL}/api/stats", timeout=5).json()
            if stats.get("active_sessions", 0) == 0:
                return True
        except Exception:
            pass
        time.sleep(3)
    print("  WARNING: Pool not fully drained, continuing anyway")
    return False


def main():
    os.makedirs(OUTPUT_DIR, exist_ok=True)

    print("=" * 70)
    print("  StealthGrid Reliability Audit — Concurrent Browser Tests")
    print(f"  Grid: {GRID_URL}")
    print(f"  Output: {OUTPUT_DIR}")
    print("=" * 70)

    if not wait_for_grid():
        sys.exit(1)

    browsers = detect_browsers()
    print(f"  Available browsers: {', '.join(browsers)}")

    # ----------------------------------------------------------------
    # Phase 1: 1 session per browser (sequential)
    # ----------------------------------------------------------------
    phase1_plan = [(bt, i) for i, bt in enumerate(browsers)]
    run_phase("phase1_sequential", phase1_plan, max_workers=1)

    print("\n  Waiting for pool to drain...")
    wait_for_pool_empty()

    # ----------------------------------------------------------------
    # Phase 2: 3 concurrent sessions (one per browser, repeated to fill 3)
    # ----------------------------------------------------------------
    phase2_plan = [(browsers[i % len(browsers)], i) for i in range(3)]
    run_phase("phase2_3concurrent", phase2_plan, max_workers=3)

    print("\n  Waiting for pool to drain...")
    wait_for_pool_empty()

    # ----------------------------------------------------------------
    # Phase 3: 10 concurrent sessions
    # ----------------------------------------------------------------
    phase3_plan = [(browsers[i % len(browsers)], i) for i in range(10)]
    run_phase("phase3_10concurrent", phase3_plan, max_workers=10)

    print("\n  Waiting for pool to drain...")
    wait_for_pool_empty()

    # ----------------------------------------------------------------
    # Phase 4: 20 concurrent sessions
    # ----------------------------------------------------------------
    phase4_plan = [(browsers[i % len(browsers)], i) for i in range(20)]
    run_phase("phase4_20concurrent", phase4_plan, max_workers=20)

    print("\n  Waiting for pool to drain...")
    wait_for_pool_empty()

    # Final summary
    print(f"\n{'='*70}")
    print("  ALL PHASES COMPLETE")
    print(f"  Results in: {OUTPUT_DIR}")
    print(f"  Final memory: {get_container_mem()}")
    print(f"  Final pool stats: {json.dumps(get_stats())}")
    print(f"{'='*70}")


if __name__ == "__main__":
    main()
