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

	"github.com/DanielD2G/browsergrid/internal/server"
	"github.com/DanielD2G/browsergrid/internal/worker"
)

// Defaults hardcoded for Docker image.
const (
	DefaultHost          = "0.0.0.0"
	DefaultPort          = 9090
	DefaultMaxWorkers    = 10
	DefaultIdleTimeout   = 300 // seconds
	DefaultCamoufoxPath   = "/opt/camoufox/camoufox-bin"
	DefaultChromiumPath   = "" // auto-detect or leave empty
	DefaultFirefoxPath    = "" // auto-detect or leave empty
	DefaultLightpandaPath = "" // auto-detect or leave empty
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

	// Flags with Docker defaults. Override via flags or env vars for local dev.
	host := flag.String("host", envOrDefault("HOST", DefaultHost), "Listen host")
	port := flag.Int("port", envOrDefaultInt("PORT", DefaultPort), "Listen port")
	maxWorkers := flag.Int("max-workers", envOrDefaultInt("MAX_WORKERS", DefaultMaxWorkers), "Max concurrent browser workers")
	idleTimeout := flag.Int("idle-timeout", envOrDefaultInt("IDLE_TIMEOUT", DefaultIdleTimeout), "Worker idle timeout in seconds")
	apiKey := flag.String("api-key", envOrDefault("API_KEY", ""), "API key for authentication (empty = no auth)")
	fpService := flag.String("fp-service", envOrDefault("FP_SERVICE_URL", DefaultFPService), "Fingerprint service URL")
	camoufoxPath := flag.String("camoufox-path", envOrDefault("CAMOUFOX_PATH", DefaultCamoufoxPath), "Path to Camoufox browser binary")
	chromiumPath := flag.String("chromium-path", envOrDefault("CHROMIUM_PATH", DefaultChromiumPath), "Path to Chromium browser binary")
	firefoxPath := flag.String("firefox-path", envOrDefault("FIREFOX_PATH", DefaultFirefoxPath), "Path to Firefox browser binary")
	lightpandaPath := flag.String("lightpanda-path", envOrDefault("LIGHTPANDA_PATH", DefaultLightpandaPath), "Path to Lightpanda browser binary")
	launchScript := flag.String("launch-script", envOrDefault("LAUNCH_SCRIPT", DefaultLaunchScript), "Path to launchServer.js")
	nodePath := flag.String("node-path", envOrDefault("NODE_PATH", DefaultNodePath), "Path to Node.js binary (empty = auto-detect from playwright)")
	headless := flag.Bool("headless", envOrDefaultBool("HEADLESS", DefaultHeadless), "Run browsers in headless mode")
	contextStoreDir := flag.String("context-store-dir", envOrDefault("CONTEXT_STORE_DIR", "/data/contexts"), "Directory for persistent context storage")
	allowQueryAuth := flag.Bool("allow-query-auth", envOrDefaultBool("ALLOW_QUERY_AUTH", false), "Allow API key via query parameter (deprecated, use Authorization header)")
	drainTimeout := flag.Int("drain-timeout", envOrDefaultInt("DRAIN_TIMEOUT", 30), "Drain timeout in seconds before force shutdown")
	liveView := flag.Bool("live-view", envOrDefaultBool("LIVE_VIEW", true), "Enable live view screen streaming (disable in production)")

	flag.Parse()

	// Auto-detect node path if not provided.
	resolvedNodePath := *nodePath
	if resolvedNodePath == "" {
		resolvedNodePath = worker.FindPlaywrightNode()
	}

	// Build BrowserPaths map from flags. Auto-detect when path is empty.
	browserPaths := make(map[string]string)
	if *camoufoxPath != "" {
		browserPaths["camoufox"] = *camoufoxPath
	}
	if *chromiumPath != "" {
		browserPaths["chromium"] = *chromiumPath
	} else if p, err := worker.FindPlaywrightBrowser("chromium"); err == nil {
		browserPaths["chromium"] = p
	}
	if *firefoxPath != "" {
		browserPaths["firefox"] = *firefoxPath
	} else if p, err := worker.FindPlaywrightBrowser("firefox"); err == nil {
		browserPaths["firefox"] = p
	}
	if *lightpandaPath != "" {
		browserPaths["lightpanda"] = *lightpandaPath
	} else if p, err := worker.FindPlaywrightBrowser("lightpanda"); err == nil {
		browserPaths["lightpanda"] = p
	}

	// Parse CHROMIUM_ARGS: comma-separated flags, or "none" to disable all.
	// Unset / empty = use defaults.
	var chromiumArgs []string // nil means use DefaultChromiumArgs
	if raw := os.Getenv("CHROMIUM_ARGS"); raw != "" {
		if raw == "none" {
			chromiumArgs = []string{}
		} else {
			for _, a := range strings.Split(raw, ",") {
				if a = strings.TrimSpace(a); a != "" {
					chromiumArgs = append(chromiumArgs, a)
				}
			}
		}
	}

	cfg := server.Config{
		Host:            *host,
		Port:            *port,
		MaxWorkers:      *maxWorkers,
		IdleTimeout:     time.Duration(*idleTimeout) * time.Second,
		APIKey:          *apiKey,
		AllowQueryAuth:  *allowQueryAuth,
		FPServiceURL:    *fpService,
		ContextStoreDir: *contextStoreDir,
		LiveViewEnabled: *liveView,
		WorkerCfg: worker.Config{
			BrowserPaths:    browserPaths,
			LaunchScript:    *launchScript,
			NodePath:        resolvedNodePath,
			FPServiceURL:    *fpService,
			DefaultHeadless: *headless,
			ChromiumArgs:    chromiumArgs,
		},
	}

	slog.Info("Browser Grid Server starting",
		"host", cfg.Host,
		"port", cfg.Port,
		"max_workers", cfg.MaxWorkers,
		"idle_timeout", cfg.IdleTimeout.String(),
		"fp_service", cfg.FPServiceURL,
		"node_path", cfg.WorkerCfg.NodePath,
		"headless", cfg.WorkerCfg.DefaultHeadless,
		"context_dir", cfg.ContextStoreDir,
		"allow_query_auth", cfg.AllowQueryAuth,
		"live_view", cfg.LiveViewEnabled,
	)

	if chromiumArgs != nil {
		slog.Info("chromium args configured", "args", strings.Join(chromiumArgs, " "))
	}

	// Log available browser types.
	available := make([]string, 0, len(browserPaths))
	for bt, bp := range browserPaths {
		available = append(available, bt)
		slog.Info("browser available", "type", bt, "path", bp)
	}
	if len(available) == 0 {
		slog.Warn("no browser paths configured")
	}

	srv := server.New(cfg)

	// Graceful shutdown on SIGINT/SIGTERM.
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

	// Enter drain mode: stop accepting new sessions.
	pool := srv.Pool()
	pool.StartDrain()

	drainDuration := time.Duration(*drainTimeout) * time.Second
	slog.Info("draining active sessions", "drain_timeout", drainDuration.String())

	// Wait for sessions to finish or drain timeout to expire.
	drainDeadline := time.After(drainDuration)
	drainTicker := time.NewTicker(2 * time.Second)
	defer drainTicker.Stop()

drainLoop:
	for {
		select {
		case <-drainTicker.C:
			active := pool.ActiveCount()
			if active == 0 {
				slog.Info("all sessions drained")
				break drainLoop
			}
			slog.Info("drain in progress", "active_sessions", active)
		case <-drainDeadline:
			active := pool.ActiveCount()
			slog.Warn("drain timeout reached, force closing", "remaining_sessions", active)
			break drainLoop
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("shutdown error", "error", err)
		os.Exit(1)
	}

	slog.Info("server stopped")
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
