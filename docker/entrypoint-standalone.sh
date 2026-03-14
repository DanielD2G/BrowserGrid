#!/bin/bash
set -e

# Start fpservice in the background
cd /opt/fpservice
gunicorn -w 2 -b 0.0.0.0:8484 main:app &
FPSERVICE_PID=$!
cd /

# Start Xvfb on display :99
Xvfb :99 -screen 0 1920x1080x24 -ac -nolisten tcp \
    +extension RENDER +extension GLX &
export DISPLAY=:99

# Wait for Xvfb socket (max 5s)
for i in $(seq 1 10); do
    [ -e /tmp/.X11-unix/X99 ] && break
    sleep 0.5
done
if [ ! -e /tmp/.X11-unix/X99 ]; then
    echo "ERROR: Xvfb failed to start" >&2
    exit 1
fi

# Wait for fpservice to be ready (max 15s)
for i in $(seq 1 30); do
    curl -sf http://localhost:8484/health >/dev/null 2>&1 && break
    sleep 0.5
done
if ! curl -sf http://localhost:8484/health >/dev/null 2>&1; then
    echo "ERROR: fpservice failed to start" >&2
    exit 1
fi

echo "fpservice ready (PID $FPSERVICE_PID)"

# Execute the main command (browser-grid by default)
exec "$@"
