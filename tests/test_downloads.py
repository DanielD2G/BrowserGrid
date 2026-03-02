#!/usr/bin/env python3
"""Integration tests for per-session download file retrieval.

Usage:
    python3 tests/test_downloads.py [--grid-url URL] [--api-key KEY]

Requires:
    - A running BrowserGrid instance
    - Camoufox and/or Chromium browser types available
"""

import argparse
import os
import sys
import time

import httpx

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
API_KEY = os.environ.get("API_KEY", "")

# A small publicly available PDF for download testing.
TEST_PDF_URL = "https://www.w3.org/WAI/ER/tests/xhtml/testfiles/resources/pdf/dummy.pdf"
TEST_PDF_NAME = "dummy.pdf"


def headers():
    h = {}
    if API_KEY:
        h["Authorization"] = f"Bearer {API_KEY}"
    return h


def create_session(browser_type="camoufox"):
    """Create a session and return its data dict."""
    resp = httpx.post(
        f"{GRID_URL}/api/sessions",
        json={"browser_type": browser_type},
        headers=headers(),
        timeout=60,
    )
    resp.raise_for_status()
    data = resp.json()
    print(f"  Created {browser_type} session: {data['id']}")
    return data


def destroy_session(session_id):
    """Destroy a session."""
    try:
        httpx.delete(
            f"{GRID_URL}/api/sessions/{session_id}",
            headers=headers(),
            timeout=10,
        )
        print(f"  Destroyed session: {session_id}")
    except Exception as e:
        print(f"  Warning: failed to destroy session {session_id}: {e}")


def connect_and_download(ws_endpoint, browser_type, session_id):
    """Connect via Playwright, trigger a download, and return open handles.

    Returns (pw, browser, context) — caller must close them after tests.
    Playwright manages download lifecycle, so the context must stay open
    while tests verify downloaded files via the API.
    """
    from playwright.sync_api import sync_playwright

    pw_type_map = {"camoufox": "firefox", "chromium": "chromium", "firefox": "firefox"}
    pw_type = pw_type_map.get(browser_type, "firefox")

    pw = sync_playwright().start()
    browser_obj = getattr(pw, pw_type)
    browser = browser_obj.connect(ws_endpoint)
    context = browser.new_context(accept_downloads=True)
    page = context.new_page()

    # Navigate to the PDF host first so fetch works (same-origin).
    page.goto("https://www.w3.org", timeout=30000)

    # Fetch the PDF and trigger download via blob URL.
    page.evaluate(
        """async (url) => {
            const resp = await fetch(url);
            const blob = await resp.blob();
            const a = document.createElement('a');
            a.href = URL.createObjectURL(blob);
            a.download = 'dummy.pdf';
            document.body.appendChild(a);
            a.click();
        }""",
        TEST_PDF_URL,
    )

    # Poll the downloads API until the file appears (max 15s).
    print("  Waiting for download to appear in API...")
    for i in range(30):
        time.sleep(0.5)
        resp = httpx.get(
            f"{GRID_URL}/api/sessions/{session_id}/downloads",
            headers=headers(),
            timeout=10,
        )
        if resp.status_code == 200:
            files = resp.json().get("files", [])
            if files:
                print(f"  Download appeared: {[f['name'] for f in files]}")
                break
    else:
        print("  Warning: download not detected via API polling")

    return pw, browser, context


def test_list_downloads(session_id):
    """Test GET /api/sessions/{id}/downloads returns a file list."""
    print("\n[TEST] List downloads")
    resp = httpx.get(
        f"{GRID_URL}/api/sessions/{session_id}/downloads",
        headers=headers(),
        timeout=30,
    )
    assert resp.status_code == 200, f"Expected 200, got {resp.status_code}: {resp.text}"
    data = resp.json()
    assert "files" in data, f"Response missing 'files': {data}"
    assert "count" in data, f"Response missing 'count': {data}"
    assert data["count"] >= 1, f"Expected at least 1 file, got {data['count']}"

    file_names = [f["name"] for f in data["files"]]
    print(f"  Files: {file_names}")

    # Verify file info structure.
    f = data["files"][0]
    assert "name" in f, "File missing 'name'"
    assert "size" in f, "File missing 'size'"
    assert "modified" in f, "File missing 'modified'"
    assert f["size"] > 0, f"File size should be > 0, got {f['size']}"
    print(f"  File: name={f['name']}, size={f['size']}")
    print("  PASSED")
    return file_names


def test_get_download(session_id, filename):
    """Test GET /api/sessions/{id}/downloads/{filename} returns file bytes."""
    print("\n[TEST] Get download file")
    resp = httpx.get(
        f"{GRID_URL}/api/sessions/{session_id}/downloads/{filename}",
        headers=headers(),
        timeout=60,
    )
    assert resp.status_code == 200, f"Expected 200, got {resp.status_code}: {resp.text}"
    assert len(resp.content) > 0, "Expected non-empty file content"

    # Check Content-Disposition header.
    cd = resp.headers.get("content-disposition", "")
    assert "attachment" in cd, f"Expected attachment disposition, got: {cd}"
    print(f"  Downloaded {len(resp.content)} bytes, Content-Disposition: {cd}")
    print("  PASSED")
    return resp.content


def test_path_traversal_blocked(session_id):
    """Test that path traversal attempts are blocked."""
    print("\n[TEST] Path traversal protection")
    traversal_paths = [
        "../etc/passwd",
        "..%2Fetc%2Fpasswd",
        "../../etc/shadow",
        "../../../etc/hosts",
    ]
    for path in traversal_paths:
        resp = httpx.get(
            f"{GRID_URL}/api/sessions/{session_id}/downloads/{path}",
            headers=headers(),
            timeout=10,
        )
        # Should either be 400 (bad request) or 404 (not found), never 200 with /etc/passwd content.
        assert resp.status_code in (
            400,
            404,
        ), f"Path traversal with '{path}' returned {resp.status_code}"
        assert b"root:" not in resp.content, f"Path traversal leaked file content for '{path}'"
        print(f"  '{path}' -> {resp.status_code} (blocked)")
    print("  PASSED")


def test_wrong_session_404():
    """Test that a nonexistent session returns 404."""
    print("\n[TEST] Wrong session ID -> 404")
    fake_id = "00000000-0000-0000-0000-000000000000"
    resp = httpx.get(
        f"{GRID_URL}/api/sessions/{fake_id}/downloads",
        headers=headers(),
        timeout=10,
    )
    assert resp.status_code == 404, f"Expected 404, got {resp.status_code}"
    print(f"  Fake session -> {resp.status_code}")
    print("  PASSED")


def test_session_isolation(session_a_id, session_b_id, filename):
    """Test that session A cannot see session B's files via the API."""
    print("\n[TEST] Session isolation")

    # Session A should have the file.
    resp_a = httpx.get(
        f"{GRID_URL}/api/sessions/{session_a_id}/downloads",
        headers=headers(),
        timeout=10,
    )
    assert resp_a.status_code == 200
    files_a = [f["name"] for f in resp_a.json().get("files", [])]

    # Session B should NOT have the same file (it didn't download anything).
    resp_b = httpx.get(
        f"{GRID_URL}/api/sessions/{session_b_id}/downloads",
        headers=headers(),
        timeout=10,
    )
    assert resp_b.status_code == 200
    files_b = [f["name"] for f in resp_b.json().get("files", [])]

    assert filename in files_a, f"Expected '{filename}' in session A files: {files_a}"
    assert filename not in files_b, f"'{filename}' should NOT be in session B files: {files_b}"
    print(f"  Session A files: {files_a}")
    print(f"  Session B files: {files_b}")
    print("  PASSED")


def main():
    global GRID_URL, API_KEY
    parser = argparse.ArgumentParser(description="Test download file retrieval")
    parser.add_argument("--grid-url", default=GRID_URL, help="Grid server URL")
    parser.add_argument("--api-key", default=API_KEY, help="API key")
    args = parser.parse_args()

    GRID_URL = args.grid_url.rstrip("/")
    API_KEY = args.api_key

    print(f"Testing downloads against {GRID_URL}")

    session_a = None
    session_b = None
    pw_a = browser_a = context_a = None

    try:
        # Create two sessions for isolation testing.
        print("\n--- Creating sessions ---")
        data_a = create_session("camoufox")
        session_a = data_a["id"]

        data_b = create_session("camoufox")
        session_b = data_b["id"]

        # Trigger a download on session A (keeps connection open).
        print("\n--- Triggering download on session A ---")
        pw_a, browser_a, context_a = connect_and_download(
            data_a["ws_endpoint"], data_a.get("browser_type", "camoufox"), session_a
        )

        # Run tests (session A still connected so Playwright downloads persist).
        file_names = test_list_downloads(session_a)
        download_filename = file_names[0]

        test_get_download(session_a, download_filename)
        test_path_traversal_blocked(session_a)
        test_wrong_session_404()
        test_session_isolation(session_a, session_b, download_filename)

        print("\n" + "=" * 50)
        print("ALL TESTS PASSED")
        print("=" * 50)

    except Exception as e:
        print(f"\nTEST FAILED: {e}")
        import traceback

        traceback.print_exc()
        sys.exit(1)

    finally:
        # Close Playwright handles first.
        print("\n--- Cleanup ---")
        for obj in [context_a, browser_a, pw_a]:
            if obj:
                try:
                    obj.close() if hasattr(obj, "close") else obj.stop()
                except Exception:
                    pass
        if session_a:
            destroy_session(session_a)
        if session_b:
            destroy_session(session_b)


if __name__ == "__main__":
    main()
