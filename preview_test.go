package main

import (
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// send delivers a message and then runs any image loading it starts.
func send(m *model, msg tea.Msg) {
	_, cmd := m.Update(msg)
	for cmd != nil {
		msg, ok := cmd().(thumbMsg)
		if !ok {
			return
		}
		_, cmd = m.Update(msg)
	}
}

func sendKey(m *model, k string) {
	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	switch k {
	case "down":
		msg = tea.KeyMsg{Type: tea.KeyDown}
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	}
	send(m, msg)
}

func similarModel(t *testing.T) *model {
	d := t.TempDir()
	img := scene(6, 600, 400)
	write(t, d, "photo.png", pngOf(t, img), 0)
	write(t, d, "photo small.jpg", jpg(t, scale(img, 300, 200), 40), 0)
	write(t, d, "photo tiny.jpg", jpg(t, scale(img, 90, 60), 40), 0)
	res, _ := scanSimilar(t, d)
	if len(res.Groups) != 1 || len(res.Groups[0].Files) != 3 {
		t.Fatalf("unexpected groups %v", res.Groups)
	}
	m := newModel(ScanOptions{Roots: []string{d}, Similar: true}, true)
	m.profile = termenv.TrueColor
	send(m, tea.WindowSizeMsg{Width: 130, Height: 36})
	send(m, scanDoneMsg{res: res})
	return m
}

func checkFits(t *testing.T, m *model) {
	t.Helper()
	lines := strings.Split(m.View(), "\n")
	if len(lines) > m.height {
		t.Errorf("%d lines on a screen of %d", len(lines), m.height)
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > m.width {
			t.Errorf("line is %d wide on a screen of %d: %q", w, m.width, ansi.Strip(l))
		}
	}
}

func TestPreviewFollowsSelection(t *testing.T) {
	m := similarModel(t)
	if len(m.thumbs) != 1 || !strings.Contains(m.View(), "▀") {
		t.Fatalf("no preview of the first image, %d loaded", len(m.thumbs))
	}
	sendKey(m, "enter")
	sendKey(m, "down")
	if len(m.thumbs) != 2 {
		t.Errorf("%d loaded after moving down", len(m.thumbs))
	}
	checkFits(t, m)

	send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	if strings.Contains(m.View(), "▀") {
		t.Error("a narrow terminal should have no preview pane")
	}
	checkFits(t, m)
}

func TestCompare(t *testing.T) {
	m := similarModel(t)
	sendKey(m, "c")
	if !m.compare || len(m.thumbs) != 2 {
		t.Fatalf("compare %v, %d loaded", m.compare, len(m.thumbs))
	}
	sendKey(m, "down") // copy 2, against the best
	if m.file != 1 || m.reference() != 0 {
		t.Errorf("selected %d, reference %d", m.file, m.reference())
	}
	sendKey(m, "enter") // keep copy 2, so others are compared with it
	sendKey(m, "down")
	if m.file != 2 || m.reference() != 1 {
		t.Errorf("selected %d, reference %d", m.file, m.reference())
	}
	for _, size := range [][2]int{{130, 36}, {80, 24}, {41, 12}} {
		send(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		checkFits(t, m)
	}
	m.profile = termenv.Ascii
	if strings.Contains(m.View(), "▀") {
		t.Error("drew an image without color")
	}
	sendKey(m, "c")
	if m.compare || m.screen != browsing {
		t.Error("c should go back to the lists")
	}
}

func TestThumbIsUpright(t *testing.T) {
	// Red top half once upright; orientation 6 stores that on the left.
	stored := image.NewRGBA(image.Rect(0, 0, 80, 40))
	for y := range 40 {
		for x := range 80 {
			c := color.RGBA{0, 0, 255, 255}
			if x < 40 {
				c = color.RGBA{255, 0, 0, 255}
			}
			stored.SetRGBA(x, y, c)
		}
	}
	p := write(t, t.TempDir(), "a.jpg", withOrientation(jpg(t, stored, 95), 6), 0)
	th := loadThumb(p)
	if th.err != nil {
		t.Fatal(th.err)
	}
	if b := th.img.Bounds(); b.Dx() != 40 || b.Dy() != 80 {
		t.Errorf("size %v", b)
	}
	if c := th.img.RGBAAt(20, 5); c.R < 200 || c.B > 60 {
		t.Errorf("top is %v, want red", c)
	}
	if th := loadThumb(filepath.Join(t.TempDir(), "missing.png")); th.err == nil {
		t.Error("no error for a missing file")
	}
}

func TestDrawImageColors(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 2))
	img.SetRGBA(0, 0, color.RGBA{255, 0, 0, 255})
	img.SetRGBA(0, 1, color.RGBA{0, 0, 255, 255})
	want := " \x1b[38;2;255;0;0;48;2;0;0;255m▀\x1b[0m "
	if got := drawImage(img, 3, 1, termenv.TrueColor); len(got) != 1 || got[0] != want {
		t.Errorf("got %q", got)
	}
	if got := drawImage(img, 3, 1, termenv.ANSI256)[0]; !strings.Contains(got, "38;5;") {
		t.Errorf("256 colors: got %q", got)
	}
}
