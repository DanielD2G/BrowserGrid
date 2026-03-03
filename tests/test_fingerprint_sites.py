"""
Fingerprint site tests for BrowserGrid on K8s.

Creates sessions, navigates to fingerprint detection sites,
takes screenshots, and saves them locally.
"""

import sys
import os
import time
import json

import httpx
from playwright.sync_api import sync_playwright

GRID_URL = os.environ.get("GRID_URL", "http://buddy-test:9090")
API_KEY = os.environ.get("API_KEY", None)
HEADERS = {"Authorization": f"Bearer {API_KEY}"} if API_KEY else {}
SCREENSHOT_DIR = os.path.join(os.path.dirname(__file__), "screenshots")


def create_session():
    r = httpx.post(f"{GRID_URL}/api/sessions", json={"os": "windows"},
                   headers=HEADERS, timeout=120)
    assert r.status_code == 201, f"Failed to create session: {r.status_code} {r.text}"
    return r.json()


def destroy_session(sid):
    httpx.delete(f"{GRID_URL}/api/sessions/{sid}", headers=HEADERS, timeout=10)


SITES = [
    ("creepjs", "https://abrahamjuliot.github.io/creepjs/", 15),
    ("browserleaks_js", "https://browserleaks.com/javascript", 8),
    ("browserleaks_canvas", "https://browserleaks.com/canvas", 8),
    ("browserleaks_webgl", "https://browserleaks.com/webgl", 8),
    ("botd", "https://fingerprint.com/products/bot-detection/", 10),
    ("pixelscan", "https://pixelscan.net/", 12),
]


def test_site(pw, name, url, wait_secs):
    print(f"\n--- {name}: {url} ---")
    data = create_session()
    sid = data["id"]
    ws = data["ws_endpoint"]
    print(f"  Session: {sid[:12]}... WS: {ws[:50]}...")

    try:
        browser = pw.firefox.connect(ws)
        context = browser.new_context()
        page = context.new_page()

        print(f"  Navigating to {url}...")
        page.goto(url, wait_until="domcontentloaded", timeout=30000)
        print(f"  Waiting {wait_secs}s for page to fully load...")
        time.sleep(wait_secs)

        screenshot_path = os.path.join(SCREENSHOT_DIR, f"{name}.png")
        page.screenshot(path=screenshot_path, full_page=True)
        print(f"  Screenshot saved: {screenshot_path}")

        context.close()
        browser.close()
    except Exception as e:
        print(f"  ERROR: {e}")
    finally:
        destroy_session(sid)
        print(f"  Session destroyed")


def main():
    os.makedirs(SCREENSHOT_DIR, exist_ok=True)

    # Verify server
    r = httpx.get(f"{GRID_URL}/api/health", timeout=5)
    health = r.json()
    print(f"Server healthy: {health['status']}")
    print(f"Nodes: {health['checks']['nodes']['total']}, Capacity: {health['checks']['nodes']['total_capacity']}")

    with sync_playwright() as pw:
        for name, url, wait in SITES:
            try:
                test_site(pw, name, url, wait)
            except Exception as e:
                print(f"  FAILED: {e}")

    print(f"\nScreenshots saved to: {SCREENSHOT_DIR}")
    print("Done!")


if __name__ == "__main__":
    main()
