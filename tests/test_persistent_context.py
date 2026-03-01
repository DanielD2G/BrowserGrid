"""
Integration tests for persistent contexts (storage state + fingerprint reuse).
Requires a running StealthGrid server at localhost:9090.
"""

import sys
import os
import json

import httpx
import pytest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))

from stealth_grid import StealthGrid

GRID_URL = os.environ.get("GRID_URL", "http://localhost:9090")
CONTEXT_KEY = "integration-test-user"


@pytest.fixture(autouse=True)
def cleanup_context():
    """Delete the test context before and after each test."""
    httpx.delete(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}")
    yield
    httpx.delete(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}")


class TestContextAPI:
    """Test the /api/contexts endpoints directly."""

    def test_context_does_not_exist_initially(self):
        resp = httpx.get(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}")
        data = resp.json()
        assert data["exists"] is False

    def test_save_and_load_state(self):
        state = {"cookies": [{"name": "test", "value": "hello"}], "origins": []}
        resp = httpx.put(
            f"{GRID_URL}/api/contexts/{CONTEXT_KEY}/state",
            json={"storage_state": state},
        )
        assert resp.status_code == 200

        info = httpx.get(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}").json()
        assert info["exists"] is True
        assert info["has_state"] is True

    def test_delete_context(self):
        httpx.put(
            f"{GRID_URL}/api/contexts/{CONTEXT_KEY}/state",
            json={"storage_state": {"cookies": [], "origins": []}},
        )
        info = httpx.get(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}").json()
        assert info["exists"] is True

        resp = httpx.delete(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}")
        assert resp.status_code == 200

        info = httpx.get(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}").json()
        assert info["exists"] is False

    def test_invalid_context_key(self):
        resp = httpx.get(f"{GRID_URL}/api/contexts/../etc/passwd")
        assert resp.status_code in (400, 404, 500)


class TestFingerprintPersistence:
    """Test that the same context_key reuses the same fingerprint."""

    def _create_session(self, key, browser_type="chromium"):
        resp = httpx.post(
            f"{GRID_URL}/api/sessions",
            json={"context_key": key, "browser_type": browser_type},
            timeout=30,
        )
        resp.raise_for_status()
        return resp.json()

    def test_fingerprint_reused_across_sessions(self):
        sess1 = self._create_session(CONTEXT_KEY)
        ua1 = sess1.get("context_options", {}).get("user_agent", "")
        assert ua1, "Session 1 should have a user_agent"

        info = httpx.get(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}").json()
        assert info["exists"] is True
        assert info["has_fingerprint"] is True

        httpx.delete(f"{GRID_URL}/api/sessions/{sess1['id']}")

        sess2 = self._create_session(CONTEXT_KEY)
        ua2 = sess2.get("context_options", {}).get("user_agent", "")
        httpx.delete(f"{GRID_URL}/api/sessions/{sess2['id']}")

        assert ua1 == ua2, f"Fingerprint should be reused: {ua1!r} != {ua2!r}"

    def test_session_response_includes_context_key(self):
        sess = self._create_session(CONTEXT_KEY)
        assert sess.get("context_key") == CONTEXT_KEY
        httpx.delete(f"{GRID_URL}/api/sessions/{sess['id']}")

    def test_session_without_context_key_has_no_key(self):
        resp = httpx.post(
            f"{GRID_URL}/api/sessions",
            json={"browser_type": "chromium"},
            timeout=30,
        )
        sess = resp.json()
        assert "context_key" not in sess or sess["context_key"] == ""
        httpx.delete(f"{GRID_URL}/api/sessions/{sess['id']}")


class TestStorageStatePersistence:
    """Test end-to-end storage state persistence using the SDK."""

    def test_cookies_persist_across_sessions(self):
        # Session 1: set cookies, exit (auto-saves state).
        with StealthGrid(GRID_URL).configure(
            context_key=CONTEXT_KEY, browser_type="chromium"
        ) as ctx:
            page = ctx.new_page()
            page.goto("https://httpbin.org/cookies/set?persistent_test=hello123")
            page.wait_for_load_state("networkidle")
            page.goto("https://httpbin.org/cookies")
            page.wait_for_load_state("networkidle")
            body = page.inner_text("body")
            assert "persistent_test" in body
            assert "hello123" in body
            ua1 = page.evaluate("navigator.userAgent")

        info = httpx.get(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}").json()
        assert info["has_state"] is True
        assert info["has_fingerprint"] is True

        # Session 2: cookies should be restored.
        with StealthGrid(GRID_URL).configure(
            context_key=CONTEXT_KEY, browser_type="chromium"
        ) as ctx:
            page = ctx.new_page()
            page.goto("https://httpbin.org/cookies")
            page.wait_for_load_state("networkidle")
            body = page.inner_text("body")
            assert "persistent_test" in body, "Cookie should persist to session 2"
            assert "hello123" in body, "Cookie value should persist to session 2"
            ua2 = page.evaluate("navigator.userAgent")
            assert ua1 == ua2, "Fingerprint should be consistent"

    def test_no_context_key_no_persistence(self):
        with StealthGrid(GRID_URL).configure(browser_type="chromium") as ctx:
            page = ctx.new_page()
            page.goto("https://httpbin.org/cookies/set?ephemeral=gone")
            page.wait_for_load_state("networkidle")

        with StealthGrid(GRID_URL).configure(browser_type="chromium") as ctx:
            page = ctx.new_page()
            page.goto("https://httpbin.org/cookies")
            page.wait_for_load_state("networkidle")
            body = page.inner_text("body")
            assert "ephemeral" not in body

    def test_delete_context_resets_identity(self):
        with StealthGrid(GRID_URL).configure(
            context_key=CONTEXT_KEY, browser_type="chromium"
        ) as ctx:
            page = ctx.new_page()
            page.goto("https://httpbin.org/cookies/set?will_be_deleted=yes")
            page.wait_for_load_state("networkidle")

        resp = httpx.delete(f"{GRID_URL}/api/contexts/{CONTEXT_KEY}")
        assert resp.status_code == 200

        with StealthGrid(GRID_URL).configure(
            context_key=CONTEXT_KEY, browser_type="chromium"
        ) as ctx:
            page = ctx.new_page()
            page.goto("https://httpbin.org/cookies")
            page.wait_for_load_state("networkidle")
            body = page.inner_text("body")
            assert "will_be_deleted" not in body
