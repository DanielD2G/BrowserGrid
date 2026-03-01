from .client import BrowserGrid, AsyncBrowserGrid
from .types import SessionConfig, SessionResult

# Backward-compatible aliases
StealthGrid = BrowserGrid
AsyncStealthGrid = AsyncBrowserGrid
CamoufoxGrid = BrowserGrid
AsyncCamoufoxGrid = AsyncBrowserGrid

__version__ = "0.1.0"

__all__ = [
    "BrowserGrid",
    "AsyncBrowserGrid",
    "StealthGrid",
    "AsyncStealthGrid",
    "CamoufoxGrid",
    "AsyncCamoufoxGrid",
    "SessionConfig",
    "SessionResult",
    "__version__",
]
