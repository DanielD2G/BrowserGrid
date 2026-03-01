package fingerprint

import (
	"fmt"
	"strings"
)

// BuildPlaywrightOptions converts a Camoufox-style fingerprint config map
// into Playwright-compatible context options and JavaScript init scripts.
func BuildPlaywrightOptions(fpConfig map[string]any) (contextOptions map[string]any, initScripts []string) {
	contextOptions = make(map[string]any)

	// User agent
	if ua, ok := getString(fpConfig, "navigator.userAgent"); ok {
		contextOptions["user_agent"] = ua
	}

	// Viewport: prefer innerWidth/innerHeight, fallback to screen dimensions.
	// Skip zero values (fpservice may return 0 for inner dimensions).
	vw, hasVW := getNumber(fpConfig, "window.innerWidth")
	vh, hasVH := getNumber(fpConfig, "window.innerHeight")
	if !hasVW || vw <= 0 {
		vw, hasVW = getNumber(fpConfig, "screen.width")
	}
	if !hasVH || vh <= 0 {
		vh, hasVH = getNumber(fpConfig, "screen.height")
	}
	if hasVW && hasVH && vw > 0 && vh > 0 {
		contextOptions["viewport"] = map[string]any{
			"width":  int(vw),
			"height": int(vh),
		}
	}

	// Locale
	if locale, ok := getString(fpConfig, "navigator.language"); ok {
		contextOptions["locale"] = locale
	}

	// Timezone
	if tz, ok := getString(fpConfig, "timezone"); ok {
		contextOptions["timezone_id"] = tz
	}

	// Geolocation
	lat, hasLat := getNumber(fpConfig, "geoip.latitude")
	lng, hasLng := getNumber(fpConfig, "geoip.longitude")
	if hasLat && hasLng {
		contextOptions["geolocation"] = map[string]any{
			"latitude":  lat,
			"longitude": lng,
		}
	}

	// Build a consolidated init script for property overrides
	script := buildInitScript(fpConfig)
	if script != "" {
		initScripts = []string{script}
	}

	return contextOptions, initScripts
}

// buildInitScript generates a single JavaScript init script that overrides
// navigator, screen, and window properties using Object.defineProperty.
func buildInitScript(fpConfig map[string]any) string {
	var lines []string

	// Navigator property overrides
	navProps := []string{
		"hardwareConcurrency", "platform", "oscpu", "appVersion",
		"doNotTrack", "maxTouchPoints", "globalPrivacyControl",
	}
	for _, prop := range navProps {
		key := "navigator." + prop
		if val, ok := fpConfig[key]; ok {
			lines = append(lines, defineProperty("navigator", prop, val))
		}
	}

	// Screen property overrides
	screenProps := []string{
		"availWidth", "availHeight", "colorDepth", "pixelDepth",
		"availLeft", "availTop",
	}
	for _, prop := range screenProps {
		key := "screen." + prop
		if val, ok := fpConfig[key]; ok {
			lines = append(lines, defineProperty("screen", prop, val))
		}
	}

	// Window property overrides
	windowProps := []string{
		"outerWidth", "outerHeight", "screenX", "screenY",
	}
	for _, prop := range windowProps {
		key := "window." + prop
		if val, ok := fpConfig[key]; ok {
			lines = append(lines, defineProperty("window", prop, val))
		}
	}

	if len(lines) == 0 {
		return ""
	}

	return strings.Join(lines, "\n")
}

// defineProperty returns a JS Object.defineProperty statement for the given
// object, property name, and value.
func defineProperty(obj, prop string, val any) string {
	return fmt.Sprintf("Object.defineProperty(%s, '%s', {get: () => %s});", obj, prop, jsLiteral(val))
}

// jsLiteral converts a Go value to its JavaScript literal representation.
func jsLiteral(val any) string {
	switch v := val.(type) {
	case string:
		return fmt.Sprintf("'%s'", strings.ReplaceAll(v, "'", "\\'"))
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v))
		}
		return fmt.Sprintf("%g", v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case nil:
		return "null"
	default:
		return fmt.Sprintf("'%v'", v)
	}
}

// getString safely extracts a string value from the config map.
func getString(m map[string]any, key string) (string, bool) {
	val, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := val.(string)
	return s, ok
}

// getNumber safely extracts a numeric value from the config map.
// JSON numbers are decoded as float64 in Go.
func getNumber(m map[string]any, key string) (float64, bool) {
	val, ok := m[key]
	if !ok {
		return 0, false
	}
	switch v := val.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}
