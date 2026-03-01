"""
StealthGrid — Multi-browser fingerprint test.

Takes screenshots of CreepJS, Browserleaks, and BrowserScan
for each browser type (camoufox, chromium, firefox).
"""

import sys, os, time
sys.path.insert(0, os.path.join(os.path.dirname(__file__), '..', 'sdk'))

from stealth_grid import StealthGrid

GRID_URL = "http://localhost:9090"
TESTS_DIR = os.path.dirname(os.path.abspath(__file__))

SITES = [
    ("creepjs", "https://abrahamjuliot.github.io/creepjs/", 45),
    ("browserleaks", "https://browserleaks.com/javascript", 15),
    ("browserscan", "https://www.browserscan.net/", 20),
]

BROWSERS = ["camoufox", "chromium", "firefox"]


def run_test(browser_type: str):
    out_dir = os.path.join(TESTS_DIR, browser_type)
    os.makedirs(out_dir, exist_ok=True)

    print(f"\n{'='*60}")
    print(f"  Testing: {browser_type.upper()}")
    print(f"{'='*60}")

    grid = StealthGrid(GRID_URL).configure(browser_type=browser_type, os="windows")

    with grid as ctx:
        page = ctx.new_page()

        for name, url, wait_secs in SITES:
            print(f"\n  [{browser_type}] {name}: navigating to {url}")
            try:
                page.goto(url, wait_until="domcontentloaded", timeout=60000)
                print(f"  [{browser_type}] {name}: waiting {wait_secs}s for page to fully render...")
                time.sleep(wait_secs)

                path = os.path.join(out_dir, f"{name}.png")
                page.screenshot(path=path, full_page=True)
                print(f"  [{browser_type}] {name}: screenshot saved to {path}")
            except Exception as e:
                print(f"  [{browser_type}] {name}: ERROR - {e}")

        # Print user agent for reference
        ua = page.evaluate("navigator.userAgent")
        print(f"\n  [{browser_type}] User-Agent: {ua}")

        page.close()


def main():
    # Filter browsers if args given, otherwise test all
    browsers = sys.argv[1:] if len(sys.argv) > 1 else BROWSERS

    print("StealthGrid Multi-Browser Fingerprint Test")
    print(f"Grid: {GRID_URL}")
    print(f"Browsers: {', '.join(browsers)}")

    for bt in browsers:
        try:
            run_test(bt)
        except Exception as e:
            print(f"\n  [{bt}] FAILED: {e}")

    print(f"\n{'='*60}")
    print("  All tests complete! Screenshots saved to tests/<browser>/")
    print(f"{'='*60}")


if __name__ == "__main__":
    main()
