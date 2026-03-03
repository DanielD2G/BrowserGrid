package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielD2G/browsergrid/internal/discovery"
	"github.com/DanielD2G/browsergrid/internal/orchestrator"
	"github.com/DanielD2G/browsergrid/internal/server"
	"github.com/DanielD2G/browsergrid/internal/worker"
	"github.com/DanielD2G/browsergrid/internal/workeragent"
)

// Defaults hardcoded for Docker image.
const (
	DefaultHost          = "0.0.0.0"
	DefaultPort          = 9090
	DefaultMaxWorkers    = 10
	DefaultIdleTimeout   = 300 // seconds
	DefaultCamoufoxPath  = "/opt/camoufox/camoufox-bin"
	DefaultChromiumPath  = "" // auto-detect or leave empty
	DefaultFirefoxPath   = "" // auto-detect or leave empty
	DefaultLaunchScript  = "/opt/browser-grid/launchServer.js"
	DefaultNodePath      = "" // auto-detect from playwright
	DefaultFPService     = "http://fpservice:8484"
	DefaultHeadless      = false
)

func main() {
	// Initialize structured logging.
	logLevel := new(slog.LevelVar)
	logLevel.Set(slog.LevelInfo)
	if envOrDefault("LOG_LEVEL", "info") == "debug" {
		logLevel.Set(slog.LevelDebug)
	}
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel})
	slog.SetDefault(slog.New(handler))

	// Common flags.
	mode := flag.String("mode", envOrDefault("GRID_MODE", "standalone"), "Run mode: standalone, orchestrator, worker")
	host := flag.String("host", envOrDefault("HOST", DefaultHost), "Listen host")
	port := flag.Int("port", envOrDefaultInt("PORT", DefaultPort), "Listen port")
	maxWorkers := flag.Int("max-workers", envOrDefaultInt("MAX_WORKERS", DefaultMaxWorkers), "Max concurrent browser workers")
	idleTimeout := flag.Int("idle-timeout", envOrDefaultInt("IDLE_TIMEOUT", DefaultIdleTimeout), "Worker idle timeout in seconds")
	apiKey := flag.String("api-key", envOrDefault("API_KEY", ""), "API key for authentication (empty = no auth)")
	fpService := flag.String("fp-service", envOrDefault("FP_SERVICE_URL", DefaultFPService), "Fingerprint service URL")
	camoufoxPath := flag.String("camoufox-path", envOrDefault("CAMOUFOX_PATH", DefaultCamoufoxPath), "Path to Camoufox browser binary")
	chromiumPath := flag.String("chromium-path", envOrDefault("CHROMIUM_PATH", DefaultChromiumPath), "Path to Chromium browser binary")
	firefoxPath := flag.String("firefox-path", envOrDefault("FIREFOX_PATH", DefaultFirefoxPath), "Path to Firefox browser binary")
	launchScript := flag.String("launch-script", envOrDefault("LAUNCH_SCRIPT", DefaultLaunchScript), "Path to launchServer.js")
	nodePath := flag.String("node-path", envOrDefault("NODE_PATH", DefaultNodePath), "Path to Node.js binary (empty = auto-detect from playwright)")
	headless := flag.Bool("headless", envOrDefaultBool("HEADLESS", DefaultHeadless), "Run browsers in headless mode")
	contextStoreDir := flag.String("context-store-dir", envOrDefault("CONTEXT_STORE_DIR", "/data/contexts"), "Directory for persistent context storage")
	allowQueryAuth := flag.Bool("allow-query-auth", envOrDefaultBool("ALLOW_QUERY_AUTH", false), "Allow API key via query parameter (deprecated, use Authorization header)")
	drainTimeout := flag.Int("drain-timeout", envOrDefaultInt("DRAIN_TIMEOUT", 30), "Drain timeout in seconds before force shutdown")
	liveView := flag.Bool("live-view", envOrDefaultBool("LIVE_VIEW", true), "Enable live view screen streaming (disable in production)")

	flag.Parse()

	switch *mode {
	case "standalone":
		runStandalone(*host, *port, *maxWorkers, *idleTimeout, *apiKey, *fpService,
			*camoufoxPath, *chromiumPath, *firefoxPath, *launchScript, *nodePath,
			*headless, *contextStoreDir, *allowQueryAuth, *drainTimeout, *liveView)
	case "orchestrator":
		runOrchestrator(*host, *port, *apiKey, *fpService, *contextStoreDir,
			*allowQueryAuth, *drainTimeout, *liveView)
	case "worker":
		runWorker(*maxWorkers, *idleTimeout, *fpService, *camoufoxPath, *chromiumPath,
			*firefoxPath, *launchScript, *nodePath, *headless, *contextStoreDir,
			*drainTimeout, *liveView)
	default:
		slog.Error("unknown mode", "mode", *mode)
		os.Exit(1)
	}
}

// runStandalone starts in standalone mode - the original single-node behavior.
func runStandalone(host string, port, maxWorkers, idleTimeout int, apiKey, fpService,
	camoufoxPath, chromiumPath, firefoxPath, launchScript, nodePath string,
	headless bool, contextStoreDir string, allowQueryAuth bool, drainTimeout int, liveView bool) {

	resolvedNodePath := nodePath
	if resolvedNodePath == "" {
		resolvedNodePath = worker.FindPlaywrightNode()
	}

	browserPaths := buildBrowserPaths(camoufoxPath, chromiumPath, firefoxPath)
	chromiumArgs := parseChromiumArgs()

	cfg := server.Config{
		Host:            host,
		Port:            port,
		MaxWorkers:      maxWorkers,
		IdleTimeout:     time.Duration(idleTimeout) * time.Second,
		APIKey:          apiKey,
		AllowQueryAuth:  allowQueryAuth,
		FPServiceURL:    fpService,
		ContextStoreDir: contextStoreDir,
		LiveViewEnabled: liveView,
		WorkerCfg: worker.Config{
			BrowserPaths:    browserPaths,
			LaunchScript:    launchScript,
			NodePath:        resolvedNodePath,
			FPServiceURL:    fpService,
			DefaultHeadless: headless,
			ChromiumArgs:    chromiumArgs,
		},
	}

	slog.Info("Browser Grid starting",
		"mode", "standalone",
		"host", cfg.Host,
		"port", cfg.Port,
		"max_workers", cfg.MaxWorkers,
		"idle_timeout", cfg.IdleTimeout.String(),
		"fp_service", cfg.FPServiceURL,
		"live_view", cfg.LiveViewEnabled,
	)

	logBrowserPaths(browserPaths)
	if chromiumArgs != nil {
		slog.Info("chromium args configured", "args", strings.Join(chromiumArgs, " "))
	}

	srv := server.New(cfg)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := srv.Start(); err != nil {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	<-stop
	slog.Info("received shutdown signal")

	pool := srv.Pool()
	pool.StartDrain()
	drainPool(pool, drainTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("shutdown error", "error", err)
		os.Exit(1)
	}

	slog.Info("server stopped")
}

// runOrchestrator starts in orchestrator mode - routes sessions across worker nodes.
func runOrchestrator(host string, port int, apiKey, fpService, contextStoreDir string,
	allowQueryAuth bool, drainTimeout int, liveView bool) {

	// Build discovery service based on DISCOVERY_TYPE.
	disc := buildDiscovery()

	cfg := orchestrator.Config{
		Host:              host,
		Port:              port,
		APIKey:            apiKey,
		AllowQueryAuth:    allowQueryAuth,
		FPServiceURL:      fpService,
		ContextStoreDir:   contextStoreDir,
		LiveViewEnabled:   liveView,
		HeartbeatTimeout:  envOrDefaultDuration("HEARTBEAT_TIMEOUT", 30*time.Second),
		NodePurgeTimeout:  envOrDefaultDuration("NODE_PURGE_TIMEOUT", 60*time.Second),
		DiscoveryInterval: envOrDefaultDuration("DISCOVERY_INTERVAL", 15*time.Second),
	}

	slog.Info("Browser Grid starting",
		"mode", "orchestrator",
		"host", cfg.Host,
		"port", cfg.Port,
		"fp_service", cfg.FPServiceURL,
		"context_dir", cfg.ContextStoreDir,
		"heartbeat_timeout", cfg.HeartbeatTimeout,
		"live_view", cfg.LiveViewEnabled,
	)

	orch := orchestrator.New(cfg, disc)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := orch.Start(); err != nil {
			slog.Error("orchestrator error", "error", err)
			os.Exit(1)
		}
	}()

	<-stop
	slog.Info("received shutdown signal")

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(drainTimeout)*time.Second)
	defer cancel()

	if err := orch.Shutdown(ctx); err != nil {
		slog.Error("shutdown error", "error", err)
		os.Exit(1)
	}

	slog.Info("orchestrator stopped")
}

// runWorker starts in worker mode - manages local browsers, registers with orchestrator.
func runWorker(maxWorkers, idleTimeout int, fpService,
	camoufoxPath, chromiumPath, firefoxPath, launchScript, nodePath string,
	headless bool, contextStoreDir string, drainTimeout int, liveView bool) {

	orchestratorURL := os.Getenv("ORCHESTRATOR_URL")
	if orchestratorURL == "" {
		slog.Error("ORCHESTRATOR_URL is required in worker mode")
		os.Exit(1)
	}

	resolvedNodePath := nodePath
	if resolvedNodePath == "" {
		resolvedNodePath = worker.FindPlaywrightNode()
	}

	browserPaths := buildBrowserPaths(camoufoxPath, chromiumPath, firefoxPath)
	chromiumArgs := parseChromiumArgs()

	cfg := workeragent.Config{
		InternalPort:      envOrDefaultInt("INTERNAL_PORT", 9091),
		OrchestratorURL:   orchestratorURL,
		AdvertiseAddr:     envOrDefault("ADVERTISE_ADDR", ""),
		NodeID:            envOrDefault("NODE_ID", ""),
		HeartbeatInterval: envOrDefaultDuration("HEARTBEAT_INTERVAL", 10*time.Second),
		MaxWorkers:        maxWorkers,
		IdleTimeout:       time.Duration(idleTimeout) * time.Second,
		FPServiceURL:      fpService,
		ContextStoreDir:   contextStoreDir,
		LiveViewEnabled:   liveView,
		WorkerCfg: worker.Config{
			BrowserPaths:    browserPaths,
			LaunchScript:    launchScript,
			NodePath:        resolvedNodePath,
			FPServiceURL:    fpService,
			DefaultHeadless: headless,
			ChromiumArgs:    chromiumArgs,
		},
	}

	slog.Info("Browser Grid starting",
		"mode", "worker",
		"internal_port", cfg.InternalPort,
		"orchestrator_url", cfg.OrchestratorURL,
		"advertise_addr", cfg.AdvertiseAddr,
		"max_workers", cfg.MaxWorkers,
		"live_view", cfg.LiveViewEnabled,
	)

	logBrowserPaths(browserPaths)
	if chromiumArgs != nil {
		slog.Info("chromium args configured", "args", strings.Join(chromiumArgs, " "))
	}

	agent := workeragent.New(cfg)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := agent.Start(); err != nil {
			slog.Error("worker agent error", "error", err)
			os.Exit(1)
		}
	}()

	<-stop
	slog.Info("received shutdown signal")

	pool := agent.Pool()
	pool.StartDrain()
	drainPool(pool, drainTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := agent.Shutdown(ctx); err != nil {
		slog.Error("shutdown error", "error", err)
		os.Exit(1)
	}

	slog.Info("worker stopped")
}

// buildDiscovery creates a ServiceDiscovery based on the DISCOVERY_TYPE env var.
func buildDiscovery() discovery.ServiceDiscovery {
	dtype := envOrDefault("DISCOVERY_TYPE", "static")

	switch dtype {
	case "static":
		raw := os.Getenv("WORKER_NODES")
		if raw == "" {
			slog.Info("no WORKER_NODES configured, workers will self-register")
			return nil
		}
		var urls []string
		for _, u := range strings.Split(raw, ",") {
			if u = strings.TrimSpace(u); u != "" {
				urls = append(urls, u)
			}
		}
		slog.Info("static discovery configured", "worker_nodes", urls)
		return discovery.NewStaticDiscovery(urls)

	case "dns":
		dnsName := os.Getenv("DISCOVERY_DNS_NAME")
		if dnsName == "" {
			slog.Error("DISCOVERY_DNS_NAME is required for dns discovery")
			os.Exit(1)
		}
		port := envOrDefaultInt("INTERNAL_PORT", 9091)
		slog.Info("DNS discovery configured", "dns_name", dnsName, "port", port)
		return discovery.NewDNSDiscovery(dnsName, port)

	case "ecs":
		ecsCluster := os.Getenv("DISCOVERY_ECS_CLUSTER")
		ecsService := os.Getenv("DISCOVERY_ECS_SERVICE")
		if ecsCluster == "" || ecsService == "" {
			slog.Error("DISCOVERY_ECS_CLUSTER and DISCOVERY_ECS_SERVICE are required for ecs discovery")
			os.Exit(1)
		}
		port := envOrDefaultInt("INTERNAL_PORT", 9091)
		slog.Info("ECS discovery configured", "cluster", ecsCluster, "service", ecsService, "port", port)
		return discovery.NewECSDiscovery(ecsCluster, ecsService, port)

	default:
		slog.Error("unknown discovery type", "type", dtype)
		os.Exit(1)
		return nil
	}
}

// buildBrowserPaths builds the browser paths map from flag values.
func buildBrowserPaths(camoufoxPath, chromiumPath, firefoxPath string) map[string]string {
	browserPaths := make(map[string]string)
	if camoufoxPath != "" {
		browserPaths["camoufox"] = camoufoxPath
	}
	if chromiumPath != "" {
		browserPaths["chromium"] = chromiumPath
	} else if p, err := worker.FindPlaywrightBrowser("chromium"); err == nil {
		browserPaths["chromium"] = p
	}
	if firefoxPath != "" {
		browserPaths["firefox"] = firefoxPath
	} else if p, err := worker.FindPlaywrightBrowser("firefox"); err == nil {
		browserPaths["firefox"] = p
	}
	return browserPaths
}

// parseChromiumArgs parses CHROMIUM_ARGS env var.
func parseChromiumArgs() []string {
	raw := os.Getenv("CHROMIUM_ARGS")
	if raw == "" {
		return nil // nil means use DefaultChromiumArgs
	}
	if raw == "none" {
		return []string{}
	}
	var args []string
	for _, a := range strings.Split(raw, ",") {
		if a = strings.TrimSpace(a); a != "" {
			args = append(args, a)
		}
	}
	return args
}

// logBrowserPaths logs available browser types.
func logBrowserPaths(browserPaths map[string]string) {
	for bt, bp := range browserPaths {
		slog.Info("browser available", "type", bt, "path", bp)
	}
	if len(browserPaths) == 0 {
		slog.Warn("no browser paths configured")
	}
}

// drainPool waits for sessions to finish or drain timeout.
func drainPool(pool *worker.Pool, drainTimeoutSec int) {
	drainDuration := time.Duration(drainTimeoutSec) * time.Second
	slog.Info("draining active sessions", "drain_timeout", drainDuration.String())

	drainDeadline := time.After(drainDuration)
	drainTicker := time.NewTicker(2 * time.Second)
	defer drainTicker.Stop()

	for {
		select {
		case <-drainTicker.C:
			active := pool.ActiveCount()
			if active == 0 {
				slog.Info("all sessions drained")
				return
			}
			slog.Info("drain in progress", "active_sessions", active)
		case <-drainDeadline:
			active := pool.ActiveCount()
			slog.Warn("drain timeout reached, force closing", "remaining_sessions", active)
			return
		}
	}
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

func envOrDefaultInt(key string, defaultVal int) int {
	if v := os.Getenv(key); v != "" {
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return defaultVal
}

func envOrDefaultBool(key string, defaultVal bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return defaultVal
}

func envOrDefaultDuration(key string, defaultVal time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return defaultVal
}
