import asyncio
import logging
import time
from pathlib import Path

import httpx
from playwright.sync_api import sync_playwright, BrowserContext
from playwright.async_api import async_playwright
from dataclasses import asdict
from typing import List, Optional, Union

from .types import SessionConfig, SessionResult

logger = logging.getLogger("browser_grid")

# Keys that are client-side only and should not be sent to the server.
_CLIENT_ONLY_KEYS = {"wait", "wait_timeout"}


class BrowserGrid:
    """Synchronous Browser Grid client. Creates browser sessions via the grid server."""

    def __init__(self, grid_url: str = "http://localhost:9090", api_key: Optional[str] = None):
        self.grid_url = grid_url.rstrip("/")
        self.headers = {"Authorization": f"Bearer {api_key}"} if api_key else {}
        self._config: dict = {}
        self._session_id: Optional[str] = None
        self._pw = None
        self._browser = None
        self._context = None
        self._wait = True
        self._wait_timeout = 300.0
        self._context_key: Optional[str] = None

    def configure(self, config: Optional[SessionConfig] = None, **kwargs) -> "BrowserGrid":
        """Configure session options. Returns self for chaining."""
        if config:
            raw = {k: v for k, v in asdict(config).items() if v is not None}
        else:
            raw = {k: v for k, v in kwargs.items() if v is not None}

        # Extract client-side only options.
        if "wait" in raw:
            self._wait = raw.pop("wait")
        if "wait_timeout" in raw:
            self._wait_timeout = raw.pop("wait_timeout")

        # Keep context_key for client-side state saving (also sent to server).
        self._context_key = raw.get("context_key")

        self._config = raw
        return self

    def _create_session(self) -> dict:
        # Filter out client-only keys before sending to server.
        server_config = {k: v for k, v in self._config.items() if k not in _CLIENT_ONLY_KEYS}
        deadline = time.monotonic() + self._wait_timeout
        delay = 1.0

        while True:
            resp = httpx.post(
                f"{self.grid_url}/api/sessions",
                json=server_config,
                headers=self.headers,
                timeout=60,
            )
            if resp.status_code == 503 and self._wait:
                if time.monotonic() + delay > deadline:
                    logger.error("No available slot after waiting %.1fs", self._wait_timeout)
                    raise TimeoutError(
                        f"No available slot after waiting {self._wait_timeout}s"
                    )
                logger.warning("Server returned 503, retrying in %.1fs", delay)
                time.sleep(delay)
                delay = min(delay * 2, 5.0)
                continue
            resp.raise_for_status()
            data = resp.json()
            logger.info("Session created: %s", data.get("id"))
            return data

    def __enter__(self) -> "BrowserContext":
        """Context manager: creates session and returns connected Playwright BrowserContext."""
        data = self._create_session()
        self._session_id = data["id"]
        browser_type = data.get("browser_type", "camoufox")
        use_cdp = data.get("cdp", False)
        context_options = data.get("context_options") or {}
        init_scripts = data.get("init_scripts") or []

        self._pw = sync_playwright().start()
        logger.debug("Connecting to WebSocket: %s", data["ws_endpoint"])

        if use_cdp:
            # CDP-native browsers (e.g. Lightpanda): connect via Chrome DevTools Protocol.
            self._browser = self._pw.chromium.connect_over_cdp(data["ws_endpoint"])
            contexts = self._browser.contexts
            self._context = contexts[0] if contexts else self._browser.new_context()
        else:
            # Playwright-launched browsers: connect via Playwright WebSocket protocol.
            # Extract storage_state before passing to new_context (needs special handling).
            storage_state = context_options.pop("storage_state", None)

            pw_browser = {
                "camoufox": self._pw.firefox,
                "chromium": self._pw.chromium,
                "firefox": self._pw.firefox,
            }[browser_type]
            self._browser = pw_browser.connect(data["ws_endpoint"])

            if storage_state:
                context_options["storage_state"] = storage_state
            self._context = self._browser.new_context(**context_options)
            for script in init_scripts:
                self._context.add_init_script(script)
        return self._context

    def __exit__(self, *args):
        # FIX F: wrap each close in its own try/except so the cleanup chain
        # continues even if one step raises (e.g. browser process already dead).
        try:
            self._save_state()
        except Exception:
            logger.error("Failed to save state for session %s", self._session_id, exc_info=True)
        if self._context:
            try:
                self._context.close()
            except Exception:
                logger.error("Failed to close context for session %s", self._session_id, exc_info=True)
        if self._browser:
            try:
                self._browser.close()
            except Exception:
                logger.error("Failed to close browser for session %s", self._session_id, exc_info=True)
            logger.debug("Disconnected from session %s", self._session_id)
        if self._pw:
            try:
                self._pw.stop()
            except Exception:
                logger.error("Failed to stop playwright for session %s", self._session_id, exc_info=True)
        try:
            self.kill()
        except Exception:
            logger.error("Failed to kill session %s", self._session_id, exc_info=True)

    def _save_state(self):
        """Save storage state to the grid if context_key is set."""
        if not self._context_key or not self._context:
            return
        state = self._context.storage_state()
        httpx.put(
            f"{self.grid_url}/api/contexts/{self._context_key}/state",
            json={"storage_state": state},
            headers=self.headers,
            timeout=30,
        )
        logger.info("State saved for context_key=%s", self._context_key)

    def get_session(self) -> SessionResult:
        """Create a session and return a SessionResult with full details."""
        data = self._create_session()
        self._session_id = data["id"]
        return SessionResult(
            id=data["id"],
            ws_endpoint=data["ws_endpoint"],
            browser_type=data.get("browser_type", "camoufox"),
            context_options=data.get("context_options") or {},
            init_scripts=data.get("init_scripts") or [],
            cdp=data.get("cdp", False),
        )

    def get_ws(self) -> str:
        """Create a session and return just the WebSocket endpoint URL.
        Use this when you want to manage Playwright yourself."""
        data = self._create_session()
        self._session_id = data["id"]
        return data["ws_endpoint"]

    def list_downloads(self, session_id: Optional[str] = None) -> List[dict]:
        """List downloaded files for a session.

        Returns a list of dicts with 'name', 'size', and 'modified' keys.
        """
        sid = session_id or self._session_id
        if not sid:
            raise ValueError("No session_id provided and no active session")
        resp = httpx.get(
            f"{self.grid_url}/api/sessions/{sid}/downloads",
            headers=self.headers,
            timeout=30,
        )
        resp.raise_for_status()
        return resp.json().get("files", [])

    def get_download(self, filename: str, session_id: Optional[str] = None) -> bytes:
        """Download a file's contents as bytes."""
        sid = session_id or self._session_id
        if not sid:
            raise ValueError("No session_id provided and no active session")
        resp = httpx.get(
            f"{self.grid_url}/api/sessions/{sid}/downloads/{filename}",
            headers=self.headers,
            timeout=60,
        )
        resp.raise_for_status()
        return resp.content

    def save_download(
        self, filename: str, dest: Union[str, Path], session_id: Optional[str] = None
    ) -> Path:
        """Download a file and save it locally. Returns the saved path."""
        data = self.get_download(filename, session_id)
        dest = Path(dest)
        if dest.is_dir():
            dest = dest / filename
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(data)
        return dest

    def kill(self):
        """Destroy the active session."""
        if self._session_id:
            logger.debug("Killing session %s", self._session_id)
            httpx.delete(
                f"{self.grid_url}/api/sessions/{self._session_id}",
                headers=self.headers,
                timeout=10,
            )


class AsyncBrowserGrid:
    """Asynchronous Browser Grid client. Creates browser sessions via the grid server."""

    def __init__(self, grid_url: str = "http://localhost:9090", api_key: Optional[str] = None):
        self.grid_url = grid_url.rstrip("/")
        self.headers = {"Authorization": f"Bearer {api_key}"} if api_key else {}
        self._config: dict = {}
        self._session_id: Optional[str] = None
        self._pw = None
        self._browser = None
        self._context = None
        self._wait = True
        self._wait_timeout = 300.0
        self._context_key: Optional[str] = None

    def configure(self, config: Optional[SessionConfig] = None, **kwargs) -> "AsyncBrowserGrid":
        """Configure session options. Returns self for chaining."""
        if config:
            raw = {k: v for k, v in asdict(config).items() if v is not None}
        else:
            raw = {k: v for k, v in kwargs.items() if v is not None}

        # Extract client-side only options.
        if "wait" in raw:
            self._wait = raw.pop("wait")
        if "wait_timeout" in raw:
            self._wait_timeout = raw.pop("wait_timeout")

        # Keep context_key for client-side state saving (also sent to server).
        self._context_key = raw.get("context_key")

        self._config = raw
        return self

    async def _create_session(self) -> dict:
        # Filter out client-only keys before sending to server.
        server_config = {k: v for k, v in self._config.items() if k not in _CLIENT_ONLY_KEYS}
        deadline = time.monotonic() + self._wait_timeout
        delay = 1.0

        async with httpx.AsyncClient() as client:
            while True:
                resp = await client.post(
                    f"{self.grid_url}/api/sessions",
                    json=server_config,
                    headers=self.headers,
                    timeout=60,
                )
                if resp.status_code == 503 and self._wait:
                    if time.monotonic() + delay > deadline:
                        logger.error("No available slot after waiting %.1fs", self._wait_timeout)
                        raise TimeoutError(
                            f"No available slot after waiting {self._wait_timeout}s"
                        )
                    logger.warning("Server returned 503, retrying in %.1fs", delay)
                    await asyncio.sleep(delay)
                    delay = min(delay * 2, 5.0)
                    continue
                resp.raise_for_status()
                data = resp.json()
                logger.info("Session created: %s", data.get("id"))
                return data

    async def __aenter__(self) -> "BrowserContext":
        """Async context manager: creates session and returns connected Playwright BrowserContext."""
        data = await self._create_session()
        self._session_id = data["id"]
        browser_type = data.get("browser_type", "camoufox")
        use_cdp = data.get("cdp", False)
        context_options = data.get("context_options") or {}
        init_scripts = data.get("init_scripts") or []

        self._pw = await async_playwright().start()
        logger.debug("Connecting to WebSocket: %s", data["ws_endpoint"])

        if use_cdp:
            # CDP-native browsers (e.g. Lightpanda): connect via Chrome DevTools Protocol.
            self._browser = await self._pw.chromium.connect_over_cdp(data["ws_endpoint"])
            contexts = self._browser.contexts
            self._context = contexts[0] if contexts else await self._browser.new_context()
        else:
            # Playwright-launched browsers: connect via Playwright WebSocket protocol.
            # Extract storage_state before passing to new_context (needs special handling).
            storage_state = context_options.pop("storage_state", None)

            pw_browser = {
                "camoufox": self._pw.firefox,
                "chromium": self._pw.chromium,
                "firefox": self._pw.firefox,
            }[browser_type]
            self._browser = await pw_browser.connect(data["ws_endpoint"])

            if storage_state:
                context_options["storage_state"] = storage_state
            self._context = await self._browser.new_context(**context_options)
            for script in init_scripts:
                await self._context.add_init_script(script)
        return self._context

    async def __aexit__(self, *args):
        # FIX F: wrap each close in its own try/except so the cleanup chain
        # continues even if one step raises (e.g. browser process already dead).
        try:
            await self._save_state()
        except Exception:
            logger.error("Failed to save state for session %s", self._session_id, exc_info=True)
        if self._context:
            try:
                await self._context.close()
            except Exception:
                logger.error("Failed to close context for session %s", self._session_id, exc_info=True)
        if self._browser:
            try:
                await self._browser.close()
            except Exception:
                logger.error("Failed to close browser for session %s", self._session_id, exc_info=True)
            logger.debug("Disconnected from session %s", self._session_id)
        if self._pw:
            try:
                await self._pw.stop()
            except Exception:
                logger.error("Failed to stop playwright for session %s", self._session_id, exc_info=True)
        try:
            await self.kill()
        except Exception:
            logger.error("Failed to kill session %s", self._session_id, exc_info=True)

    async def _save_state(self):
        """Save storage state to the grid if context_key is set."""
        if not self._context_key or not self._context:
            return
        state = await self._context.storage_state()
        async with httpx.AsyncClient() as client:
            await client.put(
                f"{self.grid_url}/api/contexts/{self._context_key}/state",
                json={"storage_state": state},
                headers=self.headers,
                timeout=30,
            )
        logger.info("State saved for context_key=%s", self._context_key)

    async def get_session(self) -> SessionResult:
        """Create a session and return a SessionResult with full details."""
        data = await self._create_session()
        self._session_id = data["id"]
        return SessionResult(
            id=data["id"],
            ws_endpoint=data["ws_endpoint"],
            browser_type=data.get("browser_type", "camoufox"),
            context_options=data.get("context_options") or {},
            init_scripts=data.get("init_scripts") or [],
            cdp=data.get("cdp", False),
        )

    async def get_ws(self) -> str:
        """Create a session and return just the WebSocket endpoint URL."""
        data = await self._create_session()
        self._session_id = data["id"]
        return data["ws_endpoint"]

    async def list_downloads(self, session_id: Optional[str] = None) -> List[dict]:
        """List downloaded files for a session.

        Returns a list of dicts with 'name', 'size', and 'modified' keys.
        """
        sid = session_id or self._session_id
        if not sid:
            raise ValueError("No session_id provided and no active session")
        async with httpx.AsyncClient() as client:
            resp = await client.get(
                f"{self.grid_url}/api/sessions/{sid}/downloads",
                headers=self.headers,
                timeout=30,
            )
        resp.raise_for_status()
        return resp.json().get("files", [])

    async def get_download(self, filename: str, session_id: Optional[str] = None) -> bytes:
        """Download a file's contents as bytes."""
        sid = session_id or self._session_id
        if not sid:
            raise ValueError("No session_id provided and no active session")
        async with httpx.AsyncClient() as client:
            resp = await client.get(
                f"{self.grid_url}/api/sessions/{sid}/downloads/{filename}",
                headers=self.headers,
                timeout=60,
            )
        resp.raise_for_status()
        return resp.content

    async def save_download(
        self, filename: str, dest: Union[str, Path], session_id: Optional[str] = None
    ) -> Path:
        """Download a file and save it locally. Returns the saved path."""
        data = await self.get_download(filename, session_id)
        dest = Path(dest)
        if dest.is_dir():
            dest = dest / filename
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(data)
        return dest

    async def kill(self):
        """Destroy the active session."""
        if self._session_id:
            logger.debug("Killing session %s", self._session_id)
            async with httpx.AsyncClient() as client:
                await client.delete(
                    f"{self.grid_url}/api/sessions/{self._session_id}",
                    headers=self.headers,
                    timeout=10,
                )
