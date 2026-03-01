"""
Integration test: verify stale/disconnected session cleanup.

This test creates a session via REST (no WebSocket connection),
then waits for the pool's health check to clean it up.

The disconnectedGrace is 60s and the health check runs every 30s,
so the session should be cleaned up within ~90s of creation.

Run: python tests/test_stale_cleanup.py
"""

import sys
import os
import time
import json

import httpx

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
API_KEY = os.environ.get("API_KEY", None)
HEADERS = {"Authorization": f"Bearer {API_KEY}"} if API_KEY else {}


def stats():
    return httpx.get(f"{GRID_URL}/api/stats", headers=HEADERS, timeout=10).json()


def sessions_list():
    return httpx.get(f"{GRID_URL}/api/sessions", headers=HEADERS, timeout=10).json()


def session_info(sid):
    r = httpx.get(f"{GRID_URL}/api/sessions/{sid}", headers=HEADERS, timeout=10)
    if r.status_code == 404:
        return None
    return r.json()


def destroy_session(sid):
    httpx.delete(f"{GRID_URL}/api/sessions/{sid}", headers=HEADERS, timeout=10)


def cleanup_all():
    data = sessions_list()
    for s in data.get("sessions", []):
        destroy_session(s["id"])


def main():
    print("=== Stale Session Cleanup Test ===")
    print(f"Grid: {GRID_URL}")
    print()

    # Clean slate.
    cleanup_all()
    time.sleep(1)

    # Create a session via REST — no WebSocket will ever connect.
    print("Creating orphan session (REST only, no WS connection)...")
    r = httpx.post(
        f"{GRID_URL}/api/sessions",
        json={"os": "windows"},
        headers=HEADERS,
        timeout=120,
    )
    assert r.status_code == 201, f"Expected 201, got {r.status_code}"
    sid = r.json()["id"]
    print(f"  Session created: {sid}")

    info = session_info(sid)
    print(f"  connected={info.get('connected')}")
    assert info.get("connected") is False

    st = stats()
    print(f"  Stats: {json.dumps(st)}")
    assert st["active_sessions"] == 1

    # Now wait for the cleanup. disconnectedGrace=60s, healthCheck every 30s.
    # Worst case: session created right after a tick → 30s + 60s idle = 90s.
    # We poll every 10s for up to 120s.
    print()
    print("Waiting for automatic cleanup (disconnectedGrace=60s, healthCheck=30s)...")
    print("This should take 60-90 seconds...")
    start = time.time()
    max_wait = 120

    while time.time() - start < max_wait:
        elapsed = int(time.time() - start)
        info = session_info(sid)
        if info is None:
            print(f"\n  Session {sid} cleaned up after ~{elapsed}s!")
            st = stats()
            print(f"  Final stats: {json.dumps(st)}")
            assert st["active_sessions"] == 0
            print("\n  PASSED")
            return

        print(f"  [{elapsed:3d}s] Session still alive (active_sessions={stats()['active_sessions']})")
        time.sleep(10)

    print(f"\n  FAILED: Session was NOT cleaned up after {max_wait}s")
    # Cleanup manually.
    destroy_session(sid)
    sys.exit(1)


if __name__ == "__main__":
    main()
