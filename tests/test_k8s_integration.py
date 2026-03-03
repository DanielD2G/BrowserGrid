"""
Kubernetes integration tests for multi-node BrowserGrid.

Discovers cluster capacity dynamically from /api/stats.
Run on server with kubectl port-forward active:
    python3 test_k8s_integration.py
"""

import sys
import os
import time
import json
import threading
import concurrent.futures

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))
from browser_grid import BrowserGrid

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
API_KEY = os.environ.get("API_KEY", None)
HEADERS = {"Authorization": f"Bearer {API_KEY}"} if API_KEY else {}

import httpx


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
    print("Waiting for grid server...")
    for _ in range(30):
        try:
            r = httpx.get(f"{GRID_URL}/api/health", timeout=5)
            if r.status_code == 200:
                data = r.json()
                print(f"  Server is ready: {json.dumps(data)}")
                return
        except Exception:
            pass
        time.sleep(2)
    print("  ERROR: Server not reachable after 60s")
    sys.exit(1)


def cleanup_all():
    data = sessions_list()
    for s in data.get("sessions", []):
        destroy_session(s["id"])
    time.sleep(1)


def get_capacity():
    st = stats()
    return st["max_workers"]


# ---------------------------------------------------------------------------
# Test 1: Discover and verify cluster topology
# ---------------------------------------------------------------------------
def test_cluster_topology():
    print("\n=== Test 1: Cluster topology ===")
    st = stats()
    print(f"  Stats: {json.dumps(st, indent=2)}")

    capacity = st["max_workers"]
    nodes = st.get("total_nodes", 0)
    print(f"  Nodes: {nodes}, Total capacity: {capacity}")
    assert capacity > 0, "Cluster has no capacity"
    assert nodes > 0, "No worker nodes registered"
    print(f"  PASSED (cluster: {nodes} nodes, {capacity} slots)")
    return capacity


# ---------------------------------------------------------------------------
# Test 2: Fill pool to capacity, verify 503
# ---------------------------------------------------------------------------
def test_fill_pool_503(capacity):
    print(f"\n=== Test 2: Fill pool to {capacity} sessions, then 503 ===")
    cleanup_all()

    session_ids = []
    for i in range(capacity):
        r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                       headers=HEADERS, timeout=120)
        assert r.status_code == 201, f"Session {i+1} failed: {r.status_code} {r.text}"
        sid = r.json()["id"]
        session_ids.append(sid)
        print(f"  Session {i+1}/{capacity} created: {sid[:12]}...")

    st = stats()
    print(f"  Stats: active={st['active_sessions']}, available={st['available_slots']}")
    assert st["active_sessions"] == capacity
    assert st["available_slots"] == 0

    # One more should get 503
    r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                   headers=HEADERS, timeout=10)
    assert r.status_code == 503, f"Expected 503, got {r.status_code}: {r.text}"
    print(f"  Extra session correctly rejected with 503")

    for sid in session_ids:
        destroy_session(sid)
    time.sleep(1)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 3: Concurrent session creation (stress test)
# ---------------------------------------------------------------------------
def test_concurrent_sessions(capacity):
    print(f"\n=== Test 3: Concurrent session creation ({capacity} at once) ===")
    cleanup_all()

    results = []
    errors = []

    def create_one(idx):
        try:
            r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                           headers=HEADERS, timeout=120)
            if r.status_code == 201:
                return ("ok", r.json()["id"])
            return ("error", f"status {r.status_code}")
        except Exception as e:
            return ("error", str(e))

    with concurrent.futures.ThreadPoolExecutor(max_workers=capacity) as pool:
        futures = [pool.submit(create_one, i) for i in range(capacity)]
        for f in concurrent.futures.as_completed(futures):
            status, data = f.result()
            if status == "ok":
                results.append(data)
            else:
                errors.append(data)

    print(f"  Created: {len(results)}, Errors: {len(errors)}")
    if errors:
        print(f"  Error details: {errors[:3]}")

    st = stats()
    print(f"  Stats: active={st['active_sessions']}, available={st['available_slots']}")
    assert len(results) == capacity, f"Expected {capacity} sessions, got {len(results)}"
    assert st["active_sessions"] == capacity

    for sid in results:
        destroy_session(sid)
    time.sleep(1)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 4: Session distribution across workers
# ---------------------------------------------------------------------------
def test_session_distribution(capacity):
    print(f"\n=== Test 4: Session distribution across workers ===")
    cleanup_all()

    session_ids = []
    node_ids = set()
    for i in range(capacity):
        r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                       headers=HEADERS, timeout=120)
        assert r.status_code == 201
        data = r.json()
        session_ids.append(data["id"])
        info = session_info(data["id"])
        node_id = info.get("node_id", "unknown")
        node_ids.add(node_id)
        print(f"  Session {i+1}: {data['id'][:12]}... -> node {node_id[:20]}...")

    print(f"  Sessions distributed across {len(node_ids)} distinct nodes")
    # With round-robin/least-loaded, all nodes should get at least 1 session
    # (unless capacity per node > 1 and some nodes happen to get more)
    assert len(node_ids) >= min(capacity, 2), "Sessions not distributed across nodes"

    for sid in session_ids:
        destroy_session(sid)
    time.sleep(1)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 5: SDK wait=True blocks until slot opens
# ---------------------------------------------------------------------------
def test_sdk_wait_true(capacity):
    print(f"\n=== Test 5: SDK wait=True with {capacity} slots ===")
    cleanup_all()

    # Fill the pool
    session_ids = []
    for i in range(capacity):
        r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                       headers=HEADERS, timeout=120)
        assert r.status_code == 201
        session_ids.append(r.json()["id"])
    print(f"  Pool full: {len(session_ids)} sessions")

    result = {"data": None, "error": None}

    def create_waiting_session():
        grid = BrowserGrid(GRID_URL, api_key=API_KEY).configure(
            os="windows", wait=True, wait_timeout=60.0,
        )
        try:
            result["data"] = grid._create_session()
        except Exception as e:
            result["error"] = e

    t = threading.Thread(target=create_waiting_session)
    t.start()
    print("  Waiting session started in background...")

    time.sleep(3)
    freed = session_ids.pop(0)
    print(f"  Destroying session {freed[:12]}... to free a slot...")
    destroy_session(freed)

    t.join(timeout=30)
    if t.is_alive():
        print("  ERROR: Thread still running after 30s")
        for sid in session_ids:
            destroy_session(sid)
        assert False, "Timeout"

    if result["error"]:
        print(f"  ERROR: {result['error']}")
        for sid in session_ids:
            destroy_session(sid)
        assert False, f"Unexpected error: {result['error']}"

    new_sid = result["data"]["id"]
    print(f"  Waiting session succeeded: {new_sid[:12]}...")

    for sid in session_ids:
        destroy_session(sid)
    destroy_session(new_sid)
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 6: Session cleanup and slot recovery
# ---------------------------------------------------------------------------
def test_cleanup_and_recovery():
    print("\n=== Test 6: Session cleanup and slot recovery ===")
    cleanup_all()

    st = stats()
    initial_capacity = st["max_workers"]
    assert st["active_sessions"] == 0

    # Create a session
    r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                   headers=HEADERS, timeout=120)
    assert r.status_code == 201
    sid = r.json()["id"]
    print(f"  Created session: {sid[:12]}...")

    st = stats()
    assert st["active_sessions"] == 1
    assert st["available_slots"] == initial_capacity - 1

    # Destroy it
    destroy_session(sid)
    time.sleep(2)

    st = stats()
    print(f"  After cleanup: active={st['active_sessions']}, available={st['available_slots']}")
    assert st["active_sessions"] == 0
    assert st["available_slots"] == initial_capacity
    print("  PASSED")


# ---------------------------------------------------------------------------
# Test 7: Kill via SDK
# ---------------------------------------------------------------------------
def test_sdk_kill():
    print("\n=== Test 7: SDK kill() destroys session ===")
    cleanup_all()

    grid = BrowserGrid(GRID_URL, api_key=API_KEY).configure(os="windows")
    data = grid._create_session()
    sid = data["id"]
    grid._session_id = sid
    print(f"  Session created: {sid[:12]}...")

    st = stats()
    assert st["active_sessions"] == 1

    grid.kill()
    time.sleep(1)

    st = stats()
    print(f"  Stats after kill: active={st['active_sessions']}")
    assert st["active_sessions"] == 0
    print("  PASSED")


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------
def main():
    wait_for_server()

    capacity = get_capacity()
    print(f"\nCluster capacity: {capacity} total slots")

    tests = [
        ("Cluster topology", lambda: test_cluster_topology()),
        ("Fill pool + 503", lambda: test_fill_pool_503(capacity)),
        ("Concurrent creation", lambda: test_concurrent_sessions(capacity)),
        ("Session distribution", lambda: test_session_distribution(capacity)),
        ("SDK wait=True", lambda: test_sdk_wait_true(capacity)),
        ("Cleanup and recovery", lambda: test_cleanup_and_recovery()),
        ("SDK kill", lambda: test_sdk_kill()),
    ]

    passed = 0
    failed = 0
    for name, test_fn in tests:
        try:
            test_fn()
            passed += 1
        except Exception as e:
            print(f"  FAILED: {e}")
            failed += 1
            cleanup_all()

    print(f"\n{'='*60}")
    print(f"  Results: {passed} passed, {failed} failed out of {len(tests)}")
    print(f"{'='*60}")

    cleanup_all()
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
