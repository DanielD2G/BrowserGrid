package workeragent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/DanielD2G/browsergrid/internal/cluster"
	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/DanielD2G/browsergrid/internal/proxy"
	"github.com/DanielD2G/browsergrid/internal/screencast"
	"github.com/gorilla/websocket"
)

// registerRoutes sets up the internal HTTP API routes.
// These endpoints have NO auth - they are intended for internal network only.
func (a *WorkerAgent) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/internal/sessions", a.handleSessions)
	mux.HandleFunc("/internal/sessions/", a.handleSessionByID)
	mux.HandleFunc("/internal/ws", a.handleWS)
	if a.screenMgr != nil {
		mux.HandleFunc("/internal/ws/screen", a.handleScreenWS)
	}
	mux.HandleFunc("/internal/health", a.handleHealth)
	mux.HandleFunc("/internal/stats", a.handleStats)
	mux.HandleFunc("/internal/drain", a.handleDrain)
}

// handleSessions handles POST and GET /internal/sessions.
func (a *WorkerAgent) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		a.createSession(w, r)
	case http.MethodGet:
		a.listSessions(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// createSession handles POST /internal/sessions.
// The orchestrator sends a CreateSessionRequest with a pre-generated fingerprint.
func (a *WorkerAgent) createSession(w http.ResponseWriter, r *http.Request) {
	var req cluster.CreateSessionRequest
	if r.Body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body required"})
		return
	}
	defer r.Body.Close()

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}

	// Build SessionConfig from the request's session config map.
	opts := buildSessionConfig(req)

	// Create the session using the pre-generated fingerprint from the orchestrator.
	sess, err := a.pool.CreateSessionWithFingerprint(opts, req.Fingerprint)
	if err != nil {
		slog.Error("failed to create session", "error", err)
		// Return 503 for capacity-related errors so the orchestrator can
		// distinguish "at capacity" from other failures.
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "pool at capacity") || strings.Contains(err.Error(), "max workers reached") {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}

	// Tag the session with this worker's node ID.
	sess.NodeID = a.nodeID

	resp := cluster.CreateSessionResponse{
		ID:             sess.ID,
		WSEndpoint:     sess.WSEndpoint,
		CreatedAt:      sess.CreatedAt,
		BrowserType:    sess.BrowserType,
		ContextKey:     sess.ContextKey,
		ContextOptions: sess.ContextOptions,
		InitScripts:    sess.InitScripts,
		NodeID:         a.nodeID,
	}

	writeJSON(w, http.StatusCreated, resp)
}

// buildSessionConfig converts a CreateSessionRequest into a fingerprint.SessionConfig.
func buildSessionConfig(req cluster.CreateSessionRequest) fingerprint.SessionConfig {
	opts := fingerprint.SessionConfig{
		BrowserType: req.BrowserType,
		ContextKey:  req.ContextKey,
	}

	cfg := req.SessionConfig
	if cfg == nil {
		return opts
	}

	if v, ok := cfg["os"].(string); ok {
		opts.OS = v
	}
	if v, ok := cfg["headless"].(bool); ok {
		opts.Headless = &v
	}
	if v, ok := cfg["proxy_server"].(string); ok {
		opts.ProxyServer = v
	}
	if v, ok := cfg["proxy_username"].(string); ok {
		opts.ProxyUsername = v
	}
	if v, ok := cfg["proxy_password"].(string); ok {
		opts.ProxyPassword = v
	}
	if v, ok := cfg["geoip"].(bool); ok {
		opts.GeoIP = &v
	}
	if v, ok := cfg["locale"].(string); ok {
		opts.Locale = v
	}
	if v, ok := cfg["block_images"].(bool); ok {
		opts.BlockImages = &v
	}
	if v, ok := cfg["block_webrtc"].(bool); ok {
		opts.BlockWebRTC = &v
	}
	if v, ok := cfg["humanize"].(bool); ok {
		opts.Humanize = &v
	}
	if v, ok := cfg["browser_type"].(string); ok && opts.BrowserType == "" {
		opts.BrowserType = v
	}
	if v, ok := cfg["context_key"].(string); ok && opts.ContextKey == "" {
		opts.ContextKey = v
	}

	return opts
}

// listSessions handles GET /internal/sessions.
func (a *WorkerAgent) listSessions(w http.ResponseWriter, r *http.Request) {
	sessions := a.pool.ListSessions()
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
		"count":    len(sessions),
	})
}

// handleSessionByID handles GET and DELETE /internal/sessions/{id}.
func (a *WorkerAgent) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	// Extract session ID from: /internal/sessions/{id}
	path := strings.TrimPrefix(r.URL.Path, "/internal/sessions/")
	path = strings.TrimSuffix(path, "/")

	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session id required"})
		return
	}

	sessionID := path

	switch r.Method {
	case http.MethodGet:
		wkr, ok := a.pool.GetSession(sessionID)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
			return
		}

		info := wkr.Session.Info()
		resp := cluster.InternalSessionInfo{
			ID:             info.ID,
			WSEndpoint:     info.WSEndpoint,
			CreatedAt:      info.CreatedAt,
			LastActive:     info.LastActive,
			BrowserType:    info.BrowserType,
			Connected:      info.Connected,
			ContextOptions: info.ContextOptions,
			InitScripts:    info.InitScripts,
			ContextKey:     info.ContextKey,
			BrowserPID:     info.BrowserPID,
			DisplayNum:     info.DisplayNum,
			DownloadDir:    info.DownloadDir,
			NodeID:         a.nodeID,
		}

		writeJSON(w, http.StatusOK, resp)

	case http.MethodDelete:
		if a.screenMgr != nil {
			a.screenMgr.StopSession(sessionID)
		}
		if err := a.pool.DestroySession(sessionID); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "destroyed"})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// handleWS proxies a WebSocket connection to a local browser session.
// GET /internal/ws?session_id=X
func (a *WorkerAgent) handleWS(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		http.Error(w, `{"error":"session_id required"}`, http.StatusBadRequest)
		return
	}

	wkr, ok := a.pool.GetSession(sessionID)
	if !ok {
		http.Error(w, `{"error":"session not found"}`, http.StatusNotFound)
		return
	}

	// Upgrade the client connection to WebSocket.
	clientConn, err := proxy.Upgrade(w, r)
	if err != nil {
		slog.Error("ws upgrade error", "error", err, "session_id", sessionID)
		return
	}
	defer clientConn.Close()

	// Connect to the worker's WebSocket endpoint.
	workerConn, err := proxy.ConnectToWorker(wkr.WSEndpoint)
	if err != nil {
		slog.Error("ws worker connect error", "error", err, "session_id", sessionID)
		return
	}
	defer workerConn.Close()

	// Mark session as connected.
	if wkr.Session != nil {
		wkr.Session.Connect()
	}

	slog.Info("ws proxying session", "session_id", sessionID, "node_id", a.nodeID)

	// Proxy bidirectionally.
	proxy.Bidirectional(clientConn, workerConn, func() {
		if w, ok := a.pool.GetSession(sessionID); ok && w.Session != nil {
			w.Session.Touch()
		}
	})

	// Mark session as disconnected.
	if wkr, ok := a.pool.GetSession(sessionID); ok && wkr.Session != nil {
		wkr.Session.Disconnect()
	}

	slog.Info("ws session disconnected", "session_id", sessionID, "node_id", a.nodeID)
}

// handleScreenWS proxies live view WebSocket frames for a session.
// GET /internal/ws/screen?session_id=X&fps=N
func (a *WorkerAgent) handleScreenWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sessionID := q.Get("session_id")
	if sessionID == "" {
		http.Error(w, `{"error":"session_id required"}`, http.StatusBadRequest)
		return
	}

	wkr, ok := a.pool.GetSession(sessionID)
	if !ok {
		http.Error(w, `{"error":"session not found"}`, http.StatusNotFound)
		return
	}

	fps := 2.0
	if v := q.Get("fps"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f <= 30 {
			fps = f
		}
	}

	conn, err := proxy.Upgrade(w, r)
	if err != nil {
		slog.Error("screen ws upgrade error", "error", err)
		return
	}
	defer conn.Close()

	sess := wkr.Session
	frameCh, err := a.screenMgr.Subscribe(sessionID, sess.DisplayNum, fps)
	if err != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"error":"%s"}`, err.Error())))
		return
	}
	defer a.screenMgr.Unsubscribe(sessionID, frameCh)

	slog.Info("screen ws connected", "session_id", sessionID, "node_id", a.nodeID)

	// Read goroutine: handle input events from dashboard, detect disconnect.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			msgType, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			// Text messages are input events (JSON).
			if msgType == websocket.TextMessage {
				var ev screencast.InputEvent
				if json.Unmarshal(data, &ev) == nil {
					a.screenMgr.SendInput(sessionID, ev)
				}
			}
		}
	}()

	// Write loop: send JPEG frames as binary WebSocket messages.
	for {
		select {
		case frame, ok := <-frameCh:
			if !ok {
				return
			}
			if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
				return
			}
		case <-done:
			return
		}
	}
}

// handleHealth handles GET /internal/health.
func (a *WorkerAgent) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "healthy",
		"node_id": a.nodeID,
	})
}

// handleStats handles GET /internal/stats.
func (a *WorkerAgent) handleStats(w http.ResponseWriter, r *http.Request) {
	stats := a.pool.Stats()

	resp := cluster.WorkerStatsResponse{
		ActiveSessions:    stats["active_sessions"].(int),
		MaxWorkers:        a.maxWorkers,
		AvailableSlots:    stats["available_slots"].(int),
		ConnectedSessions: stats["connected_sessions"].(int),
		Draining:          a.pool.IsDraining(),
	}

	writeJSON(w, http.StatusOK, resp)
}

// handleDrain handles PUT /internal/drain.
func (a *WorkerAgent) handleDrain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	a.pool.StartDrain()
	writeJSON(w, http.StatusOK, map[string]string{"status": "draining"})
}

// writeJSON writes a JSON response with the given status code.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
