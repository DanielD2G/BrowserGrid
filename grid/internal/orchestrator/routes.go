package orchestrator

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/DanielD2G/browsergrid/internal/cluster"
	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/DanielD2G/browsergrid/internal/metrics"
)

//go:embed dashboard.html
var embeddedDashboardHTML []byte

var (
	validBrowserTypes = map[string]bool{
		"":         true, // empty = default
		"camoufox": true,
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

// workerClient is the HTTP client used to communicate with worker nodes.
var workerClient = &http.Client{
	Timeout: 30 * time.Second,
}

// validateSessionConfig validates a SessionConfig and returns an error
// message if invalid, or empty string if valid.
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

// registerRoutes sets up all HTTP routes on the given mux.
func (o *Orchestrator) registerRoutes(mux *http.ServeMux) {
	// Dashboard.
	mux.HandleFunc("/", o.authMiddleware(o.handleDashboard))

	// Client-facing WebSocket endpoints.
	mux.HandleFunc("/ws", o.authMiddleware(o.handleWS))
	if o.liveViewEnabled {
		mux.HandleFunc("/ws/screen", o.authMiddleware(o.handleScreenWS))
	}

	// Client-facing REST API.
	mux.HandleFunc("/api/sessions", o.authMiddleware(o.handleSessions))
	mux.HandleFunc("/api/sessions/", o.authMiddleware(o.handleSessionByID))
	mux.HandleFunc("/api/contexts/", o.authMiddleware(o.handleContexts))
	mux.HandleFunc("/api/health", o.handleHealth)
	mux.HandleFunc("/api/stats", o.authMiddleware(o.handleStats))

	// Orchestrator-specific routes.
	mux.HandleFunc("/api/nodes", o.authMiddleware(o.handleNodes))
	mux.HandleFunc("/api/nodes/", o.authMiddleware(o.handleNodeByID))

	// Internal routes (no auth) — used by worker agents.
	mux.HandleFunc("/internal/register", o.handleRegister)
	mux.HandleFunc("/internal/heartbeat", o.handleHeartbeat)

	// Metrics.
	mux.HandleFunc("/metrics", metrics.Handler())
}

// ----- Dashboard -----

// handleDashboard serves the dashboard HTML page.
func (o *Orchestrator) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	html := o.dashboardHTML
	if html == nil {
		html = embeddedDashboardHTML
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

// ----- Session routes -----

// handleSessions handles POST /api/sessions and GET /api/sessions.
func (o *Orchestrator) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		o.createSession(w, r)
	case http.MethodGet:
		o.listSessions(w, r)
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// createSession handles POST /api/sessions.
func (o *Orchestrator) createSession(w http.ResponseWriter, r *http.Request) {
	var opts fingerprint.SessionConfig
	if r.Body != nil {
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
	}

	if errMsg := validateSessionConfig(opts); errMsg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}

	reqID := requestIDFromContext(r.Context())

	// 1. Generate fingerprint centrally.
	fpStart := time.Now()
	fpConfig, err := o.fpGen.Generate(opts)
	metrics.FPServiceLatency.Observe(time.Since(fpStart).Seconds())
	if err != nil {
		slog.Error("fingerprint generation failed", "error", err, "request_id", reqID)
		metrics.ErrorsTotal.Inc("fpservice")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "fingerprint generation failed: " + err.Error()})
		return
	}

	// 2. Determine browser type (default "camoufox").
	browserType := opts.BrowserType
	if browserType == "" {
		browserType = "camoufox"
	}

	// 3. Select the best worker node.
	selectedNode, err := o.scheduler.SelectNode(o.nodeManager.HealthyNodes())
	if err != nil {
		slog.Warn("no available nodes", "error", err, "request_id", reqID)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}

	slog.Info("selected node for session", "node_id", selectedNode.ID, "node_addr", selectedNode.Address, "available_slots", selectedNode.AvailableSlots(), "request_id", reqID)

	// Mark the node as having an in-flight request so the scheduler
	// accounts for it when selecting nodes for concurrent requests.
	o.nodeManager.IncrementPending(selectedNode.ID)

	// 4. Build the session config map to send to the worker.
	sessionConfigMap := structToMap(opts)

	createReq := cluster.CreateSessionRequest{
		SessionConfig: sessionConfigMap,
		Fingerprint:   fpConfig,
		BrowserType:   browserType,
		ContextKey:    opts.ContextKey,
	}

	// 5. POST to the worker's internal session creation endpoint.
	createBody, err := json.Marshal(createReq)
	if err != nil {
		o.nodeManager.DecrementPending(selectedNode.ID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to marshal request"})
		return
	}

	workerURL := fmt.Sprintf("%s/internal/sessions", selectedNode.Address)
	createStart := time.Now()
	workerResp, err := workerClient.Post(workerURL, "application/json", bytes.NewReader(createBody))
	if err != nil {
		o.nodeManager.DecrementPending(selectedNode.ID)
		slog.Error("worker session create failed", "error", err, "node_id", selectedNode.ID, "request_id", reqID)
		metrics.ErrorsTotal.Inc("worker_create")
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to reach worker node"})
		return
	}
	defer workerResp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(workerResp.Body, 1<<20))
	if err != nil {
		o.nodeManager.DecrementPending(selectedNode.ID)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to read worker response"})
		return
	}

	if workerResp.StatusCode != http.StatusCreated && workerResp.StatusCode != http.StatusOK {
		o.nodeManager.DecrementPending(selectedNode.ID)
		slog.Error("worker returned error", "status", workerResp.StatusCode, "body", string(respBody), "node_id", selectedNode.ID, "request_id", reqID)
		// Map worker capacity errors to 503 for the client.
		clientStatus := workerResp.StatusCode
		if clientStatus == http.StatusInternalServerError || clientStatus == http.StatusServiceUnavailable {
			clientStatus = http.StatusServiceUnavailable
		}
		writeJSON(w, clientStatus, json.RawMessage(respBody))
		return
	}

	// Success: move from pending to active.
	o.nodeManager.DecrementPending(selectedNode.ID)
	o.nodeManager.IncrementActive(selectedNode.ID)
	metrics.SessionCreateDuration.Observe(time.Since(createStart).Seconds())

	// 6. Parse worker response.
	var createResp cluster.CreateSessionResponse
	if err := json.Unmarshal(respBody, &createResp); err != nil {
		slog.Error("failed to parse worker response", "error", err, "body", string(respBody), "request_id", reqID)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid worker response"})
		return
	}

	// 7. Register session in the orchestrator registry.
	o.registry.Register(createResp.ID, selectedNode.ID, selectedNode.Address)
	metrics.SessionsActive.Inc()

	// 8. Build external WS endpoint pointing to the orchestrator.
	scheme := "ws"
	if r.TLS != nil {
		scheme = "wss"
	}
	externalWS := fmt.Sprintf("%s://%s/ws?session_id=%s", scheme, r.Host, createResp.ID)

	slog.Info("session created",
		"session_id", createResp.ID,
		"node_id", selectedNode.ID,
		"browser_type", createResp.BrowserType,
		"request_id", reqID,
	)

	// 9. Return the same JSON shape as standalone mode.
	resp := map[string]any{
		"id":           createResp.ID,
		"ws_endpoint":  externalWS,
		"created_at":   createResp.CreatedAt,
		"browser_type": createResp.BrowserType,
	}
	if createResp.ContextKey != "" {
		resp["context_key"] = createResp.ContextKey
	}
	if len(createResp.ContextOptions) > 0 {
		resp["context_options"] = createResp.ContextOptions
	}
	if len(createResp.InitScripts) > 0 {
		resp["init_scripts"] = createResp.InitScripts
	}

	writeJSON(w, http.StatusCreated, resp)
}

// listSessions aggregates sessions from all healthy worker nodes.
func (o *Orchestrator) listSessions(w http.ResponseWriter, r *http.Request) {
	nodes := o.nodeManager.HealthyNodes()
	var allSessions []json.RawMessage

	for _, node := range nodes {
		url := fmt.Sprintf("%s/internal/sessions", node.Address)
		resp, err := workerClient.Get(url)
		if err != nil {
			slog.Warn("failed to query worker sessions", "node_id", node.ID, "error", err)
			continue
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			slog.Warn("worker sessions response error", "node_id", node.ID, "status", resp.StatusCode)
			continue
		}

		var result struct {
			Sessions []json.RawMessage `json:"sessions"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			slog.Warn("failed to parse worker sessions", "node_id", node.ID, "error", err)
			continue
		}

		allSessions = append(allSessions, result.Sessions...)
	}

	if allSessions == nil {
		allSessions = []json.RawMessage{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": allSessions,
		"count":    len(allSessions),
	})
}

// handleSessionByID handles GET/DELETE /api/sessions/{id} and sub-resources.
func (o *Orchestrator) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	path = strings.TrimSuffix(path, "/")

	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session id required"})
		return
	}

	// Split into sessionID and optional sub-path.
	sessionID := path
	subPath := ""
	if idx := strings.IndexByte(path, '/'); idx != -1 {
		sessionID = path[:idx]
		subPath = path[idx+1:]
	}

	// Route sub-resources.
	if subPath == "downloads" || strings.HasPrefix(subPath, "downloads/") {
		o.handleSessionDownloads(w, r, sessionID, subPath)
		return
	}
	if subPath != "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown sub-resource"})
		return
	}

	// Lookup session in registry.
	loc := o.registry.Get(sessionID)
	if loc == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		o.proxyGetToWorker(w, loc.NodeAddr, fmt.Sprintf("/internal/sessions/%s", sessionID))

	case http.MethodDelete:
		o.proxyDeleteToWorker(w, loc.NodeAddr, fmt.Sprintf("/internal/sessions/%s", sessionID))
		o.nodeManager.DecrementActive(loc.NodeID)
		o.registry.Unregister(sessionID)
		metrics.SessionsActive.Dec()

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// handleSessionDownloads proxies download requests to the correct worker.
func (o *Orchestrator) handleSessionDownloads(w http.ResponseWriter, r *http.Request, sessionID, subPath string) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	loc := o.registry.Get(sessionID)
	if loc == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}

	workerPath := fmt.Sprintf("/internal/sessions/%s/%s", sessionID, subPath)
	o.proxyGetToWorker(w, loc.NodeAddr, workerPath)
}

// ----- WebSocket routes -----

// handleWS proxies CDP WebSocket connections to the correct worker.
func (o *Orchestrator) handleWS(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		http.Error(w, `{"error":"session_id required"}`, http.StatusBadRequest)
		return
	}

	loc := o.registry.Get(sessionID)
	if loc == nil {
		http.Error(w, `{"error":"session not found"}`, http.StatusNotFound)
		return
	}

	path := fmt.Sprintf("/internal/ws?session_id=%s", sessionID)
	o.ProxyWebSocket(w, r, sessionID, loc.NodeAddr, path)
}

// handleScreenWS proxies screen-sharing WebSocket connections to the correct worker.
func (o *Orchestrator) handleScreenWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sessionID := q.Get("session_id")
	if sessionID == "" {
		http.Error(w, `{"error":"session_id required"}`, http.StatusBadRequest)
		return
	}

	loc := o.registry.Get(sessionID)
	if loc == nil {
		http.Error(w, `{"error":"session not found"}`, http.StatusNotFound)
		return
	}

	// Pass through FPS parameter.
	fps := q.Get("fps")
	path := fmt.Sprintf("/internal/ws/screen?session_id=%s", sessionID)
	if fps != "" {
		path += "&fps=" + fps
	}

	o.ProxyWebSocket(w, r, sessionID, loc.NodeAddr, path)
}

// ----- Context routes -----

// handleContexts handles /api/contexts/{key} and /api/contexts/{key}/state.
func (o *Orchestrator) handleContexts(w http.ResponseWriter, r *http.Request) {
	if o.ctxStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "context store not configured (set CONTEXT_STORE_DIR)",
		})
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/contexts/")
	path = strings.TrimSuffix(path, "/")

	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "context key required"})
		return
	}

	key := path
	isState := false
	if strings.HasSuffix(path, "/state") {
		key = strings.TrimSuffix(path, "/state")
		isState = true
	}

	if isState {
		o.handleContextState(w, r, key)
		return
	}

	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, o.ctxStore.Info(key))

	case http.MethodDelete:
		if err := o.ctxStore.Delete(key); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// handleContextState handles PUT /api/contexts/{key}/state.
func (o *Orchestrator) handleContextState(w http.ResponseWriter, r *http.Request, key string) {
	if r.Method != http.MethodPut {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	if r.Body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body required"})
		return
	}
	defer r.Body.Close()

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20)) // 10 MB limit
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}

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

	if err := o.ctxStore.SaveState(key, envelope.StorageState); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	reqID := requestIDFromContext(r.Context())
	slog.Info("saved storage state", "context_key", key, "bytes", len(envelope.StorageState), "request_id", reqID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// ----- Health & Stats -----

// handleHealth returns orchestrator health plus a summary of worker nodes.
func (o *Orchestrator) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := "healthy"
	checks := make(map[string]any)

	// Check fpservice connectivity.
	if err := o.fpGen.HealthCheck(); err != nil {
		checks["fpservice"] = map[string]any{"status": "unhealthy", "error": err.Error()}
		status = "degraded"
	} else {
		checks["fpservice"] = map[string]any{"status": "healthy"}
	}

	// Node summary.
	allNodes := o.nodeManager.ListNodes()
	healthyCount := 0
	totalCapacity := 0
	totalActive := 0
	for _, n := range allNodes {
		if n.Status == cluster.NodeStatusHealthy || n.Status == cluster.NodeStatusDegraded {
			healthyCount++
		}
		totalCapacity += n.MaxWorkers
		totalActive += n.ActiveSessions
	}

	if healthyCount == 0 && len(allNodes) > 0 {
		status = "degraded"
	}

	checks["nodes"] = map[string]any{
		"status":         "healthy",
		"total":          len(allNodes),
		"healthy":        healthyCount,
		"total_capacity": totalCapacity,
		"total_active":   totalActive,
	}

	httpStatus := http.StatusOK
	if status == "unhealthy" {
		httpStatus = http.StatusServiceUnavailable
	}

	writeJSON(w, httpStatus, map[string]any{
		"status":    status,
		"mode":      "orchestrator",
		"timestamp": time.Now().UTC(),
		"checks":    checks,
	})
}

// handleStats returns aggregated stats from all worker nodes.
func (o *Orchestrator) handleStats(w http.ResponseWriter, r *http.Request) {
	nodes := o.nodeManager.ListNodes()

	totalActive := 0
	totalMax := 0
	totalConnected := 0
	nodeStats := make([]map[string]any, 0, len(nodes))

	for _, node := range nodes {
		// Try to fetch stats from each worker.
		url := fmt.Sprintf("%s/internal/stats", node.Address)
		resp, err := workerClient.Get(url)
		if err != nil {
			nodeStats = append(nodeStats, map[string]any{
				"node_id": node.ID,
				"status":  string(node.Status),
				"error":   err.Error(),
			})
			continue
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			nodeStats = append(nodeStats, map[string]any{
				"node_id": node.ID,
				"status":  string(node.Status),
				"error":   "failed to fetch stats",
			})
			continue
		}

		var stats cluster.WorkerStatsResponse
		if err := json.Unmarshal(body, &stats); err != nil {
			continue
		}

		totalActive += stats.ActiveSessions
		totalMax += stats.MaxWorkers
		totalConnected += stats.ConnectedSessions

		nodeStats = append(nodeStats, map[string]any{
			"node_id":            node.ID,
			"status":             string(node.Status),
			"active_sessions":    stats.ActiveSessions,
			"max_workers":        stats.MaxWorkers,
			"available_slots":    stats.AvailableSlots,
			"connected_sessions": stats.ConnectedSessions,
			"draining":           stats.Draining,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"mode":               "orchestrator",
		"active_sessions":    totalActive,
		"max_workers":        totalMax,
		"available_slots":    totalMax - totalActive,
		"connected_sessions": totalConnected,
		"total_nodes":        len(nodes),
		"live_view_enabled":  o.liveViewEnabled,
		"nodes":              nodeStats,
	})
}

// ----- Node management routes -----

// handleNodes handles GET /api/nodes.
func (o *Orchestrator) handleNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	nodes := o.nodeManager.ListNodes()
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes": nodes,
		"count": len(nodes),
	})
}

// handleNodeByID handles GET /api/nodes/{id} and PUT /api/nodes/{id}/drain.
func (o *Orchestrator) handleNodeByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	path = strings.TrimSuffix(path, "/")

	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "node id required"})
		return
	}

	nodeID := path
	subPath := ""
	if idx := strings.IndexByte(path, '/'); idx != -1 {
		nodeID = path[:idx]
		subPath = path[idx+1:]
	}

	if subPath == "drain" {
		if r.Method != http.MethodPut {
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		if err := o.nodeManager.DrainNode(nodeID); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "draining"})
		return
	}

	if subPath != "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown sub-resource"})
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	node, ok := o.nodeManager.GetNode(nodeID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node not found"})
		return
	}

	writeJSON(w, http.StatusOK, node)
}

// ----- Internal routes (no auth) -----

// handleRegister handles POST /internal/register from worker nodes.
func (o *Orchestrator) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req cluster.RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	if req.NodeID == "" || req.Address == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "node_id and address are required"})
		return
	}

	node := o.nodeManager.Register(req)
	writeJSON(w, http.StatusOK, node)
}

// handleHeartbeat handles POST /internal/heartbeat from worker nodes.
func (o *Orchestrator) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req cluster.HeartbeatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	if err := o.nodeManager.Heartbeat(req); err != nil {
		// Node not registered — tell worker to re-register.
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ----- Helpers -----

// proxyGetToWorker forwards a GET request to a worker and relays the response.
func (o *Orchestrator) proxyGetToWorker(w http.ResponseWriter, workerAddr, path string) {
	url := workerAddr + path
	resp, err := workerClient.Get(url)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to reach worker"})
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to read worker response"})
		return
	}

	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// proxyDeleteToWorker forwards a DELETE request to a worker and relays the response.
func (o *Orchestrator) proxyDeleteToWorker(w http.ResponseWriter, workerAddr, path string) {
	url := workerAddr + path
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create request"})
		return
	}

	resp, err := workerClient.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to reach worker"})
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to read worker response"})
		return
	}

	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// structToMap converts a struct to map[string]any via JSON round-trip.
func structToMap(v any) map[string]any {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

// writeJSON writes a JSON response with the given status code.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
