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
	"github.com/muesli/termenv"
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
	open      func(string) error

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

	// Image previews, only used when looking for similar images.
	compare    bool // the side by side view is open
	profile    termenv.Profile
	thumbs     map[string]thumb
	thumbOrder []string // oldest first
	loading    bool
}

func newModel(opts ScanOptions, permanent bool) *model {
	m := &model{opts: opts, permanent: permanent, remove: moveToTrash, open: openFile, profile: lipgloss.ColorProfile(), thumbs: map[string]thumb{}, marks: map[string]bool{},
		progress: &Progress{}, purged: &atomic.Int64{}, width: 80, height: 24}
	if permanent {
		m.remove = os.Remove
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

// openFile shows a file in its default app without waiting for it to close.
func openFile(path string) error {
	cmd := openCommand(path)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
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
	cmd := m.update(msg)
	return m, tea.Batch(cmd, m.loadPreview())
}

func (m *model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case thumbMsg:
		m.storeThumb(msg)
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		if m.screen == scanning || m.screen == purging {
			return tick()
		}
	case scanDoneMsg:
		m.scan, m.err, m.screen = msg.res, msg.err, browsing
	case purgeDoneMsg:
		m.outcome, m.screen = PurgeResult(msg), results
		m.dropRemoved()
	case tea.KeyMsg:
		_, cmd := m.key(msg.String())
		return cmd
	}
	return nil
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
	if m.compare {
		switch k {
		case "c", "esc":
			m.compare = false
			return m, nil
		case "left", "h", "shift+tab":
			k = "up"
		case "right", "l", "tab":
			k = "down"
		case "pgup", "pgdown":
			m.onFiles = false
			m.move(map[string]int{"pgup": -1, "pgdown": 1}[k])
			m.onFiles = true
			return m, nil
		}
	}
	switch k {
	case "c":
		if m.opts.Similar {
			m.compare, m.onFiles = true, true
		}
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
	case "b", "B":
		if !m.opts.Similar {
			break
		}
		// The best image comes first in each set.
		if k == "b" {
			m.keepOnly(g, 0)
			m.status = "Keeping the best image in this set."
			break
		}
		for _, g := range m.scan.Groups {
			m.keepOnly(g, 0)
		}
		m.status = "Keeping the best image in every set."
	case "v":
		// Only for images: opening any other file could run a program.
		if !m.opts.Similar {
			break
		}
		p := g.Files[m.file].Path
		if err := m.open(p); err != nil {
			m.status = "Could not open the image: " + clean(err.Error())
		} else {
			m.status = "Opening " + clean(filepath.Base(p))
		}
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
		for _, f := range g.Files {
			if m.marks[f.Path] {
				count++
				bytes += f.Size
			}
		}
	}
	return count, bytes
}

func (m *model) jobs() []PurgeJob {
	var jobs []PurgeJob
	for _, g := range m.scan.Groups {
		var job PurgeJob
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
	m.compare = false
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
		if n := m.progress.ToHash.Load(); n > 0 && m.opts.Similar {
			add(fmt.Sprintf("Looking at images: %d of %d", m.progress.Compared.Load(), n))
		} else if n > 0 {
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
		if m.compare {
			m.viewCompare(add)
		} else {
			m.viewBrowse(add)
		}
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
	kind := "duplicate sets"
	if m.opts.Similar {
		kind = "sets of similar images"
	}
	summary := fmt.Sprintf("%d %s, %s in extra copies", len(m.scan.Groups), kind, humanSize(wasted))
	if n := len(m.scan.Errors); n > 0 {
		summary += fmt.Sprintf(" · %d not compared (see -list)", n)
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
		add(keepStyle.Render("Nothing to purge: no duplicates found."))
		add(dimStyle.Render("q quit"))
		return
	}

	pane := m.paneWidth()
	lists := *m
	lists.width -= pane
	var rows []string
	lists.viewLists(func(s string) { rows = append(rows, ansi.Truncate(s, lists.width, "…")) })
	if pane > 0 {
		preview := m.viewImage(m.scan.Groups[m.group].Files[m.file], pane-2, len(rows))
		for i := range rows {
			gap := strings.Repeat(" ", max(0, lists.width-ansi.StringWidth(rows[i])))
			rows[i] += gap + "  " + preview[i]
		}
	}
	for _, r := range rows {
		add(r)
	}

	add(dimStyle.Render(strings.Repeat("─", max(0, m.width))))
	add(m.statusLine())
	if m.onFiles {
		add(dimStyle.Render("enter keep this, purge others · x mark one · u unmark set · tab back · p purge"))
	} else {
		add(dimStyle.Render("enter open set · u unmark set · U unmark all · p purge · q quit"))
	}
	if m.opts.Similar {
		add(dimStyle.Render("c compare · v open · keep best/newest/oldest: b/n/o this set, B/N/O every set"))
	} else {
		add(dimStyle.Render("keep newest/oldest: n/o this set, N/O every set"))
	}
}

func (m *model) statusLine() string {
	if m.status != "" {
		return m.status
	}
	count, bytes := m.totals()
	return fmt.Sprintf("Marked to purge: %d files, %s", count, humanSize(bytes))
}

// viewLists shows the sets, then the copies in the selected one.
func (m *model) viewLists(add func(string)) {
	top, bottom := m.listHeights()
	add(m.rule("Sets", !m.onFiles))
	from, to := window(m.group, len(m.scan.Groups), top)
	for i := from; i < to; i++ {
		g := m.scan.Groups[i]
		state := ""
		if n := m.marked(g); n > 0 {
			state = fmt.Sprintf("purge %d", n)
		}
		count := fmt.Sprintf("%4d × %9s", len(g.Files), humanSize(g.Files[0].Size))
		if m.opts.Similar {
			count = fmt.Sprintf("%4d images", len(g.Files))
		}
		row := fmt.Sprintf(" %-10s %s  %s", state, count, clean(filepath.Base(g.Files[0].Path)))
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
		if m.opts.Similar {
			prefix = fmt.Sprintf(" %s  %s", state, imageDetails(m.opts, f))
		}
		add(m.row(prefix+tail(clean(f.Path), m.width-ansi.StringWidth(prefix)), style, i == m.file, m.onFiles))
	}
	for i := to - from; i < bottom; i++ {
		add("")
	}
}

func (m *model) viewConfirm(add func(string)) {
	n, bytes := m.totals()
	add("")
	if m.permanent {
		add(warnStyle.Render(fmt.Sprintf("Permanently delete %d files (%s)? This cannot be undone.", n, humanSize(bytes))))
	} else {
		add(warnStyle.Render(fmt.Sprintf("Move %d files (%s) to the %s?", n, humanSize(bytes), trashName)))
	}
	rows := m.height - 7
	if m.opts.Similar {
		add(similarityCaveat)
		rows--
	}
	add("")
	var paths []string
	for _, j := range m.jobs() {
		for _, f := range j.Remove {
			paths = append(paths, f.Path)
		}
	}
	m.addSome(add, paths, rows)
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

// imageDetails describes a similar image in columns, or is empty for other scans.
func imageDetails(opts ScanOptions, f File) string {
	if !opts.Similar {
		return ""
	}
	// Rounding down keeps 100% for the best image and near-perfect matches apart.
	return fmt.Sprintf("%3d%%  %11s  %-4s  %9s  ", int(f.Match), fmt.Sprintf("%d×%d", f.Width, f.Height),
		strings.ToUpper(strings.TrimPrefix(filepath.Ext(f.Path), ".")), humanSize(f.Size))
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
