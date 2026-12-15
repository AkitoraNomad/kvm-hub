package layout

import (
	"image"
	"image/color"
	"testing"
)

func make1080pScene() (*image.Gray, Scene) {
	g := image.NewGray(image.Rect(0, 0, 1920, 1080))
	fill(g, image.Rect(0, 0, 1920, 1040), 240)
	fill(g, image.Rect(0, 1040, 1920, 1080), 30)
	// Active window: floating PowerShell on top of maximized background window.
	win := image.Rect(200, 120, 1400, 960)
	fill(g, win, 10)
	fill(g, image.Rect(200, 120, 1400, 152), 90)
	z0, z1 := 0, 1
	actT, actF := true, false
	scene := Scene{
		Taskbar: image.Rect(0, 1040, 1920, 1080),
		Windows: []Candidate{
			{
				App:     "Windows PowerShell",
				Bounds:  win,
				Title:   image.Rect(200, 120, 1400, 152),
				Content: image.Rect(201, 152, 1383, 959),
				ZIndex:  &z0,
				Active:  &actT,
				Dense:   true,
			},
			{
				App:       "Google Chrome",
				Bounds:    image.Rect(0, 0, 1920, 1040),
				Title:     image.Rect(0, 0, 1920, 34),
				Maximized: true,
				ZIndex:    &z1,
				Active:    &actF,
			},
		},
	}
	return g, scene
}

func cloneGray(src *image.Gray) *image.Gray {
	dst := image.NewGray(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func TestLayoutGateSignals(t *testing.T) {
	base, scene := make1080pScene()
	active := base.Bounds()

	// 1. Identical copy -> stable.
	curr := cloneGray(base)
	if ok, reason := Stable(base, curr, active, scene); !ok || reason != StableScene {
		t.Fatalf("expected stable on identical copy, got %v %s", ok, reason)
	}

	// 2. Content typing / terminal output + taskbar clock tick -> stable!
	curr = cloneGray(base)
	fill(curr, image.Rect(210, 200, 900, 240), 220)   // terminal text lines inside Content
	fill(curr, image.Rect(1840, 1045, 1910, 1075), 200) // taskbar clock changed
	if ok, reason := Stable(base, curr, active, scene); !ok || reason != StableScene {
		t.Fatalf("expected stable on content + clock change, got %v %s", ok, reason)
	}

	// 3. Taskbar application highlight switch -> invalidated!
	curr = cloneGray(base)
	fill(curr, image.Rect(260, 1074, 308, 1079), 220)
	if ok, reason := Stable(base, curr, active, scene); ok || reason != ReasonTaskbar {
		t.Fatalf("expected taskbar invalidation, got %v %s", ok, reason)
	}

	// 4. Title bar change (e.g., focus loss or maximized switch) -> invalidated!
	curr = cloneGray(base)
	fill(curr, image.Rect(220, 130, 400, 145), 250)
	if ok, reason := Stable(base, curr, active, scene); ok || reason != ReasonTitleBar {
		t.Fatalf("expected titleBar invalidation, got %v %s", ok, reason)
	}

	// 5. Window moved/resized (border strip changed) -> invalidated!
	curr = cloneGray(base)
	fill(curr, image.Rect(199, 300, 202, 500), 200)
	if ok, reason := Stable(base, curr, active, scene); ok || reason != ReasonBorder {
		t.Fatalf("expected border invalidation, got %v %s", ok, reason)
	}

	// 6. New popup strictly inside Content (closed rectangular frame) -> invalidated!
	curr = cloneGray(base)
	fill(curr, image.Rect(500, 350, 960, 620), 235)
	if ok, reason := Stable(base, curr, active, scene); ok || reason != ReasonPopupBox {
		t.Fatalf("expected in-content popup invalidation, got %v %s", ok, reason)
	}

	// 7. New popup with close glyph X inside Content (even without strong bottom border) -> invalidated!
	curr = cloneGray(base)
	fill(curr, image.Rect(520, 340, 820, 500), 10)
	// Draw a 10x10 diagonal X close glyph near top-right of diff box + light change on left.
	fill(curr, image.Rect(520, 340, 524, 500), 40)
	gx, gy := 800, 356
	for d := -5; d < 5; d++ {
		curr.SetGray(gx+d, gy+d, color.Gray{240})
		curr.SetGray(gx-1-d, gy+d, color.Gray{240})
	}
	if ok, reason := Stable(base, curr, active, scene); ok || reason != ReasonPopupIcon {
		t.Fatalf("expected popup close glyph invalidation, got %v %s", ok, reason)
	}

	// 8. Modal backdrop dim on light content -> invalidated!
	lightBase := image.NewGray(image.Rect(0, 0, 1920, 1080))
	fill(lightBase, image.Rect(0, 0, 1920, 1040), 230)
	fill(lightBase, image.Rect(0, 0, 1920, 32), 60)
	fill(lightBase, image.Rect(0, 1040, 1920, 1080), 30)
	lightScene := Scene{
		Taskbar: image.Rect(0, 1040, 1920, 1080),
		Windows: []Candidate{{
			App:       "IntelliJ IDEA",
			Bounds:    image.Rect(0, 0, 1920, 1040),
			Title:     image.Rect(0, 0, 1920, 32),
			Content:   image.Rect(0, 32, 1920, 1040),
			Maximized: true,
		}},
	}
	dimmed := cloneGray(lightBase)
	fill(dimmed, image.Rect(0, 32, 1920, 1040), 140)
	if ok, reason := Stable(lightBase, dimmed, active, lightScene); ok || reason != ReasonPopupDim {
		t.Fatalf("expected modal dim invalidation, got %v %s", ok, reason)
	}
}

func TestRefineSceneAndSemanticDescribe(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 1920, 1080))
	fill(g, image.Rect(0, 0, 1920, 1040), 230)
	fill(g, image.Rect(0, 1040, 1920, 1080), 25)
	// Show desktop divider on right edge of taskbar.
	fill(g, image.Rect(1914, 1040, 1915, 1080), 200)
	// Floating dark window at [300, 150, 1300, 900] with 1px frame, 32px titlebar and right scrollbar.
	win := image.Rect(300, 150, 1300, 900)
	fill(g, win, 100)
	fill(g, win.Inset(1), 12)
	fill(g, image.Rect(300, 150, 1300, 182), 95)
	fill(g, image.Rect(1282, 182, 1299, 899), 220)

	z0, z1 := 0, 1
	actT, actF := true, false
	raw := Scene{
		Windows: []Candidate{
			{App: "Windows PowerShell", Bounds: image.Rect(312, 141, 1290, 912), ZIndex: &z0, Active: &actT},
			{App: "Google Chrome", Bounds: image.Rect(0, 0, 1920, 1040), Maximized: true, ZIndex: &z1, Active: &actF},
		},
	}
	refined := RefineScene(g, g.Bounds(), raw)
	if refined.Taskbar != image.Rect(0, 1040, 1920, 1080) {
		t.Fatalf("unexpected taskbar: %v", refined.Taskbar)
	}
	if len(refined.Windows) != 2 {
		t.Fatalf("expected 2 windows, got %d", len(refined.Windows))
	}
	ps := refined.Windows[0]
	if ps.Bounds != win {
		t.Fatalf("expected refined bounds %v, got %v", win, ps.Bounds)
	}
	if ps.Title != image.Rect(300, 150, 1300, 182) {
		t.Fatalf("unexpected title: %v", ps.Title)
	}
	if ps.Content != image.Rect(301, 182, 1282, 899) || !ps.Dense {
		t.Fatalf("unexpected content/dense: %v %v", ps.Content, ps.Dense)
	}
	d := refined.Describe(g.Bounds().Size(), "r1", []string{"Windows PowerShell", ""})
	if d.Windows[0].App != "Windows PowerShell" || d.Windows[0].Active == nil || !*d.Windows[0].Active {
		t.Fatalf("missing semantic fields: %+v", d.Windows[0])
	}
	if d.Windows[0].Index == nil || *d.Windows[0].Index != 0 || d.Windows[1].Index == nil || *d.Windows[1].Index != 1 {
		t.Fatalf("unexpected z-order indices: %+v", d.Windows)
	}
	if d.Windows[1].Visibility != "partial" {
		t.Fatalf("expected background window partial, got %+v", d.Windows[1])
	}
}

func BenchmarkStable1080p_Identical(b *testing.B) {
	base, scene := make1080pScene()
	curr := cloneGray(base)
	active := base.Bounds()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := Stable(base, curr, active, scene); !ok {
			b.Fatal("expected stable")
		}
	}
}

func BenchmarkStable1080p_ContentScroll(b *testing.B) {
	base, scene := make1080pScene()
	curr := cloneGray(base)
	// Simulate 40 lines of terminal output changing inside Content + clock tick.
	for y := 170; y < 900; y += 18 {
		fill(curr, image.Rect(210, y, 1200, y+10), 210)
	}
	fill(curr, image.Rect(1840, 1045, 1910, 1075), 200)
	active := base.Bounds()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := Stable(base, curr, active, scene); !ok {
			b.Fatal("expected stable on content scroll")
		}
	}
}
