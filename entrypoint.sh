#!/bin/bash
set -e

# Start Xvfb on display :99 with a virtual 1920x1080 screen.
# Anti-bot systems detect headless mode, so the browser always runs
# with a real display provided by Xvfb.
Xvfb :99 -screen 0 1920x1080x24 -ac -nolisten tcp \
    +extension RENDER +extension GLX &
export DISPLAY=:99

# FIX I: Wait for Xvfb socket to appear (max 5s) instead of a blind sleep.
for i in $(seq 1 10); do
    [ -e /tmp/.X11-unix/X99 ] && break
    sleep 0.5
done
if [ ! -e /tmp/.X11-unix/X99 ]; then
    echo "ERROR: Xvfb failed to start" >&2
    exit 1
fi

# Execute the main command (browser-grid by default).
exec "$@"
