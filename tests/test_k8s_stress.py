"""
Stress tests for K8s BrowserGrid deployment.

Tests rapid session churn, burst traffic, and node resilience.
"""

import sys
import os
import time
import json
import concurrent.futures

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))

import httpx

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
API_KEY = os.environ.get("API_KEY", None)
HEADERS = {"Authorization": f"Bearer {API_KEY}"} if API_KEY else {}


def stats():
    r = httpx.get(f"{GRID_URL}/api/stats", headers=HEADERS, timeout=10)
    return r.json()


def sessions_list():
    r = httpx.get(f"{GRID_URL}/api/sessions", headers=HEADERS, timeout=10)
    return r.json()


def destroy_session(sid):
    httpx.delete(f"{GRID_URL}/api/sessions/{sid}", headers=HEADERS, timeout=10)


def cleanup_all():
    data = sessions_list()
    for s in data.get("sessions", []):
        destroy_session(s["id"])
    time.sleep(1)


def wait_for_server():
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
    sys.exit(1)


# ---------------------------------------------------------------------------
# Test 1: Rapid create-destroy cycles
# ---------------------------------------------------------------------------
def test_rapid_churn():
    """Create and destroy sessions rapidly to test slot accounting."""
    print("\n=== Stress Test 1: Rapid create-destroy churn (20 cycles) ===")
    cleanup_all()

    capacity = stats()["max_workers"]
    errors = 0

    for cycle in range(20):
        # Create a session
        r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                       headers=HEADERS, timeout=120)
        if r.status_code != 201:
            print(f"  Cycle {cycle+1}: create failed with {r.status_code}")
            errors += 1
            continue

        sid = r.json()["id"]
        # Immediately destroy
        destroy_session(sid)
        time.sleep(0.3)

    # After all churn, slots should be fully recovered
    time.sleep(2)
    st = stats()
    print(f"  Final stats: active={st['active_sessions']}, available={st['available_slots']}")
    assert st["active_sessions"] == 0, f"Leaked sessions: {st['active_sessions']}"
    assert st["available_slots"] == capacity, f"Lost slots: expected {capacity}, got {st['available_slots']}"
    print(f"  20 rapid cycles completed, {errors} errors, all slots recovered")
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 2: Burst beyond capacity — all excess should get 503
# ---------------------------------------------------------------------------
def test_burst_beyond_capacity():
    """Send 2x capacity requests simultaneously."""
    print("\n=== Stress Test 2: Burst 2x capacity ===")
    cleanup_all()

    capacity = stats()["max_workers"]
    total_requests = capacity * 2

    def create_session(idx):
        try:
            r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                           headers=HEADERS, timeout=120)
            return (r.status_code, r.json().get("id") if r.status_code == 201 else None)
        except Exception as e:
            return (-1, str(e))

    with concurrent.futures.ThreadPoolExecutor(max_workers=total_requests) as pool:
        futures = [pool.submit(create_session, i) for i in range(total_requests)]
        results = [f.result() for f in concurrent.futures.as_completed(futures)]

    created = [r[1] for r in results if r[0] == 201]
    rejected = [r for r in results if r[0] == 503]
    other = [r for r in results if r[0] not in (201, 503)]

    print(f"  Sent: {total_requests}, Created: {len(created)}, Rejected(503): {len(rejected)}, Other: {len(other)}")
    if other:
        print(f"  Unexpected results: {other[:3]}")

    assert len(created) == capacity, f"Expected {capacity} created, got {len(created)}"
    assert len(rejected) == capacity, f"Expected {capacity} rejected, got {len(rejected)}"

    for sid in created:
        destroy_session(sid)
    time.sleep(1)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 3: Fill-drain-fill — no leaked slots
# ---------------------------------------------------------------------------
def test_fill_drain_fill():
    """Fill to capacity, drain all, fill again. Verify no slot leaks."""
    print("\n=== Stress Test 3: Fill → Drain → Fill ===")
    cleanup_all()

    capacity = stats()["max_workers"]

    for iteration in range(3):
        # Fill
        sids = []
        for i in range(capacity):
            r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                           headers=HEADERS, timeout=120)
            assert r.status_code == 201, f"Iter {iteration+1} session {i+1} failed: {r.status_code}"
            sids.append(r.json()["id"])

        st = stats()
        assert st["active_sessions"] == capacity
        assert st["available_slots"] == 0
        print(f"  Iteration {iteration+1}: filled ({capacity} active)")

        # Drain
        for sid in sids:
            destroy_session(sid)
        time.sleep(2)

        st = stats()
        assert st["active_sessions"] == 0
        assert st["available_slots"] == capacity
        print(f"  Iteration {iteration+1}: drained ({capacity} available)")

    print("  3 fill-drain cycles completed, no slot leaks")
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 4: Concurrent create + destroy (chaos)
# ---------------------------------------------------------------------------
def test_concurrent_create_destroy():
    """Mixed concurrent creates and destroys."""
    print("\n=== Stress Test 4: Concurrent create + destroy chaos ===")
    cleanup_all()

    capacity = stats()["max_workers"]

    # First fill to half capacity
    initial_sids = []
    half = max(capacity // 2, 1)
    for i in range(half):
        r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                       headers=HEADERS, timeout=120)
        assert r.status_code == 201
        initial_sids.append(r.json()["id"])

    print(f"  Initial: {len(initial_sids)} sessions")

    # Now concurrently create new ones and destroy existing ones
    def create():
        try:
            r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                           headers=HEADERS, timeout=120)
            if r.status_code == 201:
                return ("created", r.json()["id"])
            return ("rejected", r.status_code)
        except Exception as e:
            return ("error", str(e))

    def destroy(sid):
        try:
            destroy_session(sid)
            return ("destroyed", sid)
        except Exception as e:
            return ("error", str(e))

    with concurrent.futures.ThreadPoolExecutor(max_workers=10) as pool:
        futures = []
        # Create capacity new sessions
        for _ in range(capacity):
            futures.append(pool.submit(create))
        # Destroy half the existing
        for sid in initial_sids:
            futures.append(pool.submit(destroy, sid))

        results = [f.result() for f in concurrent.futures.as_completed(futures)]

    created = [r[1] for r in results if r[0] == "created"]
    destroyed = [r[1] for r in results if r[0] == "destroyed"]
    rejected = [r[1] for r in results if r[0] == "rejected"]
    print(f"  Created: {len(created)}, Destroyed: {len(destroyed)}, Rejected: {len(rejected)}")

    # Cleanup everything
    time.sleep(1)
    cleanup_all()
    time.sleep(2)

    st = stats()
    print(f"  Final: active={st['active_sessions']}, available={st['available_slots']}")
    assert st["active_sessions"] == 0, f"Leaked sessions: {st['active_sessions']}"
    assert st["available_slots"] == capacity
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 5: Verify per-node stats consistency
# ---------------------------------------------------------------------------
def test_per_node_stats():
    """Verify per-node stats add up to global stats."""
    print("\n=== Stress Test 5: Per-node stats consistency ===")
    cleanup_all()

    capacity = stats()["max_workers"]

    # Create some sessions
    sids = []
    count = min(capacity, 3)
    for i in range(count):
        r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                       headers=HEADERS, timeout=120)
        assert r.status_code == 201
        sids.append(r.json()["id"])

    st = stats()
    nodes = st.get("nodes", [])
    sum_active = sum(n["active_sessions"] for n in nodes)
    sum_available = sum(n["available_slots"] for n in nodes)
    sum_max = sum(n["max_workers"] for n in nodes)

    print(f"  Global: active={st['active_sessions']}, available={st['available_slots']}, max={st['max_workers']}")
    print(f"  Summed: active={sum_active}, available={sum_available}, max={sum_max}")

    assert sum_active == st["active_sessions"], f"Active mismatch: {sum_active} vs {st['active_sessions']}"
    assert sum_available == st["available_slots"], f"Available mismatch: {sum_available} vs {st['available_slots']}"
    assert sum_max == st["max_workers"], f"Max mismatch: {sum_max} vs {st['max_workers']}"

    for sid in sids:
        destroy_session(sid)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------
def main():
    wait_for_server()

    tests = [
        ("Rapid churn", test_rapid_churn),
        ("Burst beyond capacity", test_burst_beyond_capacity),
        ("Fill-drain-fill", test_fill_drain_fill),
        ("Concurrent create+destroy", test_concurrent_create_destroy),
        ("Per-node stats consistency", test_per_node_stats),
    ]

    passed = 0
    failed = 0
    for name, fn in tests:
        try:
            fn()
            passed += 1
        except Exception as e:
            print(f"  FAILED: {e}")
            failed += 1
            cleanup_all()

    print(f"\n{'='*60}")
    print(f"  Stress Results: {passed} passed, {failed} failed out of {len(tests)}")
    print(f"{'='*60}")

    cleanup_all()
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
