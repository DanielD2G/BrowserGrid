package worker

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/DanielD2G/browsergrid/internal/session"
)

// Worker manages a single browser subprocess.
type Worker struct {
	Port        int
	Process     *exec.Cmd
	WSEndpoint  string
	BrowserPID  int // Browser process PID
	DisplayNum  int // Per-worker Xvfb display number for isolated screen capture
	DownloadDir string
	Session     *session.Session

	xvfbProc *os.Process
	mu       sync.Mutex
	stopped  bool
	doneChan chan struct{}
}

// DefaultChromiumArgs are flags that disable unused Chromium features to
// reduce memory and CPU inside Docker/Xvfb. Override via CHROMIUM_ARGS env.
var DefaultChromiumArgs = []string{
	"--disable-dev-shm-usage",
	"--disable-background-networking",
	"--disable-breakpad",
	"--disable-component-update",
	"--disable-extensions",
	"--disable-sync",
	"--disable-translate",
	"--metrics-recording-only",
	"--no-first-run",
	"--window-size=1920,1080",
	"--window-position=0,0",
}

// Config holds the paths and settings needed to launch workers.
type Config struct {
	BrowserPaths    map[string]string // keys: "camoufox", "chromium", "firefox"
	LaunchScript    string
	NodePath        string
	FPServiceURL    string
	DefaultHeadless bool
	ChromiumArgs    []string // extra Chromium launch flags (nil = use DefaultChromiumArgs)
}

// FindPlaywrightNode auto-detects the Playwright-bundled Node.js binary.
// pip installs to: /usr/local/lib/python3.12/site-packages/playwright/driver/node
func FindPlaywrightNode() string {
	// Try common pip install paths.
	paths := []string{
		"/usr/local/lib/python3.12/site-packages/playwright/driver/node",
		"/usr/local/lib/python3.13/site-packages/playwright/driver/node",
	}
	for _, p := range paths {
		if fileExists(p) {
			return p
		}
	}
	// Fallback: ask Python where Playwright is installed.
	out, err := exec.Command("python3", "-c",
		"from playwright._impl._driver import compute_driver_executable; print(compute_driver_executable()[0])").Output()
	if err == nil {
		p := strings.TrimSpace(string(out))
		if fileExists(p) {
			return p
		}
	}
	// Last resort: system node.
	return "node"
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// camelCase converts a snake_case string to camelCase.
func camelCase(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) > 0 {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// toCamelCaseMap converts all top-level keys of a map from snake_case to camelCase.
func toCamelCaseMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[camelCase(k)] = v
	}
	return out
}

// Start launches the browser subprocess via launchServer.js.
// browserType must be "camoufox", "chromium", or "firefox".
// For camoufox, it uses the Camoufox env-var injection flow.
// For chromium/firefox, it uses Playwright context options and init scripts.
// Returns contextOptions and initScripts for non-camoufox browsers.
func (w *Worker) Start(cfg Config, fpConfig map[string]any, sessionConfig fingerprint.SessionConfig, browserType string) (map[string]any, []string, error) {
	if browserType == "lightpanda" {
		return w.StartLightpanda(cfg)
	}

	w.doneChan = make(chan struct{})

	var contextOptions map[string]any
	var initScripts []string

	// Build the launch config that launchServer.js expects.
	headless := cfg.DefaultHeadless
	if sessionConfig.Headless != nil {
		headless = *sessionConfig.Headless
	}

	browserPath := cfg.BrowserPaths[browserType]
	childEnv := os.Environ()

	// Start a per-worker Xvfb on a unique display so each browser gets
	// an isolated screen for live-view capture without frame mixing.
	w.DisplayNum = w.Port // unique per worker
	xvfbCmd := exec.Command("Xvfb", fmt.Sprintf(":%d", w.DisplayNum),
		"-screen", "0", "1920x1080x24", "-ac", "-nolisten", "tcp",
		"+extension", "RENDER", "+extension", "GLX")
	xvfbCmd.Stdout = nil
	xvfbCmd.Stderr = nil
	if err := xvfbCmd.Start(); err != nil {
		slog.Warn("per-worker Xvfb failed, falling back to :99", "display", w.DisplayNum, "error", err)
		w.DisplayNum = 99
	} else {
		w.xvfbProc = xvfbCmd.Process
		go func() { _ = xvfbCmd.Wait() }() // reap zombie
		// Wait for Xvfb socket to appear.
		socketPath := fmt.Sprintf("/tmp/.X11-unix/X%d", w.DisplayNum)
		for i := 0; i < 20; i++ {
			if _, err := os.Stat(socketPath); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// Set DISPLAY for the browser process.
	displayEnv := fmt.Sprintf("DISPLAY=:%d", w.DisplayNum)
	childEnv = replaceOrAppendEnv(childEnv, "DISPLAY", displayEnv)

	// The Playwright browser type to pass to launchServer.js.
	playwrightType := browserType
	if playwrightType == "camoufox" {
		playwrightType = "firefox"
	}

	// Chromium launch flags from config (defaults defined in DefaultChromiumArgs).
	launchArgs := []string{}
	if playwrightType == "chromium" {
		if cfg.ChromiumArgs != nil {
			launchArgs = cfg.ChromiumArgs
		} else {
			launchArgs = DefaultChromiumArgs
		}
	}

	// Create a per-worker download directory.
	downloadDir := fmt.Sprintf("/tmp/downloads/worker-%d", w.Port)
	if err := os.MkdirAll(downloadDir, 0755); err != nil {
		return nil, nil, fmt.Errorf("create download dir: %w", err)
	}
	w.DownloadDir = downloadDir

	launchConfig := map[string]any{
		"executable_path": browserPath,
		"args":            launchArgs,
		"headless":        headless,
		"browser_type":    playwrightType,
		"downloads_path":  downloadDir,
	}

	if browserType == "camoufox" {
		// Camoufox path: build CAMOU_CONFIG_* env vars for fingerprint injection.
		userAgent, _ := fpConfig["navigator.userAgent"].(string)
		targetOS := fingerprint.DetermineTargetOS(userAgent)

		envVars, err := fingerprint.BuildEnvVars(fpConfig, targetOS)
		if err != nil {
			return nil, nil, fmt.Errorf("build env vars: %w", err)
		}

		// Build a full env map (parent env + CAMOU_CONFIG_* vars).
		// Playwright's launchServer replaces the browser's env entirely when
		// an "env" option is provided, so we must include everything.
		fullEnv := make(map[string]string)
		for _, e := range os.Environ() {
			if k, v, ok := strings.Cut(e, "="); ok {
				fullEnv[k] = v
			}
		}
		for k, v := range envVars {
			fullEnv[k] = v
		}
		// Override DISPLAY with the per-worker Xvfb display so the browser
		// renders to the isolated screen for live-view capture.
		fullEnv["DISPLAY"] = fmt.Sprintf(":%d", w.DisplayNum)
		launchConfig["env"] = fullEnv

		// Also add env vars to child process env for the Node.js process.
		for k, v := range envVars {
			childEnv = append(childEnv, fmt.Sprintf("%s=%s", k, v))
		}

		// Firefox user preferences (camoufox-specific).
		// Note: memory optimization prefs are NOT added here because they
		// conflict with Camoufox's C++ level fingerprint injection and
		// increase memory usage instead of reducing it.
		firefoxPrefs := map[string]any{
			"browser.download.folderList":              2,
			"browser.download.dir":                     downloadDir,
			"browser.download.useDownloadDir":           true,
			"browser.helperApps.neverAsk.saveToDisk":   "application/pdf,application/zip,application/octet-stream,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet,application/vnd.openxmlformats-officedocument.wordprocessingml.document,application/vnd.ms-excel,application/msword,text/csv,text/plain,image/png,image/jpeg",
		}
		if sessionConfig.BlockWebRTC != nil && *sessionConfig.BlockWebRTC {
			firefoxPrefs["media.peerconnection.enabled"] = false
		}
		if sessionConfig.BlockImages != nil && *sessionConfig.BlockImages {
			firefoxPrefs["permissions.default.image"] = 2
		}
		launchConfig["firefox_user_prefs"] = firefoxPrefs
	} else {
		// Chromium/Firefox path: use Playwright context options + init scripts.
		contextOptions, initScripts = fingerprint.BuildPlaywrightOptions(fpConfig)
	}

	// Handle proxy configuration.
	if sessionConfig.ProxyServer != "" {
		proxyConfig := map[string]string{
			"server": sessionConfig.ProxyServer,
		}
		if sessionConfig.ProxyUsername != "" {
			proxyConfig["username"] = sessionConfig.ProxyUsername
		}
		if sessionConfig.ProxyPassword != "" {
			proxyConfig["password"] = sessionConfig.ProxyPassword
		}
		launchConfig["proxy"] = proxyConfig
	}

	// Convert keys to camelCase (launchServer.js expects camelCase).
	camelConfig := toCamelCaseMap(launchConfig)

	// JSON -> base64.
	jsonBytes, err := json.Marshal(camelConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal launch config: %w", err)
	}
	b64 := base64.StdEncoding.EncodeToString(jsonBytes)

	// Determine the working directory for node.
	// launchServer.js requires cwd to be the Playwright package directory
	// where lib/browserServerImpl.js lives.
	nodePath := cfg.NodePath
	nodeDir := filepath.Dir(nodePath)
	cwd := filepath.Join(nodeDir, "package")
	// If the package directory doesn't exist, use the launch script's directory.
	if _, err := os.Stat(cwd); os.IsNotExist(err) {
		cwd = filepath.Dir(cfg.LaunchScript)
	}

	// Spawn node launchServer.js.
	w.Process = exec.Command(nodePath, cfg.LaunchScript)
	w.Process.Dir = cwd
	w.Process.Env = childEnv

	stdin, err := w.Process.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("stdin pipe: %w", err)
	}

	stdout, err := w.Process.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("stdout pipe: %w", err)
	}

	// Capture stderr for debugging.
	w.Process.Stderr = os.Stderr

	if err := w.Process.Start(); err != nil {
		return nil, nil, fmt.Errorf("start process: %w", err)
	}

	// FIX E: Monitor process in background, close doneChan on exit.
	// This goroutine is the sole caller of Process.Wait() — Stop() waits
	// on doneChan instead to avoid a double-Wait race.
	go func() {
		_ = w.Process.Wait()
		close(w.doneChan)
	}()

	// Write base64 config to stdin and close.
	// FIX C: if write fails, kill the already-started process.
	if _, err := stdin.Write([]byte(b64)); err != nil {
		_ = w.Process.Process.Kill()
		return nil, nil, fmt.Errorf("write stdin: %w", err)
	}
	stdin.Close()

	// FIX B: Read stdout with timeout to prevent deadlock if process hangs.
	endpointCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			slog.Debug("worker output", "port", w.Port, "line", line)
			// Capture browser PID (output before WS endpoint by launchServer.js).
			if pid := extractBrowserPID(line); pid > 0 {
				w.BrowserPID = pid
			}
			if ws := extractWSEndpoint(line); ws != "" {
				endpointCh <- ws
				// Continue draining stdout to prevent pipe blocking.
				for scanner.Scan() {
					slog.Debug("worker output", "port", w.Port, "line", scanner.Text())
				}
				return
			}
		}
		close(endpointCh) // signal EOF without finding endpoint
	}()

	select {
	case ws, ok := <-endpointCh:
		if !ok {
			_ = w.Process.Process.Kill()
			return nil, nil, fmt.Errorf("browser exited before providing WS endpoint")
		}
		w.WSEndpoint = ws
		return contextOptions, initScripts, nil
	case <-time.After(30 * time.Second):
		_ = w.Process.Process.Kill()
		return nil, nil, fmt.Errorf("timeout waiting for browser WS endpoint")
	}
}

// StartLightpanda launches the Lightpanda browser as a standalone CDP server.
// Unlike Playwright-based browsers, Lightpanda runs its own WebSocket server
// and does not need Node.js, launchServer.js, or Xvfb.
func (w *Worker) StartLightpanda(cfg Config) (map[string]any, []string, error) {
	w.doneChan = make(chan struct{})

	browserPath := cfg.BrowserPaths["lightpanda"]

	// No Xvfb needed — Lightpanda is purely headless.
	w.DisplayNum = 0

	// Create a per-worker download directory for consistency.
	downloadDir := fmt.Sprintf("/tmp/downloads/worker-%d", w.Port)
	if err := os.MkdirAll(downloadDir, 0755); err != nil {
		return nil, nil, fmt.Errorf("create download dir: %w", err)
	}
	w.DownloadDir = downloadDir

	// Spawn lightpanda serve.
	portStr := strconv.Itoa(w.Port)
	w.Process = exec.Command(browserPath, "serve", "--host", "127.0.0.1", "--port", portStr)
	w.Process.Env = append(os.Environ(), "LIGHTPANDA_DISABLE_TELEMETRY=true")
	w.Process.Stderr = os.Stderr

	// Capture stdout for logging.
	stdout, err := w.Process.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("stdout pipe: %w", err)
	}

	if err := w.Process.Start(); err != nil {
		return nil, nil, fmt.Errorf("start lightpanda: %w", err)
	}

	w.BrowserPID = w.Process.Process.Pid

	// Monitor process in background.
	go func() {
		_ = w.Process.Wait()
		close(w.doneChan)
	}()

	// Drain stdout in background to prevent pipe blocking.
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			slog.Debug("lightpanda output", "port", w.Port, "line", scanner.Text())
		}
	}()

	// Poll for readiness via TCP dial.
	addr := fmt.Sprintf("127.0.0.1:%d", w.Port)
	deadline := time.Now().Add(15 * time.Second)
	delay := 50 * time.Millisecond
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			conn.Close()
			w.WSEndpoint = fmt.Sprintf("ws://127.0.0.1:%d", w.Port)
			return nil, nil, nil
		}
		// Check if process died.
		select {
		case <-w.doneChan:
			return nil, nil, fmt.Errorf("lightpanda exited before becoming ready")
		default:
		}
		time.Sleep(delay)
		if delay < 500*time.Millisecond {
			delay *= 2
		}
	}

	_ = w.Process.Process.Kill()
	return nil, nil, fmt.Errorf("timeout waiting for lightpanda to become ready")
}

// FindPlaywrightBrowser auto-detects the Playwright browser executable path
// for the given browser type by checking common locations.
func FindPlaywrightBrowser(browserType string) (string, error) {
	var candidates []string

	switch browserType {
	case "camoufox":
		candidates = []string{
			"/opt/camoufox/camoufox-bin",
		}
	case "chromium":
		candidates = []string{
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
		}
		// Check Playwright's bundled chromium paths.
		pwPaths := playwrightBrowserPaths("chromium")
		candidates = append(candidates, pwPaths...)
	case "firefox":
		candidates = []string{
			"/usr/bin/firefox",
			"/usr/bin/firefox-esr",
		}
		// Check Playwright's bundled firefox paths.
		pwPaths := playwrightBrowserPaths("firefox")
		candidates = append(candidates, pwPaths...)
	case "lightpanda":
		candidates = []string{
			"/usr/local/bin/lightpanda",
			"/usr/bin/lightpanda",
		}
	default:
		return "", fmt.Errorf("unknown browser type: %s", browserType)
	}

	for _, p := range candidates {
		if fileExists(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no %s browser executable found", browserType)
}

// playwrightBrowserPaths returns common Playwright-installed browser paths.
func playwrightBrowserPaths(browserType string) []string {
	home, _ := os.UserHomeDir()
	cacheDir := filepath.Join(home, ".cache", "ms-playwright")

	var paths []string

	// Scan the cache directory for browser version directories.
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		switch browserType {
		case "chromium":
			if strings.HasPrefix(name, "chromium") {
				paths = append(paths, filepath.Join(cacheDir, name, "chrome-linux", "chrome"))
			}
		case "firefox":
			if strings.HasPrefix(name, "firefox") {
				paths = append(paths, filepath.Join(cacheDir, name, "firefox", "firefox"))
			}
		}
	}

	return paths
}

// Stop kills the browser subprocess and cleans up its temp profile directory.
func (w *Worker) Stop() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	w.mu.Unlock()

	if w.Process != nil && w.Process.Process != nil {
		slog.Info("worker stopping", "port", w.Port)
		_ = w.Process.Process.Kill()
		// Wait for the monitor goroutine (started in Start) to reap the
		// process and close doneChan. This avoids a double-Wait race.
		if w.doneChan != nil {
			<-w.doneChan
		}
	}

	// Stop the per-worker Xvfb.
	if w.xvfbProc != nil {
		_ = w.xvfbProc.Kill()
		w.xvfbProc = nil
	}

	// Clean up the per-worker download directory.
	if w.DownloadDir != "" {
		os.RemoveAll(w.DownloadDir)
	}
}

// Done returns a channel that's closed when the worker is stopped.
func (w *Worker) Done() <-chan struct{} {
	return w.doneChan
}

// extractBrowserPID parses the browser PID from launchServer.js output.
// Expected format: "Browser PID: 12345"
func extractBrowserPID(line string) int {
	clean := stripAnsi(line)
	prefix := "Browser PID:"
	idx := strings.Index(clean, prefix)
	if idx == -1 {
		return 0
	}
	pidStr := strings.TrimSpace(clean[idx+len(prefix):])
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		return 0
	}
	return pid
}

// extractWSEndpoint parses the WS endpoint from launchServer.js output.
// Expected format: "Websocket endpoint: ws://127.0.0.1:PORT/GUID"
func extractWSEndpoint(line string) string {
	// Strip ANSI color codes.
	clean := stripAnsi(line)
	prefix := "Websocket endpoint:"
	idx := strings.Index(clean, prefix)
	if idx == -1 {
		return ""
	}
	ws := strings.TrimSpace(clean[idx+len(prefix):])
	if strings.HasPrefix(ws, "ws://") {
		return ws
	}
	return ""
}

// replaceOrAppendEnv sets a key=value pair in an env slice, replacing any
// existing entry with the same key prefix.
func replaceOrAppendEnv(env []string, key, entry string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = entry
			return env
		}
	}
	return append(env, entry)
}

// stripAnsi removes ANSI escape codes from a string.
func stripAnsi(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			// Skip until we find the terminating letter.
			j := i + 2
			for j < len(s) && !((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= 'a' && s[j] <= 'z')) {
				j++
			}
			if j < len(s) {
				j++ // Skip the terminating letter.
			}
			i = j
		} else {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}
