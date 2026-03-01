package server

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/DanielD2G/stealthgrid/internal/fingerprint"
	"github.com/DanielD2G/stealthgrid/internal/metrics"
	"github.com/DanielD2G/stealthgrid/internal/proxy"
	"github.com/DanielD2G/stealthgrid/internal/worker"
)

var (
	validBrowserTypes = map[string]bool{
		"":          true, // empty = default
		"camoufox":  true,
		"chromium":  true,
		"firefox":   true,
	}
	validOSValues = map[string]bool{
		"":        true, // empty = auto
		"windows": true,
		"macos":   true,
		"linux":   true,
	}
	proxyPattern  = regexp.MustCompile(`^(https?|socks5)://`)
	localePattern = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})*$`)
)

// validateSessionConfig validates a SessionConfig and returns an error message if invalid.
func validateSessionConfig(opts fingerprint.SessionConfig) string {
	if !validBrowserTypes[opts.BrowserType] {
		return fmt.Sprintf("invalid browser_type %q: must be one of camoufox, chromium, firefox", opts.BrowserType)
	}
	if !validOSValues[opts.OS] {
		return fmt.Sprintf("invalid os %q: must be one of windows, macos, linux", opts.OS)
	}
	if opts.ProxyServer != "" && !proxyPattern.MatchString(opts.ProxyServer) {
		return fmt.Sprintf("invalid proxy_server %q: must start with http://, https://, or socks5://", opts.ProxyServer)
	}
	if opts.Locale != "" && !localePattern.MatchString(opts.Locale) {
		return fmt.Sprintf("invalid locale %q: must be BCP 47 format (e.g. en-US)", opts.Locale)
	}
	return ""
}

//go:embed dashboard.html
var dashboardHTML []byte

// registerRoutes sets up all HTTP and WebSocket routes.
func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Dashboard (no auth — reads API key from query param in JS).
	mux.HandleFunc("/", s.handleDashboard)

	// WebSocket endpoints.
	mux.HandleFunc("/ws", s.authMiddleware(s.handleWS))

	// REST API.
	mux.HandleFunc("/api/sessions", s.authMiddleware(s.handleSessions))
	mux.HandleFunc("/api/sessions/", s.authMiddleware(s.handleSessionByID))
	mux.HandleFunc("/api/contexts/", s.authMiddleware(s.handleContexts))
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/stats", s.authMiddleware(s.handleStats))
	mux.HandleFunc("/metrics", metrics.Handler())
}

// handleDashboard serves the embedded dashboard HTML.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(dashboardHTML)
}

// handleWS handles WebSocket connections.
// Supports:
//   - GET /ws              -> create new session with default config
//   - GET /ws?session_id=X -> reconnect to existing session
//   - GET /ws?os=windows   -> create session with inline config
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sessionID := q.Get("session_id")

	var wsEndpoint string

	if sessionID != "" {
		// Reconnect to existing session.
		wkr, ok := s.pool.GetSession(sessionID)
		if !ok {
			http.Error(w, `{"error":"session not found"}`, http.StatusNotFound)
			return
		}
		wsEndpoint = wkr.WSEndpoint
		wkr.Session.Touch()
	} else {
		// Create a new session with config from query params.
		opts := sessionConfigFromQuery(q)
		if errMsg := validateSessionConfig(opts); errMsg != "" {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, errMsg), http.StatusBadRequest)
			return
		}
		sess, err := s.pool.CreateSession(opts)
		if err != nil {
			if errors.Is(err, worker.ErrCapacity) {
				http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusServiceUnavailable)
			} else {
				http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
			}
			return
		}
		wsEndpoint = sess.WSEndpoint
		sessionID = sess.ID
	}

	// Upgrade client connection to WebSocket.
	clientConn, err := proxy.Upgrade(w, r)
	if err != nil {
		slog.Error("ws upgrade error", "error", err, "request_id", RequestIDFromContext(r.Context()))
		return
	}
	defer clientConn.Close()

	// Connect to the worker's WebSocket.
	workerConn, err := proxy.ConnectToWorker(wsEndpoint)
	if err != nil {
		slog.Error("ws worker connect error", "error", err, "session_id", sessionID, "request_id", RequestIDFromContext(r.Context()))
		clientConn.Close()
		return
	}
	defer workerConn.Close()

	// Mark session as connected.
	if wkr, ok := s.pool.GetSession(sessionID); ok && wkr.Session != nil {
		wkr.Session.Connect()
	}

	slog.Info("ws proxying session", "session_id", sessionID, "request_id", RequestIDFromContext(r.Context()))

	// Proxy bidirectionally.
	proxy.Bidirectional(clientConn, workerConn, func() {
		if wkr, ok := s.pool.GetSession(sessionID); ok && wkr.Session != nil {
			wkr.Session.Touch()
		}
	})

	// Mark session as disconnected.
	if wkr, ok := s.pool.GetSession(sessionID); ok && wkr.Session != nil {
		wkr.Session.Disconnect()
	}

	slog.Info("ws session disconnected", "session_id", sessionID, "request_id", RequestIDFromContext(r.Context()))
}

// handleSessions handles POST /api/sessions and GET /api/sessions.
func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.createSession(w, r)
	case http.MethodGet:
		s.listSessions(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// createSession handles POST /api/sessions.
func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var opts fingerprint.SessionConfig
	if r.Body != nil {
		defer r.Body.Close()
		json.NewDecoder(r.Body).Decode(&opts)
	}

	if errMsg := validateSessionConfig(opts); errMsg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}

	sess, err := s.pool.CreateSession(opts)
	if err != nil {
		if errors.Is(err, worker.ErrCapacity) || errors.Is(err, worker.ErrDraining) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}

	// Build the external WS endpoint URL.
	scheme := "ws"
	if r.TLS != nil {
		scheme = "wss"
	}
	host := r.Host
	externalWS := fmt.Sprintf("%s://%s/ws?session_id=%s", scheme, host, sess.ID)

	resp := map[string]any{
		"id":          sess.ID,
		"ws_endpoint": externalWS,
		"created_at":  sess.CreatedAt,
		"browser_type": sess.BrowserType,
	}
	if sess.ContextKey != "" {
		resp["context_key"] = sess.ContextKey
	}
	if len(sess.ContextOptions) > 0 {
		resp["context_options"] = sess.ContextOptions
	}
	if len(sess.InitScripts) > 0 {
		resp["init_scripts"] = sess.InitScripts
	}

	writeJSON(w, http.StatusCreated, resp)
}

// listSessions handles GET /api/sessions.
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	sessions := s.pool.ListSessions()
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
		"count":    len(sessions),
	})
}

// handleSessionByID handles GET/DELETE /api/sessions/{id}.
func (s *Server) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	// Extract session ID from path: /api/sessions/{id}
	path := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	sessionID := strings.TrimSuffix(path, "/")

	if sessionID == "" {
		http.Error(w, `{"error":"session id required"}`, http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		wkr, ok := s.pool.GetSession(sessionID)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
			return
		}
		writeJSON(w, http.StatusOK, wkr.Session.Info())

	case http.MethodDelete:
		if err := s.pool.DestroySession(sessionID); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "destroyed"})

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// handleHealth handles GET /api/health.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := "healthy"
	checks := make(map[string]any)

	// Check fpservice connectivity.
	if err := s.fpGen.HealthCheck(); err != nil {
		checks["fpservice"] = map[string]any{"status": "unhealthy", "error": err.Error()}
		status = "degraded"
	} else {
		checks["fpservice"] = map[string]any{"status": "healthy"}
	}

	// Check browser binaries.
	poolCfg := s.pool.Config()
	for browserType, path := range poolCfg.BrowserPaths {
		if _, err := os.Stat(path); err != nil {
			checks["browser_"+browserType] = map[string]any{"status": "unhealthy", "path": path, "error": err.Error()}
			status = "degraded"
		} else {
			checks["browser_"+browserType] = map[string]any{"status": "healthy", "path": path}
		}
	}

	// Check Node.js binary.
	nodePath := poolCfg.NodePath
	if nodePath != "" {
		if _, err := os.Stat(nodePath); err != nil {
			// nodePath might be "node" (bare command) — try PATH lookup.
			if _, lookupErr := exec.LookPath(nodePath); lookupErr != nil {
				checks["nodejs"] = map[string]any{"status": "unhealthy", "path": nodePath, "error": err.Error()}
				status = "degraded"
			} else {
				checks["nodejs"] = map[string]any{"status": "healthy", "path": nodePath}
			}
		} else {
			checks["nodejs"] = map[string]any{"status": "healthy", "path": nodePath}
		}
	}

	// Check available worker slots.
	stats := s.pool.Stats()
	available := stats["available_slots"].(int)
	if available == 0 {
		checks["capacity"] = map[string]any{"status": "degraded", "available_slots": 0}
		if status == "healthy" {
			status = "degraded"
		}
	} else {
		checks["capacity"] = map[string]any{"status": "healthy", "available_slots": available}
	}

	httpStatus := http.StatusOK
	if status == "unhealthy" {
		httpStatus = http.StatusServiceUnavailable
	}

	writeJSON(w, httpStatus, map[string]any{
		"status":    status,
		"timestamp": time.Now().UTC(),
		"checks":    checks,
	})
}

// handleStats handles GET /api/stats.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.pool.Stats())
}

// sessionConfigFromQuery builds a SessionConfig from URL query parameters.
func sessionConfigFromQuery(q map[string][]string) fingerprint.SessionConfig {
	opts := fingerprint.SessionConfig{}

	if v, ok := q["os"]; ok && len(v) > 0 {
		opts.OS = v[0]
	}
	if v, ok := q["headless"]; ok && len(v) > 0 {
		b := v[0] == "true" || v[0] == "1"
		opts.Headless = &b
	}
	if v, ok := q["proxy_server"]; ok && len(v) > 0 {
		opts.ProxyServer = v[0]
	}
	if v, ok := q["locale"]; ok && len(v) > 0 {
		opts.Locale = v[0]
	}
	if v, ok := q["block_images"]; ok && len(v) > 0 {
		b := v[0] == "true" || v[0] == "1"
		opts.BlockImages = &b
	}
	if v, ok := q["block_webrtc"]; ok && len(v) > 0 {
		b := v[0] == "true" || v[0] == "1"
		opts.BlockWebRTC = &b
	}
	if v, ok := q["humanize"]; ok && len(v) > 0 {
		b := v[0] == "true" || v[0] == "1"
		opts.Humanize = &b
	}
	if v, ok := q["browser_type"]; ok && len(v) > 0 {
		opts.BrowserType = v[0]
	}
	if v, ok := q["context_key"]; ok && len(v) > 0 {
		opts.ContextKey = v[0]
	}

	return opts
}

// handleContexts handles /api/contexts/{key} and /api/contexts/{key}/state.
func (s *Server) handleContexts(w http.ResponseWriter, r *http.Request) {
	store := s.pool.ContextStore()
	if store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "context store not configured (set CONTEXT_STORE_DIR)",
		})
		return
	}

	// Parse path: /api/contexts/{key} or /api/contexts/{key}/state
	path := strings.TrimPrefix(r.URL.Path, "/api/contexts/")
	path = strings.TrimSuffix(path, "/")

	if path == "" {
		http.Error(w, `{"error":"context key required"}`, http.StatusBadRequest)
		return
	}

	// Check if this is a /state sub-resource.
	key := path
	isState := false
	if strings.HasSuffix(path, "/state") {
		key = strings.TrimSuffix(path, "/state")
		isState = true
	}

	if isState {
		s.handleContextState(w, r, key)
		return
	}

	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, store.Info(key))

	case http.MethodDelete:
		if err := store.Delete(key); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// handleContextState handles PUT /api/contexts/{key}/state.
func (s *Server) handleContextState(w http.ResponseWriter, r *http.Request, key string) {
	store := s.pool.ContextStore()

	if r.Method != http.MethodPut {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	if r.Body == nil {
		http.Error(w, `{"error":"request body required"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20)) // 10 MB limit
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}

	// Expect {"storage_state": {...}}
	var envelope struct {
		StorageState json.RawMessage `json:"storage_state"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if len(envelope.StorageState) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "storage_state field required"})
		return
	}

	if err := store.SaveState(key, envelope.StorageState); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	slog.Info("saved storage state", "context_key", key, "bytes", len(envelope.StorageState), "request_id", RequestIDFromContext(r.Context()))
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// writeJSON writes a JSON response.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
