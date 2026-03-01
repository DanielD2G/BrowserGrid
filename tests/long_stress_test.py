"""
StealthGrid — Long-running stress test (30-60 min).

Simulates realistic production traffic with 15-20 concurrent browser sessions:
  - Sessions open/close continuously in waves
  - Most sessions close cleanly via SDK context manager
  - Some sessions are abandoned (no close, no kill) to test orphan cleanup
  - Some sessions are killed abruptly (kill without closing browser)
  - Each session browses multiple domains and opens multiple tabs
  - Periodic health/stats snapshots for monitoring

Usage:
    python3 -u tests/long_stress_test.py [--duration 45] [--target 15] [--output tests/long_stress]

Environment:
    GRID_URL  (default: http://localhost:9090)
"""

import sys
import os
import time
import json
import random
import argparse
import logging
import traceback
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import dataclass, field
from threading import Lock
from typing import Optional

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))

import httpx
from stealth_grid import StealthGrid

# ---------------------------------------------------------------------------
# Config
# ---------------------------------------------------------------------------

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")

# Sites organized by category — each session picks a random route.
SITE_ROUTES = {
    "news": [
        ("https://news.ycombinator.com/", 5),
        ("https://www.reuters.com/", 8),
        ("https://apnews.com/", 6),
    ],
    "tech": [
        ("https://github.com/trending", 5),
        ("https://stackoverflow.com/questions", 6),
        ("https://developer.mozilla.org/en-US/", 5),
    ],
    "shopping": [
        ("https://www.amazon.com/", 8),
        ("https://www.ebay.com/", 7),
        ("https://www.etsy.com/", 6),
    ],
    "social": [
        ("https://www.reddit.com/", 8),
        ("https://en.wikipedia.org/wiki/Special:Random", 4),
        ("https://www.imdb.com/chart/top/", 6),
    ],
    "anti_detect": [
        ("https://abrahamjuliot.github.io/creepjs/", 30),
        ("https://browserleaks.com/javascript", 10),
        ("https://www.browserscan.net/", 12),
    ],
    "general": [
        ("https://www.google.com/search?q=weather", 4),
        ("https://duckduckgo.com/?q=test", 4),
        ("https://www.wikipedia.org/", 5),
        ("https://httpbin.org/headers", 3),
    ],
}

ALL_BROWSERS = ["camoufox", "chromium", "firefox"]

# Close modes and their weights.
CLOSE_CLEAN = "clean"       # Normal __exit__ via context manager
CLOSE_KILL_ONLY = "kill"    # Kill session via API but skip browser close
CLOSE_ABANDON = "abandon"   # Don't close anything — test orphan cleanup

CLOSE_MODE_WEIGHTS = {
    CLOSE_CLEAN: 75,
    CLOSE_KILL_ONLY: 15,
    CLOSE_ABANDON: 10,
}

# ---------------------------------------------------------------------------
# Logging
# ---------------------------------------------------------------------------

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s  %(message)s",
    datefmt="%H:%M:%S",
    stream=sys.stdout,
)
log = logging.getLogger("stress")

# ---------------------------------------------------------------------------
# Stats collector
# ---------------------------------------------------------------------------

@dataclass
class RunStats:
    lock: Lock = field(default_factory=Lock)
    total_started: int = 0
    total_ok: int = 0
    total_fail: int = 0
    total_pages: int = 0
    total_tabs: int = 0
    close_clean: int = 0
    close_kill: int = 0
    close_abandon: int = 0
    active_now: int = 0
    peak_active: int = 0
    errors: list = field(default_factory=list)
    snapshots: list = field(default_factory=list)

    def inc_started(self):
        with self.lock:
            self.total_started += 1
            self.active_now += 1
            self.peak_active = max(self.peak_active, self.active_now)

    def inc_finished(self, ok: bool, close_mode: str, pages: int, tabs: int, error: str = ""):
        with self.lock:
            self.active_now -= 1
            if ok:
                self.total_ok += 1
            else:
                self.total_fail += 1
                if error:
                    self.errors.append(error)
            self.total_pages += pages
            self.total_tabs += tabs
            if close_mode == CLOSE_CLEAN:
                self.close_clean += 1
            elif close_mode == CLOSE_KILL_ONLY:
                self.close_kill += 1
            elif close_mode == CLOSE_ABANDON:
                self.close_abandon += 1

    def snapshot(self):
        """Take a point-in-time snapshot for the monitoring log."""
        with self.lock:
            snap = {
                "time": time.strftime("%H:%M:%S"),
                "elapsed_min": 0,  # filled by caller
                "started": self.total_started,
                "ok": self.total_ok,
                "fail": self.total_fail,
                "active": self.active_now,
                "peak": self.peak_active,
                "pages": self.total_pages,
                "tabs": self.total_tabs,
                "clean": self.close_clean,
                "kill": self.close_kill,
                "abandon": self.close_abandon,
            }
            self.snapshots.append(snap)
            return dict(snap)


# ---------------------------------------------------------------------------
# Session worker
# ---------------------------------------------------------------------------

def pick_close_mode() -> str:
    modes = list(CLOSE_MODE_WEIGHTS.keys())
    weights = list(CLOSE_MODE_WEIGHTS.values())
    return random.choices(modes, weights=weights, k=1)[0]


def pick_route() -> list[tuple[str, int]]:
    """Pick 2-4 random sites from different categories."""
    cats = random.sample(list(SITE_ROUTES.keys()), k=min(random.randint(2, 4), len(SITE_ROUTES)))
    route = []
    for cat in cats:
        route.append(random.choice(SITE_ROUTES[cat]))
    return route


def run_session(idx: int, browsers: list[str], stats: RunStats, output_dir: str) -> dict:
    """Run a single browser session: create, browse, close.

    Close modes affect only server-side cleanup:
      - clean:   full __exit__ (close context, browser, pw, kill session)
      - kill:    close pw locally but kill session via API without graceful close
      - abandon: close pw locally but never call kill — server must clean up orphan
    Playwright is ALWAYS stopped client-side to avoid leaking event loops in the
    thread pool.
    """
    # Fresh event loop for this thread — prevents "Sync API inside asyncio loop"
    # when ThreadPoolExecutor reuses threads.
    import asyncio
    try:
        old = asyncio.get_event_loop()
        if old.is_running():
            old.stop()
        if not old.is_closed():
            old.close()
    except RuntimeError:
        pass
    asyncio.set_event_loop(asyncio.new_event_loop())

    browser = random.choice(browsers)
    close_mode = pick_close_mode()
    route = pick_route()
    pages_visited = 0
    tabs_opened = 0
    result = {"idx": idx, "browser": browser, "close_mode": close_mode, "status": "ok", "error": ""}

    stats.inc_started()
    t0 = time.time()

    try:
        grid = StealthGrid(GRID_URL).configure(
            browser_type=browser,
            os=random.choice(["windows", "macos"]),
            wait=True,
            wait_timeout=120,
        )

        if close_mode == CLOSE_CLEAN:
            # Full clean close via context manager.
            with grid as ctx:
                pages_visited, tabs_opened = _browse(ctx, route, idx, browser)

        elif close_mode == CLOSE_KILL_ONLY:
            # Browse, then kill session abruptly via API (no graceful browser close).
            # Playwright is still cleaned up client-side to avoid thread leaks.
            ctx = grid.__enter__()
            try:
                pages_visited, tabs_opened = _browse(ctx, route, idx, browser)
            finally:
                # Close playwright client-side, then kill server session directly.
                _force_close_pw(grid)
                try:
                    grid.kill()
                except Exception:
                    pass

        elif close_mode == CLOSE_ABANDON:
            # Browse, then abandon: close playwright client-side but NEVER call kill().
            # The server's health check loop should eventually reap the orphaned session.
            ctx = grid.__enter__()
            try:
                pages_visited, tabs_opened = _browse(ctx, route, idx, browser)
            finally:
                _force_close_pw(grid)
                # Intentionally skip grid.kill() — session stays on server as orphan.

    except Exception as e:
        result["status"] = "error"
        result["error"] = f"{type(e).__name__}: {e}"
        log.warning("  [FAIL] #%d %s (%s): %s", idx, browser, close_mode, result["error"])

    elapsed = time.time() - t0
    result["elapsed"] = round(elapsed, 1)
    result["pages"] = pages_visited
    result["tabs"] = tabs_opened

    stats.inc_finished(
        ok=result["status"] == "ok",
        close_mode=close_mode,
        pages=pages_visited,
        tabs=tabs_opened,
        error=result["error"],
    )

    icon = "OK" if result["status"] == "ok" else "FAIL"
    log.info(
        "  [%s] #%d %s mode=%s pages=%d tabs=%d %.1fs",
        icon, idx, browser, close_mode, pages_visited, tabs_opened, elapsed,
    )
    return result


def _force_close_pw(grid: StealthGrid):
    """Close playwright resources client-side without calling kill().
    This prevents event loop leaks when threads are reused."""
    try:
        if grid._context:
            grid._context.close()
    except Exception:
        pass
    try:
        if grid._browser:
            grid._browser.close()
    except Exception:
        pass
    try:
        if grid._pw:
            grid._pw.stop()
    except Exception:
        pass


def _browse(ctx, route: list[tuple[str, int]], idx: int, browser: str) -> tuple[int, int]:
    """Browse the route in the context. Returns (pages_visited, tabs_opened)."""
    pages_visited = 0
    tabs_opened = 0

    page = ctx.new_page()
    tabs_opened += 1

    for url, wait_secs in route:
        try:
            page.goto(url, wait_until="domcontentloaded", timeout=30000)
            # Shorter wait for stress test — we care about stability, not full render.
            time.sleep(min(wait_secs, 8))
            pages_visited += 1
        except Exception as e:
            log.debug("  #%d %s page error on %s: %s", idx, browser, url, e)

    # Randomly open 1-2 extra tabs on some sessions.
    if random.random() < 0.4:
        extra_tabs = random.randint(1, 2)
        for _ in range(extra_tabs):
            try:
                extra = ctx.new_page()
                tabs_opened += 1
                extra_url, extra_wait = random.choice(SITE_ROUTES["general"])
                extra.goto(extra_url, wait_until="domcontentloaded", timeout=20000)
                time.sleep(min(extra_wait, 4))
                pages_visited += 1
                # Read something to exercise the page.
                extra.evaluate("document.title")
            except Exception as e:
                log.debug("  #%d extra tab error: %s", idx, e)

    # Read user agent on main page as a sanity check.
    try:
        page.evaluate("navigator.userAgent")
    except Exception:
        pass

    return pages_visited, tabs_opened


# ---------------------------------------------------------------------------
# Health monitor
# ---------------------------------------------------------------------------

def fetch_grid_health() -> dict:
    try:
        return httpx.get(f"{GRID_URL}/api/health", timeout=5).json()
    except Exception:
        return {"status": "unreachable"}


def fetch_grid_stats() -> dict:
    try:
        return httpx.get(f"{GRID_URL}/api/stats", timeout=5).json()
    except Exception:
        return {}


def fetch_container_mem() -> str:
    try:
        import subprocess
        return subprocess.check_output(
            ["docker", "stats", "camoufoxgrid-grid-1", "--no-stream", "--format", "{{.MemUsage}}"],
            text=True, timeout=10,
        ).strip()
    except Exception:
        return "N/A"


def fetch_container_cpu() -> str:
    try:
        import subprocess
        return subprocess.check_output(
            ["docker", "stats", "camoufoxgrid-grid-1", "--no-stream", "--format", "{{.CPUPerc}}"],
            text=True, timeout=10,
        ).strip()
    except Exception:
        return "N/A"


def print_insight(stats: RunStats, t_start: float, grid_stats: dict, mem: str):
    elapsed_min = (time.time() - t_start) / 60
    snap = stats.snapshot()
    snap["elapsed_min"] = round(elapsed_min, 1)

    log.info("")
    log.info("=" * 70)
    log.info("  INSIGHT @ %.1f min", elapsed_min)
    server_sessions = grid_stats.get("active_sessions", "?")
    log.info("  Sessions: %d started | %d ok | %d fail | %d client-active | %s server-active | %d peak",
             snap["started"], snap["ok"], snap["fail"], snap["active"], server_sessions, snap["peak"])
    log.info("  Pages: %d | Tabs: %d", snap["pages"], snap["tabs"])
    log.info("  Close modes: %d clean | %d kill | %d abandon",
             snap["clean"], snap["kill"], snap["abandon"])
    log.info("  Grid pool: %s", json.dumps(grid_stats))
    cpu = fetch_container_cpu()
    log.info("  Container CPU: %s | Memory: %s", cpu, mem)
    health = fetch_grid_health()
    log.info("  Health: %s", health.get("status", "unknown"))
    if stats.errors:
        recent = stats.errors[-3:]
        log.info("  Recent errors: %s", recent)
    log.info("=" * 70)
    log.info("")


# ---------------------------------------------------------------------------
# Wave scheduler
# ---------------------------------------------------------------------------

def run_test(duration_min: int, target_concurrent: int, output_dir: str):
    os.makedirs(output_dir, exist_ok=True)

    # Detect available browsers.
    health = fetch_grid_health()
    browsers = []
    for key, val in health.get("checks", {}).items():
        if key.startswith("browser_") and val.get("status") == "healthy":
            browsers.append(key.replace("browser_", ""))
    if not browsers:
        browsers = ["camoufox"]

    stats = RunStats()
    session_idx = 0
    all_results = []
    t_start = time.time()
    t_end = t_start + duration_min * 60
    last_insight = t_start

    log.info("=" * 70)
    log.info("  StealthGrid Long Stress Test")
    log.info("  Duration: %d min | Target concurrent: %d", duration_min, target_concurrent)
    log.info("  Browsers: %s", ", ".join(browsers))
    log.info("  Grid: %s", GRID_URL)
    log.info("  Output: %s", output_dir)
    log.info("  Close mode weights: %s", CLOSE_MODE_WEIGHTS)
    log.info("=" * 70)

    pool = ThreadPoolExecutor(max_workers=target_concurrent + 5)
    futures = {}

    try:
        while time.time() < t_end:
            # Launch sessions to reach target concurrency.
            # Check BOTH client-side active count AND server-side active sessions.
            # Abandoned sessions stay alive on the server for ~60s (disconnectedGrace)
            # even after the client decrements its counter, so we must respect the
            # server-side count to avoid overloading resources.
            server_active = fetch_grid_stats().get("active_sessions", 0)
            effective_active = max(stats.active_now, server_active)
            while effective_active < target_concurrent and time.time() < t_end:
                idx = session_idx
                session_idx += 1
                fut = pool.submit(run_session, idx, browsers, stats, output_dir)
                futures[fut] = idx
                effective_active += 1

            # Collect completed futures.
            done_futs = [f for f in futures if f.done()]
            for f in done_futs:
                try:
                    result = f.result()
                    all_results.append(result)
                except Exception as e:
                    log.error("  Future exception: %s", e)
                del futures[f]

            # Print insight every ~10 min.
            if time.time() - last_insight >= 600:
                grid_stats = fetch_grid_stats()
                mem = fetch_container_mem()
                print_insight(stats, t_start, grid_stats, mem)
                last_insight = time.time()

            # Small pause before next scheduling check.
            time.sleep(2)

    except KeyboardInterrupt:
        log.info("\n  Interrupted by user — collecting remaining results...")

    # Wait for remaining sessions to finish (max 3 min).
    log.info("  Waiting for %d remaining sessions to finish...", len(futures))
    remaining_deadline = time.time() + 180
    for f in as_completed(futures, timeout=max(0, remaining_deadline - time.time())):
        try:
            result = f.result()
            all_results.append(result)
        except Exception:
            pass

    # Final insight.
    grid_stats = fetch_grid_stats()
    mem = fetch_container_mem()
    print_insight(stats, t_start, grid_stats, mem)

    # Wait for pool to drain (abandoned sessions need grace period).
    log.info("  Waiting for abandoned sessions to be cleaned up (up to 90s)...")
    for _ in range(30):
        gs = fetch_grid_stats()
        if gs.get("active_sessions", 1) == 0:
            log.info("  Pool fully drained.")
            break
        time.sleep(3)
    else:
        gs = fetch_grid_stats()
        log.warning("  Pool still has %d sessions after grace period.", gs.get("active_sessions", 0))

    # Final report.
    total_time = (time.time() - t_start) / 60
    log.info("")
    log.info("=" * 70)
    log.info("  FINAL REPORT")
    log.info("  Total runtime: %.1f min", total_time)
    log.info("  Sessions: %d started | %d ok | %d fail", stats.total_started, stats.total_ok, stats.total_fail)
    log.info("  Pages visited: %d | Tabs opened: %d", stats.total_pages, stats.total_tabs)
    log.info("  Peak concurrent: %d", stats.peak_active)
    log.info("  Close modes: %d clean | %d kill | %d abandon", stats.close_clean, stats.close_kill, stats.close_abandon)
    log.info("  Final memory: %s", fetch_container_mem())
    log.info("  Final pool: %s", json.dumps(fetch_grid_stats()))
    log.info("  Final health: %s", fetch_grid_health().get("status", "unknown"))
    if stats.errors:
        log.info("  Unique errors (%d total):", len(stats.errors))
        seen = set()
        for e in stats.errors:
            short = e[:120]
            if short not in seen:
                seen.add(short)
                log.info("    - %s", short)
    log.info("=" * 70)

    # Save results JSON.
    report = {
        "duration_min": round(total_time, 1),
        "target_concurrent": target_concurrent,
        "browsers": browsers,
        "total_started": stats.total_started,
        "total_ok": stats.total_ok,
        "total_fail": stats.total_fail,
        "total_pages": stats.total_pages,
        "total_tabs": stats.total_tabs,
        "peak_concurrent": stats.peak_active,
        "close_clean": stats.close_clean,
        "close_kill": stats.close_kill,
        "close_abandon": stats.close_abandon,
        "errors": stats.errors,
        "snapshots": stats.snapshots,
        "sessions": all_results,
    }
    report_path = os.path.join(output_dir, "report.json")
    with open(report_path, "w") as f:
        json.dump(report, f, indent=2)
    log.info("  Report saved to: %s", report_path)

    pool.shutdown(wait=False)


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def main():
    parser = argparse.ArgumentParser(description="StealthGrid long stress test")
    parser.add_argument("--duration", type=int, default=45, help="Test duration in minutes (default: 45)")
    parser.add_argument("--target", type=int, default=15, help="Target concurrent sessions (default: 15)")
    parser.add_argument("--output", type=str, default=None, help="Output directory")
    args = parser.parse_args()

    output_dir = args.output or os.path.join(os.path.dirname(os.path.abspath(__file__)), "long_stress")
    run_test(args.duration, args.target, output_dir)


if __name__ == "__main__":
    main()
