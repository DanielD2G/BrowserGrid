package screencast

import (
	"bytes"
	"fmt"
	"os/exec"
	"sync"
	"time"
)

// X11Capture takes periodic screenshots of the Xvfb root window via ImageMagick import.
// Each browser session runs in its own Xvfb display, so capturing the root window
// captures exactly that browser's output.
type X11Capture struct {
	display  string
	interval time.Duration
	onFrame  func([]byte)
	stopChan chan struct{}
	stopped  bool
	mu       sync.Mutex
}

// NewX11Capture creates a screenshot streamer that captures the root window at the given FPS.
// display is the X11 display string (e.g., ":10000").
func NewX11Capture(display string, fps float64, onFrame func([]byte)) *X11Capture {
	interval := time.Duration(float64(time.Second) / fps)
	if interval < 33*time.Millisecond {
		interval = 33 * time.Millisecond // cap at 30 FPS
	}

	xc := &X11Capture{
		display:  display,
		interval: interval,
		onFrame:  onFrame,
		stopChan: make(chan struct{}),
	}
	go xc.captureLoop()
	return xc
}

func (xc *X11Capture) captureLoop() {
	ticker := time.NewTicker(xc.interval)
	defer ticker.Stop()

	for {
		select {
		case <-xc.stopChan:
			return
		case <-ticker.C:
			data, err := xc.takeScreenshot()
			if err != nil {
				continue // skip frame on error
			}
			if xc.onFrame != nil {
				xc.onFrame(data)
			}
		}
	}
}

// takeScreenshot captures the root window as JPEG bytes using ImageMagick import.
func (xc *X11Capture) takeScreenshot() ([]byte, error) {
	cmd := exec.Command("import", "-window", "root", "-quality", "50", "jpeg:-")
	cmd.Env = append(cmd.Environ(), "DISPLAY="+xc.display)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("import: %s: %w", stderr.String(), err)
	}
	return stdout.Bytes(), nil
}

// DispatchInput sends a mouse or keyboard event via xdotool.
func (xc *X11Capture) DispatchInput(ev InputEvent) {
	x := int(ev.X * viewportWidth)
	y := int(ev.Y * viewportHeight)
	env := []string{"DISPLAY=" + xc.display}

	switch ev.Type {
	case "mousemove":
		cmd := exec.Command("xdotool", "mousemove", "--", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	case "mousedown":
		cmd := exec.Command("xdotool", "mousemove", "--", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
		cmd = exec.Command("xdotool", "mousedown", xdotoolButton(ev.Button))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	case "mouseup":
		cmd := exec.Command("xdotool", "mouseup", xdotoolButton(ev.Button))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	case "click":
		cmd := exec.Command("xdotool", "mousemove", "--", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
		cmd = exec.Command("xdotool", "click", xdotoolButton(ev.Button))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	case "dblclick":
		cmd := exec.Command("xdotool", "mousemove", "--", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
		cmd = exec.Command("xdotool", "click", "--repeat", "2", xdotoolButton(ev.Button))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	case "wheel":
		btn := "5" // scroll down
		dy := ev.DeltaY
		if dy < 0 {
			btn = "4" // scroll up
			dy = -dy
		}
		clicks := int(dy / 40)
		if clicks == 0 {
			clicks = 1
		}
		if clicks > 5 {
			clicks = 5 // cap to prevent runaway scrolling
		}
		cmd := exec.Command("xdotool", "mousemove", "--", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y))
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
		cmd = exec.Command("xdotool", "click", "--repeat", fmt.Sprintf("%d", clicks), btn)
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	case "keydown", "keyup":
		xkey := mapKeyToXdotool(ev.Key)
		if xkey == "" {
			return
		}
		action := "keydown"
		if ev.Type == "keyup" {
			action = "keyup"
		}
		cmd := exec.Command("xdotool", action, xkey)
		cmd.Env = append(cmd.Environ(), env...)
		_ = cmd.Run()
	}
}

// mapKeyToXdotool converts a JS key name to an xdotool key name.
func mapKeyToXdotool(jsKey string) string {
	// Single printable characters map directly.
	if len(jsKey) == 1 {
		return jsKey
	}
	m := map[string]string{
		"Enter": "Return", "Backspace": "BackSpace", "Tab": "Tab",
		"Escape": "Escape", "Delete": "Delete", "Insert": "Insert",
		"Home": "Home", "End": "End", "PageUp": "Prior", "PageDown": "Next",
		"ArrowUp": "Up", "ArrowDown": "Down", "ArrowLeft": "Left", "ArrowRight": "Right",
		"Shift": "Shift_L", "Control": "Control_L", "Alt": "Alt_L", "Meta": "Super_L",
		"F1": "F1", "F2": "F2", "F3": "F3", "F4": "F4", "F5": "F5", "F6": "F6",
		"F7": "F7", "F8": "F8", "F9": "F9", "F10": "F10", "F11": "F11", "F12": "F12",
		" ": "space",
	}
	if v, ok := m[jsKey]; ok {
		return v
	}
	return ""
}

// Navigate loads a URL using Ctrl+L, typing the URL, and pressing Enter.
func (xc *X11Capture) Navigate(url string) {
	env := []string{"DISPLAY=" + xc.display}
	// Ctrl+L to focus address bar
	cmd := exec.Command("xdotool", "key", "ctrl+l")
	cmd.Env = append(cmd.Environ(), env...)
	_ = cmd.Run()
	time.Sleep(100 * time.Millisecond)
	// Clear and type URL
	cmd = exec.Command("xdotool", "key", "ctrl+a")
	cmd.Env = append(cmd.Environ(), env...)
	_ = cmd.Run()
	cmd = exec.Command("xdotool", "type", "--clearmodifiers", "--delay", "0", url)
	cmd.Env = append(cmd.Environ(), env...)
	_ = cmd.Run()
	time.Sleep(50 * time.Millisecond)
	cmd = exec.Command("xdotool", "key", "Return")
	cmd.Env = append(cmd.Environ(), env...)
	_ = cmd.Run()
}

// GoBack navigates back via Alt+Left.
func (xc *X11Capture) GoBack() {
	cmd := exec.Command("xdotool", "key", "alt+Left")
	cmd.Env = append(cmd.Environ(), "DISPLAY="+xc.display)
	_ = cmd.Run()
}

// GoForward navigates forward via Alt+Right.
func (xc *X11Capture) GoForward() {
	cmd := exec.Command("xdotool", "key", "alt+Right")
	cmd.Env = append(cmd.Environ(), "DISPLAY="+xc.display)
	_ = cmd.Run()
}

// Reload reloads the page via F5.
func (xc *X11Capture) Reload() {
	cmd := exec.Command("xdotool", "key", "F5")
	cmd.Env = append(cmd.Environ(), "DISPLAY="+xc.display)
	_ = cmd.Run()
}

// Stop terminates the capture loop.
func (xc *X11Capture) Stop() {
	xc.mu.Lock()
	defer xc.mu.Unlock()
	if xc.stopped {
		return
	}
	xc.stopped = true
	close(xc.stopChan)
}
