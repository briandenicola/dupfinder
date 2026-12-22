package main

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/tiff"
)

// scene draws a made-up picture from overlapping soft blobs.
func scene(seed int64, w, h int) *image.RGBA {
	r := rand.New(rand.NewSource(seed))
	type blob struct {
		x, y, s float64
		c       [3]float64
	}
	var blobs []blob
	for range 25 {
		blobs = append(blobs, blob{r.Float64(), r.Float64(), 0.03 + r.Float64()*0.15,
			[3]float64{r.Float64()*400 - 200, r.Float64()*400 - 200, r.Float64()*400 - 200}})
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := [3]float64{120, 120, 120}
			for _, b := range blobs {
				dx, dy := float64(x)/float64(w)-b.x, float64(y)/float64(h)-b.y
				k := math.Exp(-(dx*dx + dy*dy) / (2 * b.s * b.s))
				for i := range c {
					c[i] += b.c[i] * k
				}
			}
			u := func(v float64) uint8 { return uint8(max(0, min(255, v))) }
			img.SetRGBA(x, y, color.RGBA{u(c[0]), u(c[1]), u(c[2]), 255})
		}
	}
	return img
}

func scale(img image.Image, w, h int) image.Image {
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(out, out.Bounds(), img, img.Bounds(), draw.Src, nil)
	return out
}

func encode(t *testing.T, enc func(*bytes.Buffer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := enc(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpg(t *testing.T, img image.Image, q int) []byte {
	return encode(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, img, &jpeg.Options{Quality: q}) })
}

func pngOf(t *testing.T, img image.Image) []byte {
	return encode(t, func(b *bytes.Buffer) error { return png.Encode(b, img) })
}

// withOrientation adds an EXIF orientation to a JPEG.
func withOrientation(data []byte, o byte) []byte {
	exif := append([]byte("Exif\x00\x00"), "MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00"...)
	exif = append(exif, o, 0, 0, 0, 0, 0, 0)
	seg := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, byte(len(exif) + 2)}, exif...)
	return append(seg, data[2:]...)
}

func scanSimilar(t *testing.T, dir string) (ScanResult, [][]string) {
	t.Helper()
	res, err := Scan(t.Context(), ScanOptions{Roots: []string{dir}, MinSize: 1, Similar: true, MinMatch: defaultMinMatch}, &Progress{})
	if err != nil {
		t.Fatal(err)
	}
	var names [][]string
	for _, g := range res.Groups {
		var set []string
		for _, f := range g.Files {
			set = append(set, filepath.Base(f.Path))
			t.Logf("%s%s", imageDetails(ScanOptions{Similar: true}, f), filepath.Base(f.Path))
		}
		names = append(names, set)
	}
	return res, names
}

func TestSimilarAcrossFormats(t *testing.T) {
	d := t.TempDir()
	img := scene(1, 600, 400)
	write(t, d, "original.png", pngOf(t, img), 0)
	write(t, d, "IMG_0001.jpg", jpg(t, img, 85), 0)
	write(t, d, "low quality.jpeg", jpg(t, img, 25), 0)
	write(t, d, "thumb.jpg", jpg(t, scale(img, 150, 100), 80), 0)
	write(t, d, "scan.TIFF", encode(t, func(b *bytes.Buffer) error { return tiff.Encode(b, img, nil) }), 0)
	write(t, d, "paint.bmp", encode(t, func(b *bytes.Buffer) error { return bmp.Encode(b, img) }), 0)
	write(t, d, "web.gif", encode(t, func(b *bytes.Buffer) error { return gif.Encode(b, img, nil) }), 0)
	for i := range int64(12) { // unrelated pictures of the same shape
		write(t, d, string(rune('a'+i))+"-other.jpg", jpg(t, scene(100+i, 300, 200), 85), 0)
	}
	res, got := scanSimilar(t, d)
	if len(got) != 1 || len(got[0]) != 7 || len(res.Errors) != 0 {
		t.Fatalf("got %v, errors %v", got, res.Errors)
	}
	if last := got[0][6]; last != "thumb.jpg" {
		t.Errorf("smallest image should come last, got %s", last)
	}
}

func TestSimilarRotatedByExif(t *testing.T) {
	img := scene(2, 300, 200)
	for o := byte(2); o <= 8; o++ {
		d := t.TempDir()
		w, h := 300, 200
		if o >= 5 {
			w, h = h, w
		}
		// Store the pixels so that applying the orientation restores img.
		stored := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range 200 {
			for x := range 300 {
				sx, sy := [9]int{2: 299 - x, 3: 299 - x, 4: x, 5: y, 6: y, 7: 199 - y, 8: 199 - y}[o],
					[9]int{2: y, 3: 199 - y, 4: 199 - y, 5: x, 6: 299 - x, 7: 299 - x, 8: x}[o]
				stored.Set(sx, sy, img.At(x, y))
			}
		}
		write(t, d, "camera.jpg", withOrientation(jpg(t, stored, 90), o), 0)
		write(t, d, "upright.png", pngOf(t, img), 0)
		if _, got := scanSimilar(t, d); len(got) != 1 {
			t.Errorf("orientation %d not matched", o)
		}
	}
}

func TestSimilarLeavesDifferentImagesAlone(t *testing.T) {
	d := t.TempDir()
	img := scene(3, 300, 200)
	write(t, d, "color.png", pngOf(t, img), 0)
	gray := image.NewGray(img.Bounds())
	draw.Draw(gray, gray.Bounds(), img, image.Point{}, draw.Src)
	write(t, d, "gray.png", pngOf(t, gray), 0)
	write(t, d, "stretched.png", pngOf(t, scale(img, 200, 200)), 0)
	for i, c := range []uint8{0, 128, 255} { // blank images carry nothing to compare
		blank := image.NewUniform(color.Gray{c})
		page := image.NewRGBA(image.Rect(0, 0, 300, 200))
		draw.Draw(page, page.Bounds(), blank, image.Point{}, draw.Src)
		write(t, d, string(rune('x'+i))+"-blank.png", pngOf(t, page), 0)
	}
	// Two pages of "text" with the same layout.
	for p := range int64(2) {
		r := rand.New(rand.NewSource(p))
		page := image.NewGray(image.Rect(0, 0, 300, 400))
		draw.Draw(page, page.Bounds(), image.White, image.Point{}, draw.Src)
		for y := 20; y < 380; y += 12 {
			for x := 20; x < 280; x += 6 {
				if r.Intn(5) > 0 {
					draw.Draw(page, image.Rect(x, y, x+2+r.Intn(3), y+4+r.Intn(4)), image.Black, image.Point{}, draw.Src)
				}
			}
		}
		write(t, d, string(rune('1'+p))+"-page.png", pngOf(t, page), 0)
	}
	if _, got := scanSimilar(t, d); len(got) != 0 {
		t.Errorf("wrongly matched %v", got)
	}
}

func TestSimilarSkipsWhatItCannotCompare(t *testing.T) {
	d := t.TempDir()
	img := scene(4, 60, 40)
	write(t, d, "still.png", pngOf(t, img), 0)
	pal := image.NewPaletted(img.Bounds(), []color.Color{color.Black, color.White, color.Gray{128}})
	draw.Draw(pal, pal.Bounds(), img, image.Point{}, draw.Src)
	write(t, d, "moving.gif", encode(t, func(b *bytes.Buffer) error {
		return gif.EncodeAll(b, &gif.GIF{Image: []*image.Paletted{pal, pal}, Delay: []int{1, 1}})
	}), 0)
	write(t, d, "damaged.jpg", jpg(t, img, 90)[:200], 0)
	write(t, d, "fake.png", []byte("not an image"), 0)
	write(t, d, "notes.txt", []byte("not an image"), 0)
	res, got := scanSimilar(t, d)
	if len(got) != 0 || len(res.Errors) != 3 {
		t.Errorf("got %v, errors %v", got, res.Errors)
	}
}

func TestSimilarKeepBest(t *testing.T) {
	d := t.TempDir()
	img := scene(5, 300, 200)
	small := write(t, d, "a.jpg", jpg(t, scale(img, 150, 100), 80), 0)
	best := write(t, d, "z.png", pngOf(t, img), 0)
	res, _ := scanSimilar(t, d)
	m := newModel(ScanOptions{Roots: []string{d}, Similar: true}, true)
	var opened string
	m.open = func(p string) error { opened = p; return nil }
	m.Update(scanDoneMsg{res: res})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 16})
	press(m, "tab", "v", "B")
	if opened != best {
		t.Errorf("opened %q", opened)
	}
	t.Log("\n" + m.View())
	confirmPurge(t, m)
	if exists(small) || !exists(best) || len(m.outcome.Errors) != 0 {
		t.Errorf("small exists: %v, best exists: %v, errors: %v", exists(small), exists(best), m.outcome.Errors)
	}
}

func TestViewOnlyOpensImages(t *testing.T) {
	d := t.TempDir()
	write(t, d, "a.exe", []byte("same"), 0)
	write(t, d, "b.exe", []byte("same"), 0)
	m := loaded(t, d)
	m.open = func(string) error { t.Error("opened a file"); return nil }
	press(m, "v", "tab", "v")
}

func TestSimilarHEIC(t *testing.T) {
	// Go cannot write HEIC, so borrow a sample from the decoder's own module.
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/gen2brain/heic").Output()
	if err != nil {
		t.Skip("needs the go command to find a sample")
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "testdata", "test8.heic"))
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := decodeImage(data)
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	write(t, d, "IMG_1.HEIC", data, 0)
	write(t, d, "export.jpg", jpg(t, scale(img, img.Bounds().Dx()/2, img.Bounds().Dy()/2), 80), 0)
	_, got := scanSimilar(t, d)
	if len(got) != 1 || !slices.Equal(got[0], []string{"IMG_1.HEIC", "export.jpg"}) {
		t.Errorf("got %v", got)
	}
}
