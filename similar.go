package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/gen2brain/heic"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	graySize  = 64 // side of the grayscale thumbnail that gets compared
	colorSize = 8  // side of the coarse colour thumbnail

	maxPixels    = 200_000_000
	maxImageFile = 512 << 20

	maxHashDistance  = 14   // of 64 bits; only rules out clearly different pictures
	maxAspectDiff    = 0.02 // relative
	maxColorDiff     = 20.0 // mean difference per channel, of 255
	minContrast      = 2.0  // standard deviation below which a picture is blank
	defaultMinMatch  = 97.0
	similarityCaveat = "Similar images may not be identical. View them first if you are unsure."
)

var imageExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".jpe": true, ".jfif": true, ".png": true, ".gif": true, ".webp": true,
	".bmp": true, ".tif": true, ".tiff": true, ".heic": true, ".heif": true,
}

func init() { heic.ForceWasmMode = true } // do not depend on libraries installed on the system

func isImage(name string) bool { return imageExts[strings.ToLower(filepath.Ext(name))] }

// picture is what is remembered about a decoded image.
type picture struct {
	file  File
	hash  uint64 // perceptual hash
	gray  [graySize * graySize]uint8
	mean  float64
	dev   float64 // standard deviation
	color [colorSize * colorSize * 3]uint8
}

// similarGroups finds images that look the same whatever their format, size or
// compression. Every image in a group matches its first and best one.
func similarGroups(ctx context.Context, files []File, minMatch float64, p *Progress, res *ScanResult) []Group {
	p.ToHash.Store(int64(len(files)))
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		pics []*picture
		jobs = make(chan File)
	)
	// Decoded photos are large, so fewer run at once than when hashing.
	for range min(runtime.NumCPU(), 4) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				pic, err := loadPicture(ctx, f, p)
				mu.Lock()
				if err == nil {
					pics = append(pics, pic)
				} else if ctx.Err() == nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", f.Path, err))
				}
				mu.Unlock()
				p.Compared.Add(1)
			}
		}()
	}
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		jobs <- f
	}
	close(jobs)
	wg.Wait()

	// Best first: most pixels, then the largest file.
	slices.SortFunc(pics, func(a, b *picture) int {
		if d := b.file.Width*b.file.Height - a.file.Width*a.file.Height; d != 0 {
			return d
		}
		if a.file.Size != b.file.Size {
			return int(max(-1, min(1, b.file.Size-a.file.Size)))
		}
		return strings.Compare(a.file.Path, b.file.Path)
	})

	// Members are compared with the best image only. Chaining matches would let
	// a slowly changing series of photos merge into one group.
	var groups []Group
	used := make([]bool, len(pics))
	for i, best := range pics {
		if used[i] {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		best.file.Match = 100
		g := Group{Files: []File{best.file}}
		for j := i + 1; j < len(pics); j++ {
			if used[j] {
				continue
			}
			if m := match(best, pics[j]); m >= minMatch {
				used[j] = true
				pics[j].file.Match = m
				g.Files = append(g.Files, pics[j].file)
			}
		}
		if len(g.Files) > 1 {
			groups = append(groups, g)
		}
	}
	return groups
}

// match scores how alike two pictures are, from 0 to 100.
func match(a, b *picture) float64 {
	if a.file.Hash == b.file.Hash {
		return 100
	}
	if bits.OnesCount64(a.hash^b.hash) > maxHashDistance || a.dev < minContrast || b.dev < minContrast {
		return 0
	}
	ra := float64(a.file.Width) / float64(a.file.Height)
	rb := float64(b.file.Width) / float64(b.file.Height)
	if math.Abs(ra/rb-1) > maxAspectDiff {
		return 0
	}
	var diff float64
	for i := range a.color {
		diff += math.Abs(float64(a.color[i]) - float64(b.color[i]))
	}
	if diff/float64(len(a.color)) > maxColorDiff {
		return 0 // such as a black and white version
	}
	// Correlation ignores small brightness shifts between encoders.
	var sum float64
	for i := range a.gray {
		sum += (float64(a.gray[i]) - a.mean) * (float64(b.gray[i]) - b.mean)
	}
	return max(0, min(100, 100*sum/float64(len(a.gray))/(a.dev*b.dev)))
}

func loadPicture(ctx context.Context, f File, p *Progress) (pic *picture, err error) {
	// A damaged file should not be able to end the scan.
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("could not decode the image")
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.Size > maxImageFile {
		return nil, errors.New("skipped, because the file is too large")
	}
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	p.Hashed.Add(int64(len(data)))
	f.Hash = sha256.Sum256(data)
	f.Size = int64(len(data))

	img, orientation, err := decodeImage(data)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	f.Width, f.Height = b.Dx(), b.Dy()
	if orientation >= 5 {
		f.Width, f.Height = f.Height, f.Width
	}
	pic = &picture{file: f}
	pic.sample(img, orientation)
	return pic, nil
}

func decodeImage(data []byte) (img image.Image, orientation int, err error) {
	orientation = 1
	if len(data) > 12 && string(data[4:8]) == "ftyp" {
		cfg, err := heic.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return nil, 0, err
		}
		if err := checkSize(cfg); err != nil {
			return nil, 0, err
		}
		all, err := heic.DecodeAll(bytes.NewReader(data)) // applies rotation itself
		if err != nil {
			return nil, 0, err
		}
		if len(all.Image) != 1 {
			return nil, 0, errSeveral
		}
		return all.Image[0], 1, nil
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	if err := checkSize(cfg); err != nil {
		return nil, 0, err
	}
	switch format {
	case "gif":
		if n, err := gifFrames(data); err != nil {
			return nil, 0, err
		} else if n > 1 {
			return nil, 0, errSeveral
		}
	case "tiff":
		o, more := tiffInfo(data)
		if more {
			return nil, 0, errSeveral
		}
		orientation = o
	case "jpeg":
		orientation = jpegOrientation(data)
	}
	img, _, err = image.Decode(bytes.NewReader(data))
	return img, orientation, err
}

// Only the first frame or page could be compared, which says nothing about the rest.
var errSeveral = errors.New("skipped, because it has several frames or pages")

func checkSize(cfg image.Config) error {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return errors.New("the image is empty")
	}
	if cfg.Width > maxPixels/cfg.Height {
		return errors.New("skipped, because the image is too large")
	}
	return nil
}

// gifFrames counts frames by walking the blocks, without decoding any pixels.
func gifFrames(data []byte) (int, error) {
	bad := errors.New("the GIF is damaged")
	if len(data) < 13 {
		return 0, bad
	}
	table := func(flags byte) int {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	i, n := 13+table(data[10]), 0
	for i < len(data) {
		switch data[i] {
		case 0x3b: // trailer
			return n, nil
		case 0x21: // extension
			i += 2
		case 0x2c: // frame
			if i+10 > len(data) {
				return 0, bad
			}
			n++
			i += 10 + table(data[i+9]) + 1
		default:
			return 0, bad
		}
		for i < len(data) && data[i] != 0 { // sub-blocks
			i += int(data[i]) + 1
		}
		i++
	}
	return n, nil // no trailer, which decoders tolerate
}

// jpegOrientation returns the EXIF orientation, or 1 if there is none.
func jpegOrientation(data []byte) int {
	for i := 2; i+4 <= len(data) && data[i] == 0xff; {
		marker, size := data[i+1], int(binary.BigEndian.Uint16(data[i+2:]))
		if marker == 0xda || size < 2 || i+2+size > len(data) {
			break
		}
		if seg := data[i+4 : i+2+size]; marker == 0xe1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			o, _ := tiffInfo(seg[6:])
			return o
		}
		i += 2 + size
	}
	return 1
}

// tiffInfo reads the orientation from the first directory of TIFF data, which
// EXIF uses too, and whether another directory follows.
func tiffInfo(d []byte) (orientation int, more bool) {
	orientation = 1
	if len(d) < 8 {
		return
	}
	var order binary.ByteOrder = binary.LittleEndian
	if d[0] == 'M' {
		order = binary.BigEndian
	}
	at := int64(order.Uint32(d[4:]))
	if at+2 > int64(len(d)) {
		return
	}
	n := int64(order.Uint16(d[at:]))
	at += 2
	for ; n > 0 && at+12 <= int64(len(d)); n, at = n-1, at+12 {
		if order.Uint16(d[at:]) == 0x0112 {
			if v := int(order.Uint16(d[at+8:])); v >= 1 && v <= 8 {
				orientation = v
			}
		}
	}
	more = n == 0 && at+4 <= int64(len(d)) && order.Uint32(d[at:]) != 0
	return
}

// sample shrinks an image to the thumbnails, upright and over white.
func (p *picture) sample(img image.Image, orientation int) {
	const steps = 12 // sample points per thumbnail pixel, each way
	const n = graySize * steps
	b := img.Bounds()
	w, h := float64(b.Dx()), float64(b.Dy())
	var gray [graySize * graySize]float64
	var color [colorSize * colorSize * 3]float64
	for sy := range n {
		for sx := range n {
			u, v := (float64(sx)+0.5)/n, (float64(sy)+0.5)/n
			x, y := unrotate(u, v, orientation)
			r, g, bl, a := img.At(b.Min.X+int(x*w), b.Min.Y+int(y*h)).RGBA()
			white := 0xffff - a
			rf, gf, bf := float64(r+white)/257, float64(g+white)/257, float64(bl+white)/257
			gray[sy/steps*graySize+sx/steps] += 0.299*rf + 0.587*gf + 0.114*bf
			c := (sy*colorSize/n*colorSize + sx*colorSize/n) * 3
			color[c] += rf
			color[c+1] += gf
			color[c+2] += bf
		}
	}
	for i, v := range gray {
		p.gray[i] = uint8(v/(steps*steps) + 0.5)
		p.mean += float64(p.gray[i])
	}
	p.mean /= float64(len(gray))
	for _, v := range p.gray {
		p.dev += (float64(v) - p.mean) * (float64(v) - p.mean)
	}
	p.dev = math.Sqrt(p.dev / float64(len(gray)))
	for i, v := range color {
		p.color[i] = uint8(v/(n*n/(colorSize*colorSize)) + 0.5)
	}
	p.hash = perceptualHash(&p.gray)
}

// unrotate maps a point in the upright image, with coordinates from 0 to 1, to
// the stored one.
func unrotate(u, v float64, orientation int) (x, y float64) {
	const one = 1 - 1e-9 // keeps results below 1
	switch orientation {
	case 2:
		return one - u, v
	case 3:
		return one - u, one - v
	case 4:
		return u, one - v
	case 5:
		return v, u
	case 6:
		return v, one - u
	case 7:
		return one - v, one - u
	case 8:
		return one - v, u
	}
	return u, v
}

var cosines = func() (c [8][graySize]float64) {
	for k := range c {
		for x := range c[k] {
			c[k][x] = math.Cos(math.Pi * float64(k) * (float64(x) + 0.5) / graySize)
		}
	}
	return c
}()

// perceptualHash records which of the lowest frequencies of the picture are
// above their median. Similar pictures differ in few bits.
func perceptualHash(gray *[graySize * graySize]uint8) (hash uint64) {
	var rows [graySize][8]float64
	for y := range rows {
		for k := range 8 {
			for x := range graySize {
				rows[y][k] += float64(gray[y*graySize+x]) * cosines[k][x]
			}
		}
	}
	var freq [64]float64
	for j := range 8 {
		for k := range 8 {
			for y := range graySize {
				freq[j*8+k] += rows[y][k] * cosines[j][y]
			}
		}
	}
	freq[0] = 0 // overall brightness
	sorted := freq
	slices.Sort(sorted[:])
	median := (sorted[31] + sorted[32]) / 2
	for i, f := range freq {
		if f > median {
			hash |= 1 << i
		}
	}
	return hash
}
