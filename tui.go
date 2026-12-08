package main

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// runTUI starts the interactive mode in the current directory.
func runTUI(overflow OverflowMode) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(newModel(dir, overflow)).Run()
	return err
}

type screen int

const (
	screenFiles screen = iota
	screenSettings
	screenConfirm
	screenRunning
	screenResult
)

type csvFile struct {
	name    string
	path    string
	size    int64
	mod     time.Time
	hasXLSX bool
}

// Delimiter choices on the settings screen. delimAuto and delimCustom are
// placeholders resolved by effectiveDelim.
const (
	delimAuto   rune = 0
	delimCustom rune = -1
)

var delimChoices = []rune{delimAuto, ';', ',', '\t', '|', delimCustom}

type field int

const (
	fieldDelim field = iota
	fieldOverflow
	fieldConvert
	numFields
)

// Lines of the first record parsed with a given delimiter, for the preview.
type recordPreview struct {
	fields []string
	err    error
}

type convertDoneMsg struct {
	res Result
	err error
}

type model struct {
	dir           string
	width, height int
	screen        screen

	// File list.
	files   []csvFile
	listErr error
	cursor  int
	offset  int

	// Settings for the chosen file.
	file      csvFile
	firstLine string
	lineErr   error
	detected  rune // 0 if detection failed
	records   map[rune]recordPreview
	delimIdx  int
	custom    textinput.Model
	overflow  OverflowMode
	focus     field
	notice    string // validation message on the settings screen

	// Running conversion.
	spin     spinner.Model
	rows     *atomic.Int64
	started  time.Time
	cancel   context.CancelFunc
	quitting bool
	runDelim rune

	// Result.
	res     Result
	resErr  error
	elapsed time.Duration
	vp      viewport.Model
}

func newModel(dir string, overflow OverflowMode) model {
	ti := textinput.New()
	ti.Placeholder = "char"
	ti.CharLimit = 3 // room for `\t`
	ti.SetWidth(4)
	ti.Prompt = ""

	m := model{
		dir:      dir,
		width:    80,
		height:   24,
		custom:   ti,
		overflow: overflow,
		spin:     spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(accentStyle)),
		vp:       viewport.New(),
	}
	m.loadFiles()
	return m
}

func (m model) Init() tea.Cmd { return nil }

// --- styles -----------------------------------------------------------------

var (
	accent      = lipgloss.Color("#7D56F4")
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(accent).Padding(0, 1)
	accentStyle = lipgloss.NewStyle().Foreground(accent)
	boldStyle   = lipgloss.NewStyle().Bold(true)
	dimStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("9")).Bold(true)
	okStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("10")).Bold(true)
	warnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	cursorStyle = lipgloss.NewStyle().Foreground(accent).Bold(true)
	chosenStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF")).Background(accent).Bold(true).Padding(0, 1)
	optionStyle = lipgloss.NewStyle().Padding(0, 1)
	markStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#1A1A1A")).Background(lipgloss.Color("#FFD866")).Bold(true)
	quotedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("110"))
	boxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240")).Padding(0, 1)
	helpStyle   = dimStyle
)

// --- update -----------------------------------------------------------------

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.resizeViewport()
		return m, nil

	case spinner.TickMsg:
		if m.screen != screenRunning {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case convertDoneMsg:
		if m.quitting {
			return m, tea.Quit
		}
		m.cancel()
		m.res, m.resErr, m.elapsed = msg.res, msg.err, time.Since(m.started)
		m.screen = screenResult
		m.vp.SetContent(m.resultDetails())
		m.vp.GotoTop()
		m.resizeViewport()
		return m, nil

	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			if m.screen == screenRunning {
				m.quitting = true
				m.cancel()
				return m, nil
			}
			return m, tea.Quit
		}
		switch m.screen {
		case screenFiles:
			return m.updateFiles(msg)
		case screenSettings:
			return m.updateSettings(msg)
		case screenConfirm:
			return m.updateConfirm(msg)
		case screenResult:
			return m.updateResult(msg)
		}
	}

	// Let the custom delimiter input blink etc.
	if m.screen == screenSettings && m.customActive() {
		var cmd tea.Cmd
		m.custom, cmd = m.custom.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m model) updateFiles(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	page := max(1, m.listHeight())
	switch msg.String() {
	case "q", "esc":
		return m, tea.Quit
	case "up", "k":
		m.cursor--
	case "down", "j":
		m.cursor++
	case "pgup":
		m.cursor -= page
	case "pgdown":
		m.cursor += page
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.cursor = len(m.files) - 1
	case "r":
		m.loadFiles()
	case "enter":
		if len(m.files) > 0 {
			return m.openFile(m.files[m.cursor])
		}
	}
	m.cursor = max(0, min(m.cursor, len(m.files)-1))
	m.scrollList()
	return m, nil
}

func (m model) updateSettings(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		m.custom.Blur()
		m.loadFiles()
		m.screen = screenFiles
		return m, nil
	case "up", "shift+tab":
		m.focus = (m.focus + numFields - 1) % numFields
		return m, m.syncCustomFocus()
	case "down", "tab":
		m.focus = (m.focus + 1) % numFields
		return m, m.syncCustomFocus()
	case "left", "right", "space", " ":
		step := 1
		if key == "left" {
			step = -1
		}
		switch m.focus {
		case fieldDelim:
			m.delimIdx = (m.delimIdx + step + len(delimChoices)) % len(delimChoices)
			m.notice = ""
			return m, m.syncCustomFocus()
		case fieldOverflow:
			if m.overflow == OverflowError {
				m.overflow = OverflowTruncate
			} else {
				m.overflow = OverflowError
			}
			return m, nil
		case fieldConvert:
			if key == "space" || key == " " {
				return m.startConvert()
			}
		}
		return m, nil
	case "enter":
		return m.startConvert()
	}

	if m.customActive() {
		var cmd tea.Cmd
		m.custom, cmd = m.custom.Update(msg)
		m.notice = ""
		return m, cmd
	}
	return m, nil
}

func (m model) updateConfirm(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y", "enter":
		return m.run()
	case "n", "N", "esc":
		m.screen = screenSettings
	}
	return m, nil
}

func (m model) updateResult(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "esc", "b", "enter":
		m.screen = screenSettings
		m.file.hasXLSX = fileExists(xlsxPathFor(m.file.path))
		return m, m.syncCustomFocus()
	case "f":
		m.loadFiles()
		m.screen = screenFiles
		return m, nil
	}
	var cmd tea.Cmd
	m.vp, cmd = m.vp.Update(msg)
	return m, cmd
}

// --- actions ----------------------------------------------------------------

func (m *model) loadFiles() {
	m.files, m.listErr = listCSVFiles(m.dir)
	m.cursor = max(0, min(m.cursor, len(m.files)-1))
	m.scrollList()
}

func listCSVFiles(dir string) ([]csvFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []csvFile
	for _, e := range entries {
		if !strings.EqualFold(filepath.Ext(e.Name()), ".csv") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		fi, err := os.Stat(path) // follows symlinks
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		files = append(files, csvFile{
			name:    e.Name(),
			path:    path,
			size:    fi.Size(),
			mod:     fi.ModTime(),
			hasXLSX: fileExists(xlsxPathFor(path)),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		return strings.ToLower(files[i].name) < strings.ToLower(files[j].name)
	})
	return files, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (m model) openFile(f csvFile) (tea.Model, tea.Cmd) {
	m.file = f
	m.firstLine, m.lineErr = readFirstLine(f.path, 64*1024)
	m.detected, _ = detectDelimiter(f.path)
	m.records = map[rune]recordPreview{}
	m.delimIdx = 0
	m.custom.SetValue("")
	m.focus = fieldDelim
	m.notice = ""
	m.screen = screenSettings
	return m, m.syncCustomFocus()
}

// customActive reports whether keystrokes go to the custom delimiter input.
func (m model) customActive() bool {
	return m.focus == fieldDelim && delimChoices[m.delimIdx] == delimCustom
}

func (m *model) syncCustomFocus() tea.Cmd {
	if m.customActive() {
		return m.custom.Focus()
	}
	m.custom.Blur()
	return nil
}

// effectiveDelim resolves the selected delimiter choice.
func (m model) effectiveDelim() (rune, error) {
	switch d := delimChoices[m.delimIdx]; d {
	case delimAuto:
		if m.detected == 0 {
			return 0, errors.New("the delimiter could not be detected; choose one")
		}
		return m.detected, nil
	case delimCustom:
		if m.custom.Value() == "" {
			return 0, errors.New("type a custom delimiter")
		}
		return parseDelimiter(m.custom.Value())
	default:
		return d, nil
	}
}

func (m model) startConvert() (tea.Model, tea.Cmd) {
	delim, err := m.effectiveDelim()
	if err != nil {
		m.notice = err.Error()
		m.focus = fieldDelim
		return m, m.syncCustomFocus()
	}
	m.runDelim = delim
	m.custom.Blur()
	if fileExists(xlsxPathFor(m.file.path)) {
		m.screen = screenConfirm
		return m, nil
	}
	return m.run()
}

func (m model) run() (tea.Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	rows := &atomic.Int64{}
	m.cancel, m.rows, m.started = cancel, rows, time.Now()
	m.screen = screenRunning

	path, opt := m.file.path, Options{
		Delimiter: m.runDelim,
		Overflow:  m.overflow,
		Progress:  func(n int) { rows.Store(int64(n)) },
	}
	convert := func() tea.Msg {
		res, err := Convert(ctx, path, xlsxPathFor(path), opt)
		return convertDoneMsg{res, err}
	}
	return m, tea.Batch(m.spin.Tick, convert)
}

// --- layout helpers ---------------------------------------------------------

func (m model) contentWidth() int { return max(20, m.width-4) }

// listHeight is how many file rows fit on the files screen.
func (m model) listHeight() int { return max(3, m.height-7) }

func (m *model) scrollList() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, len(m.files)-h))
}

func (m *model) resizeViewport() {
	m.vp.SetWidth(m.contentWidth())
	m.vp.SetHeight(max(3, m.height-lipgloss.Height(m.resultHeader())-5))
}

// --- views ------------------------------------------------------------------

func (m model) View() tea.View {
	var body string
	switch m.screen {
	case screenFiles:
		body = m.viewFiles()
	case screenSettings:
		body = m.viewSettings()
	case screenConfirm:
		body = m.viewConfirm()
	case screenRunning:
		body = m.viewRunning()
	case screenResult:
		body = m.viewResult()
	}
	v := tea.NewView(lipgloss.NewStyle().Padding(1, 2, 0, 2).Render(body))
	v.AltScreen = true
	v.WindowTitle = "hz-csv-to-xlsx"
	return v
}

func (m model) header(sub string) string {
	return titleStyle.Render("CSV → XLSX") + "  " + dimStyle.Render(ansi.Truncate(sub, max(10, m.contentWidth()-14), "…"))
}

func (m model) viewFiles() string {
	var b strings.Builder
	b.WriteString(m.header("choose a CSV file in " + m.dir))
	b.WriteString("\n\n")

	switch {
	case m.listErr != nil:
		b.WriteString(errStyle.Render("Cannot read the directory: " + m.listErr.Error()))
	case len(m.files) == 0:
		b.WriteString(warnStyle.Render("No .csv files in this directory."))
		b.WriteString("\n" + dimStyle.Render("Run hz-csv-to-xlsx from the folder with your CSV files, or press r to reload."))
	default:
		nameW := 0
		for _, f := range m.files {
			nameW = max(nameW, ansi.StringWidth(f.name))
		}
		nameW = min(nameW, max(12, m.contentWidth()-42))
		end := min(len(m.files), m.offset+m.listHeight())
		for i := m.offset; i < end; i++ {
			f := m.files[i]
			name := ansi.Truncate(f.name, nameW, "…")
			name += strings.Repeat(" ", nameW-ansi.StringWidth(name))
			info := fmt.Sprintf("%9s  %s", humanSize(f.size), f.mod.Format("2006-01-02 15:04"))
			xlsx := ""
			if f.hasXLSX {
				xlsx = "  " + warnStyle.Render(".xlsx exists")
			}
			if i == m.cursor {
				b.WriteString(cursorStyle.Render("▸ "+name) + "  " + info + xlsx)
			} else {
				b.WriteString("  " + name + "  " + dimStyle.Render(info) + xlsx)
			}
			b.WriteString("\n")
		}
		if len(m.files) > m.listHeight() {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  %d/%d", m.cursor+1, len(m.files))))
		}
	}
	b.WriteString("\n\n" + helpStyle.Render("↑/↓ move · enter choose · r reload · q quit"))
	return b.String()
}

func (m model) viewSettings() string {
	w := m.contentWidth()
	var b strings.Builder
	b.WriteString(m.header(fmt.Sprintf("%s  (%s)", m.file.name, humanSize(m.file.size))))
	b.WriteString("\n\n")

	delim, delimErr := m.effectiveDelim()
	if delimErr != nil {
		delim = 0
	}

	// First line preview with the chosen delimiter highlighted.
	b.WriteString(boldStyle.Render("First line of the file") + dimStyle.Render("  (delimiter highlighted, quoted text in blue)") + "\n")
	if m.lineErr != nil {
		b.WriteString(errStyle.Render(m.lineErr.Error()) + "\n")
	} else {
		b.WriteString(boxStyle.Render(renderFirstLine(m.firstLine, delim, w-4, 6)) + "\n")
	}

	// Delimiter counts as a hint.
	counts := countOutsideQuotes(m.firstLine)
	var hints []string
	for _, d := range candidateDelimiters {
		s := fmt.Sprintf("%s ×%d", delimiterName(d), counts[d])
		if counts[d] > 0 {
			s = boldStyle.Render(s)
		} else {
			s = dimStyle.Render(s)
		}
		hints = append(hints, s)
	}
	detected := warnStyle.Render("not detected")
	if m.detected != 0 {
		detected = okStyle.Render(delimiterName(m.detected))
	}
	b.WriteString(dimStyle.Render("Outside quotes: ") + strings.Join(hints, "   ") + dimStyle.Render("    Detected: ") + detected + "\n")

	// The first record split with the chosen delimiter.
	if delim != 0 {
		b.WriteString(m.columnsPreview(delim, w) + "\n")
	}
	b.WriteString("\n")

	// Options.
	var delimOpts []string
	for i, d := range delimChoices {
		label := ""
		switch d {
		case delimAuto:
			label = "Auto"
			if m.detected != 0 {
				label += " (" + delimiterName(m.detected) + ")"
			}
		case delimCustom:
			label = "Custom"
		case '\t':
			label = "Tab"
		default:
			label = string(d)
		}
		delimOpts = append(delimOpts, renderOption(label, i == m.delimIdx, m.focus == fieldDelim))
	}
	delimRow := strings.Join(delimOpts, " ")
	if delimChoices[m.delimIdx] == delimCustom {
		delimRow += "  " + dimStyle.Render("[") + m.custom.View() + dimStyle.Render("]")
	}
	b.WriteString(m.fieldLabel(fieldDelim, "Delimiter") + delimRow + "\n")

	b.WriteString(m.fieldLabel(fieldOverflow, "Too-long cells") +
		renderOption("Stop with error", m.overflow == OverflowError, m.focus == fieldOverflow) + " " +
		renderOption(fmt.Sprintf("Truncate to %d", maxCellChars), m.overflow == OverflowTruncate, m.focus == fieldOverflow) + "\n")

	b.WriteString(m.fieldLabel(fieldConvert, "") + renderOption("Convert", m.focus == fieldConvert, true))
	out := filepath.Base(xlsxPathFor(m.file.path))
	if fileExists(xlsxPathFor(m.file.path)) {
		b.WriteString("  " + dimStyle.Render("→ "+out+" ") + warnStyle.Render("(exists, will ask before overwriting)"))
	} else {
		b.WriteString("  " + dimStyle.Render("→ "+out))
	}
	b.WriteString("\n")

	if m.notice != "" {
		b.WriteString("\n" + errStyle.Render(m.notice) + "\n")
	}
	b.WriteString("\n" + helpStyle.Render("↑/↓ field · ←/→ change · enter convert · esc back to files · ctrl+c quit"))
	return b.String()
}

func (m model) fieldLabel(f field, label string) string {
	marker := "  "
	style := lipgloss.NewStyle()
	if m.focus == f {
		marker = cursorStyle.Render("▸ ")
		style = boldStyle
	}
	return marker + style.Render(fmt.Sprintf("%-16s", label))
}

func renderOption(label string, chosen, focused bool) string {
	switch {
	case chosen && focused:
		return chosenStyle.Render(label)
	case chosen:
		return optionStyle.Bold(true).Underline(true).Render(label)
	default:
		return optionStyle.Foreground(lipgloss.Color("245")).Render(label)
	}
}

// columnsPreview shows the first record as split by delim.
func (m model) columnsPreview(delim rune, w int) string {
	p, ok := m.records[delim]
	if !ok {
		// records is a map shared between model copies, so caching here is
		// visible to later renders.
		p.fields, p.err = readFirstRecord(m.file.path, delim)
		m.records[delim] = p
	}
	if p.err != nil {
		return errStyle.Render(fmt.Sprintf("Split by %s: %v", delimiterName(delim), p.err))
	}
	var parts []string
	for i, f := range p.fields {
		f = strings.NewReplacer("\n", "⏎", "\r", "", "\t", "→").Replace(f)
		parts = append(parts, dimStyle.Render(fmt.Sprintf("%d:", i+1))+truncate(f, 30))
	}
	label := fmt.Sprintf("Split by %s → %d column(s): ", delimiterName(delim), len(p.fields))
	if len(p.fields) == 1 {
		label = warnStyle.Render(label)
	} else {
		label = okStyle.Render(label)
	}
	return clampLines(ansi.Wrap(label+strings.Join(parts, dimStyle.Render(" │ ")), w, ""), 3)
}

// renderFirstLine styles line for the preview: delim outside quotes is
// highlighted, quoted text colored, tabs and control characters made visible.
// The result is wrapped to width and cut to maxLines.
func renderFirstLine(line string, delim rune, width, maxLines int) string {
	if line == "" {
		return dimStyle.Render("(empty)")
	}
	line = truncate(line, width*maxLines+1)
	var b strings.Builder
	inQuotes := false
	for _, c := range line {
		shown := string(c)
		switch {
		case c == '\t':
			shown = "→"
		case c < 0x20 || c == 0x7f:
			shown = "·"
		}
		switch {
		case c == '"':
			inQuotes = !inQuotes
			b.WriteString(quotedStyle.Render(shown))
		case inQuotes:
			b.WriteString(quotedStyle.Render(shown))
		case c == delim:
			b.WriteString(markStyle.Render(shown))
		default:
			b.WriteString(shown)
		}
	}
	return clampLines(ansi.Hardwrap(b.String(), width, true), maxLines)
}

// clampLines keeps at most n lines of s, marking a cut with "…".
func clampLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + dimStyle.Render(" …")
}

func (m model) viewConfirm() string {
	return m.header(m.file.name) + "\n\n" +
		warnStyle.Render(filepath.Base(xlsxPathFor(m.file.path))+" already exists.") + "\n\n" +
		"Overwrite it? " + boldStyle.Render("(Y/n)") + "\n\n" +
		helpStyle.Render("y/enter overwrite · n/esc back")
}

func (m model) viewRunning() string {
	status := fmt.Sprintf("%s Converting with delimiter %s…  %d rows  %s",
		m.spin.View(), delimiterName(m.runDelim), m.rows.Load(), time.Since(m.started).Round(time.Second))
	help := "ctrl+c cancel and quit"
	if m.quitting {
		help = "cancelling…"
	}
	return m.header(m.file.name) + "\n\n" + status + "\n\n" + helpStyle.Render(help)
}

// resultHeader is the summary above the details viewport.
func (m model) resultHeader() string {
	out := xlsxPathFor(m.file.path)
	if m.resErr == nil {
		s := okStyle.Render(fmt.Sprintf("✓ Converted %d rows in %s", m.res.Rows, m.elapsed.Round(time.Millisecond))) +
			"\n" + dimStyle.Render("→ "+out)
		if n := len(m.res.Truncated); n > 0 {
			s += "\n" + warnStyle.Render(fmt.Sprintf("%d value(s) were truncated to %d characters:", n, maxCellChars))
		}
		return s
	}

	s := errStyle.Render("✗ Conversion failed") + "\n" + ansi.Wrap(m.resErr.Error(), m.contentWidth(), "")
	var limit *cellLimitError
	var bad *badDataError
	switch {
	case errors.As(m.resErr, &limit):
		s += "\n" + dimStyle.Render("Tip: choose \"Truncate\" for too-long cells to cut them instead.")
	case errors.As(m.resErr, &bad):
		s += "\n" + dimStyle.Render(fmt.Sprintf("Used delimiter %s. Tip: check the first-line preview and try another delimiter.", delimiterName(m.runDelim)))
	}
	return s
}

// resultDetails is the scrollable part of the result screen.
func (m model) resultDetails() string {
	w := m.contentWidth()
	var b strings.Builder
	cells := m.res.Truncated
	var limit *cellLimitError
	if errors.As(m.resErr, &limit) {
		cells = limit.cells
	}
	for _, c := range cells {
		b.WriteString(boldStyle.Render(ansi.Wrap(describeOversized(c), w, "")) + "\n")
		b.WriteString(dimStyle.Render(ansi.Hardwrap(strings.ReplaceAll(c.preview, "\r", ""), w, true)) + "\n\n")
	}
	var pe *csv.ParseError
	if errors.As(m.resErr, &pe) {
		b.WriteString(boldStyle.Render(fmt.Sprintf("Bad data on line %d:", pe.Line)) + "\n")
		b.WriteString(warnStyle.Render(ansi.Hardwrap(badDataLines(m.file.path, pe), w, true)) + "\n")
	}
	return b.String()
}

func (m model) viewResult() string {
	s := m.header(m.file.name) + "\n\n" + m.resultHeader() + "\n\n"
	if m.vp.TotalLineCount() > 0 && strings.TrimSpace(m.resultDetails()) != "" {
		s += m.vp.View() + "\n"
		if !m.vp.AtBottom() || !m.vp.AtTop() {
			s += dimStyle.Render(fmt.Sprintf("%3.f%%", m.vp.ScrollPercent()*100)) + "\n"
		}
	}
	return s + "\n" + helpStyle.Render("↑/↓ scroll · b/enter back to settings · f choose another file · q quit")
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
