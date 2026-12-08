package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

func TestTooltipEndFrameDrawsDirectlyAfterOverlayPass(t *testing.T) {
	th := material.NewTheme()
	overlays := &overlayManager{}
	tooltips := newTooltipManager(overlays)

	var router input.Router
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	renderFrame := func(now time.Time) (drawn bool, deferredAdded int) {
		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Now:         now,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(400, 300)),
		}
		overlays.beginFrame(gtx)
		tooltips.beginFrame()
		tooltips.Wrap(gtx, "btn-1", "Helpful hint text", func(gtx layout.Context) layout.Dimensions {
			return layout.Dimensions{Size: image.Pt(100, 32)}
		})
		overlays.layoutOverlayPass(gtx)
		before := len(overlays.drawFuncs)
		tooltips.endFrame(gtx, th)
		after := len(overlays.drawFuncs)
		router.Frame(gtx.Ops)
		return tooltips.activeBefore, after - before
	}

	// Frame 1: register hit area.
	renderFrame(t0)

	// Hover inside the wrapped widget (Gio synthesizes pointer.Enter from pointer.Move).
	router.Queue(pointer.Event{
		Kind:     pointer.Move,
		Source:   pointer.Mouse,
		Position: f32.Pt(20, 16),
	})
	if drawn, _ := renderFrame(t0); drawn {
		t.Fatalf("tooltip should not draw before 1s hover delay")
	}
	if tooltips.hoveredID != "btn-1" {
		t.Fatalf("hoveredID = %q, want btn-1", tooltips.hoveredID)
	}
	if _, ok := router.WakeupTime(); !ok {
		t.Fatalf("expected invalidation wakeup scheduled for tooltip delay")
	}

	// Frame after 1s hover delay: tooltip must draw directly, not append to drawFuncs after overlay pass.
	drawn, deferredAdded := renderFrame(t0.Add(1100 * time.Millisecond))
	if !drawn {
		t.Fatalf("expected tooltip to draw after 1s hover delay")
	}
	if deferredAdded != 0 {
		t.Fatalf("endFrame deferred %d draw func(s) after layoutOverlayPass; they would be wiped next frame", deferredAdded)
	}
}

func TestSliderInvalidatesAndEmitsSameFrameReturnToInitial(t *testing.T) {
	th := material.NewTheme()

	t.Run("LayoutInt", func(t *testing.T) {
		var s uiSlider
		var router input.Router
		cur := 10
		var changes []int

		frame := func() {
			var ops op.Ops
			gtx := layout.Context{
				Ops:         &ops,
				Source:      router.Source(),
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(image.Pt(260, 24)),
			}
			s.LayoutInt(gtx, th, cur, 0, 100, "", unit.Dp(36), true, func(v int) {
				cur = v
				changes = append(changes, v)
			}, nil)
			router.Frame(gtx.Ops)
		}

		// Prime hit area.
		frame()

		// Track width is ~204px (260 minus pill+gap); padX=7, trackLen=~190 -> x=180 gives ~91, x=26 gives ~10.
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(180, 12)},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(26, 12)},
		)
		frame()

		if len(changes) != 2 {
			t.Fatalf("expected 2 onChange calls (A->B->A in same frame), got %v", changes)
		}
		if changes[0] <= 75 || changes[1] != 10 {
			t.Fatalf("unexpected onChange sequence %v (want [>75, 10])", changes)
		}
		if cur != 10 {
			t.Fatalf("cur = %d, want 10", cur)
		}
		if _, ok := router.WakeupTime(); !ok {
			t.Fatalf("expected uiSlider to invalidate after Press/Release")
		}
	})

	t.Run("LayoutFloat", func(t *testing.T) {
		var s uiSlider
		var router input.Router
		cur := 1.0
		var changes []float64

		frame := func() {
			var ops op.Ops
			gtx := layout.Context{
				Ops:         &ops,
				Source:      router.Source(),
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(image.Pt(260, 24)),
			}
			s.LayoutFloat(gtx, th, cur, 0.5, 10.0, 0.5, "1.0%", unit.Dp(44), true, func(v float64) {
				cur = v
				changes = append(changes, v)
			}, nil)
			router.Frame(gtx.Ops)
		}

		frame()
		// Press near max then release back at 1.0 in the same frame.
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(175, 12)},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(16, 12)},
		)
		frame()

		if len(changes) != 2 {
			t.Fatalf("expected 2 float onChange calls (A->B->A), got %v", changes)
		}
		if changes[0] < 7.0 || changes[1] != 1.0 {
			t.Fatalf("unexpected float onChange sequence %v (want [>=7.0, 1.0])", changes)
		}
		if cur != 1.0 {
			t.Fatalf("cur = %v, want 1.0", cur)
		}
		if _, ok := router.WakeupTime(); !ok {
			t.Fatalf("expected LayoutFloat slider to invalidate after Press/Release")
		}
	})
}

func TestDropdownSelectionUpdatesAndInvalidates(t *testing.T) {
	th := material.NewTheme()
	overlays := &overlayManager{}
	var dd uiDropdown
	var router input.Router

	opts := []uiSelectOption{
		{Value: "horizontal", Label: "Horizontal"},
		{Value: "overlay", Label: "Overlay"},
	}
	selected := "horizontal"

	frame := func() {
		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(300, 200)),
		}
		overlays.beginFrame(gtx)
		cg := gtx
		cg.Constraints.Min = image.Pt(160, 0)
		cg.Constraints.Max = image.Pt(180, 32)
		dd.Layout(cg, th, overlays, opts, selected, true, func(v string) {
			selected = v
		})
		overlays.layoutOverlayPass(gtx)
		router.Frame(gtx.Ops)
	}

	// Frame 1: register trigger button.
	frame()

	// Click trigger to open popup.
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(40, 14)},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(40, 14)},
	)
	frame()
	if !dd.open {
		t.Fatalf("expected dropdown to open on trigger click")
	}

	// Frame 3: popup is now laid out via overlays; click second option ("Overlay").
	// anchorPos is (0, triggerH), item 0 is ~[4..32], item 1 is ~[32..60].
	optY := dd.anchorPos.Y + 42
	optX := dd.anchorPos.X + 40
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(optX, optY)},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(optX, optY)},
	)
	frame()

	if selected != "overlay" {
		t.Fatalf("selected = %q, want overlay", selected)
	}
	if dd.open {
		t.Fatalf("expected dropdown to close after option selection")
	}
	if _, ok := router.WakeupTime(); !ok {
		t.Fatalf("expected uiDropdown to execute InvalidateCmd on option selection")
	}
}
