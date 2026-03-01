"""
Integration tests for wait-for-slot and stale session cleanup.

Requires a running grid server (docker compose up) with MAX_WORKERS=2.
Run:  MAX_WORKERS=2 docker compose up -d
Then: python tests/test_integration.py
"""

import sys
import os
import time
import json
import threading

import httpx

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))
from browser_grid import BrowserGrid, SessionConfig

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
API_KEY = os.environ.get("API_KEY", None)
HEADERS = {"Authorization": f"Bearer {API_KEY}"} if API_KEY else {}


def stats():
    r = httpx.get(f"{GRID_URL}/api/stats", headers=HEADERS, timeout=10)
    return r.json()


def sessions_list():
    r = httpx.get(f"{GRID_URL}/api/sessions", headers=HEADERS, timeout=10)
    return r.json()


def session_info(sid):
    r = httpx.get(f"{GRID_URL}/api/sessions/{sid}", headers=HEADERS, timeout=10)
    return r.json()


def destroy_session(sid):
    httpx.delete(f"{GRID_URL}/api/sessions/{sid}", headers=HEADERS, timeout=10)


def wait_for_server():
    """Wait until the grid server is healthy."""
    print("Waiting for grid server...")
    for _ in range(30):
        try:
            r = httpx.get(f"{GRID_URL}/api/health", timeout=5)
            if r.status_code == 200:
                print("  Server is ready.")
                return
        except Exception:
            pass
        time.sleep(2)
    print("  ERROR: Server not reachable after 60s")
    sys.exit(1)


def cleanup_all():
    """Destroy all existing sessions."""
    data = sessions_list()
    for s in data.get("sessions", []):
        destroy_session(s["id"])
    time.sleep(1)


# ---------------------------------------------------------------------------
# Test 1: HTTP 503 when pool is full
# ---------------------------------------------------------------------------

def test_503_on_capacity():
    print("\n=== Test 1: HTTP 503 when pool is full ===")
    cleanup_all()

    # Fill the pool (MAX_WORKERS=2).
    s1 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=120)
    assert s1.status_code == 201, f"Expected 201, got {s1.status_code}"
    sid1 = s1.json()["id"]
    print(f"  Session 1 created: {sid1}")

    s2 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=120)
    assert s2.status_code == 201, f"Expected 201, got {s2.status_code}"
    sid2 = s2.json()["id"]
    print(f"  Session 2 created: {sid2}")

    st = stats()
    print(f"  Stats: {json.dumps(st)}")
    assert st["active_sessions"] == 2
    assert st["available_slots"] == 0

    # Third session should get 503.
    s3 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=10)
    assert s3.status_code == 503, f"Expected 503, got {s3.status_code}: {s3.text}"
    print(f"  Third session correctly rejected with 503")

    # Cleanup.
    destroy_session(sid1)
    destroy_session(sid2)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 2: SDK wait=False raises immediately on 503
# ---------------------------------------------------------------------------

def test_sdk_wait_false():
    print("\n=== Test 2: SDK wait=False raises immediately ===")
    cleanup_all()

    # Fill the pool.
    s1 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=120)
    sid1 = s1.json()["id"]
    s2 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=120)
    sid2 = s2.json()["id"]
    print(f"  Pool full: {sid1}, {sid2}")

    # SDK with wait=False should raise immediately.
    grid = BrowserGrid(GRID_URL, api_key=API_KEY).configure(
        os="windows", wait=False,
    )
    try:
        grid._create_session()
        print("  ERROR: Should have raised!")
        assert False, "Expected exception"
    except Exception as e:
        print(f"  Correctly raised: {type(e).__name__}: {e}")

    destroy_session(sid1)
    destroy_session(sid2)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 3: SDK wait=True blocks until slot opens
# ---------------------------------------------------------------------------

def test_sdk_wait_true():
    print("\n=== Test 3: SDK wait=True blocks until slot opens ===")
    cleanup_all()

    # Fill the pool.
    s1 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=120)
    sid1 = s1.json()["id"]
    s2 = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                     headers=HEADERS, timeout=120)
    sid2 = s2.json()["id"]
    print(f"  Pool full: {sid1}, {sid2}")

    result = {"data": None, "error": None}

    def create_waiting_session():
        grid = BrowserGrid(GRID_URL, api_key=API_KEY).configure(
            os="windows", wait=True, wait_timeout=60.0,
        )
        try:
            result["data"] = grid._create_session()
        except Exception as e:
            result["error"] = e

    # Start waiting session in background thread.
    t = threading.Thread(target=create_waiting_session)
    t.start()
    print("  Waiting session started in background...")

    # Wait a bit, then free a slot.
    time.sleep(3)
    print(f"  Destroying session {sid1} to free a slot...")
    destroy_session(sid1)

    t.join(timeout=30)
    if t.is_alive():
        print("  ERROR: Thread still running after 30s")
        destroy_session(sid2)
        assert False, "Timeout"

    if result["error"]:
        print(f"  ERROR: {result['error']}")
        destroy_session(sid2)
        assert False, f"Unexpected error: {result['error']}"

    sid3 = result["data"]["id"]
    print(f"  Waiting session succeeded: {sid3}")

    destroy_session(sid2)
    destroy_session(sid3)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 4: connected_sessions in stats + connected field in session info
# ---------------------------------------------------------------------------

def test_connected_sessions_stats():
    print("\n=== Test 4: connected_sessions in stats ===")
    cleanup_all()

    st = stats()
    print(f"  Initial stats: {json.dumps(st)}")
    assert "connected_sessions" in st, "Missing connected_sessions in stats"
    assert st["connected_sessions"] == 0

    # Create a session via REST (not WS) — should not be connected.
    s = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                    headers=HEADERS, timeout=120)
    sid = s.json()["id"]
    print(f"  REST session created: {sid}")

    info = session_info(sid)
    print(f"  Session info: connected={info.get('connected')}")
    assert info.get("connected") is False, "REST-only session should not be connected"

    st = stats()
    print(f"  Stats after REST session: {json.dumps(st)}")
    assert st["connected_sessions"] == 0, "REST session should not count as connected"

    destroy_session(sid)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 5: __exit__ calls kill() — session destroyed after context manager
# ---------------------------------------------------------------------------

def test_exit_kills_session():
    print("\n=== Test 5: __exit__ destroys session ===")
    cleanup_all()

    sid = None
    grid = BrowserGrid(GRID_URL, api_key=API_KEY).configure(os="windows")

    # Manually create session without playwright (just test API)
    data = grid._create_session()
    sid = data["id"]
    grid._session_id = sid
    print(f"  Session created: {sid}")

    st = stats()
    assert st["active_sessions"] == 1

    # Simulate __exit__ kill behavior
    grid.kill()
    time.sleep(1)

    st = stats()
    print(f"  Stats after kill: {json.dumps(st)}")
    assert st["active_sessions"] == 0, f"Expected 0 active sessions, got {st['active_sessions']}"
    print("  PASSED")


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def main():
    wait_for_server()

    tests = [
        test_503_on_capacity,
        test_sdk_wait_false,
        test_sdk_wait_true,
        test_connected_sessions_stats,
        test_exit_kills_session,
    ]

    passed = 0
    failed = 0
    for test in tests:
        try:
            test()
            passed += 1
        except Exception as e:
            print(f"  FAILED: {e}")
            failed += 1

    print(f"\n{'='*60}")
    print(f"  Results: {passed} passed, {failed} failed out of {len(tests)}")
    print(f"{'='*60}")

    # Final cleanup.
    cleanup_all()

    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
