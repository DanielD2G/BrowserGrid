package orchestrator

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/DanielD2G/browsergrid/internal/proxy"
)

// ProxyWebSocket proxies a WebSocket connection from the client to a worker
// node. It upgrades the client connection, dials the worker's internal
// WebSocket endpoint, and proxies messages bidirectionally.
func (o *Orchestrator) ProxyWebSocket(w http.ResponseWriter, r *http.Request, sessionID, workerAddr, path string) {
	// Upgrade client connection to WebSocket.
	clientConn, err := proxy.Upgrade(w, r)
	if err != nil {
		slog.Error("ws upgrade error", "error", err, "session_id", sessionID)
		return
	}
	defer clientConn.Close()

	// Build the worker WebSocket URL.
	// Strip any http:// or https:// prefix from the worker address.
	addr := workerAddr
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")

	workerURL := "ws://" + addr + path

	slog.Info("proxying ws to worker", "session_id", sessionID, "worker_url", workerURL)

	// Dial the worker's internal WebSocket.
	workerConn, err := proxy.ConnectToWorker(workerURL)
	if err != nil {
		slog.Error("ws worker dial error", "error", err, "session_id", sessionID, "worker_url", workerURL)
		return
	}
	defer workerConn.Close()

	// Proxy bidirectionally until one side disconnects.
	proxy.Bidirectional(clientConn, workerConn, nil)

	slog.Info("ws proxy session ended", "session_id", sessionID)
}
