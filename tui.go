package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	dimStyle    = lipgloss.NewStyle().Faint(true)
	keepStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	purgeStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	cursorStyle = lipgloss.NewStyle().Reverse(true)
	warnStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("1"))
)

type screen int

const (
	scanning screen = iota
	browsing
	confirming
	purging
	results
)

type (
	tickMsg     struct{}
	scanDoneMsg struct {
		res ScanResult
		err error
	}
	purgeDoneMsg PurgeResult
)

type model struct {
	opts      ScanOptions
	permanent bool
	remove    func(string) error

	ctx      context.Context
	cancel   context.CancelFunc
	progress *Progress
	purged   *atomic.Int64

	screen        screen
	width, height int
	scan          ScanResult
	err           error
	marks         map[string]bool // paths to purge
	group, file   int             // cursors
	onFiles       bool            // focus is on the file list
	status        string
	outcome       PurgeResult
}

func newModel(opts ScanOptions, permanent bool) *model {
	m := &model{opts: opts, permanent: permanent, remove: moveToTrash, marks: map[string]bool{},
		progress: &Progress{}, purged: &atomic.Int64{}, width: 80, height: 24}
	if permanent {
		m.remove = os.Remove
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

func tick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(tick(), func() tea.Msg {
		res, err := Scan(m.ctx, m.opts, m.progress)
		return scanDoneMsg{res, err}
	})
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		if m.screen == scanning || m.screen == purging {
			return m, tick()
		}
	case scanDoneMsg:
		m.scan, m.err, m.screen = msg.res, msg.err, browsing
	case purgeDoneMsg:
		m.outcome, m.screen = PurgeResult(msg), results
		m.dropRemoved()
	case tea.KeyMsg:
		return m.key(msg.String())
	}
	return m, nil
}

func (m *model) key(k string) (tea.Model, tea.Cmd) {
	switch m.screen {
	case scanning:
		if k == "q" || k == "esc" || k == "ctrl+c" {
			m.cancel()
			return m, tea.Quit
		}
	case purging:
		// Stop after the current file, then show what was done.
		if k == "esc" || k == "ctrl+c" {
			m.cancel()
		}
	case confirming:
		switch k {
		case "y", "Y":
			return m, m.startPurge()
		case "n", "N", "esc", "q":
			m.screen = browsing
		case "ctrl+c":
			return m, tea.Quit
		}
	case results:
		if k == "ctrl+c" {
			return m, tea.Quit
		}
		m.screen = browsing
	case browsing:
		return m.browseKey(k)
	}
	return m, nil
}

func (m *model) browseKey(k string) (tea.Model, tea.Cmd) {
	m.status = ""
	if k == "q" || k == "ctrl+c" {
		return m, tea.Quit
	}
	if len(m.scan.Groups) == 0 {
		return m, nil
	}
	g := m.scan.Groups[m.group]
	top, _ := m.listHeights()
	switch k {
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-top)
	case "pgdown":
		m.move(top)
	case "home", "g":
		m.move(-1 << 30)
	case "end", "G":
		m.move(1 << 30)
	case "tab":
		m.onFiles = !m.onFiles
	case "right", "l":
		m.onFiles = true
	case "left", "h", "esc":
		m.onFiles = false
	case "enter", " ":
		if !m.onFiles {
			m.onFiles = true
			break
		}
		m.keepOnly(g, m.file)
		m.status = "Keeping this copy. The others are marked to purge."
	case "x":
		if !m.onFiles {
			m.status = "Press tab to move to the files, then x to mark one."
			break
		}
		p := g.Files[m.file].Path
		if !m.marks[p] && m.marked(g) == len(g.Files)-1 {
			m.status = "At least one copy has to stay. Keep another one first."
			break
		}
		m.marks[p] = !m.marks[p]
	case "n":
		m.keepOnly(g, pick(g, true))
		m.status = "Keeping the newest copy in this set."
	case "o":
		m.keepOnly(g, pick(g, false))
		m.status = "Keeping the oldest copy in this set."
	case "N", "O":
		for _, g := range m.scan.Groups {
			m.keepOnly(g, pick(g, k == "N"))
		}
		m.status = map[string]string{"N": "Keeping the newest", "O": "Keeping the oldest"}[k] + " copy in every set."
	case "u":
		for _, f := range g.Files {
			delete(m.marks, f.Path)
		}
	case "U":
		m.marks = map[string]bool{}
		m.status = "Cleared all marks."
	case "p":
		if n, _ := m.totals(); n == 0 {
			m.status = "Nothing is marked. Choose a copy to keep first."
		} else {
			m.screen = confirming
		}
	}
	return m, nil
}

func (m *model) move(by int) {
	if m.onFiles {
		m.file = clamp(m.file+by, len(m.scan.Groups[m.group].Files))
		return
	}
	if next := clamp(m.group+by, len(m.scan.Groups)); next != m.group {
		m.group, m.file = next, 0
	}
}

func clamp(i, n int) int { return max(0, min(i, n-1)) }

func (m *model) keepOnly(g Group, keep int) {
	for i, f := range g.Files {
		m.marks[f.Path] = i != keep
	}
}

func pick(g Group, newest bool) int {
	best := 0
	for i, f := range g.Files {
		b := g.Files[best].ModTime
		if newest && f.ModTime.After(b) || !newest && f.ModTime.Before(b) {
			best = i
		}
	}
	return best
}

func (m *model) marked(g Group) (n int) {
	for _, f := range g.Files {
		if m.marks[f.Path] {
			n++
		}
	}
	return n
}

func (m *model) totals() (count int, bytes int64) {
	for _, g := range m.scan.Groups {
		n := m.marked(g)
		count += n
		bytes += int64(n) * g.Size
	}
	return count, bytes
}

func (m *model) jobs() []PurgeJob {
	var jobs []PurgeJob
	for _, g := range m.scan.Groups {
		job := PurgeJob{Hash: g.Hash}
		for _, f := range g.Files {
			if m.marks[f.Path] {
				job.Remove = append(job.Remove, f)
			} else {
				job.Keep = append(job.Keep, f)
			}
		}
		if len(job.Remove) > 0 {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

func (m *model) startPurge() tea.Cmd {
	m.screen = purging
	m.purged.Store(0)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	ctx, jobs := m.ctx, m.jobs()
	return tea.Batch(tick(), func() tea.Msg {
		return purgeDoneMsg(Purge(ctx, jobs, m.remove, func() { m.purged.Add(1) }))
	})
}

// dropRemoved takes purged files out of the lists, along with any set that no
// longer has duplicates.
func (m *model) dropRemoved() {
	gone := map[string]bool{}
	for _, f := range m.outcome.Removed {
		gone[f.Path] = true
		delete(m.marks, f.Path)
	}
	var groups []Group
	for _, g := range m.scan.Groups {
		var files []File
		for _, f := range g.Files {
			if !gone[f.Path] {
				files = append(files, f)
			}
		}
		if g.Files = files; len(files) > 1 {
			groups = append(groups, g)
		} else {
			for _, f := range files {
				delete(m.marks, f.Path)
			}
		}
	}
	m.scan.Groups = groups
	m.group, m.file, m.onFiles = clamp(m.group, len(groups)), 0, false
}

// listHeights splits the rows left over by the fixed lines between the lists.
func (m *model) listHeights() (groups, files int) {
	free := max(2, m.height-8)
	groups = max(1, free/2)
	return groups, max(1, free-groups)
}

func (m *model) View() string {
	var lines []string
	add := func(s string) { lines = append(lines, ansi.Truncate(s, m.width, "…")) }
	add(titleStyle.Render("dupfinder") + dimStyle.Render("  "+clean(strings.Join(m.opts.Roots, ", "))))

	switch m.screen {
	case scanning:
		add("")
		add(fmt.Sprintf("Scanning… %d files found", m.progress.Found.Load()))
		if n := m.progress.ToHash.Load(); n > 0 {
			add(fmt.Sprintf("Comparing %d files of matching size, %s read", n, humanSize(m.progress.Hashed.Load())))
		}
		add("")
		add(dimStyle.Render("q quit"))
	case purging:
		n, _ := m.totals()
		add("")
		add(fmt.Sprintf("Purging… %d of %d", m.purged.Load(), n))
		add("")
		add(dimStyle.Render("esc stop"))
	case confirming:
		m.viewConfirm(add)
	case results:
		m.viewResults(add)
	case browsing:
		m.viewBrowse(add)
	}
	return strings.Join(lines, "\n")
}

func (m *model) viewBrowse(add func(string)) {
	if m.err != nil {
		add("")
		add(warnStyle.Render("The scan failed: " + clean(m.err.Error())))
		add(dimStyle.Render("q quit"))
		return
	}
	var wasted int64
	for _, g := range m.scan.Groups {
		wasted += g.Wasted()
	}
	summary := fmt.Sprintf("%d duplicate sets, %s in extra copies", len(m.scan.Groups), humanSize(wasted))
	if n := len(m.scan.Errors); n > 0 {
		summary += fmt.Sprintf(" · %d unreadable (see -list)", n)
	}
	if n := m.scan.Offline; n > 0 {
		summary += fmt.Sprintf(" · %d online-only skipped", n)
	}
	if n := m.scan.HardLinks; n > 0 {
		summary += fmt.Sprintf(" · %d hard links skipped", n)
	}
	add(summary)
	if len(m.scan.Groups) == 0 {
		add("")
		add(keepStyle.Render("No duplicates left."))
		add(dimStyle.Render("q quit"))
		return
	}

	top, bottom := m.listHeights()
	add(m.rule("Duplicate sets", !m.onFiles))
	from, to := window(m.group, len(m.scan.Groups), top)
	for i := from; i < to; i++ {
		g := m.scan.Groups[i]
		state := ""
		if n := m.marked(g); n > 0 {
			state = fmt.Sprintf("purge %d", n)
		}
		row := fmt.Sprintf(" %-10s %4d × %9s  %s", state, len(g.Files), humanSize(g.Size), clean(filepath.Base(g.Files[0].Path)))
		style := lipgloss.NewStyle()
		if state != "" {
			style = purgeStyle
		}
		add(m.row(row, style, i == m.group, !m.onFiles))
	}
	for i := to - from; i < top; i++ {
		add("")
	}

	g := m.scan.Groups[m.group]
	add(m.rule(fmt.Sprintf("Copies in set %d of %d", m.group+1, len(m.scan.Groups)), m.onFiles))
	anyMarked := m.marked(g) > 0
	from, to = window(m.file, len(g.Files), bottom)
	for i := from; i < to; i++ {
		f := g.Files[i]
		state, style := "     ", lipgloss.NewStyle()
		if m.marks[f.Path] {
			state, style = "purge", purgeStyle
		} else if anyMarked {
			state, style = "keep ", keepStyle
		}
		prefix := fmt.Sprintf(" %s  %s  ", state, f.ModTime.Format("2006-01-02 15:04"))
		add(m.row(prefix+tail(clean(f.Path), m.width-ansi.StringWidth(prefix)), style, i == m.file, m.onFiles))
	}
	for i := to - from; i < bottom; i++ {
		add("")
	}

	count, bytes := m.totals()
	add(dimStyle.Render(strings.Repeat("─", max(0, m.width))))
	if m.status != "" {
		add(m.status)
	} else {
		add(fmt.Sprintf("Marked to purge: %d files, %s", count, humanSize(bytes)))
	}
	if m.onFiles {
		add(dimStyle.Render("enter keep this, purge others · x mark one · u unmark set · tab back · p purge"))
	} else {
		add(dimStyle.Render("enter open set · u unmark set · U unmark all · p purge · q quit"))
	}
	add(dimStyle.Render("keep newest/oldest: n/o this set, N/O every set"))
}

func (m *model) viewConfirm(add func(string)) {
	n, bytes := m.totals()
	add("")
	if m.permanent {
		add(warnStyle.Render(fmt.Sprintf("Permanently delete %d files (%s)? This cannot be undone.", n, humanSize(bytes))))
	} else {
		add(warnStyle.Render(fmt.Sprintf("Move %d files (%s) to the %s?", n, humanSize(bytes), trashName)))
	}
	add("")
	var paths []string
	for _, j := range m.jobs() {
		for _, f := range j.Remove {
			paths = append(paths, f.Path)
		}
	}
	m.addSome(add, paths, m.height-7)
	add("")
	add("y yes · n no")
}

func (m *model) viewResults(add func(string)) {
	var bytes int64
	for _, f := range m.outcome.Removed {
		bytes += f.Size
	}
	add("")
	if m.permanent {
		add(fmt.Sprintf("Deleted %d files (%s).", len(m.outcome.Removed), humanSize(bytes)))
	} else {
		add(fmt.Sprintf("Moved %d files (%s) to the %s.", len(m.outcome.Removed), humanSize(bytes), trashName))
	}
	if n := len(m.outcome.Errors); n > 0 {
		add(warnStyle.Render(fmt.Sprintf("%d files were not removed:", n)))
		m.addSome(add, m.outcome.Errors, m.height-7)
	}
	add("")
	add(dimStyle.Render("press any key to continue"))
}

// addSome adds as many items as fit, then says how many are left.
func (m *model) addSome(add func(string), items []string, rows int) {
	rows = max(2, rows)
	for i, s := range items {
		if i == rows-1 && len(items) > rows {
			add(dimStyle.Render(fmt.Sprintf("  …and %d more", len(items)-i)))
			return
		}
		add("  " + tail(clean(s), m.width-2))
	}
}

func (m *model) rule(title string, focused bool) string {
	style := dimStyle
	if focused {
		style = titleStyle
	}
	return style.Render("── " + title + " " + strings.Repeat("─", max(0, m.width-len(title)-4)))
}

func (m *model) row(s string, style lipgloss.Style, selected, focused bool) string {
	s = ansi.Truncate(s, m.width, "…")
	if selected && focused {
		s += strings.Repeat(" ", max(0, m.width-ansi.StringWidth(s)))
		return cursorStyle.Render(s)
	}
	if selected {
		style = style.Bold(true)
	}
	return style.Render(s)
}

// window returns the range of rows to show so that the cursor stays visible.
func window(cursor, n, rows int) (from, to int) {
	from = max(0, min(cursor-rows/2, n-rows))
	return from, min(n, from+rows)
}

// tail shortens s from the left, since the end of a path says the most.
func tail(s string, width int) string {
	if w := ansi.StringWidth(s); w > width {
		return ansi.TruncateLeft(s, w-max(1, width)+1, "…")
	}
	return s
}

// clean replaces control characters, so a file name cannot drive the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return '\uFFFD'
		}
		return r
	}, s)
}

func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	f, unit := float64(n), -1
	for f >= 1024 && unit < 4 {
		f /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %cB", f, "KMGTP"[unit])
}
