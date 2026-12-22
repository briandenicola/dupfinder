package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// prefixSize is how much of each file is hashed first, to rule out files that
// share a size but differ early on without reading them in full.
const prefixSize = 64 * 1024

// skippedDirs are managed by other tools. Deleting "duplicates" inside them
// breaks repositories and installs, and a NAS keeps thumbnails, deleted files and
// snapshots in them that would match the real files.
var skippedDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true,
	"@eaDir": true, "#recycle": true, "#snapshot": true, // Synology
}

type File struct {
	Path    string
	Size    int64
	ModTime time.Time
	Hash    [sha256.Size]byte // of the whole file, once it is in a group

	// Set only when looking for similar images.
	Width, Height int
	Match         float64 // likeness to the first file in the group, up to 100
}

// Group is a set of two or more files with identical content or, when looking
// for similar images, with pictures that match the first one.
type Group struct {
	Files []File
}

type ScanOptions struct {
	Roots   []string
	MinSize int64
	All     bool // also descend into skippedDirs

	Similar  bool    // compare images by how they look
	MinMatch float64 // lowest likeness that counts, up to 100
}

// Progress is updated during a scan and may be read concurrently.
type Progress struct {
	Found  atomic.Int64 // files seen
	ToHash atomic.Int64 // files worth comparing
	Hashed atomic.Int64 // bytes read

	Compared atomic.Int64 // images decoded
}

type ScanResult struct {
	Groups    []Group
	Files     int64
	HardLinks int      // extra names for a file already listed
	Offline   int      // cloud placeholders that would need downloading
	Errors    []string // unreadable files and folders
}

// Scan finds duplicate files, or images that look alike if opts.Similar is set.
func Scan(ctx context.Context, opts ScanOptions, p *Progress) (ScanResult, error) {
	var res ScanResult
	var files []File
	for _, root := range opts.Roots {
		root, err := resolveRoot(root)
		if err != nil {
			return res, err
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				res.Errors = append(res.Errors, err.Error())
				return nil // keep going with the rest of the tree
			}
			if d.IsDir() {
				if path != root && !opts.All && skippedDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil // symlinks, devices, sockets
			}
			info, err := d.Info()
			if err != nil {
				res.Errors = append(res.Errors, err.Error())
				return nil
			}
			p.Found.Add(1)
			if info.Size() < opts.MinSize || opts.Similar && !isImage(path) {
				return nil
			}
			if isOffline(info) {
				res.Offline++
				return nil
			}
			files = append(files, File{Path: path, Size: info.Size(), ModTime: info.ModTime()})
			return nil
		})
		if err != nil {
			return res, err
		}
	}
	res.Files = p.Found.Load()

	var groups []Group
	if opts.Similar {
		groups = similarGroups(ctx, files, opts.MinMatch, p, &res)
	} else {
		groups = identicalGroups(ctx, files, p, &res)
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}

	for _, g := range groups {
		n := len(g.Files)
		g.Files = dropHardLinks(g.Files)
		res.HardLinks += n - len(g.Files)
		if len(g.Files) > 1 {
			res.Groups = append(res.Groups, g)
		}
	}
	sort.Slice(res.Groups, func(i, j int) bool {
		a, b := res.Groups[i], res.Groups[j]
		if wa, wb := a.Wasted(), b.Wasted(); wa != wb {
			return wa > wb
		}
		return a.Files[0].Path < b.Files[0].Path
	})
	return res, nil
}

// identicalGroups finds files with the same content. They are compared by size,
// then by a hash of their first bytes, then by a SHA-256 of everything.
func identicalGroups(ctx context.Context, files []File, p *Progress, res *ScanResult) []Group {
	bySize := map[int64][]File{}
	for _, f := range files {
		bySize[f.Size] = append(bySize[f.Size], f)
	}
	var candidates []File
	for _, files := range bySize {
		if len(files) > 1 {
			candidates = append(candidates, files...)
		}
	}
	p.ToHash.Store(int64(len(candidates)))

	// Files no longer than the prefix are fully hashed by the first pass.
	var groups []Group
	var large []File
	for _, g := range groupByHash(ctx, candidates, prefixSize, p, res) {
		if g.Files[0].Size <= prefixSize {
			groups = append(groups, g)
		} else {
			large = append(large, g.Files...)
		}
	}
	return append(groups, groupByHash(ctx, large, -1, p, res)...)
}

// Wasted is the space freed by keeping only the first copy, which is the best
// one when images are only similar.
func (g Group) Wasted() (n int64) {
	for _, f := range g.Files[1:] {
		n += f.Size
	}
	return n
}

func resolveRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", root)
	}
	// WalkDir does not follow a root that is itself a link.
	if li, err := os.Lstat(abs); err == nil && !li.IsDir() {
		return filepath.EvalSymlinks(abs)
	}
	return abs, nil
}

// groupByHash hashes files in parallel and returns the sets that match.
func groupByHash(ctx context.Context, files []File, limit int64, p *Progress, res *ScanResult) []Group {
	type key struct {
		size int64
		hash [sha256.Size]byte
	}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		sets = map[key][]File{}
		jobs = make(chan File)
	)
	for range min(runtime.NumCPU(), 8) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				h, err := hashFile(ctx, f.Path, limit, &p.Hashed)
				mu.Lock()
				if err == nil {
					k := key{f.Size, h}
					f.Hash = h
					sets[k] = append(sets[k], f)
				} else if ctx.Err() == nil {
					res.Errors = append(res.Errors, err.Error())
				}
				mu.Unlock()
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

	var groups []Group
	for _, set := range sets {
		if len(set) < 2 {
			continue
		}
		sort.Slice(set, func(i, j int) bool { return set[i].Path < set[j].Path })
		groups = append(groups, Group{Files: set})
	}
	return groups
}

// hashFile hashes up to limit bytes of a file, or all of it if limit is negative.
func hashFile(ctx context.Context, path string, limit int64, read *atomic.Int64) (sum [sha256.Size]byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	var r io.Reader = f
	if limit >= 0 {
		r = io.LimitReader(f, limit)
	}
	h := sha256.New()
	if _, err := io.CopyBuffer(h, &trackedReader{ctx, r, read}, make([]byte, 256*1024)); err != nil {
		return sum, err
	}
	h.Sum(sum[:0])
	return sum, nil
}

// trackedReader counts bytes and stops when the context is cancelled.
type trackedReader struct {
	ctx  context.Context
	r    io.Reader
	read *atomic.Int64
}

func (t *trackedReader) Read(b []byte) (int, error) {
	if err := t.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := t.r.Read(b)
	if t.read != nil {
		t.read.Add(int64(n))
	}
	return n, err
}

// dropHardLinks keeps one name per file on disk. Removing another name for the
// same data would free nothing. It also covers overlapping roots.
func dropHardLinks(files []File) []File {
	var out []File
	var infos []os.FileInfo
next:
	for _, f := range files {
		info, err := os.Lstat(f.Path)
		if err != nil {
			continue // removed since it was hashed
		}
		for _, seen := range infos {
			if os.SameFile(info, seen) {
				continue next
			}
		}
		infos = append(infos, info)
		out = append(out, f)
	}
	return out
}
