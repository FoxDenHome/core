package gui

// Popup placement next to the tray icon (from foxcast/internal/gui).

// Layer-shell anchor bits (zwlr_layer_surface_v1.anchor).
const (
	anchorTop    = 1
	anchorBottom = 2
	anchorLeft   = 4
	anchorRight  = 8
)

// rect is a screen-space rectangle.
type rect struct{ x, y, w, h int }

// placement positions the popup: as layer-shell anchors and left/top
// margins relative to the screen, and as a global position for window
// systems that allow placing windows directly.
type placement struct {
	anchors   int
	left, top int
	x, y      int
}

// popupPlacement places a w×h popup opened by a click at (cx, cy) on a
// screen whose usable area is screen. Like a Plasma applet popup, it hugs
// the screen edge nearest the click (where the panel is), centred on the
// click along that edge and kept on screen.
func popupPlacement(cx, cy int, screen rect, w, h int) placement {
	clamp := func(v, lo, hi int) int {
		if v > hi {
			v = hi
		}
		if v < lo {
			v = lo
		}
		return v
	}
	cx = clamp(cx, screen.x, screen.x+screen.w)
	cy = clamp(cy, screen.y, screen.y+screen.h)
	toLeft, toRight := cx-screen.x, screen.x+screen.w-cx
	toTop, toBottom := cy-screen.y, screen.y+screen.h-cy
	along := clamp(cx-screen.x-w/2, 0, max(screen.w-w, 0))
	across := clamp(cy-screen.y-h/2, 0, max(screen.h-h, 0))

	var p placement
	switch min(toLeft, toRight, toTop, toBottom) {
	case toBottom:
		p = placement{anchors: anchorBottom | anchorLeft, left: along}
		p.x, p.y = screen.x+along, screen.y+screen.h-h
	case toTop:
		p = placement{anchors: anchorTop | anchorLeft, left: along}
		p.x, p.y = screen.x+along, screen.y
	case toLeft:
		p = placement{anchors: anchorLeft | anchorTop, top: across}
		p.x, p.y = screen.x, screen.y+across
	default:
		p = placement{anchors: anchorRight | anchorTop, top: across}
		p.x, p.y = screen.x+screen.w-w, screen.y+across
	}
	return p
}
