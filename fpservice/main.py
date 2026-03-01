"""
Fingerprint generation microservice for StealthGrid.

Generates complete browser fingerprint configs compatible with Camoufox
using browserforge and supplemental data (WebGL, fonts, screen geometry).

NOTE: webgl_data.db is copied from the camoufox pip package at Docker build time.
The service degrades gracefully if the DB is not present.
"""

import json
import os
import random
import re
import sqlite3
from pathlib import Path

import numpy as np
import orjson
import yaml
from browserforge.fingerprints import FingerprintGenerator
from flask import Flask, Response, request

app = Flask(__name__)

DATA_DIR = Path(__file__).parent / "data"

# ---------------------------------------------------------------------------
# Load static data at startup
# ---------------------------------------------------------------------------

with open(DATA_DIR / "browserforge.yml") as f:
    BF_MAPPING = yaml.safe_load(f)

with open(DATA_DIR / "fonts.json") as f:
    FONTS = json.load(f)

WEBGL_DB_PATH = DATA_DIR / "webgl_data.db"

FP_GENERATOR = FingerprintGenerator()

# OS key used for fonts / webgl lookup
OS_KEYS = {"Mac": "mac", "Windows": "win"}

# Screen properties that must be non-negative
SCREEN_PROPS = {
    "screen.availLeft",
    "screen.availTop",
    "screen.availWidth",
    "screen.availHeight",
    "screen.height",
    "screen.width",
    "screen.colorDepth",
    "screen.pixelDepth",
    "screen.pageXOffset",
    "screen.pageYOffset",
    "window.outerHeight",
    "window.outerWidth",
    "window.innerHeight",
    "window.innerWidth",
}

# Firefox version regex – matches e.g. "Firefox/128.0" or "rv:128.0"
_FF_VER_RE = re.compile(r"(Firefox|rv:)\/?\d+\.\d+")


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------


def _detect_os(user_agent: str) -> str:
    """Return OS key ('win', 'mac', 'lin') from a user-agent string."""
    for substr, key in OS_KEYS.items():
        if substr in user_agent:
            return key
    return "lin"


def _cast_to_properties(
    bf_dict: dict, mapping: dict, prefix: str = ""
) -> dict:
    """Recursively convert a browserforge fingerprint dict into Camoufox
    config properties using the YAML mapping."""
    result: dict = {}
    for bf_key, target in mapping.items():
        if isinstance(target, dict):
            # Nested mapping – recurse into the browserforge sub-dict
            sub = bf_dict.get(bf_key, {})
            if isinstance(sub, dict):
                result.update(_cast_to_properties(sub, target, prefix))
            continue

        # target is the Camoufox config key string
        value = bf_dict.get(bf_key)
        if value is None:
            continue

        # Clamp negative screen/window values to 0
        if target in SCREEN_PROPS and isinstance(value, (int, float)) and value < 0:
            value = 0

        result[target] = value
    return result


def _handle_screen_xy(config: dict) -> None:
    """Set screenX / screenY with realistic behaviour."""
    screen_x = config.get("window.screenX")
    if screen_x is None:
        config["window.screenX"] = 0
        config["window.screenY"] = 0
        return

    if -50 <= screen_x <= 50:
        config["window.screenY"] = screen_x
    else:
        avail_h = config.get("screen.availHeight", 900)
        outer_h = config.get("window.outerHeight", 800)
        max_y = max(0, avail_h - outer_h)
        config["window.screenY"] = random.randint(0, max_y) if max_y > 0 else 0


def _replace_ff_version(ua: str, new_version: str) -> str:
    """Replace Firefox version tokens in a UA string."""
    return _FF_VER_RE.sub(
        lambda m: f"{m.group(1)}/{new_version}"
        if "Firefox" in m.group(0)
        else f"{m.group(1)}:{new_version}",
        ua,
    )


def _sample_webgl(os_key: str) -> dict | None:
    """Sample a WebGL fingerprint from webgl_data.db weighted by OS
    probability. Returns None if the DB is not available."""
    if not WEBGL_DB_PATH.exists():
        return None

    col_map = {"win": "win", "mac": "mac", "lin": "lin"}
    prob_col = col_map.get(os_key, "lin")

    try:
        conn = sqlite3.connect(str(WEBGL_DB_PATH))
        try:
            cur = conn.cursor()
            cur.execute(
                f"SELECT vendor, renderer, data, {prob_col} FROM webgl_fingerprints"
            )
            rows = cur.fetchall()
        finally:
            conn.close()
    except Exception:
        return None

    if not rows:
        return None

    weights = np.array([r[3] for r in rows], dtype=np.float64)
    total = weights.sum()
    if total <= 0:
        return None
    weights /= total

    idx = np.random.choice(len(rows), p=weights)
    vendor, renderer, data_json, _ = rows[idx]

    webgl: dict = {}
    webgl["webGl:vendor"] = vendor
    webgl["webGl:renderer"] = renderer

    try:
        data = json.loads(data_json) if isinstance(data_json, str) else data_json
        if isinstance(data, dict):
            webgl.update(data)
    except Exception:
        pass

    return webgl


def _build_config(params: dict) -> dict:
    """Generate a full Camoufox-compatible config dict."""
    # Optional OS constraint for browserforge
    target_os = params.get("os")

    # Map browser_type to browserforge browser names
    browser_type = params.get("browser_type", "camoufox")
    if browser_type in ("chromium", "chrome"):
        browser_list = ["chrome"]
    else:
        browser_list = ["firefox"]

    # Generate fingerprint
    fp = FP_GENERATOR.generate(
        browser=browser_list,
        os=target_os if target_os else None,
    )

    # Convert to dict (browserforge Fingerprint has a to_dict helper or attrs)
    if hasattr(fp, "to_dict"):
        fp_dict = fp.to_dict()
    elif hasattr(fp, "__dict__"):
        fp_dict = {}
        for attr in ("navigator", "screen", "headers", "battery"):
            val = getattr(fp, attr, None)
            if val is not None:
                if hasattr(val, "to_dict"):
                    fp_dict[attr] = val.to_dict()
                elif hasattr(val, "__dict__"):
                    fp_dict[attr] = vars(val)
                elif isinstance(val, dict):
                    fp_dict[attr] = val
    else:
        fp_dict = {}

    # Map through browserforge.yml -> Camoufox config keys
    config = _cast_to_properties(fp_dict, BF_MAPPING)

    # Determine OS from user agent
    ua = config.get("navigator.userAgent", "")
    os_key = _detect_os(ua)

    # Handle screenX / screenY
    _handle_screen_xy(config)

    # WebGL
    if not params.get("block_webgl"):
        webgl = _sample_webgl(os_key)
        if webgl:
            config.update(webgl)

        # Allow explicit overrides
        if params.get("webgl_vendor"):
            config["webGl:vendor"] = params["webgl_vendor"]
        if params.get("webgl_renderer"):
            config["webGl:renderer"] = params["webgl_renderer"]
    else:
        config["webGl:blocked"] = True

    # Fonts
    config["fonts"] = FONTS.get(os_key, FONTS["lin"])

    # Canvas anti-fingerprinting
    config["canvas:aaOffset"] = random.randint(-50, 50)
    config["canvas:aaCapOffset"] = True

    # Random window.history.length
    config["window.history.length"] = random.randint(1, 5)

    # Random font spacing seed
    config["fonts:spacing_seed"] = random.randint(0, 1073741823)

    # Optional flags
    if params.get("block_webrtc"):
        config["webRtc:blocked"] = True

    if params.get("humanize"):
        config["humanize"] = True

    if params.get("locale"):
        config["locale"] = params["locale"]

    if params.get("geoip"):
        config["geoip"] = params["geoip"]

    if params.get("block_images"):
        config["block_images"] = True

    return config


# ---------------------------------------------------------------------------
# Routes
# ---------------------------------------------------------------------------


def _sanitize_for_json(obj):
    """Recursively convert numpy integers and oversized ints to Python int/float
    so orjson can serialize them."""
    if isinstance(obj, dict):
        return {k: _sanitize_for_json(v) for k, v in obj.items()}
    if isinstance(obj, list):
        return [_sanitize_for_json(v) for v in obj]
    if isinstance(obj, (np.integer,)):
        return int(obj)
    if isinstance(obj, (np.floating,)):
        return float(obj)
    if isinstance(obj, int) and (obj > 2**63 - 1 or obj < -(2**63)):
        return float(obj)
    return obj


@app.route("/generate", methods=["POST"])
def generate():
    params = request.get_json(silent=True) or {}
    config = _build_config(params)
    config = _sanitize_for_json(config)
    body = orjson.dumps(config)
    return Response(body, status=200, mimetype="application/json")


@app.route("/health", methods=["GET"])
def health():
    return Response(
        orjson.dumps({"status": "ok"}), status=200, mimetype="application/json"
    )


if __name__ == "__main__":
    port = int(os.environ.get("PORT", 8484))
    app.run(host="0.0.0.0", port=port)
