from dataclasses import dataclass, field
from typing import Optional


@dataclass
class SessionConfig:
    """Configuration for a Browser Grid browser session."""
    os: Optional[str] = None           # windows, macos, linux
    headless: Optional[bool] = None
    proxy_server: Optional[str] = None
    proxy_username: Optional[str] = None
    proxy_password: Optional[str] = None
    geoip: Optional[bool] = None
    locale: Optional[str] = None
    block_images: Optional[bool] = None
    block_webrtc: Optional[bool] = None
    humanize: Optional[bool] = None
    browser_type: Optional[str] = None
    context_key: Optional[str] = None
    wait: Optional[bool] = None
    wait_timeout: Optional[float] = None


@dataclass
class SessionResult:
    id: str
    ws_endpoint: str
    browser_type: str
    context_options: dict = field(default_factory=dict)
    init_scripts: list = field(default_factory=list)
    connected: bool = False
    cdp: bool = False
