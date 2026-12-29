// Package tui is the interactive keep/remove checklist.
package tui

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/TheNoumanDev/buybytes-cli/internal/sweep"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// SmallCutoff: outside RECOMMENDED, items below this are folded away until
// the user presses S, so the list isn't overwhelming.
const SmallCutoff = 300 << 20

type phase int

const (
	phaseScanning phase = iota
	phaseList
	phaseConfirm
	phaseRemoving
	phaseDone
	phaseTrashConfirm
	phaseEmptying
	phasePickMode // choosing dev / media / all before scanning
)

// modeChoices are shown on the start screen, developer first (the default).
var modeChoices = []struct {
	mode       sweep.Mode
	name, what string
}{
	{sweep.ModeDev, "Developer", "build folders, SDKs, simulators, emulators, AI models and chats, worktrees, caches, apps"},
	{sweep.ModeMedia, "Media", "screen recordings, screenshots, Zoom, big videos, archives, Downloads, apps · fastest"},
	{sweep.ModeAll, "Everything", "both of the above"},
}

type (
	progressMsg struct {
		frac  float64
		label string
	}
	scannedMsg struct {
		items    []sweep.Item
		projects int
		took     time.Duration
		blocked  []string
	}
	removedMsg  sweep.Result
	finishedMsg struct{ free int64 }
	emptiedMsg  struct {
		free int64
		err  error
	}
)

type rowKind int

const (
	rowItem rowKind = iota
	rowSection
	rowCategory
	rowNote
	rowSpacer
)

type row struct {
	kind    rowKind
	text    string
	item    int // index into items for rowItem
	sec     int
	cat     sweep.Category
	color   lipgloss.TerminalColor
	members []int // rowCategory: every item in the category, shown or folded
	last    bool  // rowItem: last item of its category (draws └ instead of ├)
}

// selectable rows: items, and category headers outside the read-only section
// (ticking a category ticks everything in it).
func (r row) selectable() bool {
	return r.kind == rowItem || (r.kind == rowCategory && r.sec != secReadOnly)
}

const secReadOnly = 2

type model struct {
	home      string
	minSize   int64
	mode      sweep.Mode
	pick      int                   // highlighted choice on the mode screen
	startScan func(mode sweep.Mode) // set by Run
	purge     bool
	dryRun    bool

	phase    phase
	spin     spinner.Model
	frac     float64
	label    string
	projects int
	took     time.Duration
	blocked  []string

	items     []sweep.Item
	selected  map[int]bool
	rows      []row
	cursor    int // index into rows
	offset    int
	expanded  map[int]bool
	showSmall bool
	opened    map[string]bool // category open/folded, overriding the default
	width     int
	height    int

	queue        []int
	removing     string
	removeTotal  int64
	removeDone   int64
	removeCount  int
	results      []sweep.Result
	freeBefore   int64
	freeAfter    int64
	trashEmptied bool
	trashErr     error
	post         string
	notice       string
	now          time.Time
}

var (
	accent   = lipgloss.AdaptiveColor{Light: "#6D28D9", Dark: "#A78BFA"}
	green    = lipgloss.AdaptiveColor{Light: "#047857", Dark: "#34D399"}
	amber    = lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FBBF24"}
	red      = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}
	gray     = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#8B8B9A"}
	dim      = lipgloss.NewStyle().Foreground(gray)
	bold     = lipgloss.NewStyle().Bold(true)
	title    = lipgloss.NewStyle().Bold(true).Foreground(accent)
	capKey   = lipgloss.NewStyle().Bold(true).Padding(0, 1).Foreground(lipgloss.AdaptiveColor{Light: "#FFFFFF", Dark: "#111827"}).Background(accent)
	cursorS  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(lipgloss.Color("#6D28D9"))
	orange   = lipgloss.AdaptiveColor{Light: "#C2410C", Dark: "#FB923C"}
	yellow   = lipgloss.AdaptiveColor{Light: "#A16207", Dark: "#FACC15"}
	cyan     = lipgloss.AdaptiveColor{Light: "#0E7490", Dark: "#67E8F9"}
	lime     = lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#86EFAC"}
	tickS    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "#FFFFFF", Dark: "#111827"}).Background(accent)
	tickedBg = lipgloss.AdaptiveColor{Light: "#EDE9FE", Dark: "#352B5C"}
	colHdr   = lipgloss.NewStyle().Bold(true).Underline(true).Foreground(accent)
	banner   = lipgloss.NewStyle().Bold(true).Padding(0, 1).Foreground(lipgloss.Color("#FFFFFF")).Background(lipgloss.Color("#6D28D9"))
)

// sizeStyle colours sizes like heat: red for the biggest, then orange, yellow.
func sizeStyle(b int64) lipgloss.Style {
	st := lipgloss.NewStyle().Bold(true)
	switch {
	case b >= 5<<30:
		return st.Foreground(red)
	case b >= 1<<30:
		return st.Foreground(orange)
	case b >= SmallCutoff:
		return st.Foreground(yellow)
	}
	return st
}

// lastUsedStyle makes age easy to spot: recent, getting old, old.
func lastUsedStyle(t, now time.Time) lipgloss.Style {
	st := lipgloss.NewStyle().Bold(true)
	switch days := sweep.DaysSince(t, now); {
	case t.IsZero():
		return dim
	case days <= 14:
		return st.Foreground(cyan)
	case days <= 25:
		return st.Foreground(amber)
	}
	return st.Foreground(orange)
}

func verdictStyle(v string) lipgloss.Style {
	st := lipgloss.NewStyle().Bold(true)
	switch v {
	case sweep.VerdictRemove:
		return st.Foreground(green)
	case sweep.VerdictProbably:
		return st.Foreground(lime)
	case sweep.VerdictKeep:
		return st.Foreground(cyan)
	case sweep.VerdictCheck:
		return st.Foreground(amber)
	}
	return st.Foreground(gray) // read-only: what to do first
}

// Run starts the interactive UI.
// Run starts the interactive UI. With askMode it first lets the user pick the
// mode (developer is preselected); otherwise it scans mode right away.
func Run(home string, minSize int64, mode sweep.Mode, askMode, purge, dryRun bool) error {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = lipgloss.NewStyle().Foreground(accent)
	m := &model{
		home: home, minSize: minSize, mode: mode, purge: purge, dryRun: dryRun, spin: sp,
		selected: map[int]bool{}, expanded: map[int]bool{}, now: time.Now(), freeBefore: sweep.FreeBytes(home),
	}
	p := tea.NewProgram(m, tea.WithAltScreen())
	m.startScan = func(mode sweep.Mode) {
		go func() {
			start := time.Now()
			progress := func(f float64, s string) { p.Send(progressMsg{f, s}) }
			env := sweep.NewEnvMode(home, minSize, mode, progress)
			items := sweep.Scan(env, mode, progress)
			p.Send(scannedMsg{items: items, projects: len(env.Projects), took: time.Since(start), blocked: env.Blocked})
		}()
	}
	if askMode {
		m.phase = phasePickMode
	} else {
		m.startScan(mode)
	}
	final, err := p.Run()
	if fm, ok := final.(*model); ok && fm.phase >= phaseDone && fm.phase != phasePickMode {
		fmt.Print(fm.summary(false))
	}
	return err
}

func (m *model) Init() tea.Cmd { return m.spin.Tick }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case progressMsg:
		if msg.frac >= m.frac {
			m.frac = msg.frac
		}
		m.label = msg.label
	case scannedMsg:
		m.items, m.projects, m.took, m.blocked = msg.items, msg.projects, msg.took, msg.blocked
		for i, it := range m.items {
			if it.Recommended && !it.ReadOnly {
				m.selected[i] = true
			}
		}
		m.buildRows()
		m.phase = phaseList
	case removedMsg:
		m.results = append(m.results, sweep.Result(msg))
		m.removeDone += msg.Item.Size
		return m, m.removeNext()
	case finishedMsg:
		m.freeAfter = msg.free
		m.phase = phaseDone
		if !m.dryRun {
			var removed []sweep.Item
			for _, r := range m.results {
				if r.Err == nil {
					removed = append(removed, r.Item)
				}
			}
			if len(removed) > 0 {
				c := sweep.Summarize(removed)
				_ = sweep.SaveLast(m.home, c)
				m.post = sweep.SharePost(c, time.Now().UnixNano())
			}
		}
	case emptiedMsg:
		m.freeAfter, m.trashErr = msg.free, msg.err
		m.trashEmptied = msg.err == nil
		m.phase = phaseDone
	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *model) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	switch m.phase {
	case phasePickMode:
		switch s {
		case "up", "k":
			m.pick = (m.pick + len(modeChoices) - 1) % len(modeChoices)
		case "down", "j", "tab":
			m.pick = (m.pick + 1) % len(modeChoices)
		case "1", "2", "3":
			m.pick = int(s[0] - '1')
			return m.beginScan()
		case "enter", " ":
			return m.beginScan()
		case "q", "Q", "esc":
			return m, tea.Quit
		}
		return m, nil
	case phaseScanning, phaseRemoving, phaseEmptying:
		return m, nil
	case phaseDone:
		switch {
		case (s == "e" || s == "E") && m.canEmptyTrash():
			m.phase = phaseTrashConfirm
			return m, nil
		case (s == "c" || s == "C") && m.post != "":
			m.notice = "copied: paste it anywhere"
			if err := copyText(m.post); err != nil {
				m.notice = "couldn't copy: " + err.Error()
			}
			return m, nil
		case (s == "l" || s == "L") && m.post != "":
			// Copied too: LinkedIn sometimes drops the pre-filled text.
			_ = copyText(m.post)
			m.notice = "opened LinkedIn: check it, then press Post (also copied, paste it if the box is empty)"
			if err := exec.Command("open", sweep.LinkedInURL(m.post)).Run(); err != nil {
				m.notice = "couldn't open the browser: " + err.Error()
			}
			return m, nil
		case (s == "x" || s == "X") && m.post != "":
			m.notice = "opened X in your browser: check it, then press Post"
			if err := exec.Command("open", sweep.PostURL(m.post)).Run(); err != nil {
				m.notice = "couldn't open the browser: " + err.Error()
			}
			return m, nil
		}
		return m, tea.Quit
	case phaseTrashConfirm:
		if s == "y" || s == "Y" {
			m.phase = phaseEmptying
			home, moved := m.home, m.movedPaths()
			return m, func() tea.Msg {
				err := sweep.EmptyFromTrash(home, moved)
				time.Sleep(1500 * time.Millisecond)
				return emptiedMsg{sweep.FreeBytes(home), err}
			}
		}
		m.phase = phaseDone
		return m, nil
	case phaseConfirm:
		switch s {
		case "y", "Y", "enter":
			m.phase = phaseRemoving
			m.queue = nil
			for _, r := range m.rows {
				if r.kind == rowItem && m.selected[r.item] && !m.items[r.item].ReadOnly {
					m.queue = append(m.queue, r.item)
				}
			}
			for i, on := range m.selected { // selected, then folded away with S
				if on && !m.items[i].ReadOnly && !m.inQueue(i) {
					m.queue = append(m.queue, i)
				}
			}
			m.removeTotal, m.removeDone, m.removeCount = m.selectedBytes(), 0, len(m.queue)
			return m, m.removeNext()
		default:
			m.phase = phaseList
		}
		return m, nil
	}
	// list
	switch s {
	case "q", "Q", "esc":
		return m, tea.Quit
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup", "ctrl+u":
		m.move(-m.listHeight() / 2)
	case "pgdown", "ctrl+d":
		m.move(m.listHeight() / 2)
	case "home", "g":
		m.cursor = 0
		m.move(1)
		m.move(-1)
	case "end", "G":
		m.cursor = len(m.rows) - 1
		m.move(-1)
		m.move(1)
	case " ", "x":
		if m.cursor < len(m.rows) && m.rows[m.cursor].kind == rowCategory {
			m.toggleGroup(m.categoryItems(m.cursor))
		} else if i, ok := m.current(); ok && !m.items[i].ReadOnly {
			m.selected[i] = !m.selected[i]
		}
	case "right", "l", "tab", "left", "h":
		if m.cursor < 0 || m.cursor >= len(m.rows) {
			break
		}
		open := s == "right" || s == "l"
		rw := m.rows[m.cursor]
		switch {
		case rw.kind == rowCategory:
			if m.opened == nil {
				m.opened = map[string]bool{}
			}
			if s == "tab" {
				open = !m.isOpen(rw.sec, rw.cat)
			}
			m.opened[catKey(rw.sec, rw.cat)] = open
			m.buildRows()
			if open {
				m.revealGroup()
			}
		case rw.kind == rowItem && (open || s == "tab"):
			m.expanded[rw.item] = !m.expanded[rw.item]
		case rw.kind == rowItem && m.expanded[rw.item]:
			m.expanded[rw.item] = false
		case rw.kind == rowItem: // ← on an item folds its category
			if m.opened == nil {
				m.opened = map[string]bool{}
			}
			m.opened[catKey(rw.sec, rw.cat)] = false
			m.buildRows()
		}
	case "a", "A":
		m.toggleGroup(m.sectionItems(m.cursor))
	case "s", "S":
		m.showSmall = !m.showSmall
		m.buildRows()
	case "p", "P":
		m.purge = !m.purge
	case "enter":
		if m.selectedCount() > 0 {
			m.phase = phaseConfirm
		}
	}
	m.clampScroll()
	return m, nil
}

func (m *model) beginScan() (tea.Model, tea.Cmd) {
	m.mode = modeChoices[m.pick].mode
	m.phase = phaseScanning
	if m.startScan != nil {
		m.startScan(m.mode)
	}
	return m, nil
}

func (m *model) inQueue(i int) bool {
	for _, q := range m.queue {
		if q == i {
			return true
		}
	}
	return false
}

func (m *model) removeNext() tea.Cmd {
	if len(m.queue) == 0 {
		m.removing = ""
		home := m.home
		return func() tea.Msg {
			time.Sleep(1500 * time.Millisecond) // let APFS settle before measuring
			return finishedMsg{sweep.FreeBytes(home)}
		}
	}
	i := m.queue[0]
	m.queue = m.queue[1:]
	it := m.items[i]
	m.removing = it.Title
	home, purge, dry := m.home, m.purge, m.dryRun
	return func() tea.Msg { return removedMsg(sweep.Remove(home, it, purge, dry)) }
}

// secYourCall categories start folded so the list stays short.
const secYourCall = 1

func catKey(sec int, c sweep.Category) string { return fmt.Sprint(sec, "/", c) }

func (m *model) isOpen(sec int, c sweep.Category) bool {
	if v, ok := m.opened[catKey(sec, c)]; ok {
		return v
	}
	return sec != secYourCall
}

// buildRows lays out sections, categories and items, keeping the cursor on
// the same row when possible.
func (m *model) buildRows() {
	var keep *row
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		r := m.rows[m.cursor]
		keep = &r
	}
	m.rows = nil
	type sec struct {
		name, desc string
		color      lipgloss.TerminalColor
		fold       bool
		keep       func(sweep.Item) bool
	}
	secs := []sec{
		{"RECOMMENDED", "safe to remove: comes back on its own or unused for a while", green, false,
			func(it sweep.Item) bool { return (it.Recommended || it.InUse) && !it.ReadOnly }},
		{"YOUR CALL", "check before removing · → opens a category", amber, true,
			func(it sweep.Item) bool { return !it.Recommended && !it.InUse && !it.ReadOnly }},
		{"NEEDS YOU FIRST", "buybytes won't touch these: do what VERDICT says, then scan again", gray, true,
			func(it sweep.Item) bool { return it.ReadOnly }},
	}
	for si, s := range secs {
		var idx []int
		var total, hiddenBytes int64
		hidden := 0
		for i, it := range m.items {
			if !s.keep(it) {
				continue
			}
			if !it.InUse {
				total += it.Size
			}
			if s.fold && !m.showSmall && it.Size < SmallCutoff {
				hidden++
				hiddenBytes += it.Size
				continue
			}
			idx = append(idx, i)
		}
		if len(idx) == 0 && hidden == 0 {
			continue
		}
		if len(m.rows) > 0 {
			m.rows = append(m.rows, row{kind: rowSpacer, sec: si})
		}
		m.rows = append(m.rows, row{kind: rowSection, sec: si, color: s.color,
			text: fmt.Sprintf("%s · %s  %s", s.name, s.desc, sweep.HumanSize(total))})
		for start := 0; start < len(idx); {
			c := m.items[idx[start]].Category
			end := start
			for end < len(idx) && m.items[idx[end]].Category == c {
				end++
			}
			members := append([]int(nil), idx[start:end]...)
			m.rows = append(m.rows, row{kind: rowCategory, sec: si, cat: c, text: string(c), members: members})
			if m.isOpen(si, c) {
				for k, i := range members {
					m.rows = append(m.rows, row{kind: rowItem, sec: si, cat: c, item: i, last: k == len(members)-1})
				}
			}
			start = end
		}
		if hidden > 0 {
			m.rows = append(m.rows, row{kind: rowNote, sec: si,
				text: fmt.Sprintf("+ %d smaller items under 300 MB (%s) · press S to show them", hidden, sweep.HumanSize(hiddenBytes))})
		}
	}
	m.cursor = -1
	if keep != nil {
		for r, rw := range m.rows {
			if rw.kind == keep.kind && rw.sec == keep.sec && rw.cat == keep.cat && (rw.kind != rowItem || rw.item == keep.item) {
				m.cursor = r
				break
			}
		}
		if m.cursor < 0 && keep.kind == rowItem { // its category was folded: land on the category
			for r, rw := range m.rows {
				if rw.kind == rowCategory && rw.sec == keep.sec && rw.cat == keep.cat {
					m.cursor = r
					break
				}
			}
		}
	}
	if m.cursor < 0 {
		m.cursor, m.offset = 0, 0
		m.move(1)
		m.move(-1)
	}
	m.clampScroll()
}

func (m *model) current() (int, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) || m.rows[m.cursor].kind != rowItem {
		return 0, false
	}
	return m.rows[m.cursor].item, true
}

// toggleGroup ticks every item in idx, or unticks them all if all are ticked.
func (m *model) toggleGroup(idx []int) {
	all := true
	for _, i := range idx {
		if !m.selected[i] {
			all = false
		}
	}
	for _, i := range idx {
		m.selected[i] = !all
	}
}

// categoryItems lists the selectable items under the category row r.
func (m *model) categoryItems(r int) []int {
	var out []int
	for _, i := range m.rows[r].members {
		if it := m.items[i]; !it.ReadOnly && !it.InUse {
			out = append(out, i)
		}
	}
	return out
}

// move steps the cursor by n selectable rows, skipping headers and notes.
func (m *model) move(n int) {
	if len(m.rows) == 0 {
		return
	}
	step := 1
	if n < 0 {
		step, n = -1, -n
	}
	if n == 0 {
		n = 1
	}
	pos := m.cursor
	for moved := 0; moved < n; {
		next := pos + step
		for next >= 0 && next < len(m.rows) && !m.rows[next].selectable() {
			next += step
		}
		if next < 0 || next >= len(m.rows) {
			break
		}
		pos = next
		moved++
	}
	if !m.rows[pos].selectable() { // started on a header (initial state)
		for pos < len(m.rows)-1 && !m.rows[pos].selectable() {
			pos++
		}
	}
	m.cursor = pos
}

// sectionItems lists the selectable items in the cursor's section.
func (m *model) sectionItems(r int) []int {
	if r < 0 || r >= len(m.rows) {
		return nil
	}
	var out []int
	for _, rw := range m.rows {
		if rw.kind == rowItem && rw.sec == m.rows[r].sec && !m.items[rw.item].ReadOnly && !m.items[rw.item].InUse {
			out = append(out, rw.item)
		}
	}
	return out
}

func (m *model) selectedCount() int {
	n := 0
	for i, ok := range m.selected {
		if ok && !m.items[i].ReadOnly {
			n++
		}
	}
	return n
}

func (m *model) selectedBytes() int64 {
	var t int64
	for i, ok := range m.selected {
		if ok && !m.items[i].ReadOnly {
			t += m.items[i].Size
		}
	}
	return t
}

const (
	topLines    = 6 // framed title + keys (4), scan info, column header
	bigTopLines = 8 // the same with the big selected total
)

// showBig: the big total needs room; small windows keep the one-line header.
func (m *model) showBig() bool { return m.height >= 24 && m.width >= 90 }

func (m *model) topHeight() int {
	if m.showBig() {
		return bigTopLines
	}
	return topLines
}

// keepSelected counts ticked items whose verdict says to keep them.
func (m *model) keepSelected() int {
	n := 0
	for i, on := range m.selected {
		if on && !m.items[i].ReadOnly && m.items[i].Verdict == sweep.VerdictKeep {
			n++
		}
	}
	return n
}

func (m *model) keepWarning() string {
	switch n := m.keepSelected(); n {
	case 0:
		return ""
	case 1:
		return "⚠ 1 ticked item says keep: you used it recently"
	default:
		return fmt.Sprintf("⚠ %d ticked items say keep: you still use them", n)
	}
}

// bigHeader is the framed header with the selected total in big digits.
func (m *model) bigHeader(mode string) string {
	bytes, n := m.selectedBytes(), m.selectedCount()
	digits := lipgloss.NewStyle().Foreground(accent).Bold(true)
	if n == 0 {
		digits = dim
	}
	big := bigText(sweep.HumanSize(bytes))
	items := fmt.Sprintf("SELECTED · %d items", n)
	if n == 1 {
		items = "SELECTED · 1 item"
	}
	after := " once the Trash is emptied"
	if m.purge {
		after = " after deleting"
	}
	space := "free now " + bold.Render(sweep.HumanSize(m.freeBefore))
	if n > 0 {
		space += " → " + lipgloss.NewStyle().Foreground(green).Bold(true).Render(sweep.HumanSize(m.freeBefore+bytes)) + dim.Render(after)
	}
	third := dim.Render("tick items with SPACE, then press ENTER")
	if w := m.keepWarning(); w != "" {
		third = lipgloss.NewStyle().Foreground(amber).Bold(true).Render(w)
	} else if n > 0 {
		third = dim.Render("press ENTER to review them")
	}
	return digits.Render(big[0]) + "  " + digits.Render(items) + "   " + mode + "\n" +
		digits.Render(big[1]) + "  " + space + "\n" +
		digits.Render(big[2]) + "  " + third
}

func (m *model) listHeight() int {
	return max(m.height-m.topHeight(), 3)
}

// rowLines is how many screen lines a row takes (expanded items show paths).
func (m *model) rowLines(r int) int {
	if m.rows[r].kind == rowItem && m.expanded[m.rows[r].item] {
		return 2 + min(len(m.items[m.rows[r].item].Paths), 6)
	}
	return 1
}

func (m *model) clampScroll() {
	if len(m.rows) == 0 {
		return
	}
	if m.cursor < m.offset {
		m.offset = m.cursor
		for m.offset > 0 && m.rows[m.offset-1].kind == rowSection {
			m.offset-- // keep the headers above the first item visible
		}
	}
	for {
		lines := 0
		for r := m.offset; r <= m.cursor && r < len(m.rows); r++ {
			lines += m.rowLines(r)
		}
		if lines <= m.listHeight() || m.offset >= m.cursor {
			break
		}
		m.offset++
	}
}

// revealGroup scrolls just enough to show every item of the category under the
// cursor. A group taller than the screen gets its title at the top.
func (m *model) revealGroup() {
	end := m.cursor
	for end+1 < len(m.rows) && m.rows[end+1].kind == rowItem {
		end++
	}
	lines := 0
	for r := m.offset; r <= end; r++ {
		lines += m.rowLines(r)
	}
	for lines > m.listHeight() && m.offset < m.cursor {
		lines -= m.rowLines(m.offset)
		m.offset++
	}
}

func (m *model) View() string {
	switch m.phase {
	case phasePickMode:
		return m.viewPickMode()
	case phaseScanning:
		return m.viewScanning()
	case phaseConfirm:
		return m.viewConfirm()
	case phaseRemoving:
		return m.viewRemoving()
	case phaseDone, phaseTrashConfirm, phaseEmptying:
		return m.summary(true)
	}
	return m.viewList()
}

func (m *model) barWidth() int {
	w := m.width
	if w <= 0 {
		w = 80
	}
	return max(min(40, w-14), 10)
}

func (m *model) progressLine(frac float64) string {
	return "  " + lipgloss.NewStyle().Foreground(accent).Render(sweep.Bar(frac, m.barWidth())) +
		bold.Render(fmt.Sprintf(" %3d%%", int(frac*100)))
}

func (m *model) viewScanning() string {
	var b strings.Builder
	b.WriteString("\n  " + title.Render("buybytes") + dim.Render("  looking for space you forgot about") + "\n\n")
	b.WriteString(m.progressLine(m.frac) + "\n")
	b.WriteString("  " + m.spin.View() + " " + dim.Render(ansi.Truncate(m.label, max(m.width-6, 20), "…")) + "\n")
	return b.String()
}

func (m *model) viewRemoving() string {
	var b strings.Builder
	frac := 1.0
	if m.removeTotal > 0 {
		frac = float64(m.removeDone) / float64(m.removeTotal)
	}
	verb := "moving to the Trash"
	if m.purge {
		verb = "deleting"
	}
	if m.dryRun {
		verb = "dry run"
	}
	b.WriteString("\n  " + title.Render("buybytes") + dim.Render("  "+verb) + "\n\n")
	b.WriteString(m.progressLine(frac) + dim.Render(fmt.Sprintf("   %s of %s", sweep.HumanSize(m.removeDone), sweep.HumanSize(m.removeTotal))) + "\n")
	if m.removing != "" {
		b.WriteString(fmt.Sprintf("  %s %s %s\n", m.spin.View(), ansi.Truncate(m.removing, max(m.width-20, 20), "…"),
			dim.Render(fmt.Sprintf("(%d of %d)", len(m.results)+1, m.removeCount))))
	} else {
		b.WriteString("  " + m.spin.View() + dim.Render(" measuring the space you got back…") + "\n")
	}
	return b.String()
}

func keyBar(keys [][2]string) string {
	var parts []string
	for _, k := range keys {
		parts = append(parts, capKey.Render(k[0])+" "+k[1])
	}
	return strings.Join(parts, "   ")
}

// columns returns the name, verdict and last-used widths for a screen width
// (0 means the column is hidden on narrow screens).
func columns(w int) (nameW, verdW, lastW int) {
	nameW = min(46, max(16, w/3))
	if w >= 70 {
		verdW = 15
	}
	if w >= 90 {
		lastW = 10
	}
	return
}

func (m *model) viewList() string {
	w := m.width
	if w <= 0 {
		w = 100
	}
	if len(m.items) == 0 {
		return "\n  " + title.Render("buybytes") + "  nothing big to clean. Nice.\n\n  " + dim.Render("q to quit") + "\n"
	}
	mode := lipgloss.NewStyle().Foreground(green).Render("move to Trash")
	if m.purge {
		mode = lipgloss.NewStyle().Foreground(red).Bold(true).Render("DELETE PERMANENTLY")
	}
	if m.dryRun {
		mode += dim.Render(" (dry run)")
	}
	mode += dim.Render(" · P to switch")
	head := fmt.Sprintf("%s  free %s · selected %s in %d items · %s",
		banner.Render("buybytes"), bold.Render(sweep.HumanSize(m.freeBefore)),
		lipgloss.NewStyle().Foreground(accent).Bold(true).Render(sweep.HumanSize(m.selectedBytes())), m.selectedCount(), mode)
	keys := keyBar([][2]string{
		{"SPACE", "select (category = all)"}, {"ENTER", "review & remove"}, {"A", "whole section"},
		{"S", "smaller"}, {"→ ←", "open / close"}, {"Q", "quit"},
	})
	subText := fmt.Sprintf(" %s mode · scanned %d projects in %s", m.modeName(), m.projects, m.took.Round(time.Second))
	if m.mode == sweep.ModeMedia {
		subText = fmt.Sprintf(" media mode · scanned in %s", m.took.Round(time.Second))
	}
	if len(m.blocked) > 0 {
		var names []string
		for _, b := range m.blocked {
			names = append(names, "~/"+filepath.Base(b))
		}
		subText += " · skipped " + strings.Join(names, ", ") + " (macOS privacy: allow access or grant Full Disk Access)"
	}
	if m.showBig() { // the compact header already carries the name
		subText = " buybytes ·" + subText
	}
	nameW, verdW, lastW := columns(w)
	colHead := strings.Repeat(" ", itemIndent+4) + "     " + colHdr.Render("SIZE") + "  " + colHdr.Render("NAME") + strings.Repeat(" ", nameW-4) + "  "
	if verdW > 0 {
		colHead += colHdr.Render("VERDICT") + strings.Repeat(" ", verdW-7) + "  "
	}
	if lastW > 0 {
		colHead += colHdr.Render("LAST USED") + strings.Repeat(" ", lastW-9) + "  "
	}
	colHead += colHdr.Render("ABOUT")
	inner := max(w-4, 10)
	if m.showBig() {
		var ls []string
		for _, l := range strings.Split(m.bigHeader(mode), "\n") {
			ls = append(ls, ansi.Truncate(l, inner, "…"))
		}
		head = strings.Join(ls, "\n")
	} else {
		head = ansi.Truncate(head, inner, "…")
	}
	top := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 1).Width(max(w-2, 12)).
		Render(head + "\n" + ansi.Truncate(keys, inner, "…"))

	var lines []string
	used := 0
	for r := m.offset; r < len(m.rows) && used < m.listHeight(); r++ {
		for _, l := range m.renderRow(r, w) {
			if used >= m.listHeight() {
				break
			}
			lines = append(lines, l)
			used++
		}
	}
	for used < m.listHeight() {
		lines = append(lines, "")
		used++
	}
	return top + "\n" + dim.Render(ansi.Truncate(subText, w, "…")) + "\n" + ansi.Truncate(colHead, w, "") + "\n" +
		strings.Join(lines, "\n")
}

func pad(s string, n int) string {
	s = ansi.Truncate(s, n, "…")
	return s + strings.Repeat(" ", max(0, n-ansi.StringWidth(s)))
}

// itemIndent is the width before an item's checkbox: gutter, indent and tree line.
const (
	itemIndent = 7
	pathIndent = "              "
)

func (m *model) renderRow(r, w int) []string {
	rw := m.rows[r]
	switch rw.kind {
	case rowSection:
		return []string{" " + lipgloss.NewStyle().Foreground(rw.color).Bold(true).Render(ansi.Truncate(rw.text, w-2, "…"))}
	case rowCategory:
		return []string{m.renderCategory(r, w)}
	case rowNote:
		return []string{dim.Italic(true).Render("      " + ansi.Truncate(rw.text, w-7, "…"))}
	case rowSpacer:
		return []string{""}
	}
	tree := "├─"
	if rw.last {
		tree = "└─"
	}
	it := m.items[rw.item]
	nameW, verdW, lastW := columns(w)
	box := "[ ]"
	switch {
	case it.ReadOnly:
		box = " · "
	case m.selected[rw.item]:
		box = "[✓]"
	}
	last := sweep.Ago(it.LastUsed, m.now)
	if last == "" {
		last = "-"
	}
	size := fmt.Sprintf("%9s", sweep.HumanSize(it.Size))
	name := pad(sweep.Fit(it.Title, nameW), nameW)
	fixed := itemIndent + 3 + 1 + 9 + 2 + nameW + 2
	if verdW > 0 {
		fixed += verdW + 2
	}
	if lastW > 0 {
		fixed += lastW + 2
	}
	detail := ""
	if rest := w - fixed - 1; rest > 8 {
		detail = ansi.Truncate(it.Detail, rest, "…")
	}

	var line string
	if r == m.cursor {
		// One style over plain text, so the highlight covers the whole row.
		plain := "▶   " + tree + " " + box + " " + size + "  " + name + "  "
		if verdW > 0 {
			plain += pad(it.Verdict, verdW) + "  "
		}
		if lastW > 0 {
			plain += pad(last, lastW) + "  "
		}
		plain += detail
		line = cursorS.Render(pad(plain, w))
	} else {
		// Ticked rows get their own background, so what will go stands out.
		ticked := m.selected[rw.item] && !it.ReadOnly
		on := func(st lipgloss.Style, t string) string {
			if ticked {
				st = st.Background(tickedBg)
			}
			return st.Render(t)
		}
		plain := lipgloss.NewStyle()
		nameS, detailS := plain, dim
		boxS := on(plain, box)
		if ticked {
			boxS = tickS.Render(" ✓ ")
			nameS = bold
		} else if it.ReadOnly {
			boxS = dim.Render(box)
		}
		if it.InUse {
			detailS = plain.Foreground(green)
		}
		line = on(plain, "    ") + on(dim, tree) + on(plain, " ") + boxS + on(plain, " ") +
			on(sizeStyle(it.Size), size) + on(plain, "  ") + on(nameS, name) + on(plain, "  ")
		if verdW > 0 {
			line += on(verdictStyle(it.Verdict), pad(it.Verdict, verdW)) + on(plain, "  ")
		}
		if lastW > 0 {
			line += on(lastUsedStyle(it.LastUsed, m.now), pad(last, lastW)) + on(plain, "  ")
		}
		line += on(detailS, detail)
		if ticked {
			line += on(plain, strings.Repeat(" ", max(0, w-ansi.StringWidth(line))))
		}
	}
	out := []string{line}
	if m.expanded[rw.item] {
		out = append(out, dim.Render(pathIndent+ansi.Truncate(it.Detail, w-15, "…")))
		for i, p := range it.Paths {
			if i == 5 && len(it.Paths) > 6 {
				out = append(out, dim.Render(fmt.Sprintf(pathIndent+"… and %d more", len(it.Paths)-5)))
				break
			}
			out = append(out, dim.Render(pathIndent+ansi.Truncate(p, w-15, "…")))
		}
		if len(it.Paths) == 0 && len(it.Command) > 0 {
			out = append(out, dim.Render(pathIndent+"runs: "+strings.Join(it.Command, " ")))
		}
	}
	return out
}

func (m *model) renderCategory(r, w int) string {
	rw := m.rows[r]
	idx := m.categoryItems(r)
	var total int64
	for _, i := range rw.members {
		if it := m.items[i]; !it.InUse { // in-use items stay, so they don't count
			total += it.Size
		}
	}
	box := "   "
	if rw.sec != secReadOnly && len(idx) > 0 {
		n := 0
		for _, i := range idx {
			if m.selected[i] {
				n++
			}
		}
		switch {
		case n == len(idx):
			box = "[✓]"
		case n > 0:
			box = "[-]"
		default:
			box = "[ ]"
		}
	}
	caret := "▾"
	if !m.isOpen(rw.sec, rw.cat) {
		caret = "▸"
	}
	count := fmt.Sprintf("%d items", len(rw.members))
	if len(rw.members) == 1 {
		count = "1 item"
	}
	hint := sweep.CategoryHint[rw.cat]
	size := fmt.Sprintf("%9s", sweep.HumanSize(total))
	if r == m.cursor {
		plain := "▶ " + box + " " + caret + " " + rw.text + "  " + strings.TrimSpace(size) + " · " + count
		if hint != "" {
			plain += " · " + hint
		}
		return cursorS.Render(pad(ansi.Truncate(plain, w, "…"), w))
	}
	boxS := box
	if box == "[✓]" {
		boxS = tickS.Render(" ✓ ")
	} else if box == "[-]" {
		boxS = lipgloss.NewStyle().Foreground(accent).Bold(true).Render(box)
	}
	line := "  " + boxS + " " + dim.Render(caret) + " " + bold.Render(rw.text) + "  " +
		sizeStyle(total).Render(strings.TrimSpace(size)) + dim.Render(" · "+count)
	if hint != "" {
		line += dim.Render(" · " + hint)
	}
	return ansi.Truncate(line, w, "…")
}

func (m *model) viewConfirm() string {
	var b strings.Builder
	verb := "Move to Trash"
	if m.purge {
		verb = lipgloss.NewStyle().Foreground(red).Bold(true).Render("PERMANENTLY DELETE")
	}
	b.WriteString("\n  " + title.Render("Ready to clean") + "\n\n")
	// Items that say keep come first, so they can't hide in "… and N more".
	var picked, rest []int
	for i, it := range m.items {
		switch {
		case !m.selected[i] || it.ReadOnly:
		case it.Verdict == sweep.VerdictKeep:
			picked = append(picked, i)
		default:
			rest = append(rest, i)
		}
	}
	picked = append(picked, rest...)
	n := len(picked)
	for _, i := range picked[:min(n, 15)] {
		it := m.items[i]
		b.WriteString(fmt.Sprintf("    %9s  %s", sweep.HumanSize(it.Size), it.Title))
		if it.Verdict == sweep.VerdictKeep {
			used := "says keep"
			if ago := sweep.Ago(it.LastUsed, m.now); ago != "" {
				used += " · used " + ago
			}
			b.WriteString("  " + lipgloss.NewStyle().Foreground(amber).Bold(true).Render("⚠ "+used))
		}
		b.WriteString("\n")
		if it.Category == sweep.CatDev { // the title is the project; say what really goes
			b.WriteString(dim.Render("               "+ansi.Truncate(it.Detail, max(m.width-16, 30), "…")) + "\n")
		}
	}
	if n > 15 {
		b.WriteString(dim.Render(fmt.Sprintf("    … and %d more\n", n-15)))
	}
	b.WriteString(fmt.Sprintf("\n  %s %d items, %s?\n\n", verb, n, bold.Render(sweep.HumanSize(m.selectedBytes()))))
	if w := m.keepWarning(); w != "" {
		b.WriteString("  " + lipgloss.NewStyle().Foreground(amber).Bold(true).Render(w) + "\n\n")
	}
	b.WriteString(keyBar([][2]string{{"Y", "yes, go ahead"}, {"N", "no, back to the list"}}) + "\n")
	if m.dryRun {
		b.WriteString(dim.Render("\n  dry run: nothing will actually be touched\n"))
	}
	return b.String()
}

func (m *model) movedPaths() []string {
	var out []string
	for _, r := range m.results {
		if r.Err == nil {
			out = append(out, r.Moved...)
		}
	}
	return out
}

func (m *model) trashedBytes() int64 {
	var t int64
	for _, r := range m.results {
		if r.Err == nil && len(r.Moved) > 0 {
			t += r.Item.Size
		}
	}
	return t
}

func (m *model) canEmptyTrash() bool {
	return !m.dryRun && !m.trashEmptied && len(m.movedPaths()) > 0
}

func (m *model) summary(interactive bool) string {
	var b strings.Builder
	var ok int64
	var errs []string
	for _, r := range m.results {
		if r.Err != nil {
			errs = append(errs, fmt.Sprintf("    ✗ %s: %v", r.Item.Title, r.Err))
			continue
		}
		ok += r.Item.Size
	}
	freed := max(m.freeAfter-m.freeBefore, 0)
	trashed := m.trashedBytes()
	b.WriteString("\n  " + title.Render("buybytes") + "\n\n")
	if m.dryRun {
		b.WriteString(fmt.Sprintf("  Dry run: would have removed %s. Nothing was touched.\n", bold.Render(sweep.HumanSize(ok))))
	} else {
		b.WriteString(fmt.Sprintf("  %s freed on disk (measured)\n", lipgloss.NewStyle().Foreground(green).Bold(true).Render(sweep.HumanSize(freed))))
		switch {
		case m.trashEmptied:
			b.WriteString(fmt.Sprintf("  %s removed from the Trash for good\n", bold.Render(sweep.HumanSize(trashed))))
		case trashed > 0:
			b.WriteString(fmt.Sprintf("  %s is in the Trash, so that space comes back once it's emptied\n", bold.Render(sweep.HumanSize(trashed))))
		}
	}
	if m.trashErr != nil {
		errs = append(errs, fmt.Sprintf("    ✗ emptying the Trash: %v", m.trashErr))
	}
	if len(errs) > 0 {
		b.WriteString("\n  Couldn't remove:\n" + strings.Join(errs, "\n") + "\n")
	}
	if interactive {
		b.WriteString("\n")
		switch m.phase {
		case phaseTrashConfirm:
			b.WriteString(fmt.Sprintf("  Permanently delete the %s buybytes just moved to the Trash?\n", bold.Render(sweep.HumanSize(trashed))))
			b.WriteString(dim.Render("  Anything else in your Trash is left alone. This can't be undone.") + "\n\n")
			b.WriteString(keyBar([][2]string{{"Y", "yes, delete"}, {"N", "no"}}) + "\n")
		case phaseEmptying:
			b.WriteString("  " + m.spin.View() + " emptying those items from the Trash…\n")
		default:
			var keys [][2]string
			if m.canEmptyTrash() {
				keys = append(keys, [2]string{"E", fmt.Sprintf("empty them from the Trash now (%s)", sweep.HumanSize(trashed))})
			}
			if m.post != "" {
				keys = append(keys, [2]string{"L", "post on LinkedIn"}, [2]string{"X", "post on X"}, [2]string{"C", "copy"})
				box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 2).MarginLeft(2)
				b.WriteString(bold.Render("  Brag about it on LinkedIn or X:") + "\n" + box.Render(m.post) + "\n\n")
			}
			keys = append(keys, [2]string{"Q", "quit"})
			b.WriteString("  " + keyBar(keys) + "\n")
			if m.notice != "" {
				b.WriteString("\n  " + lipgloss.NewStyle().Foreground(green).Render(m.notice) + "\n")
			}
		}
	}
	b.WriteString("\n")
	return b.String()
}

// Styles shared with the plain `buybytes scan` output.
var (
	Green         lipgloss.TerminalColor = green
	Amber         lipgloss.TerminalColor = amber
	Gray          lipgloss.TerminalColor = gray
	Dim                                  = dim
	ColumnHeader                         = colHdr
	SizeStyle                            = sizeStyle
	VerdictStyle                         = verdictStyle
	LastUsedStyle                        = lastUsedStyle
)

func copyText(s string) error {
	cmd := exec.Command("pbcopy")
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run()
}

func (m *model) modeName() string {
	switch m.mode {
	case sweep.ModeMedia:
		return "media"
	case sweep.ModeAll:
		return "all"
	}
	return "developer"
}

func (m *model) viewPickMode() string {
	w := m.width
	if w <= 0 {
		w = 100
	}
	var b strings.Builder
	b.WriteString("\n  " + banner.Render("buybytes") + "  " + dim.Render("buy back your bytes!") + "\n\n")
	b.WriteString("  " + bold.Render("What should I look at?") + "\n\n")
	for i, c := range modeChoices {
		radio, line := "( )", fmt.Sprintf("%d  %-11s %s", i+1, c.name, c.what)
		if i == m.pick {
			radio = "(•)"
			b.WriteString(cursorS.Render(pad("  ▶ "+radio+" "+line, w-2)) + "\n")
			continue
		}
		b.WriteString("    " + dim.Render(radio) + " " + bold.Render(fmt.Sprintf("%d  %-11s", i+1, c.name)) + " " +
			dim.Render(ansi.Truncate(c.what, max(w-24, 10), "…")) + "\n")
	}
	b.WriteString("\n  " + keyBar([][2]string{{"↑↓", "choose"}, {"ENTER", "start scanning"}, {"1-3", "pick and start"}, {"Q", "quit"}}) + "\n")
	b.WriteString("\n  " + dim.Render("Skip this next time: buybytes --mode dev · buybytes media · buybytes --mode all") + "\n")
	return b.String()
}
