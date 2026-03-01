from .client import StealthGrid, AsyncStealthGrid
from .types import SessionConfig, SessionResult

CamoufoxGrid = StealthGrid  # backward compat
AsyncCamoufoxGrid = AsyncStealthGrid  # backward compat

__version__ = "0.1.0"

__all__ = [
    "StealthGrid",
    "AsyncStealthGrid",
    "CamoufoxGrid",
    "AsyncCamoufoxGrid",
    "SessionConfig",
    "SessionResult",
    "__version__",
]
