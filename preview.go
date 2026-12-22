package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"golang.org/x/image/draw"
)

const (
	thumbSize    = 480 // longest side of a preview kept in memory
	maxThumbs    = 24
	minPaneWidth = 100 // terminals narrower than this only show images in the compare view
)

type thumb struct {
	img *image.RGBA
	err error
}

type thumbMsg struct {
	path string
	thumb
}

// loadThumb reads an image and shrinks it, upright and over white.
func loadThumb(path string) (t thumb) {
	defer func() {
		if r := recover(); r != nil {
			t = thumb{err: errors.New("could not decode the image")}
		}
	}()
	data, err := os.ReadFile(path)
	if err != nil {
		return thumb{err: err}
	}
	src, orientation, err := decodeImage(data)
	if err != nil {
		return thumb{err: err}
	}
	b := src.Bounds()
	w, h := fit(b.Dx(), b.Dy(), thumbSize, thumbSize)
	small := onWhite(w, h)
	draw.BiLinear.Scale(small, small.Bounds(), src, b, draw.Over, nil)
	if orientation == 1 {
		return thumb{img: small}
	}
	uw, uh := w, h
	if orientation >= 5 {
		uw, uh = h, w
	}
	up := image.NewRGBA(image.Rect(0, 0, uw, uh))
	for y := range uh {
		for x := range uw {
			sx, sy := unrotate((float64(x)+0.5)/float64(uw), (float64(y)+0.5)/float64(uh), orientation)
			up.SetRGBA(x, y, small.RGBAAt(int(sx*float64(w)), int(sy*float64(h))))
		}
	}
	return thumb{img: up}
}

func onWhite(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	return img
}

// fit returns the largest size with the same shape that fits in maxW by maxH,
// without enlarging.
func fit(w, h, maxW, maxH int) (int, int) {
	s := min(1, float64(maxW)/float64(w), float64(maxH)/float64(h))
	return max(1, int(float64(w)*s+0.5)), max(1, int(float64(h)*s+0.5))
}

// drawImage renders an image centred in cols by rows. Each character cell shows
// two pixels, one above the other, as the two colours of a half block.
func drawImage(img *image.RGBA, cols, rows int, profile termenv.Profile) []string {
	w, h := fit(img.Bounds().Dx(), img.Bounds().Dy(), cols, rows*2)
	px := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.BiLinear.Scale(px, px.Bounds(), img, img.Bounds(), draw.Src, nil)

	used := (h + 1) / 2
	left := strings.Repeat(" ", (cols-w)/2)
	right := strings.Repeat(" ", cols-w-len(left))
	lines := make([]string, 0, rows)
	for range (rows - used) / 2 {
		lines = append(lines, strings.Repeat(" ", cols))
	}
	for y := 0; y < h; y += 2 {
		var b strings.Builder
		b.WriteString(left)
		last := ""
		for x := range w {
			seq := sgr(profile, px.RGBAAt(x, y), false)
			if y+1 < h {
				seq += ";" + sgr(profile, px.RGBAAt(x, y+1), true)
			}
			if seq != last {
				b.WriteString("\x1b[" + seq + "m")
				last = seq
			}
			b.WriteString("▀")
		}
		b.WriteString("\x1b[0m" + right)
		lines = append(lines, b.String())
	}
	for len(lines) < rows {
		lines = append(lines, strings.Repeat(" ", cols))
	}
	return lines
}

func sgr(profile termenv.Profile, c color.RGBA, background bool) string {
	if profile == termenv.TrueColor {
		layer := 38
		if background {
			layer = 48
		}
		return fmt.Sprintf("%d;2;%d;%d;%d", layer, c.R, c.G, c.B)
	}
	return profile.Color(fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)).Sequence(background)
}

// paneWidth is the width of the preview beside the lists, or 0 without one.
func (m *model) paneWidth() int {
	if !m.opts.Similar || m.width < minPaneWidth || len(m.scan.Groups) == 0 {
		return 0
	}
	return m.width * 2 / 5
}

// reference is the copy to compare the selected one with: one being kept if
// any are marked, otherwise the best.
func (m *model) reference() int {
	g := m.scan.Groups[m.group]
	if m.marked(g) > 0 {
		for i, f := range g.Files {
			if i != m.file && !m.marks[f.Path] {
				return i
			}
		}
	}
	if m.file == 0 {
		return 1
	}
	return 0
}

// loadPreview starts loading the next image that is on screen but not in
// memory. One loads at a time, so moving quickly does not start a pile of them.
func (m *model) loadPreview() tea.Cmd {
	if m.loading || m.screen != browsing || len(m.scan.Groups) == 0 || !m.compare && m.paneWidth() == 0 {
		return nil
	}
	files := m.scan.Groups[m.group].Files
	want := []string{files[m.file].Path}
	if m.compare {
		want = append(want, files[m.reference()].Path)
	}
	for _, p := range want {
		if _, ok := m.thumbs[p]; !ok {
			m.loading = true
			return func() tea.Msg { return thumbMsg{p, loadThumb(p)} }
		}
	}
	return nil
}

func (m *model) storeThumb(msg thumbMsg) {
	m.loading = false
	m.thumbs[msg.path] = msg.thumb
	m.thumbOrder = append(m.thumbOrder, msg.path)
	if len(m.thumbOrder) > maxThumbs {
		delete(m.thumbs, m.thumbOrder[0])
		m.thumbOrder = m.thumbOrder[1:]
	}
}

// viewImage fills cols by rows with a file's image and three lines about it.
func (m *model) viewImage(f File, cols, rows int) []string {
	state, style := "", lipgloss.NewStyle()
	if m.marks[f.Path] {
		state, style = "purge  ", purgeStyle
	} else if m.marked(m.scan.Groups[m.group]) > 0 {
		state, style = "keep  ", keepStyle
	}
	center := func(s string) string {
		return lipgloss.PlaceHorizontal(cols, lipgloss.Center, ansi.Truncate(s, cols, "…"))
	}

	area := max(1, rows-3)
	var lines []string
	t, ok := m.thumbs[f.Path]
	note := ""
	switch {
	case m.profile == termenv.Ascii:
		note = "This terminal has no color, so press v to view."
	case !ok:
		note = "Loading…"
	case t.err != nil:
		note = "Could not show this image: " + clean(t.err.Error())
	default:
		lines = drawImage(t.img, cols, area, m.profile)
	}
	if note != "" {
		for i := range area {
			if i == area/2 {
				lines = append(lines, center(dimStyle.Render(note)))
			} else {
				lines = append(lines, strings.Repeat(" ", cols))
			}
		}
	}
	return append(lines,
		center(style.Render(state+tail(clean(filepath.Base(f.Path)), cols-len(state)))),
		center(strings.Join(strings.Fields(imageDetails(m.opts, f)), " ")),
		center(dimStyle.Render(tail(clean(filepath.Dir(f.Path)), cols))))
}

// viewCompare shows the selected copy next to the reference, over the whole screen.
func (m *model) viewCompare(add func(string)) {
	g := m.scan.Groups[m.group]
	ref := m.reference()
	cols := max(1, (m.width-2)/2)
	rows := max(4, m.height-6)
	label := func(s string, i int, focused bool) string {
		n := *m
		n.width = cols
		return n.rule(fmt.Sprintf("%s · copy %d of %d", s, i+1, len(g.Files)), focused)
	}
	add(fmt.Sprintf("Comparing set %d of %d", m.group+1, len(m.scan.Groups)))
	add(label("Selected", m.file, true) + "  " + label("Compared with", ref, false))
	left, right := m.viewImage(g.Files[m.file], cols, rows), m.viewImage(g.Files[ref], cols, rows)
	for i := range left {
		add(left[i] + "  " + right[i])
	}
	add(m.statusLine())
	add(dimStyle.Render("↑/↓ copy · PgUp/PgDn set · enter keep selected, purge others · x mark · v open"))
	add(dimStyle.Render("b/n/o keep best/newest/oldest · u unmark · p purge · c back"))
}
