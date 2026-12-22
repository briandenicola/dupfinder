package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func write(t *testing.T, dir, name string, data []byte, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	mt := time.Now().Add(-age)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func scanDir(t *testing.T, roots ...string) ScanResult {
	t.Helper()
	res, err := Scan(context.Background(), ScanOptions{Roots: roots, MinSize: 1}, &Progress{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestScan(t *testing.T) {
	d := t.TempDir()
	big := bytes.Repeat([]byte("x"), prefixSize+100)
	other := bytes.Clone(big)
	other[len(other)-1] = 'y' // same size and prefix, different end
	write(t, d, "big1", big, 0)
	write(t, d, "sub/big2", big, 0)
	write(t, d, "big3", other, 0)
	a := write(t, d, "a.txt", []byte("hello"), 0)
	write(t, d, "sub/b.txt", []byte("hello"), 0)
	write(t, d, "c.txt", []byte("world"), 0)
	write(t, d, ".git/a", []byte("hello"), 0)
	write(t, d, "@eaDir/a.txt/thumb", []byte("hello"), 0)
	write(t, d, "empty1", nil, 0)
	write(t, d, "empty2", nil, 0)
	if err := os.Link(a, filepath.Join(d, "z-link.txt")); err != nil {
		t.Fatal(err)
	}

	// The overlapping root must not make files duplicates of themselves.
	res := scanDir(t, d, filepath.Join(d, "sub"))
	if len(res.Groups) != 2 {
		t.Fatalf("got %d groups: %+v", len(res.Groups), res.Groups)
	}
	for i, size := range []int64{int64(len(big)), 5} {
		if g := res.Groups[i]; g.Files[0].Size != size || len(g.Files) != 2 {
			t.Errorf("group %d = %+v", i, g)
		}
	}
}

func press(m *model, keys ...string) (cmd tea.Cmd) {
	for _, k := range keys {
		_, cmd = m.key(k)
	}
	return cmd
}

// loaded returns a model showing the duplicates in dir, deleting permanently.
func loaded(t *testing.T, dir string) *model {
	m := newModel(ScanOptions{Roots: []string{dir}, MinSize: 1}, true)
	m.Update(scanDoneMsg{res: scanDir(t, dir)})
	return m
}

func confirmPurge(t *testing.T, m *model) {
	t.Helper()
	press(m, "p")
	if m.screen != confirming {
		t.Fatalf("not confirming: %s", m.status)
	}
	for _, c := range press(m, "y")().(tea.BatchMsg) {
		if msg, ok := c().(purgeDoneMsg); ok {
			m.Update(msg)
		}
	}
}

func TestKeepOnePurgeOthers(t *testing.T) {
	d := t.TempDir()
	a := write(t, d, "a", []byte("same"), 0)
	b := write(t, d, "b", []byte("same"), 0)
	c := write(t, d, "c", []byte("same"), 0)
	m := loaded(t, d)
	press(m, "p")
	if m.screen != browsing {
		t.Fatal("purge offered with nothing marked")
	}
	press(m, "enter", "down", "enter", "p", "n")
	if !exists(a) || !exists(c) {
		t.Fatal("declining still deleted files")
	}
	confirmPurge(t, m)
	if exists(a) || !exists(b) || exists(c) {
		t.Error("expected only b to remain")
	}
	if len(m.scan.Groups) != 0 || len(m.outcome.Errors) != 0 {
		t.Errorf("groups %v, errors %v", m.scan.Groups, m.outcome.Errors)
	}
}

func TestCannotMarkLastCopy(t *testing.T) {
	d := t.TempDir()
	write(t, d, "a", []byte("same"), 0)
	write(t, d, "b", []byte("same"), 0)
	m := loaded(t, d)
	press(m, "tab", "x", "down", "x")
	if n, _ := m.totals(); n != 1 {
		t.Errorf("marked %d of 2 copies", n)
	}
}

func TestNewestAndOldest(t *testing.T) {
	d := t.TempDir()
	old := write(t, d, "a", []byte("same"), 48*time.Hour)
	recent := write(t, d, "b", []byte("same"), time.Hour)
	m := loaded(t, d)
	press(m, "N")
	if !m.marks[old] || m.marks[recent] {
		t.Error("N should keep the newest")
	}
	press(m, "O")
	if m.marks[old] || !m.marks[recent] {
		t.Error("O should keep the oldest")
	}
}

func TestPurgeLeavesChangedFiles(t *testing.T) {
	for _, changed := range []string{"a", "b"} { // the kept copy, then the marked one
		t.Run(changed, func(t *testing.T) {
			d := t.TempDir()
			write(t, d, "a", []byte("same"), 0)
			b := write(t, d, "b", []byte("same"), 0)
			m := loaded(t, d)
			press(m, "tab", "enter")
			write(t, d, changed, []byte("diff"), 0)
			confirmPurge(t, m)
			if !exists(b) || len(m.outcome.Errors) != 1 {
				t.Errorf("b exists: %v, errors: %v", exists(b), m.outcome.Errors)
			}
		})
	}
}

func TestViewFitsScreen(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"a", "b", "日本語のとても長いファイル名日本語のとても長いファイル名"} {
		write(t, d, n+"1", []byte(n), 0)
		write(t, d, n+"2", []byte(n), 0)
	}
	m := loaded(t, d)
	press(m, "N")
	for _, size := range [][2]int{{80, 24}, {40, 12}, {120, 40}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, s := range []screen{browsing, confirming, results} {
			m.screen = s
			lines := strings.Split(m.View(), "\n")
			if len(lines) > size[1] {
				t.Errorf("screen %d at %v: %d lines", s, size, len(lines))
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] {
					t.Errorf("screen %d at %v: line too wide: %q", s, size, l)
				}
			}
		}
	}
	m.screen = browsing
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	t.Log("\n" + ansi.Strip(m.View()))
}

func TestCleanStripsEscapes(t *testing.T) {
	if s := clean("a\x1b[2Jb\n"); strings.ContainsAny(s, "\x1b\n") {
		t.Errorf("got %q", s)
	}
}
