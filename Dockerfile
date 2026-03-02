# ==============================================
# Stage 1: Build Go grid server
# ==============================================
FROM golang:1.23-alpine AS go-builder

WORKDIR /build
COPY grid/ ./grid/
RUN cd grid && CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /build/browser-grid ./cmd/browser-grid/

# ==============================================
# Stage 2: Runtime — all browsers
# ==============================================
FROM python:3.12-slim

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    libgtk-3-0 libdbus-glib-1-2 libasound2 libx11-xcb1 \
    libxcomposite1 libxdamage1 libxrandr2 libxfixes3 \
    libpango-1.0-0 libcairo2 libatk1.0-0 \
    xvfb ca-certificates curl xdotool imagemagick \
    && pip install --no-cache-dir playwright camoufox[geoip] \
    && python3 -m camoufox fetch \
    && mkdir -p /opt/camoufox \
    && CAMOU_SRC=$(python3 -c "from camoufox.pkgman import camoufox_path; print(camoufox_path())") \
    && cp -r "$CAMOU_SRC"/* /opt/camoufox/ \
    && rm -rf "$CAMOU_SRC" \
    && playwright install --with-deps chromium firefox \
    && apt-get clean && rm -rf /var/lib/apt/lists/* /tmp/* /root/.cache/pip \
    && find / -type d -name __pycache__ -exec rm -rf {} + 2>/dev/null; true

ENV CAMOUFOX_PATH=/opt/camoufox/camoufox-bin

COPY launchServer.js /opt/browser-grid/launchServer.js
COPY --from=go-builder /build/browser-grid /usr/local/bin/browser-grid
COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

RUN useradd -r -m -s /bin/bash stealth \
    && chown -R stealth:stealth /opt/browser-grid /tmp

USER stealth

EXPOSE 9090

ENTRYPOINT ["/entrypoint.sh"]
CMD ["browser-grid"]
