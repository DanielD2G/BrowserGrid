package screencast

// InputEvent represents a mouse, keyboard, or navigation event from the dashboard.
// Coordinates are relative (0-1) to the viewport.
type InputEvent struct {
	Type      string  `json:"type"`                // mousemove, mousedown, mouseup, click, dblclick, wheel, keydown, keyup, navigate, goBack, goForward, reload
	X         float64 `json:"x,omitempty"`          // 0-1 relative x
	Y         float64 `json:"y,omitempty"`          // 0-1 relative y
	Button    int     `json:"button,omitempty"`      // 0=left, 1=middle, 2=right
	DeltaX    float64 `json:"deltaX,omitempty"`      // scroll delta
	DeltaY    float64 `json:"deltaY,omitempty"`      // scroll delta
	Key       string  `json:"key,omitempty"`         // key value ("a", "Enter", "Backspace")
	Code      string  `json:"code,omitempty"`        // physical key code ("KeyA", "Enter")
	Modifiers int     `json:"modifiers,omitempty"`   // bitmask: 1=Alt, 2=Ctrl, 4=Meta, 8=Shift
	URL       string  `json:"url,omitempty"`         // URL for navigate command
}

// viewportWidth/viewportHeight is the Xvfb display size used for coordinate mapping.
const (
	viewportWidth  = 1920
	viewportHeight = 1080
)

// cdpButton maps JS button codes to CDP button names.
func cdpButton(btn int) string {
	switch btn {
	case 0:
		return "left"
	case 1:
		return "middle"
	case 2:
		return "right"
	default:
		return "none"
	}
}

// xdotoolButton maps JS button codes to xdotool button numbers.
func xdotoolButton(btn int) string {
	switch btn {
	case 0:
		return "1"
	case 1:
		return "2"
	case 2:
		return "3"
	default:
		return "1"
	}
}
