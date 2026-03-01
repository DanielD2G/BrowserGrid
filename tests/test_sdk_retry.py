"""
Unit tests for SDK wait-for-slot retry logic and auto-kill on exit.
Mocks httpx so no running server is needed.
"""

import sys
import os
import time
from unittest.mock import patch, MagicMock, call

import pytest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "sdk"))

from stealth_grid import StealthGrid, AsyncStealthGrid, SessionConfig


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

def _ok_response():
    """Simulates a successful 201 session-create response."""
    resp = MagicMock()
    resp.status_code = 201
    resp.raise_for_status = MagicMock()
    resp.json.return_value = {
        "id": "sess-123",
        "ws_endpoint": "ws://localhost:9090/ws?session_id=sess-123",
        "browser_type": "camoufox",
        "created_at": "2026-03-01T00:00:00Z",
    }
    return resp


def _503_response():
    """Simulates a 503 capacity error."""
    resp = MagicMock()
    resp.status_code = 503
    resp.raise_for_status.side_effect = Exception("503 Service Unavailable")
    resp.json.return_value = {"error": "max workers reached (2): pool at capacity"}
    return resp


# ---------------------------------------------------------------------------
# Test: configure() extracts wait/wait_timeout, doesn't send to server
# ---------------------------------------------------------------------------

class TestConfigure:
    def test_wait_defaults(self):
        g = StealthGrid("http://localhost:9090")
        assert g._wait is True
        assert g._wait_timeout == 300.0

    def test_configure_with_session_config(self):
        g = StealthGrid("http://localhost:9090")
        cfg = SessionConfig(os="windows", wait=False, wait_timeout=10.0)
        g.configure(cfg)
        assert g._wait is False
        assert g._wait_timeout == 10.0
        # wait/wait_timeout should NOT be in _config (not sent to server)
        assert "wait" not in g._config
        assert "wait_timeout" not in g._config
        assert g._config["os"] == "windows"

    def test_configure_with_kwargs(self):
        g = StealthGrid("http://localhost:9090")
        g.configure(os="linux", wait=False, wait_timeout=5.0)
        assert g._wait is False
        assert g._wait_timeout == 5.0
        assert "wait" not in g._config
        assert "wait_timeout" not in g._config
        assert g._config["os"] == "linux"

    def test_async_configure(self):
        g = AsyncStealthGrid("http://localhost:9090")
        g.configure(wait=False, wait_timeout=60.0, browser_type="chromium")
        assert g._wait is False
        assert g._wait_timeout == 60.0
        assert g._config["browser_type"] == "chromium"
        assert "wait" not in g._config


# ---------------------------------------------------------------------------
# Test: _create_session retries on 503 when wait=True
# ---------------------------------------------------------------------------

class TestRetryOnCapacity:
    @patch("stealth_grid.client.httpx.post")
    @patch("stealth_grid.client.time.sleep")
    def test_retries_then_succeeds(self, mock_sleep, mock_post):
        """503 twice, then 201 → should succeed after 2 retries."""
        mock_post.side_effect = [_503_response(), _503_response(), _ok_response()]

        g = StealthGrid("http://localhost:9090")
        g._wait = True
        g._wait_timeout = 30.0

        data = g._create_session()

        assert data["id"] == "sess-123"
        assert mock_post.call_count == 3
        # Should have slept with exponential backoff: 1s, 2s
        assert mock_sleep.call_count == 2
        mock_sleep.assert_any_call(1.0)
        mock_sleep.assert_any_call(2.0)

    @patch("stealth_grid.client.httpx.post")
    def test_wait_false_raises_immediately(self, mock_post):
        """503 with wait=False → raises immediately, no retry."""
        mock_post.return_value = _503_response()

        g = StealthGrid("http://localhost:9090")
        g._wait = False

        with pytest.raises(Exception, match="503"):
            g._create_session()

        assert mock_post.call_count == 1

    @patch("stealth_grid.client.httpx.post")
    @patch("stealth_grid.client.time.sleep")
    def test_timeout_raises(self, mock_sleep, mock_post):
        """Continuous 503s until timeout → raises TimeoutError."""
        mock_post.return_value = _503_response()

        g = StealthGrid("http://localhost:9090")
        g._wait = True
        g._wait_timeout = 2.0  # Very short timeout

        with pytest.raises(TimeoutError, match="No available slot"):
            g._create_session()

    @patch("stealth_grid.client.httpx.post")
    @patch("stealth_grid.client.time.sleep")
    def test_backoff_caps_at_5s(self, mock_sleep, mock_post):
        """Backoff should cap at 5 seconds."""
        # Return 503 many times then succeed
        responses = [_503_response()] * 6 + [_ok_response()]
        mock_post.side_effect = responses

        g = StealthGrid("http://localhost:9090")
        g._wait = True
        g._wait_timeout = 120.0

        data = g._create_session()
        assert data["id"] == "sess-123"

        # Check backoff sequence: 1, 2, 4, 5, 5, 5 (capped at 5)
        sleep_calls = [c.args[0] for c in mock_sleep.call_args_list]
        assert sleep_calls == [1.0, 2.0, 4.0, 5.0, 5.0, 5.0]


# ---------------------------------------------------------------------------
# Test: __exit__ calls kill()
# ---------------------------------------------------------------------------

class TestAutoKill:
    @patch("stealth_grid.client.httpx.delete")
    @patch("stealth_grid.client.httpx.post")
    @patch("stealth_grid.client.sync_playwright")
    def test_exit_calls_kill(self, mock_pw, mock_post, mock_delete):
        """__exit__ should call kill() to destroy the session."""
        mock_post.return_value = _ok_response()

        # Mock playwright chain
        mock_pw_instance = MagicMock()
        mock_pw.return_value.start.return_value = mock_pw_instance
        mock_browser = MagicMock()
        mock_pw_instance.firefox.connect.return_value = mock_browser
        mock_context = MagicMock()
        mock_browser.new_context.return_value = mock_context

        g = StealthGrid("http://localhost:9090")
        ctx = g.__enter__()
        g.__exit__(None, None, None)

        # kill() should have been called → DELETE request
        mock_delete.assert_called_once_with(
            "http://localhost:9090/api/sessions/sess-123",
            headers={},
        )

    @patch("stealth_grid.client.httpx.delete")
    @patch("stealth_grid.client.httpx.post")
    @patch("stealth_grid.client.sync_playwright")
    def test_exit_kill_failure_is_swallowed(self, mock_pw, mock_post, mock_delete):
        """kill() failure in __exit__ should be silently swallowed."""
        mock_post.return_value = _ok_response()
        mock_delete.side_effect = Exception("connection refused")

        mock_pw_instance = MagicMock()
        mock_pw.return_value.start.return_value = mock_pw_instance
        mock_browser = MagicMock()
        mock_pw_instance.firefox.connect.return_value = mock_browser
        mock_context = MagicMock()
        mock_browser.new_context.return_value = mock_context

        g = StealthGrid("http://localhost:9090")
        g.__enter__()
        # Should NOT raise
        g.__exit__(None, None, None)


# ---------------------------------------------------------------------------
# Test: Async variant
# ---------------------------------------------------------------------------

class TestAsyncRetry:
    @pytest.mark.asyncio
    async def test_async_retries_then_succeeds(self):
        """Async: 503 twice, then 201 → should succeed."""
        import asyncio

        responses = [_503_response(), _503_response(), _ok_response()]
        call_idx = {"i": 0}

        async def mock_post(*args, **kwargs):
            resp = responses[call_idx["i"]]
            call_idx["i"] += 1
            return resp

        sleep_calls = []

        async def mock_sleep(s):
            sleep_calls.append(s)

        g = AsyncStealthGrid("http://localhost:9090")
        g._wait = True
        g._wait_timeout = 30.0

        # Create a proper async context manager mock.
        mock_client = MagicMock()
        mock_client.post = mock_post

        class FakeAsyncClient:
            async def __aenter__(self_inner):
                return mock_client

            async def __aexit__(self_inner, *a):
                pass

        with patch("stealth_grid.client.httpx.AsyncClient", FakeAsyncClient):
            with patch("stealth_grid.client.asyncio.sleep", side_effect=mock_sleep):
                data = await g._create_session()

        assert data["id"] == "sess-123"
        assert sleep_calls == [1.0, 2.0]


# ---------------------------------------------------------------------------
# Test: SessionConfig / SessionResult new fields
# ---------------------------------------------------------------------------

class TestTypes:
    def test_session_config_wait_fields(self):
        cfg = SessionConfig(os="windows", wait=True, wait_timeout=60.0)
        assert cfg.wait is True
        assert cfg.wait_timeout == 60.0

    def test_session_config_defaults(self):
        cfg = SessionConfig()
        assert cfg.wait is None
        assert cfg.wait_timeout is None

    def test_session_result_connected(self):
        from stealth_grid.types import SessionResult
        r = SessionResult(id="x", ws_endpoint="ws://...", browser_type="camoufox")
        assert r.connected is False

        r2 = SessionResult(id="x", ws_endpoint="ws://...", browser_type="camoufox", connected=True)
        assert r2.connected is True
