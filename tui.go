package main

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	titleSt  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#1e1e2e")).Background(lipgloss.Color(hexGreen)).Padding(0, 1)
	headSt   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(hexBlue))
	cursorSt = lipgloss.NewStyle().Foreground(lipgloss.Color("#cba6f7")).Bold(true)
	appSt    = lipgloss.NewStyle().Padding(1, 2)
)

type pane int

const (
	reposPane pane = iota
	checksPane
)

type (
	statusesMsg struct {
		statuses []RepoStatus
		at       time.Time
	}
	tickMsg   struct{}
	openedMsg struct{ err error }
	rerunMsg  struct {
		desc string
		err  error
	}
	refreshSoonMsg struct{}
	notifiedMsg    struct{ err error }
	logMsg         struct {
		key string // the check it was read for
		log jobLog
		err error
	}
)

// logView is a check's log, shown in place of the checks pane.
type logView struct {
	key     string // repo and check, to drop a stale load
	check   Check
	repo    string
	log     jobLog
	loading bool
	err     error
	offset  int // lines scrolled up from the end
}

type model struct {
	gh    *github
	repos []Repo
	every time.Duration
	// badge names the CI badge cache for these repos and branch, refreshed
	// with each fetch so the status bar matches what the TUI shows.
	badge    string
	statuses []RepoStatus
	at       time.Time
	loading  bool
	spin     spinner.Model
	err      error

	focus       pane
	cursor      int // index into visible()
	checkCursor int
	attention   bool // only repos with failing, running or unreachable checks

	notify  notifier   // desktop notifications of checks that finish; nil for none
	confirm *rerunPlan // awaiting y/n
	log     *logView   // a check's log, open over the checks pane
	note    string     // the outcome of the last action, until the next key

	notifyFailed bool // a notification failed and that has been shown

	width, height int
}

func newModel(gh *github, repos []Repo, every time.Duration) model {
	return model{gh: gh, repos: repos, every: every,
		spin: spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(runSt))}
}

func (m model) Init() tea.Cmd { return m.fetch() }

func (m *model) fetch() tea.Cmd {
	m.loading = true
	gh, repos := m.gh, m.repos
	return tea.Batch(m.spin.Tick, func() tea.Msg {
		s := gh.fetchAll(context.Background(), repos)
		return statusesMsg{s, time.Now()}
	})
}

// visible is the repos shown, honouring the attention filter.
func (m model) visible() []RepoStatus {
	if !m.attention {
		return m.statuses
	}
	var out []RepoStatus
	for _, s := range m.statuses {
		if w := s.Worst(); w == stateFailed || w == stateRunning || len(s.Checks) == 0 && len(s.Errors) > 0 {
			out = append(out, s)
		}
	}
	return out
}

func (m model) selected() (RepoStatus, bool) {
	v := m.visible()
	if m.cursor < len(v) {
		return v[m.cursor], true
	}
	return RepoStatus{}, false
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case spinner.TickMsg:
		if m.loading || m.log != nil && m.log.loading {
			var cmd tea.Cmd
			m.spin, cmd = m.spin.Update(msg)
			return m, cmd
		}
	case statusesMsg:
		var cmds []tea.Cmd
		if cs := changes(m.statuses, msg.statuses); m.notify != nil && len(cs) > 0 && m.statuses != nil {
			title, body := changeNotice(cs)
			notify := m.notify
			cmds = append(cmds, func() tea.Msg { return notifiedMsg{notify(title, body)} })
		}
		m.loading, m.statuses, m.at = false, msg.statuses, msg.at
		if m.badge != "" {
			writeBadgeCache(m.badge, msg.statuses)
		}
		m.cursor = min(m.cursor, max(0, len(m.visible())-1))
		m.clampChecks()
		if m.every > 0 {
			next := nextRefresh(m.every, m.gh.RateLimitedUntil(), time.Now())
			cmds = append(cmds, tea.Tick(next, func(time.Time) tea.Msg { return tickMsg{} }))
		}
		return m, tea.Batch(cmds...)
	case notifiedMsg:
		if msg.err != nil && !m.notifyFailed {
			// Say so once, rather than on every refresh.
			m.notifyFailed, m.err = true, msg.err
		}
	case tickMsg:
		if !m.loading {
			return m, m.fetch()
		}
	case openedMsg:
		m.err = msg.err
	case rerunMsg:
		if m.err = msg.err; m.err == nil {
			m.note = "Requested: " + msg.desc
			// Give GitHub a moment to queue the jobs, then show them.
			return m, tea.Tick(3*time.Second, func(time.Time) tea.Msg { return refreshSoonMsg{} })
		}
	case logMsg:
		if m.log != nil && m.log.key == msg.key {
			m.log.loading, m.log.log, m.log.err = false, msg.log, msg.err
		}
	case refreshSoonMsg:
		if !m.loading {
			return m, m.fetch()
		}
	case tea.KeyMsg:
		return m.key(msg.String())
	}
	return m, nil
}

// nextRefresh is how long to wait before the next automatic refresh: every,
// or longer while GitHub's rate limit lasts, so refreshing does not prolong it.
func nextRefresh(every time.Duration, limitedUntil, now time.Time) time.Duration {
	return max(every, limitedUntil.Sub(now)+time.Second)
}

func (m *model) clampChecks() {
	s, _ := m.selected()
	m.checkCursor = min(m.checkCursor, max(0, len(s.Checks)-1))
}

func (m model) key(k string) (tea.Model, tea.Cmd) {
	m.err, m.note = nil, ""
	if plan := m.confirm; plan != nil {
		m.confirm = nil
		if k == "ctrl+c" {
			return m, tea.Quit
		}
		if k != "y" && k != "Y" && k != "enter" {
			m.note = "Cancelled"
			return m, nil
		}
		gh := m.gh
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			return rerunMsg{plan.desc, plan.do(ctx, gh)}
		}
	}
	if m.log != nil {
		return m.logKey(k)
	}
	switch k {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "esc":
		if m.focus == checksPane {
			m.focus = reposPane
			return m, nil
		}
		return m, tea.Quit
	case "r":
		if !m.loading {
			return m, m.fetch()
		}
	case "f":
		m.attention = !m.attention
		m.cursor, m.checkCursor, m.focus = 0, 0, reposPane
	case "tab", "right", "l", "enter":
		s, ok := m.selected()
		switch {
		case !ok || len(s.Checks) == 0:
		case m.focus == reposPane:
			m.focus = checksPane
		case k == "enter" && m.checkCursor < len(s.Checks):
			return m.openLog(s, s.Checks[m.checkCursor])
		}
	case "shift+tab", "left", "h":
		m.focus = reposPane
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-10)
	case "pgdown":
		m.move(10)
	case "home", "g":
		m.move(-1 << 20)
	case "end", "G":
		m.move(1 << 20)
	case "R":
		s, ok := m.selected()
		if !ok {
			return m, nil
		}
		var plan rerunPlan
		var err error
		if m.focus == checksPane && m.checkCursor < len(s.Checks) {
			plan, err = planRerun(s.Name, s.Checks[m.checkCursor])
		} else {
			plan, err = planRerunFailed(s)
		}
		if m.err = err; err == nil {
			m.confirm = &plan
		}
	case "o":
		s, ok := m.selected()
		if !ok {
			return m, nil
		}
		url := s.URL(m.gh.base)
		if m.focus == checksPane && m.checkCursor < len(s.Checks) && s.Checks[m.checkCursor].URL != "" {
			url = s.Checks[m.checkCursor].URL
		}
		return m, openURL(url)
	}
	return m, nil
}

// layout splits the rows below the header between repos and the pane below
// (checks, or a log, which gets more room).
func (m model) layout() (repoRows, lowerRows int) {
	_, h := appSt.GetFrameSize()
	body := max(8, m.height-h) - 4 // header, blank, detail title, help
	repoRows = min(max(len(m.visible()), 1), max(3, body/2))
	if m.log != nil {
		repoRows = min(repoRows, 3)
	}
	return repoRows, max(1, body-repoRows)
}

// logRows is how many log lines fit.
func (m model) logRows() int {
	_, rows := m.layout()
	return max(1, rows-1) // less the step line
}

func (m model) logTitle() string {
	lv := m.log
	title := lv.check.Name
	if lv.log.Job != "" && lv.log.Job != lv.check.Name {
		title += " › " + lv.log.Job
	}
	return title + graySt.Render(" · log")
}

// renderLog is the open log: the failed step, then as many of its last
// lines as fit, scrolled up by offset.
func (m model) renderLog(rows, width int) string {
	lv := m.log
	var b strings.Builder
	line := func(s string) {
		b.WriteString(s + "\n")
		rows--
	}
	switch {
	case lv.loading:
		line("  " + m.spin.View() + graySt.Render(" Reading the log…"))
	case lv.err != nil:
		line(failSt.Render(truncate("  "+cleanText(lv.err.Error()), width)))
	default:
		st := lv.log.State
		step := st.style().Render(st.icon()+" "+st.String()) + graySt.Render(" · ")
		if lv.log.Step != "" {
			step += failSt.Render("failed at: " + lv.log.Step)
		} else {
			step += graySt.Render("end of the log")
		}
		line("  " + truncate(step, width-2))
		if lv.log.Note != "" {
			line(graySt.Render(truncate("  "+lv.log.Note, width)))
		}
		lines := lv.log.Lines
		end := max(0, len(lines)-lv.offset)
		start := max(0, end-rows)
		for _, l := range lines[start:end] {
			switch {
			case strings.HasPrefix(l, "##[error]"):
				l = failSt.Render(truncate("  "+strings.TrimPrefix(l, "##[error]"), width))
			case strings.HasPrefix(l, "##[warning]"):
				l = runSt.Render(truncate("  "+strings.TrimPrefix(l, "##[warning]"), width))
			case strings.HasPrefix(l, "##[group]"):
				l = headSt.Render(truncate("  ▸ "+strings.TrimPrefix(l, "##[group]"), width))
			default:
				l = truncate("  "+l, width)
			}
			line(l)
		}
	}
	return b.String() + strings.Repeat("\n", max(0, rows))
}

// openLog shows check c's log, reading it in the background.
func (m model) openLog(s RepoStatus, c Check) (tea.Model, tea.Cmd) {
	key := s.Name + "@" + s.Branch + "#" + c.Source + c.Name
	m.log = &logView{key: key, check: c, repo: s.Name, loading: true}
	gh := m.gh
	return m, tea.Batch(m.spin.Tick, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		l, err := gh.jobLog(ctx, s.Name, c)
		return logMsg{key, l, err}
	})
}

// logKey handles keys while a log is open.
func (m model) logKey(k string) (tea.Model, tea.Cmd) {
	lv := *m.log
	m.log = &lv
	page := max(1, m.logRows()-1)
	switch k {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "esc", "left", "h", "enter", "backspace":
		m.log = nil
	case "up", "k":
		lv.offset++
	case "down", "j":
		lv.offset--
	case "pgup", "b":
		lv.offset += page
	case "pgdown", " ":
		lv.offset -= page
	case "home", "g":
		lv.offset = len(lv.log.Lines)
	case "end", "G":
		lv.offset = 0
	case "o":
		url := cmpOr(lv.log.URL, lv.check.URL)
		if url != "" {
			return m, openURL(url)
		}
	case "R":
		plan, err := planRerun(lv.repo, lv.check)
		if m.err = err; err == nil {
			m.confirm = &plan
		}
	}
	lv.offset = max(0, min(lv.offset, len(lv.log.Lines)-m.logRows()))
	return m, nil
}

func (m *model) move(d int) {
	if m.focus == checksPane {
		s, _ := m.selected()
		m.checkCursor = max(0, min(m.checkCursor+d, len(s.Checks)-1))
		return
	}
	m.cursor = max(0, min(m.cursor+d, len(m.visible())-1))
	m.checkCursor = 0
}

// openCommand is the command that opens url in the browser on goos.
func openCommand(goos, url string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{url}
	case "windows":
		// Not `cmd /c start`, which would read & and ^ in the URL as shell syntax.
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	return "xdg-open", []string{url}
}

func openURL(url string) tea.Cmd {
	return func() tea.Msg {
		name, args := openCommand(runtime.GOOS, url)
		cmd := exec.Command(name, args...)
		if err := cmd.Start(); err != nil {
			return openedMsg{fmt.Errorf("open %s: %w", url, err)}
		}
		go cmd.Wait()
		return openedMsg{}
	}
}

func (m model) View() string {
	w, _ := appSt.GetFrameSize()
	width := max(20, m.width-w)

	var total Counts
	unreachable := 0
	for _, s := range m.statuses {
		c := s.Counts()
		total.Passed, total.Failed, total.Running = total.Passed+c.Passed, total.Failed+c.Failed, total.Running+c.Running
		if len(s.Checks) == 0 && len(s.Errors) > 0 {
			unreachable++
		}
	}
	header := titleSt.Render("ghstat") + " "
	switch {
	case m.statuses == nil:
		return appSt.Render(header + m.spin.View() + fmt.Sprintf(" Fetching %d repos...", len(m.repos)))
	case m.loading:
		header += m.spin.View() + graySt.Render(" refreshing  ")
	default:
		header += graySt.Render("updated " + m.at.Format("15:04:05") + "  ")
	}
	header += summary(total, unreachable)
	if m.attention {
		header += graySt.Render("  · needs attention only")
	}

	help := graySt.Render("↑/↓ move • tab checks • enter log • o open in browser • R re-run • f needs attention • r refresh • q quit")
	if m.log != nil {
		help = graySt.Render("↑/↓ scroll • g/G top/bottom • o open in browser • R re-run • esc back • q quit")
	}
	switch {
	case m.confirm != nil:
		help = runSt.Render(strings.ToUpper(m.confirm.desc[:1])+m.confirm.desc[1:]+"?") + graySt.Render(" y/n")
	case m.err != nil:
		help = failSt.Render(cleanLines(m.err.Error()))
	case m.note != "":
		help = passSt.Render(m.note)
	}

	visible := m.visible()
	s, ok := m.selected()
	repoRows, checkRows := m.layout()

	var b strings.Builder
	b.WriteString(header + "\n\n")
	b.WriteString(m.renderRepos(visible, repoRows, width))
	title := "No repos need attention"
	if ok {
		title = s.Label() + graySt.Render(" · "+cleanText(s.Branch))
		if len(s.SHA) >= 7 {
			title += graySt.Render(" @ " + s.SHA[:7])
		}
	}
	if m.log != nil {
		title = m.logTitle()
	}
	b.WriteString(headSt.Render("── ") + headSt.Render(title) + " " + headSt.Render(strings.Repeat("─", max(0, min(width, 90)-lipgloss.Width(title)-4))) + "\n")
	if m.log != nil {
		b.WriteString(m.renderLog(checkRows, width))
	} else {
		b.WriteString(m.renderChecks(s, checkRows, width))
	}
	b.WriteString(help)
	return appSt.Render(b.String())
}

func summary(c Counts, unreachable int) string {
	parts := []string{}
	if c.Failed > 0 {
		parts = append(parts, failSt.Render(fmt.Sprintf("✗ %d", c.Failed)))
	}
	if c.Running > 0 {
		parts = append(parts, runSt.Render(fmt.Sprintf("⟳ %d", c.Running)))
	}
	if unreachable > 0 {
		parts = append(parts, graySt.Render(fmt.Sprintf("⚠ %d", unreachable)))
	}
	parts = append(parts, passSt.Render(fmt.Sprintf("✓ %d", c.Passed)))
	return strings.Join(parts, " ")
}

// window returns the first row to show so that cursor is visible.
func window(cursor, rows int) int { return max(0, cursor-rows+1) }

func (m model) renderRepos(visible []RepoStatus, rows, width int) string {
	if len(visible) == 0 {
		return graySt.Render("  Nothing failing or running.") + "\n" + strings.Repeat("\n", rows-1)
	}
	labelW := 0
	for _, s := range visible {
		labelW = max(labelW, lipgloss.Width(s.Label()))
	}
	labelW = min(labelW, max(12, width/2))
	var b strings.Builder
	start := window(m.cursor, rows)
	for i := start; i < start+rows; i++ {
		if i >= len(visible) {
			b.WriteString("\n")
			continue
		}
		s := visible[i]
		worst := s.Worst()
		glyph := worst.style().Render(worst.icon())
		detail := summary(s.Counts(), 0)
		if len(s.Checks) == 0 {
			glyph, detail = graySt.Render("⚠"), graySt.Render("no runs")
			if len(s.Errors) > 0 {
				detail = graySt.Render(truncate("could not fetch: "+s.Errors[0], width-labelW-8))
			}
		}
		label := truncate(s.Label(), labelW)
		line := glyph + " " + label + strings.Repeat(" ", labelW-lipgloss.Width(label)) + "  " + detail
		if i == m.cursor {
			pointer := cursorSt.Render("▌ ")
			if m.focus == checksPane {
				pointer = graySt.Render("▌ ")
			}
			b.WriteString(pointer + boldSt.Render(line) + "\n")
		} else {
			b.WriteString("  " + line + "\n")
		}
	}
	return b.String()
}

func (m model) renderChecks(s RepoStatus, rows, width int) string {
	var b strings.Builder
	if len(s.Checks) == 0 {
		for _, e := range s.Errors {
			b.WriteString(failSt.Render(truncate("  "+e, width)) + "\n")
			rows--
		}
		return b.String() + strings.Repeat("\n", max(0, rows))
	}
	nameW := 0
	for _, c := range s.Checks {
		nameW = max(nameW, lipgloss.Width(c.Name))
	}
	nameW = min(nameW, max(12, width-30))
	now := time.Now()
	start := window(m.checkCursor, rows)
	for i := start; i < start+rows; i++ {
		if i >= len(s.Checks) {
			b.WriteString("\n")
			continue
		}
		c := s.Checks[i]
		st := c.State()
		result := c.Conclusion
		if result == "" {
			result = c.Status
		}
		name := truncate(c.Name, nameW)
		line := graySt.Render(c.Source) + " " + st.style().Render(st.icon()) + " " + name +
			strings.Repeat(" ", nameW-lipgloss.Width(name)) + "  " + st.style().Render(fmt.Sprintf("%-15s", result)) + graySt.Render(ago(c.Updated, now))
		if m.focus == checksPane && i == m.checkCursor {
			b.WriteString(cursorSt.Render("▌ ") + line + "\n")
		} else {
			b.WriteString("  " + line + "\n")
		}
	}
	return b.String()
}

func truncate(s string, w int) string {
	if w <= 1 || lipgloss.Width(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > w-1 {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}
