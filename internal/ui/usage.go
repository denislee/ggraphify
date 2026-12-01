package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/dns/ggraphify/internal/applog"
	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/usage"
)

// The usage half of the board answers the question the rest of it cannot:
// not "does this repository have an index" but "does anything read it".
//
// It is derived in internal/usage from Claude Code's transcripts and graft's
// own per-session counters — see that package for why those two sources and
// no others. Everything here is the board's side of it: when the rollup is
// refreshed, how a row renders it, and the dashboard behind U.
//
// The refresh is deliberately not on the board's scan path. A cold rollup is
// a six-second walk over gigabytes of transcript; a warm one is a few
// milliseconds of stat calls. Folding that into board.Scan would make the
// first tick of every session six seconds late for no benefit, so it runs on
// its own goroutine and publishes when it is done.

// usageColumnDays is the window the board column summarises. A week is what
// makes a row's sparkline mean "lately" rather than "ever".
const usageColumnDays = 7

// usageSaveEvery bounds how often the rollup is written back. It is a few
// hundred kilobytes; writing it on every refresh tick would be a needless
// write amplification on a file nothing reads until the next launch.
const usageSaveEvery = 5 * time.Minute

// usageSpark is the ramp a sparkline is drawn from, lowest to highest.
var usageSpark = []rune("▁▂▃▄▅▆▇█")

// startUsage loads the rollup and kicks the first refresh. Called once, from
// activate, after the window is up: the board must not wait on it.
func (a *App) startUsage() {
	dir := "."
	if a.opts.Store != nil {
		dir = filepath.Dir(a.opts.Store.Path())
	}
	a.usagePath = usage.DefaultPath(dir)
	a.usage = usage.Load(a.usagePath)
	a.refreshUsage()
}

// refreshUsage folds everything new in the transcripts and in graft's session
// counters into the rollup, then republishes the per-row summaries.
//
// It is guarded rather than queued: if a refresh is still running when the
// next tick arrives, the tick is dropped. Nothing is lost by that — the next
// one reads from the same offsets.
func (a *App) refreshUsage() {
	if a.usage == nil || a.usageBusy {
		return
	}
	a.usageBusy = true

	sel := a.claudeAccountSetting()
	// The paths only, read under the lock: two allRows copies of the whole
	// board to collect one string per row was the old cost of this.
	a.mu.RLock()
	repos := make([]string, 0, len(a.rows))
	for i := range a.rows {
		repos = append(repos, a.rows[i].Path)
	}
	rowsGen := a.rowsGen
	a.mu.RUnlock()
	idx := a.usage
	path := a.usagePath

	go func() {
		// Off the main thread: listing the accounts is a ReadDir of $HOME and
		// a few stats per login, every 2 s with Watch on.
		accounts := usageAccountsFor(sel)
		t0 := time.Now()
		err := idx.Update(context.Background(), usage.Options{Accounts: accounts, Repos: repos})
		_, scanned := idx.LastUpdate()
		if err == nil && scanned > 0 {
			applog.Debugf("usage: %d transcripts read in %v", scanned, time.Since(t0).Round(time.Millisecond))
		}
		idle(func() {
			a.usageBusy = false
			a.usageAccts = accounts
			if err != nil {
				applog.Errorf("usage scan: %v", err)
				return
			}
			a.publishUsage(repos, rowsGen)
			if time.Since(a.usageSaved) > usageSaveEvery {
				a.usageSaved = time.Now()
				go func() {
					if err := idx.Save(path); err != nil {
						applog.Errorf("usage: saving the rollup: %v", err)
					}
				}()
			}
		})
	}()
}

// publishUsage recomputes the per-row window and repaints. Main thread.
//
// Usage lives BESIDE the rows rather than in them — it is keyed by path in a
// map this type owns, not carried on board.Row — so nothing the model knows
// about changes when the rollup lands. That is why a repaint is not enough:
// GTK's factory binds a cell's text once and QueueDraw redraws pixels without
// re-running the bind, so the Used column kept whatever it was bound with.
// On a cold start that is the empty map the first refresh publishes before the
// first scan has produced any rows at all, and the column stayed blank until
// an unrelated rescan happened to rebind it.
//
// Three things are stale at once and each is told separately: the Used cell's
// text, the Used ✕ filter — which selects on usage and would otherwise keep a
// row it should now drop — and the usage sort key.
//
// rowsGen is the board generation repos was read at. Together with the
// rollup's generation and the day it keys the last publish: while all three
// hold, the window cannot have moved, and RepoUses over every row (~380 KB a
// call) plus a whole-board QueueDraw is work that would find nothing.
func (a *App) publishUsage(repos []string, rowsGen uint64) {
	key := usagePubKey{a.usage.Gen(), rowsGen, usage.DayKey(time.Now())}
	if key == a.usagePub {
		if a.onUsagePage() && a.usagePane != nil {
			a.usagePane.reloadIfChanged()
		}
		return
	}
	a.usagePub = key
	uses := usageRepoUses(a.usage, repos, usage.Window{Days: usageColumnDays})

	a.mu.Lock()
	changed := !sameUses(a.usageUses, uses)
	a.usageUses = uses
	a.mu.Unlock()

	// Only when it actually moved. The live watch republishes every couple of
	// seconds, and a full re-filter and re-sort of three hundred rows on every
	// tick would shuffle the board under someone reading it.
	if changed {
		// Three separate staleness problems, and each needs its own signal.
		//
		// The TEXT is repainted cell by cell rather than by invalidating the
		// model. GTK does not re-bind a cell whose item did not itself change,
		// so neither a filter nor a sorter signal refreshes it — and
		// items-changed over the whole range, which would, is the same thing
		// a splice emits: it drops the scroll position and the selection. On
		// a live watch republishing every couple of seconds that would yank
		// the board out from under whoever is reading it. There are about as
		// many realised cells as visible rows, so doing it directly is both
		// cheaper and quieter.
		a.repaintUsageCells()
		// The FILTER, because the Used ✕ chip selects on usage: a row that
		// just earned its first use has to appear, and one whose usage aged
		// out of the window has to go.
		if a.cfilt != nil && a.filterID == filterGap {
			a.cfilt.Changed(gtk.FilterChangeDifferent)
		}
		// The SORT KEY, but only when the board is actually sorted by it —
		// every Changed costs a full re-sort.
		if col, _ := a.currentSort(); col == "usage" {
			if s := a.sorters["usage"]; s != nil {
				s.Changed(gtk.SorterChangeDifferent)
			}
		}
	}
	if a.view != nil {
		a.view.QueueDraw()
	}
	if a.onUsagePage() && a.usagePane != nil {
		a.usagePane.reloadIfChanged()
	}
}

// repaintUsageCells re-renders the Used column's realised cells in place,
// for the rows they are currently bound to. Main thread only.
func (a *App) repaintUsageCells() {
	for _, c := range a.usageCells {
		if c == nil || c.path == "" || c.label == nil {
			continue
		}
		r := a.row(c.path)
		if r == nil {
			continue
		}
		u := a.usageFor(r.Path)
		gap := a.usageGap(r)
		text, class := usageCell(u, gap)
		if c.text != text {
			c.label.SetText(text)
			c.text = text
		}
		setClass(c.label, &c.class, class)
	}
}

// sameUses reports whether two windows of per-repository usage would render
// and filter identically. Only the fields the board reads are compared: the
// per-tool totals and the mark's input. The daily series is not — it is drawn
// from the same counts, and a series that moved without a total moving is a
// day boundary passing, which no cell renders differently.
func sameUses(old, next map[string]usage.RepoUse) bool {
	if len(old) != len(next) {
		return false
	}
	for path, n := range next {
		o, ok := old[path]
		if !ok || o.Graphify != n.Graphify || o.Graft != n.Graft {
			return false
		}
	}
	return true
}

// usageAccounts is every Claude Code login on this machine, because usage is
// a fact about the machine and not about the account the board happens to be
// configured to run jobs as. A directory that is selected in settings but no
// longer exists is skipped rather than reported: there is nothing to read.
//
// The last refresh's answer when there is one: refreshUsage resolves it on its
// worker, and the footer and the report read it from here instead of listing
// $HOME again on the main thread.
func (a *App) usageAccounts() []usage.Account {
	if a.usageAccts != nil {
		return a.usageAccts
	}
	return usageAccountsFor(a.claudeAccountSetting())
}

// claudeAccountSetting is the configured Claude login, or "". Main thread.
func (a *App) claudeAccountSetting() string {
	if a.opts.Store == nil {
		return ""
	}
	return a.opts.Store.Settings().ClaudeAccount
}

// usageAccountsFor lists the logins for a selected one. Any goroutine.
func usageAccountsFor(sel string) []usage.Account {
	out := []usage.Account{} // non-nil: "resolved, none" is not "not resolved"
	for _, c := range gfy.ClaudeAccounts(sel) {
		if c.Missing || c.Dir == "" {
			continue
		}
		out = append(out, usage.Account{Name: c.Name, Dir: c.Dir})
	}
	return out
}

// saveUsage writes the rollup back, unconditionally. Called when the window
// closes: losing the last few minutes of offsets only costs the next launch a
// re-read of the transcripts those minutes appended, but losing the whole file
// costs a six-second cold scan.
func (a *App) saveUsage() {
	if a.usage == nil || a.usagePath == "" {
		return
	}
	if err := a.usage.Save(a.usagePath); err != nil {
		applog.Errorf("usage: saving the rollup: %v", err)
	}
}

// usageFor is one row's window summary.
func (a *App) usageFor(path string) usage.RepoUse {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.usageUses[path]
}

// usageCell renders the board column: how much an agent used either tool on
// this checkout in the last week, as a shape and a number.
//
// The two tools are not split here — the Graph and Graft columns already say
// which indexes exist, and what this column adds is whether anything reads
// them. The tooltip carries the split.
func usageCell(u usage.RepoUse, gap bool) (string, string) {
	if u.Total() == 0 {
		return "", "st-none"
	}
	cell := sparkline(u.Series) + " " + fmt.Sprint(u.Total())
	if gap {
		// The conjunction the board could not previously state. Both halves
		// were already on screen — the sparkline here, the state dot in the
		// first column — but reading them together meant tracking two columns
		// across ninety rows, so the one combination that is always wrong is
		// marked where the usage is.
		return cell + " ✕", "st-broken"
	}
	return cell, ""
}

// sparkline draws a series as block characters, scaled to its own maximum.
//
// Scaling per row rather than across the board is the right call for a column
// whose job is "is this repository being used lately": a row with three calls
// a day every day should look steady, not invisible beside the one with two
// hundred.
func sparkline(series []int) string {
	if len(series) == 0 {
		return ""
	}
	peak := 0
	for _, v := range series {
		if v > peak {
			peak = v
		}
	}
	var b strings.Builder
	for _, v := range series {
		switch {
		case v <= 0:
			b.WriteRune('·')
		case peak <= 1:
			b.WriteRune(usageSpark[len(usageSpark)-1])
		default:
			i := (v - 1) * (len(usageSpark) - 1) / peak
			b.WriteRune(usageSpark[i])
		}
	}
	return b.String()
}

// usageTooltip is the long form behind the column.
func usageTooltip(r *board.Row, u usage.RepoUse, gap bool) string {
	if u.Total() == 0 {
		return "No agent used graphify or graft on this repository in the last " +
			fmt.Sprint(usageColumnDays) + " days"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s — last %d days\n", r.Name, usageColumnDays)
	fmt.Fprintf(&b, "graphify %d · graft %d\n", u.Graphify, u.Graft)
	if !u.Last.IsZero() {
		fmt.Fprintf(&b, "last used %s\n", board.Age(u.Last))
	}
	if gap {
		fmt.Fprintf(&b, "\n✕  used %d times with %s — every one of those queries fell "+
			"through to raw source. Extract is what closes it.", u.Total(), stateWord(r.Graph.State))
	}
	return strings.TrimSpace(b.String())
}

// usageGap is the board's side of usage.UsedWithoutGraph, over the same window
// the Used column draws.
func (a *App) usageGap(r *board.Row) bool {
	return usage.UsedWithoutGraph(*r, a.usageFor(r.Path).Total())
}

// usageWeight sorts the column: most-used first, then by recency, so the
// rows worth extracting next float to the top of a descending sort.
func usageWeight(a *App, r *board.Row) int {
	u := a.usageFor(r.Path)
	return u.Total()
}

// --- the Usage tab --------------------------------------------------------

// usagePane is the Usage tab: the same rollup at two scopes — this
// repository, or every repository on the machine — with an optional live
// watch.
//
// It is a tab and not a dialog on purpose. A dialog is something you open,
// read and dismiss; usage is something you leave up beside the board while an
// agent works, which is also why the live watch exists. The scope switch is
// what lets one page answer both "is anything reading THIS index" and "what is
// this machine doing with either tool".
type usagePane struct {
	a      *App
	widget gtk.Widgetter

	days     int
	scopeAll bool
	live     bool
	row      *board.Row

	scope    *gtk.Box
	scopeBtn []*gtk.ToggleButton
	lastLive time.Time
	windows  *gtk.Box
	wbtns    []*gtk.ToggleButton
	liveBtn  *gtk.ToggleButton
	spin     *gtk.Spinner

	head     *gtk.Label
	tiles    *gtk.FlowBox
	recs     *gtk.Box
	recsSec  gtk.Widgetter
	fixAll   *gtk.Button
	targets  []string
	fails    *gtk.Box
	failsSec gtk.Widgetter
	timeline *gtk.Label
	verbs    *gtk.Box
	where    gtk.Widgetter
	whereBox *gtk.Box
	sessions *gtk.Box
	recent   *gtk.Box
	foot     *gtk.Label
	// sig is the identity of what the sections last drew. The live watch
	// republishes every couple of seconds; rebuilding ~100 widgets when the
	// rollup did not move is the C-heap churn reloadIfChanged exists to skip.
	sig string
	// key is what the queries behind sig were last run for, and sum the
	// summary they returned. While it holds, the rollup cannot answer them
	// differently, so render(false) does not ask: the queries and sig cost
	// up to ~30 ms and ~700 KB on the GTK thread every 2 s with Watch on.
	key usageRenderKey
	sum usage.Summary
}

// usageRenderKey is everything the usage page's queries depend on: the
// rollup's generation, the scope, the board's rows (the recommendations are
// computed against them) and the day, which moves every window's edges.
type usageRenderKey struct {
	gen     uint64
	days    int
	repo    string
	rowsGen uint64
	day     string
}

// usageSummarize is the page's Summarize, a seam so a test can count it.
var usageSummarize = (*usage.Index).Summarize

// usagePubKey is what publishUsage last computed the board's window for: the
// rollup's generation, the board's row generation and the day.
type usagePubKey struct {
	gen     uint64
	rowsGen uint64
	day     string
}

// usageRepoUses is publishUsage's RepoUses, a seam so a test can count it.
var usageRepoUses = (*usage.Index).RepoUses

// usageWindows are the windows the page offers. Seven days is the board
// column's window, thirty is the habit, ninety is everything retained.
var usageWindows = []int{7, 30, 90}

// usageLiveEvery is how often the live watch re-reads. A warm read is a few
// milliseconds of stat calls over the transcript corpus, so a two-second
// cadence is affordable — and two seconds is about how fast a running agent
// produces a line worth seeing.
const usageLiveEvery = 2 * time.Second

func (a *App) newUsagePane() *usagePane {
	p := &usagePane{a: a, days: 30}

	p.head = gtk.NewLabel("")
	p.head.SetXAlign(0)
	p.head.SetWrap(true)
	p.head.AddCSSClass("title-2")

	p.scope = gtk.NewBox(gtk.OrientationHorizontal, 0)
	p.scope.AddCSSClass("linked")
	for i, label := range []string{"This repository", "Everything"} {
		all := i == 1
		b := gtk.NewToggleButtonWithLabel(label)
		b.SetActive(all == p.scopeAll)
		b.ConnectClicked(func() { p.setScopeAll(all) })
		p.scope.Append(b)
		p.scopeBtn = append(p.scopeBtn, b)
	}

	p.windows = gtk.NewBox(gtk.OrientationHorizontal, 0)
	p.windows.AddCSSClass("linked")
	for _, d := range usageWindows {
		days := d
		b := gtk.NewToggleButtonWithLabel(fmt.Sprintf("%dd", days))
		b.SetActive(days == p.days)
		b.ConnectClicked(func() {
			if p.days == days {
				return
			}
			p.days = days
			p.syncButtons()
			p.reload()
		})
		p.windows.Append(b)
		p.wbtns = append(p.wbtns, b)
	}

	p.spin = gtk.NewSpinner()
	p.spin.SetSizeRequest(16, 16)
	p.spin.SetVisible(false)

	p.liveBtn = gtk.NewToggleButtonWithLabel("Watch live")
	p.liveBtn.SetTooltipText("Re-read the transcripts every couple of seconds, so a call an agent makes right now shows up here")
	p.liveBtn.ConnectToggled(func() {
		p.live = p.liveBtn.Active()
		p.spin.SetVisible(p.live)
		if p.live {
			p.spin.Start()
			p.a.refreshUsage()
		} else {
			p.spin.Stop()
		}
		p.reload()
	})

	copyBtn := gtk.NewButtonFromIconName("edit-copy-symbolic")
	copyBtn.AddCSSClass("flat")
	copyBtn.SetTooltipText("Copy this window as markdown — the briefing to paste into a Claude Code " +
		"session to be told where the two indexes are being left on the table")
	copyBtn.ConnectClicked(func() { p.copyReport() })

	refresh := gtk.NewButtonFromIconName("view-refresh-symbolic")
	refresh.AddCSSClass("flat")
	refresh.SetTooltipText("Re-read the transcripts now")
	refresh.ConnectClicked(func() { p.a.refreshUsage() })

	bar := gtk.NewBox(gtk.OrientationHorizontal, 6)
	bar.Append(p.scope)
	spacer := gtk.NewLabel("")
	spacer.SetHExpand(true)
	bar.Append(spacer)
	bar.Append(p.spin)
	bar.Append(p.liveBtn)
	bar.Append(p.windows)
	bar.Append(copyBtn)
	bar.Append(refresh)

	// A flow box rather than a row: the detail pane is half of a window the
	// compositor sizes, and five fixed tiles run off the end of a narrow one.
	p.tiles = gtk.NewFlowBox()
	p.tiles.SetSelectionMode(gtk.SelectionNone)
	p.tiles.SetColumnSpacing(18)
	p.tiles.SetRowSpacing(12)
	p.tiles.SetMinChildrenPerLine(2)
	p.tiles.SetMaxChildrenPerLine(5)
	p.tiles.SetHomogeneous(true)

	p.timeline = gtk.NewLabel("")
	p.timeline.SetXAlign(0)
	p.timeline.SetSelectable(true)
	p.timeline.AddCSSClass("argv")

	p.recs = gtk.NewBox(gtk.OrientationVertical, 4)
	p.fixAll = gtk.NewButtonWithLabel("Fix all automatically")
	p.fixAll.AddCSSClass("flat")
	p.fixAll.ConnectClicked(func() { p.a.autoFixNow(p.targets) })
	p.recsSec = usageSectionAction("Worth doing next", p.fixAll, p.recs)
	p.syncFixAll()

	p.fails = gtk.NewBox(gtk.OrientationVertical, 4)
	p.failsSec = usageSection("Asked, and got nothing", p.fails)

	p.verbs = gtk.NewBox(gtk.OrientationHorizontal, 24)
	p.verbs.SetHomogeneous(true)
	p.whereBox = gtk.NewBox(gtk.OrientationVertical, 2)
	p.where = usageSection("Where", p.whereBox)
	p.sessions = gtk.NewBox(gtk.OrientationVertical, 2)
	p.recent = gtk.NewBox(gtk.OrientationVertical, 2)

	p.foot = gtk.NewLabel("")
	p.foot.SetXAlign(0)
	p.foot.SetWrap(true)
	p.foot.AddCSSClass("dim")

	// The controls are pinned above the scroller, not scrolled with it: the
	// window switch, the scope and the live watch are how you drive the page,
	// and a control you have to scroll back up to reach is a control that
	// gets used once.
	bar.SetMarginTop(12)
	bar.SetMarginBottom(6)
	bar.SetMarginStart(18)
	bar.SetMarginEnd(18)

	body := gtk.NewBox(gtk.OrientationVertical, 18)
	body.SetMarginTop(6)
	body.SetMarginBottom(18)
	body.SetMarginStart(18)
	body.SetMarginEnd(18)
	body.Append(p.head)
	body.Append(p.tiles)
	// The recommendations sit directly under the tiles, above every
	// breakdown: they are the only part of this page that asks for an action,
	// and a work queue below three sections of statistics is a work queue
	// nobody scrolls to.
	body.Append(p.recsSec)
	// The failures sit with the recommendations rather than down among the
	// breakdowns, and above them: a recommendation is an inference from
	// counters, a failure is an agent that already asked this repository a
	// question and was told there was no graph. The stronger evidence goes
	// first, and both are within one screen of the tiles.
	body.Append(p.failsSec)
	body.Append(usageSection("Every day", p.timeline))
	body.Append(usageSection("What was run", p.verbs))
	body.Append(p.where)
	// The sessions sit directly above "Latest", which is the same data one
	// call at a time: a row here is a whole sitting, and the list under it is
	// the individual calls those sittings were made of.
	body.Append(usageSection("Every session", p.sessions))
	body.Append(usageSection("Latest", p.recent))
	body.Append(p.foot)

	// Clamped, because this page now takes the whole window: on a 4K screen
	// an unclamped row puts its action button three thousand pixels from the
	// text that explains it, and a line of prose that wide cannot be read at
	// all. The clamp is what makes the same page work at both sizes.
	sw := gtk.NewScrolledWindow()
	sw.SetChild(clampWidth(body))
	sw.SetVExpand(true)
	sw.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)

	page := gtk.NewBox(gtk.OrientationVertical, 0)
	page.Append(clampWidth(bar))
	page.Append(sw)
	p.widget = page
	return p
}

func (p *usagePane) syncButtons() {
	for i, b := range p.scopeBtn {
		b.SetActive((i == 1) == p.scopeAll)
		// "This repository" is meaningless with nothing selected.
		b.SetSensitive(i == 1 || p.row != nil)
	}
	for i, b := range p.wbtns {
		b.SetActive(usageWindows[i] == p.days)
	}
}

// setScopeAll switches between this repository and the whole machine. It is
// the one place that transition happens, so the toggle buttons and anything
// else that wants it cannot drift apart on whether to repaint.
func (p *usagePane) setScopeAll(all bool) {
	if p.scopeAll == all {
		return
	}
	p.scopeAll = all
	p.syncButtons()
	p.reload()
}

// show binds the pane to a row and repaints. A nil row is legitimate: it is
// the machine-wide scope with nothing selected on the board.
func (p *usagePane) show(r *board.Row) {
	p.row = r
	if r == nil {
		p.scopeAll = true
	}
	p.syncButtons()
	p.reload()
}

// setRow follows the board's selection without forcing a repaint of a page
// that is not on screen.
func (p *usagePane) setRow(r *board.Row) {
	if p == nil {
		return
	}
	p.row = r
	if p.a.onUsagePage() {
		p.syncButtons()
		p.reload()
	}
}

// repo is the checkout the current scope narrows to, empty for everything.
func (p *usagePane) repo() string {
	if p.scopeAll || p.row == nil {
		return ""
	}
	return p.row.Path
}

// reload repaints the whole page from the rollup.
func (p *usagePane) reload() { p.render(true) }

// reloadIfChanged repaints the sections only when what they would show has
// moved; otherwise it refreshes the small print, whose "last read N ago" is
// the one line that changes on every republish, and the Fix-all button,
// which follows the settings rather than the rollup.
func (p *usagePane) reloadIfChanged() { p.render(false) }

func (p *usagePane) render(force bool) {
	if p == nil || p.a.usage == nil {
		return
	}
	repo := p.repo()
	key := usageRenderKey{p.a.usage.Gen(), p.days, repo, p.a.rowsGen, usage.DayKey(time.Now())}
	if !force && key == p.key {
		p.syncFixAll()
		p.foot.SetText(p.footText(p.sum))
		return
	}
	s := usageSummarize(p.a.usage, usage.Window{Days: p.days, Repo: repo})
	p.key, p.sum = key, s
	total, used := p.a.usage.SessionCount(usage.Window{Days: p.days, Repo: repo})
	rolls := p.a.usage.SessionRolls(usage.Window{Days: p.days, Repo: repo}, usageSessions)
	events := p.a.usage.Recents(repo, 14)
	sig := usagePageSig(repo, p.days, s, total, used, rolls, events, p.a.rowsGen)
	if !force && sig == p.sig {
		p.syncFixAll()
		p.foot.SetText(p.footText(s))
		return
	}
	p.sig = sig

	if repo == "" {
		p.head.SetText(fmt.Sprintf("%d uses over %d days, every repository", s.Events, s.Days))
	} else {
		p.head.SetText(fmt.Sprintf("%d uses over %d days — %s", s.Events, s.Days, p.row.Name))
	}

	clearChildren(p.tiles)
	p.tiles.Append(usageTile(fmt.Sprint(s.ByTool[usage.Graphify]), "graphify calls"))
	p.tiles.Append(usageTile(fmt.Sprint(s.ByTool[usage.Graft]), "graft calls"))
	// The denominator the rest of the page does not have: every session the
	// transcripts recorded, not only the ones that touched a tool. A machine
	// where forty sittings ran and three used graft is the whole finding, and
	// it is invisible in a count of the three.
	if total > used {
		p.tiles.Append(usageTile(fmt.Sprint(total), fmt.Sprintf("agent sessions — %d used a tool", used)))
	} else {
		p.tiles.Append(usageTile(fmt.Sprint(total), "agent sessions"))
	}
	if mix, ok := s.Mix(); ok {
		p.tiles.Append(usageTile(fmt.Sprintf("%d%%", mix), "reads through graft"))
	} else {
		p.tiles.Append(usageTile("—", "reads through graft"))
	}
	p.tiles.Append(usageTile(shortCount(s.SavedTokens), "tokens graft saved"))
	// The failure tile is only drawn when there are failures. A permanent
	// "0 failed" tile would push one of the five that always mean something
	// onto a second row of the flow box to say nothing.
	if s.Fails > 0 {
		label := "calls came back with nothing"
		if n := s.FailByReason[usage.FailNoGraph]; n > 0 {
			label = fmt.Sprintf("failed — %d for want of an index", n)
		}
		p.tiles.Append(usageFailTile(fmt.Sprint(s.Fails), label))
	}

	p.fillRecs(s, repo)
	p.fillFails(s)

	p.timeline.SetText(usageTimeline(s))

	clearChildren(p.verbs)
	p.verbs.Append(verbColumn("graphify", s.Verbs[usage.Graphify]))
	p.verbs.Append(verbColumn("graft", s.Verbs[usage.Graft]))

	// "Where" only means something across repositories; in the narrow scope
	// the answer is the row the board already has selected.
	p.where.(*gtk.Box).SetVisible(repo == "")
	if repo == "" {
		clearChildren(p.whereBox)
		if len(s.Repos) == 0 {
			p.whereBox.Append(dimLabel("Nothing yet. A repository appears here once an agent has run either tool in it."))
		}
		for i, r := range s.Repos {
			if i >= 12 {
				break
			}
			p.whereBox.Append(p.a.usageRepoRow(r))
		}
	}

	p.fillSessions(repo, rolls)

	clearChildren(p.recent)
	if len(events) == 0 {
		p.recent.Append(dimLabel("Nothing recorded here yet."))
	}
	for _, e := range events {
		p.recent.Append(usageEventRow(e))
	}

	p.foot.SetText(p.footText(s))
}

// fillRecs repaints the recommendation list: the repositories where agent
// usage and index state disagree.
//
// In the narrow scope it is the selected repository's own verdict, which is
// the answer to "should I build something here" for the row the board has
// highlighted; in the wide scope it is every repository, ranked by how much
// use is going unindexed.
func (p *usagePane) fillRecs(s usage.Summary, repo string) {
	rows := p.a.allRows()
	recs := usage.Recommend(rows, s, 8)
	if repo != "" {
		// Summarize already narrowed the counts, so anything Recommend
		// returns here belongs to this repository or to a directory under it.
		if len(recs) > 1 {
			recs = recs[:1]
		}
	}

	p.targets = autoFixTargets(recs)
	p.syncFixAll()

	clearChildren(p.recs)
	if len(recs) == 0 {
		switch {
		case s.Events == 0 && repo != "":
			p.recs.Append(dimLabel("No agent has used either tool here in this window, so there is nothing to recommend."))
		case repo != "":
			p.recs.Append(dimLabel("This repository's indexes are current — nothing to build."))
		default:
			p.recs.Append(dimLabel("Every repository an agent used in this window already has a current index."))
		}
		return
	}
	for _, r := range recs {
		p.recs.Append(p.recRow(r))
	}
}

// syncFixAll states what the section-wide button can do about the list under
// it right now.
//
// It is insensitive rather than hidden when there is nothing to fix, because
// a control that comes and goes with a two-second live refresh is a control
// that moves under the pointer; the tooltip carries the reason instead. The
// label says what it will spend, and that comes from the settings rather than
// from the click: the metered switch is the only thing that lets this reach a
// billed backend, exactly as it is for the unattended loop.
func (p *usagePane) syncFixAll() {
	if p.fixAll == nil {
		return
	}
	metered := false
	if p.a.opts.Store != nil {
		metered = p.a.opts.Store.Settings().AutoFixMetered
	}
	switch {
	case metered:
		p.fixAll.SetLabel("Fix all automatically  $")
		p.fixAll.AddCSSClass("metered")
	default:
		p.fixAll.SetLabel("Fix all automatically")
		p.fixAll.RemoveCSSClass("metered")
	}

	can := len(p.targets) > 0 && p.a.runner != nil && p.a.autofix != nil
	p.fixAll.SetSensitive(can)
	switch {
	case !can:
		p.fixAll.SetTooltipText("Nothing on this list the auto-fix loop can do on its own — " +
			"adding a scan root is a decision about which checkouts the board watches, not a repair.")
	case metered:
		p.fixAll.SetTooltipText("Runs the auto-fix loop over " +
			plural(len(p.targets), "repository", "repositories") +
			" on this list, now. Metered fixes are ON in settings, so the LLM steps may run " +
			"against the billed backend.")
	default:
		p.fixAll.SetTooltipText("Runs the auto-fix loop over " +
			plural(len(p.targets), "repository", "repositories") +
			" on this list, now — the same plan the board would run on its own. Free steps, " +
			"plus a local model if one is up; it never reaches a billed backend unless the " +
			"metered switch in settings says it may.")
	}
}

// recRow is one recommendation: what to do, why, and the button that does it.
//
// The button runs the same job kind the board's own actions do, which means a
// metered one goes through the same confirm dialog naming the backend, the
// model and the repository count. Nothing here is a shortcut around the cost
// gate — it is the cost gate, reached from the page that explains why the
// money would be worth spending.
func (p *usagePane) recRow(r usage.Rec) gtk.Widgetter {
	title := fmt.Sprintf("%s — %s", r.Name, r.Why)
	name := gtk.NewLabel(title)
	name.SetXAlign(0)
	name.SetWrap(true)
	name.SetHExpand(true)

	uses := gtk.NewLabel(fmt.Sprintf("%d", r.Uses))
	uses.AddCSSClass("heading")
	uses.SetWidthChars(5)
	uses.SetXAlign(1)
	uses.SetTooltipText(fmt.Sprintf("%d uses in this window", r.Uses))

	box := gtk.NewBox(gtk.OrientationHorizontal, 12)
	box.Append(uses)
	box.Append(name)
	box.Append(p.recButton(r))
	return box
}

// recButton is the action itself.
func (p *usagePane) recButton(r usage.Rec) *gtk.Button {
	if r.Action == usage.AddRoot {
		b := gtk.NewButtonWithLabel("Add a scan root…")
		b.AddCSSClass("flat")
		b.SetTooltipText(gfy.Tilde(r.Repo) + " is not under any root this board scans")
		b.ConnectClicked(func() { p.a.showSettings() })
		return b
	}

	label := r.Action.Command()
	b := gtk.NewButtonWithLabel(label)
	b.AddCSSClass("flat")
	if r.Metered() {
		// The same mark and the same colour the rest of the board gives work
		// that spends money — `.metered`, not `suggested-action`, which on a
		// flat button paints white text onto no background at all.
		b.SetLabel(label + "  $")
		b.AddCSSClass("metered")
		b.SetTooltipText("Metered: this runs an LLM backend and costs money. A confirm names the backend and the model first.")
	} else {
		b.SetTooltipText("Free: an AST pass, no API key and no LLM call")
	}
	b.ConnectClicked(func() {
		row := p.a.row(r.Repo)
		if row == nil {
			p.a.toastf("%s is no longer on the board", r.Name)
			return
		}
		p.a.run(string(r.Action), []board.Row{*row}, nil)
	})
	return b
}

// fillFails repaints the failure list: the directories where a call actually
// ran and came back unusable.
//
// This is the section the dashboard was missing. Everything else on the page
// is derived from counters that only say a tool WAS used; this says what came
// back, and the common answer — "error: graph file not found" — names a
// repository that an agent tried to use and could not, with the button that
// creates the thing it was asking for.
func (p *usagePane) fillFails(s usage.Summary) {
	blocked := usage.Blockages(p.a.allRows(), s, 8)

	clearChildren(p.fails)
	if len(blocked) == 0 {
		switch s.Events {
		case 0:
			p.fails.Append(dimLabel("No call was made here in this window, so none could fail."))
		default:
			p.fails.Append(dimLabel("Every call either tool made in this window came back usable."))
		}
		return
	}
	head := fmt.Sprintf("%d of %d calls failed in this window", s.Fails, s.Events)
	if n := s.FailByReason[usage.FailNoGraph]; n > 0 {
		head += fmt.Sprintf(" — %d of them had no index to answer from", n)
	}
	p.fails.Append(dimLabel(head))
	for _, b := range blocked {
		p.fails.Append(p.failRow(b))
	}
}

// failRow is one directory's failures: how many, why, and — when an index is
// what was missing — the button that builds it.
func (p *usagePane) failRow(b usage.Blocked) gtk.Widgetter {
	count := gtk.NewLabel(fmt.Sprint(b.Fails))
	count.AddCSSClass("heading")
	if b.NoGraph > 0 {
		// The same mark the board's Used column gives a repository that was
		// used with no graph, for the same reason: this is the failure that
		// has a fix.
		count.AddCSSClass("st-broken")
	}
	count.SetWidthChars(5)
	count.SetXAlign(1)
	count.SetTooltipText(fmt.Sprintf("%d failed call(s) of %d here — %s", b.Fails, b.Uses, b.Reasons))

	title := fmt.Sprintf("%s — %s", b.Name, b.Why)
	if !b.Last.IsZero() {
		title += fmt.Sprintf(" (last %s)", board.Age(b.Last))
	}
	name := gtk.NewLabel(title)
	name.SetXAlign(0)
	name.SetWrap(true)
	name.SetHExpand(true)
	name.SetTooltipText(gfy.Tilde(b.Repo) + "\n" + b.Reasons)

	box := gtk.NewBox(gtk.OrientationHorizontal, 12)
	box.Append(count)
	box.Append(name)
	if b.Action == "" {
		// Nothing to build: the calls failed on a timeout, a denied
		// permission or a bad command line, and a button offering to spend
		// money on an extraction here would be answering a question nobody
		// asked.
		box.Append(dimLabel(b.Reasons))
		return box
	}
	box.Append(p.recButton(usage.Rec{
		Repo: b.Repo, Name: b.Name, Uses: b.Fails, Action: b.Action, Why: b.Why,
	}))
	return box
}

// copyReport puts the whole window on the clipboard as markdown.
//
// The dashboard can show that graft was offered to two hundred sessions and
// reached for in nine; it cannot say whether that is bad. The thing qualified
// to judge it is an agent, so the button produces the artefact worth handing
// to one — the same text `ggraphify-scan -usage -markdown` prints, rendered by
// internal/usage so the two can never drift.
func (p *usagePane) copyReport() {
	if p == nil || p.a.usage == nil {
		return
	}
	repo := p.repo()
	s := p.a.usage.Summarize(usage.Window{Days: p.days, Repo: repo})
	when, scanned := p.a.usage.LastUpdate()
	rows := p.a.allRows()
	w := usage.Window{Days: p.days, Repo: repo}
	total, used := p.a.usage.SessionCount(w)
	text := usage.Report(s, usage.Recommend(rows, s, 0), usage.ReportOptions{
		Scope:      repo,
		Version:    p.a.opts.Version,
		Accounts:   p.a.usageAccounts(),
		LastUpdate: when,
		Scanned:    scanned,
		Repos:      repoPaths(rows),
		Recents:    p.a.usage.Recents(repo, 20),
		Blocked:    usage.Blockages(rows, s, 0),
		// A longer list than the pane shows: the report is read by an agent,
		// which has no scrollbar to get tired of.
		Sessions:      p.a.usage.SessionRolls(w, 40),
		SessionsTotal: total,
		SessionsUsed:  used,
	})
	p.a.win.Clipboard().SetText(text)
	p.a.toastf("copied %s of usage — paste it to an agent and ask where the indexes are being missed",
		board.Bytes(int64(len(text))))
}

// repoPaths is the board's checkout list, which the report uses to keep its
// told-and-never-used section to directories a person can act on.
func repoPaths(rows []board.Row) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Path)
	}
	return out
}

// footText is the honest small print: what the numbers are not, what the money
// one actually means, and when the rollup was last brought up to date.
func (p *usagePane) footText(s usage.Summary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d hook injections in this window are counted separately and not as uses — "+
		"the integration firing is not an agent choosing to use anything.\n", s.Hooks)
	if s.CostMicros > 0 {
		fmt.Fprintf(&b, "The sessions that used graft were billed $%.2f of input over this window "+
			"(graft's own figure, for the whole session — not the cost of graft).\n", s.CostUSD())
	}
	when, scanned := p.a.usage.LastUpdate()
	switch {
	case when.IsZero():
		b.WriteString("The transcripts have not been read yet.")
	case p.live:
		fmt.Fprintf(&b, "Watching live: %d Claude Code account(s), re-read every %s; last read %s, %d transcript(s) were new.",
			len(p.a.usageAccounts()), usageLiveEvery, board.Age(when), scanned)
	default:
		fmt.Fprintf(&b, "Read from %d Claude Code account(s) %s; %d transcript(s) were new. "+
			"Refreshes with the board; Watch live re-reads every %s.",
			len(p.a.usageAccounts()), board.Age(when), scanned, usageLiveEvery)
	}
	return b.String()
}

// tick is the live watch. It is driven by the board's one-second repaint and
// does nothing unless the watch is on and this page is the visible one: a
// dashboard nobody is looking at has no business re-reading gigabytes of
// transcript.
func (p *usagePane) tick(visible bool) {
	if p == nil || !p.live || !visible {
		return
	}
	if time.Since(p.lastLive) < usageLiveEvery {
		return
	}
	p.lastLive = time.Now()
	p.a.refreshUsage()
}

// The window's three pages.
const (
	pageBoard      = "board"
	pageUsageName  = "usage"
	pageGlobalName = "global"
)

// pageUsage maps the header toggle's state to a page name.
func pageUsage(on bool) string {
	if on {
		return pageUsageName
	}
	return pageBoard
}

// onUsagePage reports whether the dashboard is the page on screen.
func (a *App) onUsagePage() bool { return a.onPage(pageUsageName) }

// onGlobalPage reports whether the Global screen is the page on screen.
func (a *App) onGlobalPage() bool { return a.onPage(pageGlobalName) }

// onBoardPage is the question the key dispatcher asks: are the rows on screen
// at all? Every binding that acts on a row is inert when they are not.
func (a *App) onBoardPage() bool {
	return a.main == nil || a.main.VisibleChildName() == pageBoard
}

func (a *App) onPage(name string) bool {
	return a.main != nil && a.main.VisibleChildName() == name
}

// setMainPage switches the window between the board and the dashboard.
//
// The filter bar goes with the board: it filters rows, and rows are not on
// screen here. The header and the status line stay, so the window never loses
// the controls that are about the whole board.
func (a *App) setMainPage(name string) {
	if a.main == nil || a.main.VisibleChildName() == name {
		return
	}
	a.main.SetVisibleChildName(name)
	if a.filterBar != nil {
		a.filterBar.SetVisible(name == pageBoard)
	}
	// Both header toggles are set from here and nowhere else, so leaving one
	// page for another cannot leave two buttons looking active.
	a.pageGuard = true
	if a.usageBtn != nil {
		a.usageBtn.SetActive(name == pageUsageName)
	}
	if a.globalBtn != nil {
		a.globalBtn.SetActive(name == pageGlobalName)
	}
	a.pageGuard = false
	if name == pageUsageName && a.usagePane != nil {
		a.usagePane.show(a.current())
		a.refreshUsage()
	}
	if name == pageGlobalName && a.globalPane != nil {
		a.globalPane.reload()
	}
	a.refreshStatus()
}

// showUsage puts the dashboard on screen; U toggles back to the board.
func (a *App) showUsage() {
	if a.onUsagePage() {
		a.setMainPage(pageBoard)
		return
	}
	a.setMainPage(pageUsageName)
}

// clampWidth bounds a widget's width and centres it, so the dashboard reads the
// same on a tiled half-screen and on a fullscreen 4K panel.
func clampWidth(child gtk.Widgetter) gtk.Widgetter {
	c := adw.NewClamp()
	c.SetMaximumSize(1180)
	c.SetTighteningThreshold(820)
	c.SetChild(child)
	return c
}

// usageSection wraps a widget in a titled block.
func usageSection(title string, child gtk.Widgetter) gtk.Widgetter {
	lbl := gtk.NewLabel(title)
	lbl.SetXAlign(0)
	lbl.AddCSSClass("heading")
	box := gtk.NewBox(gtk.OrientationVertical, 6)
	box.Append(lbl)
	box.Append(child)
	return box
}

// usageSectionAction is usageSection with a control on the title row: one
// button that acts on everything listed under it, rather than one per line.
func usageSectionAction(title string, action gtk.Widgetter, child gtk.Widgetter) gtk.Widgetter {
	lbl := gtk.NewLabel(title)
	lbl.SetXAlign(0)
	lbl.SetHExpand(true)
	lbl.AddCSSClass("heading")
	head := gtk.NewBox(gtk.OrientationHorizontal, 6)
	head.Append(lbl)
	head.Append(action)
	box := gtk.NewBox(gtk.OrientationVertical, 6)
	box.Append(head)
	box.Append(child)
	return box
}

// usageTimeline is the per-day line under the tiles: one glyph per day for
// each tool, with the busiest day named.
func usageTimeline(s usage.Summary) string {
	gfy := make([]int, len(s.Series))
	graft := make([]int, len(s.Series))
	peak, peakDay := 0, ""
	for i, pt := range s.Series {
		gfy[i], graft[i] = pt.Graphify, pt.Graft
		if pt.Total() > peak {
			peak, peakDay = pt.Total(), pt.Day
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "graphify  %s\n", sparkline(gfy))
	fmt.Fprintf(&b, "graft     %s\n", sparkline(graft))
	if peak > 0 {
		fmt.Fprintf(&b, "%s → %s, busiest %s with %d",
			s.From.Local().Format("Jan 2"), s.To.Local().Format("Jan 2"),
			usage.ParseDay(peakDay).Format("Jan 2"), peak)
	} else {
		fmt.Fprintf(&b, "%s → %s", s.From.Local().Format("Jan 2"), s.To.Local().Format("Jan 2"))
	}
	return b.String()
}

// verbColumn is one tool's subcommand breakdown, as a small bar chart made of
// text so it scales with the font and copies as plain text.
func verbColumn(title string, counts []usage.Count) gtk.Widgetter {
	box := gtk.NewBox(gtk.OrientationVertical, 2)
	head := gtk.NewLabel(title)
	head.SetXAlign(0)
	head.AddCSSClass("heading")
	box.Append(head)
	if len(counts) == 0 {
		box.Append(dimLabel("not used"))
		return box
	}
	// The bars are scaled to the busiest REAL subcommand, not to the busiest
	// row. A hook that injected eleven thousand times would otherwise flatten
	// every command an agent actually chose to run into a single block.
	peak := 0
	for _, c := range counts {
		if c.Name != hookVerbName && c.Count > peak {
			peak = c.Count
		}
	}
	counts = hookLast(counts)
	for i, c := range counts {
		if i >= 8 {
			break
		}
		width := 1 + c.Count*12/max(peak, 1)
		if width > 13 {
			width = 13 // the hook row, pinned to full width rather than off the page
		}
		l := gtk.NewLabel(fmt.Sprintf("%-14s %4d %s", ellipsis(c.Name, 14), c.Count, strings.Repeat("▇", width)))
		l.SetXAlign(0)
		l.AddCSSClass("argv")
		if c.Name == hookVerbName {
			// The hook's own injections: shown, because a silent integration
			// that fires a thousand times is worth knowing about, but dimmed,
			// because nobody asked for it.
			l.AddCSSClass("dim")
			l.SetTooltipText("Context the integration's hook injected on its own")
		}
		box.Append(l)
	}
	return box
}

// hookVerbName is what internal/usage calls a hook's own injected context.
// It is the one row in a breakdown that nobody asked for, so it is sorted
// last, dimmed, and kept out of the bar scale.
const hookVerbName = "context"

// hookLast moves the hook row to the end without disturbing the rest of the
// order.
func hookLast(counts []usage.Count) []usage.Count {
	out := make([]usage.Count, 0, len(counts))
	var hooks []usage.Count
	for _, c := range counts {
		if c.Name == hookVerbName {
			hooks = append(hooks, c)
			continue
		}
		out = append(out, c)
	}
	return append(out, hooks...)
}

// usageRepoRow is one line of the "Where" list: the checkout, how much, and
// whether the board even knows about it.
func (a *App) usageRepoRow(c usage.Count) gtk.Widgetter {
	name := board.Tilde(c.Name)
	dim := false
	if a.row(c.Name) == nil && a.ownerRow(c.Name) == nil {
		// Usage in a directory that is not a boarded checkout. It is still
		// usage, and hiding it would make the totals not add up.
		dim = true
		name += "  (not on the board)"
	}
	l := gtk.NewLabel(fmt.Sprintf("%5d  %s", c.Count, name))
	l.SetXAlign(0)
	l.AddCSSClass("argv")
	if dim {
		l.AddCSSClass("dim")
	}
	return l
}

// ownerRow finds the boarded checkout a working directory belongs to.
func (a *App) ownerRow(cwd string) *board.Row {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var best *board.Row
	for i := range a.rows {
		r := &a.rows[i]
		if usage.RepoMatch(r.Path, cwd) && (best == nil || len(r.Path) > len(best.Path)) {
			best = r
		}
	}
	return best
}

// usageSessions is how many sessions the list shows. It is longer than the
// call list beside it because a session is a coarser thing: fourteen calls can
// be one sitting, and fourteen sittings are a fortnight of work.
const usageSessions = 16

// fillSessions repaints the per-session list: every Claude Code session in the
// window, newest activity first, with how many times it reached for each tool.
//
// Sessions that used neither are shown, dimmed, rather than filtered out. They
// are the denominator — a list of only the sessions that used something cannot
// answer "and how many did not".
func (p *usagePane) fillSessions(repo string, rolls []usage.SessionRoll) {
	clearChildren(p.sessions)
	if len(rolls) == 0 {
		if repo == "" {
			p.sessions.Append(dimLabel("No Claude Code session in this window. The list is read from the transcripts of every account on this machine."))
		} else {
			p.sessions.Append(dimLabel("No session has run in this repository in this window."))
		}
		return
	}
	p.sessions.Append(sessionHeader())
	for _, r := range rolls {
		p.sessions.Append(usageSessionRow(r))
	}
}

// sessionHeader names the columns. It is built here rather than with dimLabel
// because that one wraps, and a wrapped header over fixed-width columns lines
// up with nothing.
func sessionHeader() gtk.Widgetter {
	l := gtk.NewLabel(fmt.Sprintf("%-12s  %-18s %5s %5s  %13s %s",
		"last", "repository", "gfy", "graft", "of all calls", "account"))
	l.SetXAlign(0)
	l.AddCSSClass("argv")
	l.AddCSSClass("dim")
	return l
}

// usageSessionRow is one session: when it was last active, where it ran, how
// many times it reached for each tool, and what share of everything it did that
// was.
//
// The share is the column worth having. Two graft calls is a number; two out of
// four hundred tool calls is a session that worked around the index, and two out
// of six is one that lived in it.
func usageSessionRow(r usage.SessionRoll) gtk.Widgetter {
	where := filepath.Base(r.Repo)
	if where == "." || where == "" {
		where = "—"
	}
	share := "    —"
	if pct, ok := r.Share(); ok {
		share = fmt.Sprintf("%3d%%", pct)
	}
	l := gtk.NewLabel(fmt.Sprintf("%-12s  %-18s %5d %5d  %5s of %-5d %s",
		r.Last.Local().Format("Jan 2 15:04"), ellipsis(where, 18),
		r.ByTool(usage.Graphify), r.ByTool(usage.Graft),
		share, r.Tools, ellipsis(r.Account, 12)))
	l.SetXAlign(0)
	l.AddCSSClass("argv")
	if r.Idle() {
		// It used neither tool. Dimmed rather than dropped: it still counts
		// against every share on this page.
		l.AddCSSClass("dim")
	}
	if r.Failed() > 0 {
		l.AddCSSClass("st-broken")
	}
	l.SetTooltipText(sessionTip(r))
	return l
}

func sessionTip(r usage.SessionRoll) string {
	var b strings.Builder
	fmt.Fprintf(&b, "session %s\n%s", r.Session, r.Repo)
	if r.Branch != "" {
		fmt.Fprintf(&b, "\non %s", r.Branch)
	}
	if !r.Start.IsZero() {
		fmt.Fprintf(&b, "\n%s → %s", r.Start.Local().Format("Jan 2 15:04"), r.Last.Local().Format("15:04"))
	}
	fmt.Fprintf(&b, "\n%d tool calls, %d into an index", r.Tools, r.Uses())
	if h := r.Hooks(); h > 0 {
		// An integration that fired and was never acted on is the case this
		// line exists to name.
		fmt.Fprintf(&b, "\n%d hook injections", h)
	}
	if f := r.Failed(); f > 0 {
		fmt.Fprintf(&b, "\n%d call(s) came back with nothing", f)
	}
	if mix, ok := r.Mix(); ok {
		fmt.Fprintf(&b, "\n%d%% of reads went through graft", mix)
	}
	if r.SavedTokens > 0 {
		fmt.Fprintf(&b, "\n%s tokens saved", shortCount(r.SavedTokens))
	}
	if r.CostMicros > 0 {
		fmt.Fprintf(&b, "\nbilled $%.2f for input", r.CostUSD())
	}
	return b.String()
}

func usageEventRow(e usage.Event) gtk.Widgetter {
	where := filepath.Base(e.Repo)
	if where == "." || where == "" {
		where = "—"
	}
	// Local time: transcripts record UTC, and a list headed "Latest" that
	// disagrees with the clock on the wall by three hours is worse than no
	// list at all.
	verb := ellipsis(e.Verb, 16)
	tip := e.Repo + "\nsession " + e.Session + "\nvia " + e.Kind.String()
	if e.Failed() {
		// The one mark this list needed: a call that ran and came back with
		// nothing reads identically to one that answered, and on a list headed
		// "Latest" that is the difference between a tool being used and a tool
		// being tried.
		verb = ellipsis("✕ "+e.Verb, 16)
		tip += "\nfailed: " + e.Fail.Why()
	}
	l := gtk.NewLabel(fmt.Sprintf("%s  %-9s %-16s %-18s %s",
		e.At.Local().Format("Jan 2 15:04"), e.Tool, verb, ellipsis(where, 18), e.Account))
	l.SetXAlign(0)
	l.AddCSSClass("argv")
	if e.Failed() {
		l.AddCSSClass("st-broken")
	}
	l.SetTooltipText(tip)
	return l
}

func usageTile(value, label string) gtk.Widgetter { return tile(value, label, "") }

// usageFailTile is the same tile in the colour the board gives a broken state.
func usageFailTile(value, label string) gtk.Widgetter { return tile(value, label, "st-broken") }

func tile(value, label, class string) gtk.Widgetter {
	v := gtk.NewLabel(value)
	v.SetXAlign(0)
	v.AddCSSClass("title-2")
	if class != "" {
		v.AddCSSClass(class)
	}
	l := gtk.NewLabel(label)
	l.SetXAlign(0)
	l.AddCSSClass("dim")
	l.SetWrap(true)
	box := gtk.NewBox(gtk.OrientationVertical, 0)
	box.Append(v)
	box.Append(l)
	return box
}

func dimLabel(s string) *gtk.Label {
	l := gtk.NewLabel(s)
	l.SetXAlign(0)
	l.SetWrap(true)
	l.AddCSSClass("dim")
	return l
}

// clearChildren empties any GTK container whose FirstChild/Remove pair has the
// common signature — GtkBox, GtkListBox, GtkFlowBox and GtkGrid all do.
func clearChildren(parent interface {
	FirstChild() gtk.Widgetter
	Remove(child gtk.Widgetter)
}) {
	for {
		c := parent.FirstChild()
		if c == nil {
			break
		}
		parent.Remove(c)
	}
}

// shortCount is the compact form big token counts are read in.
func shortCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// usagePageSig is the identity of everything the usage page's sections draw:
// the scope, the summary's numbers (not its From/To, which move with the
// clock), the session and recent-event lists, and the board's row generation,
// which the recommendations are computed against. The footer's relative age
// is deliberately left out — reloadIfChanged rewrites that line every time.
func usagePageSig(repo string, days int, s usage.Summary, total, used int,
	rolls []usage.SessionRoll, events []usage.Event, rowsGen uint64) string {
	return fmt.Sprintf("%s|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%v|%v|%v|%v|%v|%d|%d|%v|%v|%d",
		repo, days, s.Days, s.Events, s.Hooks, s.Sessions, s.Fails,
		s.GraftReads, s.SourceReads, s.Nudges, s.SavedTokens, s.BilledTokens, s.CostMicros,
		len(s.Repos), s.Series, s.ByTool, s.FailByReason, s.Repos, s.Verbs,
		total, used, rolls, events, rowsGen)
}
