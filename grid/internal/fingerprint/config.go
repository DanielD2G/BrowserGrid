package fingerprint

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const (
	// chunkSizeLinux is the max env var size on Linux/macOS.
	chunkSizeLinux = 32767
	// chunkSizeWindows is the max env var size on Windows.
	chunkSizeWindows = 2047
)

// BuildEnvVars takes a Camoufox config map and produces the CAMOU_CONFIG_*
// environment variable chunks that the C++ MaskConfig.hpp expects.
func BuildEnvVars(config map[string]any, userAgentOS string) (map[string]string, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}

	chunkSize := chunkSizeLinux
	if runtime.GOOS == "windows" {
		chunkSize = chunkSizeWindows
	}

	configStr := string(data)
	envVars := make(map[string]string)

	for i := 0; i < len(configStr); i += chunkSize {
		end := i + chunkSize
		if end > len(configStr) {
			end = len(configStr)
		}
		chunk := configStr[i:end]
		envName := fmt.Sprintf("CAMOU_CONFIG_%d", (i/chunkSize)+1)
		envVars[envName] = chunk
	}

	// Set FONTCONFIG_PATH on Linux for font configuration.
	if runtime.GOOS == "linux" {
		fontconfigPath := getFontconfigPath(userAgentOS)
		if fontconfigPath != "" {
			envVars["FONTCONFIG_PATH"] = fontconfigPath
		}
	}

	return envVars, nil
}

// getFontconfigPath returns the fontconfig path for the given target OS.
// This should point to the bundled fontconfig directory.
func getFontconfigPath(userAgentOS string) string {
	// In Docker, the browser is at /opt/camoufox/
	browserPath := os.Getenv("CAMOUFOX_PATH")
	if browserPath == "" {
		browserPath = "/opt/camoufox/camoufox-bin"
	}
	baseDir := filepath.Dir(browserPath)
	return filepath.Join(baseDir, "fontconfig", userAgentOS)
}

// DetermineTargetOS determines the target OS from a user agent string.
// Returns "win", "mac", or "lin".
func DetermineTargetOS(userAgent string) string {
	if userAgent == "" {
		switch runtime.GOOS {
		case "darwin":
			return "mac"
		case "windows":
			return "win"
		default:
			return "lin"
		}
	}

	// Simple heuristic based on UA string content.
	for i := 0; i < len(userAgent)-3; i++ {
		sub := userAgent[i : i+3]
		if sub == "Mac" {
			return "mac"
		}
		if sub == "Win" {
			return "win"
		}
	}
	return "lin"
}
