#!/bin/bash
set -e

REPO_RAW="https://raw.githubusercontent.com/DanielD2G/BrowserGrid/main"
COMPOSE_FILE="docker-compose.prod.yml"

echo "Downloading $COMPOSE_FILE..."
curl -fsSL "$REPO_RAW/$COMPOSE_FILE" -o "$COMPOSE_FILE"

echo "Starting BrowserGrid..."
docker compose -f "$COMPOSE_FILE" up -d

echo ""
echo "BrowserGrid is starting. Check status with:"
echo "  docker compose -f $COMPOSE_FILE ps"
echo ""
echo "Dashboard: http://localhost:9090"
echo "API:       http://localhost:9090/api/health"
