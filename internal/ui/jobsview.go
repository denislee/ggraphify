package ui

import (
	"strconv"
	"strings"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/jobs"
)

// jobsView is the run queue across every repository: what is queued, what is
// running with its live log, what has finished, and the two things you want
// from a finished job — its exit status and its exact command line.
type jobsView struct {
	a   *App
	dlg *adw.Dialog

	list    *gtk.ListBox
	log     *gtk.TextView
	head    *gtk.Label
	pause   *gtk.Button
	rows    []jobs.Snapshot
	sel     uint64
	lastGen uint64
	// stopAll is held because its label carries the count of what it would
	// stop. A button that says "Stop all" over an empty queue and a button
	// that says it over 290 running jobs are different promises, and the
	// second is the one somebody is looking for in a hurry.
	stopAll *gtk.Button
	// start releases held jobs — the queue a restart brought back, waiting
	// for the click it never got. Two buttons rather than one because the two
	// answers are different questions: "run this one" is the row you are
	// looking at, and "run the lot" is the sweep you started yesterday.
	start    *gtk.Button
	startAll *gtk.Button
	// bars is the progress bar of each listed job, by job id. The list is
	// rebuilt on a transition, so the tick needs a handle on the widgets it
	// repaints between rebuilds.
	bars map[uint64]*gtk.ProgressBar
	// rowW and keys are the list's rows and what each was built from,
	// parallel to rows, so reload rebuilds only what moved. See diffJobRows.
	rowW []*gtk.ListBoxRow
	keys []jobRowKey
	// open is false between the dialog's closed signal and its next Present.
	// The view is kept for reuse, but a closed dialog must not keep rebuilding
	// 200 rows and redrawing a 256 KiB log every second for nobody.
	open bool
	// logSync keeps the log view in step with the selected job's ring buffer
	// by appending only new bytes; logID is the job it is tracking.
	logSync textSync
	logID   uint64
}

func (a *App) showJobs() {
	if a.jobsPage != nil {
		a.jobsPage.open = true
		a.jobsPage.dlg.Present(a.win)
		a.jobsPage.reload()
		return
	}
	v := &jobsView{a: a}

	v.list = gtk.NewListBox()
	v.list.SetSelectionMode(gtk.SelectionSingle)
	v.list.AddCSSClass("navigation-sidebar")
	v.list.ConnectRowSelected(func(row *gtk.ListBoxRow) {
		if row == nil {
			return
		}
		idx := row.Index()
		if idx < 0 || idx >= len(v.rows) {
			return
		}
		v.sel = v.rows[idx].ID
		v.lastGen = 0
		v.showSelected()
	})
	listSW := gtk.NewScrolledWindow()
	listSW.SetChild(v.list)
	listSW.SetSizeRequest(360, -1)

	v.head = gtk.NewLabel("")
	v.head.SetXAlign(0)
	v.head.SetWrap(true)
	v.head.SetSelectable(true)

	cancel := gtk.NewButtonWithLabel("Cancel")
	cancel.AddCSSClass("destructive-action")
	cancel.ConnectClicked(func() {
		if v.sel != 0 {
			a.runner.Cancel(v.sel)
		}
	})
	v.pause = gtk.NewButtonWithLabel("Pause")
	v.pause.AddCSSClass("flat")
	v.pause.ConnectClicked(func() {
		if v.sel != 0 {
			a.togglePause(v.sel)
		}
	})
	v.start = gtk.NewButtonWithLabel("Start")
	v.start.AddCSSClass("suggested-action")
	v.start.SetTooltipText("Run this job now. It was restored from a previous session and " +
		"is being held because it costs something — an LLM bill, or hours of this machine.")
	v.start.ConnectClicked(func() {
		s := v.selected()
		if s == nil || !a.runner.Release(s.ID) {
			return
		}
		a.toastf("started %s", s.Label)
		v.reload()
	})
	retry := gtk.NewButtonWithLabel("Retry")
	retry.AddCSSClass("flat")
	retry.ConnectClicked(func() { v.retry() })
	copyCmd := gtk.NewButtonWithLabel("Copy command line")
	copyCmd.AddCSSClass("flat")
	copyCmd.ConnectClicked(func() {
		if s := v.selected(); s != nil {
			a.win.Clipboard().SetText(s.Command())
			a.toast("command line copied")
		}
	})

	bar := gtk.NewBox(gtk.OrientationHorizontal, 6)
	bar.SetMarginStart(12)
	bar.SetMarginEnd(12)
	bar.SetMarginTop(8)
	bar.SetMarginBottom(8)
	v.head.SetHExpand(true)
	bar.Append(v.head)
	bar.Append(v.start)
	bar.Append(copyCmd)
	bar.Append(retry)
	bar.Append(v.pause)
	bar.Append(cancel)

	v.log = gtk.NewTextView()
	v.log.SetEditable(false)
	v.log.SetMonospace(true)
	v.log.SetWrapMode(gtk.WrapWordChar)
	v.log.SetLeftMargin(12)
	v.log.AddCSSClass("joblog")
	logSW := gtk.NewScrolledWindow()
	logSW.SetChild(v.log)
	logSW.SetVExpand(true)

	right := gtk.NewBox(gtk.OrientationVertical, 0)
	right.Append(bar)
	right.Append(logSW)
	right.SetHExpand(true)

	paned := gtk.NewPaned(gtk.OrientationHorizontal)
	paned.SetStartChild(listSW)
	paned.SetEndChild(right)
	paned.SetPosition(380)
	paned.SetVExpand(true)

	header := adw.NewHeaderBar()
	// Stopping work already running is the recoverable direction — every job
	// it kills can simply be run again — so this stays one click, and friction
	// here would be friction in the one moment somebody needs it immediately,
	// having just started a sweep over the whole board. A large QUEUE is the
	// exception, and the only one: see cancelall.go, which owns that policy
	// for all three of these buttons.
	v.stopAll = gtk.NewButtonWithLabel("Stop all")
	v.stopAll.AddCSSClass("destructive-action")
	v.stopAll.SetTooltipText("Cancel every running and queued job, across every repository. " +
		"Running jobs can be re-run from their rows; a large queue is asked about first.")
	v.stopAll.ConnectClicked(func() { a.cancelAll(v.reload) })
	header.PackEnd(v.stopAll)

	// Unlike Stop all, this one starts work, so it says exactly how much and
	// disappears when the answer is none. It is the counterpart of the toast
	// the board shows at launch: the held queue in one click.
	v.startAll = gtk.NewButtonWithLabel("Start all held")
	v.startAll.AddCSSClass("suggested-action")
	v.startAll.SetTooltipText("Release every held job at once. The lane limits still apply — " +
		"metered jobs run one at a time, as they always do.")
	v.startAll.ConnectClicked(func() {
		a.startAllHeld()
		v.reload()
	})
	header.PackEnd(v.startAll)

	toolbar := adw.NewToolbarView()
	toolbar.AddTopBar(header)
	toolbar.SetContent(paned)

	v.dlg = adw.NewDialog()
	v.dlg.SetTitle("Jobs")
	v.dlg.SetContentWidth(1100)
	v.dlg.SetContentHeight(700)
	v.dlg.SetChild(toolbar)
	v.dlg.ConnectClosed(func() { v.open = false })

	a.jobsPage = v
	v.open = true
	v.reload()
	v.dlg.Present(a.win)
}

func (v *jobsView) selected() *jobs.Snapshot {
	for i := range v.rows {
		if v.rows[i].ID == v.sel {
			return &v.rows[i]
		}
	}
	return nil
}

// reload brings the list up to date with the runner. It runs on every flush
// while the dialog is open — during a sweep, several times a second — so it
// rebuilds only the rows whose look moved and inserts the new ones, rather
// than all of Snapshot's (up to 200 retired jobs plus the queue) each time.
func (v *jobsView) reload() {
	if !v.open {
		return
	}
	snaps := v.a.runner.Snapshot()
	v.rows = snaps
	keys := make([]jobRowKey, len(snaps))
	for i := range snaps {
		keys[i] = jobRowKeyOf(&snaps[i])
	}
	from, ok := diffJobRows(v.keys, keys)
	if !ok || v.bars == nil {
		clearChildren(v.list)
		v.bars = map[uint64]*gtk.ProgressBar{}
		v.rowW = nil
		from = make([]int, len(snaps))
		for i := range from {
			from[i] = -1
		}
	}
	kept := make([]bool, len(v.rowW))
	for _, j := range from {
		if j >= 0 {
			kept[j] = true
		}
	}
	for j, r := range v.rowW {
		if !kept[j] {
			v.list.Remove(r)
			delete(v.bars, v.keys[j].id)
		}
	}
	rowW := make([]*gtk.ListBoxRow, len(snaps))
	selIdx := -1
	for i, s := range snaps {
		if s.ID == v.sel {
			selIdx = i
		}
		if j := from[i]; j >= 0 {
			rowW[i] = v.rowW[j]
			continue
		}
		rowW[i] = v.jobRow(s)
		v.list.Insert(rowW[i], i)
	}
	v.rowW, v.keys = rowW, keys
	if selIdx >= 0 {
		v.list.SelectRow(v.list.RowAtIndex(selIdx))
	} else if len(snaps) > 0 {
		v.sel = snaps[0].ID
		v.list.SelectRow(v.list.RowAtIndex(0))
	}
	v.showSelected()
	v.refreshStopAll()
	v.refreshStart()
}

// jobRowKey is what one list row was built from: its job, and everything
// jobRow draws that can change — the status text and colour (which carry the
// pause and the hold) and, through the status, the Retry button.
type jobRowKey struct {
	id   uint64
	look string
}

func jobRowKeyOf(s *jobs.Snapshot) jobRowKey {
	text, class := jobCell(s)
	return jobRowKey{id: s.ID, look: text + "\x00" + class}
}

// diffJobRows maps each row of cur to the row of old it can keep (-1: build
// it). Snapshot is newest first by id, so the kept rows are in the same order
// in both; ok is false when they are not, and the caller rebuilds the lot.
func diffJobRows(old, cur []jobRowKey) (from []int, ok bool) {
	at := make(map[uint64]int, len(old))
	for i, k := range old {
		at[k.id] = i
	}
	from = make([]int, len(cur))
	last := -1
	for i, k := range cur {
		j, found := at[k.id]
		if !found || old[j].look != k.look {
			from[i] = -1
			continue
		}
		if j < last {
			return nil, false
		}
		from[i], last = j, j
	}
	return from, true
}

// refreshStart keeps both start buttons on the actual queue: the per-job one is
// visible only when the selected job is one that can be started, and the
// header one names how many are waiting and hides itself when none are.
func (v *jobsView) refreshStart() {
	if v.start != nil {
		s := v.selected()
		v.start.SetVisible(s != nil && s.Status == jobs.Queued && s.Held)
	}
	if v.startAll == nil {
		return
	}
	n := v.a.runner.HeldCount()
	v.startAll.SetVisible(n > 0)
	v.startAll.SetLabel("Start all held (" + strconv.Itoa(n) + ")")
}

// refreshStopAll keeps the button's label and sensitivity on the actual queue:
// it names the number it would stop, and it is insensitive when that number is
// zero rather than being a live button that does nothing.
func (v *jobsView) refreshStopAll() {
	if v.stopAll == nil {
		return
	}
	queued, running := v.a.runner.Active()
	n := queued + running
	if n == 0 {
		v.stopAll.SetLabel("Stop all")
		v.stopAll.SetSensitive(false)
		return
	}
	v.stopAll.SetLabel("Stop all (" + strconv.Itoa(n) + ")")
	v.stopAll.SetSensitive(true)
}

func (v *jobsView) jobRow(s jobs.Snapshot) *gtk.ListBoxRow {
	box := gtk.NewBox(gtk.OrientationHorizontal, 8)
	box.SetMarginStart(8)
	box.SetMarginEnd(8)
	box.SetMarginTop(6)
	box.SetMarginBottom(6)

	text, class := jobCell(&s)
	dot := gtk.NewLabel("●")
	if class != "" {
		dot.AddCSSClass(class)
	}
	box.Append(dot)

	l := label(s.Label)
	l.SetHExpand(true)
	box.Append(l)

	appendCostMark(box, s)
	prog := newJobProgressBar()
	box.Append(progressSlot(prog))
	setJobProgress(prog, &s)
	if v.bars != nil {
		v.bars[s.ID] = prog
	}

	status := gtk.NewLabel(text)
	status.AddCSSClass("dim-label")
	box.Append(status)

	// The per-row Retry, on the failed rows only. It acts on THIS row's job
	// rather than on the selection: the button is in the row you are pointing
	// at, and having it re-run a different job because the click landed
	// before the selection changed would be the worst bug this dialog could
	// have. The snapshot is captured by value for the same reason — v.rows is
	// rebuilt from under these closures on every reload.
	box.Append(retrySlot(v, s))

	row := gtk.NewListBoxRow()
	row.SetChild(box)
	return row
}

func (v *jobsView) showSelected() {
	s := v.selected()
	setPauseButton(v.pause, s)
	if s == nil {
		v.head.SetText("")
		v.log.Buffer().SetText("")
		v.logSync.reset()
		v.logID = 0
		return
	}
	v.head.SetText(jobHeadline(s) + "\n" + s.Command())
	if s.ID != v.logID {
		v.logSync.reset()
		v.logID = s.ID
	}
	v.logSync.update(v.log.Buffer(), s.Log.String())
	v.lastGen = s.Log.Gen()
	v.refreshStart()
}

// tick refreshes the selected job's log when it has moved, and nothing else.
func (v *jobsView) tick() {
	if !v.open {
		return
	}
	// Before the early return below: the count on Stop all has to keep up with
	// a draining queue even when nothing is selected, which is exactly the
	// state a finished sweep leaves the dialog in.
	v.refreshStopAll()
	v.refreshStart()

	s := v.selected()
	if s == nil {
		return
	}
	if gen := s.Log.Gen(); gen != v.lastGen {
		v.lastGen = gen
		v.logSync.update(v.log.Buffer(), s.Log.String())
	}
	if !s.Status.Done() {
		v.head.SetText(jobHeadline(s) + "\n" + s.Command())
		setPauseButton(v.pause, s)
	}
	// Every listed job's bar, not just the selected one: the list is the
	// place you watch a queue from, and a bar that only moved when its row
	// was selected would be worse than none.
	for i := range v.rows {
		setJobProgress(v.bars[v.rows[i].ID], &v.rows[i])
	}
}

// retrySlot is one row's Retry button, in a fixed-width box so that the rows
// without one line up with the rows that have one — the same reason
// progressSlot exists, and the same failure without it: a list whose right
// edge steps in and out down its length.
//
// The button is flat and icon-only because it repeats down the list. A row is
// a glance, not a form.
func retrySlot(v *jobsView, s jobs.Snapshot) *gtk.Box {
	slot := gtk.NewBox(gtk.OrientationHorizontal, 0)
	slot.SetSizeRequest(retrySlotWidth, -1)
	slot.SetVAlign(gtk.AlignCenter)
	slot.SetHAlign(gtk.AlignEnd)
	if !jobRetryable(&s) {
		return slot
	}
	b := gtk.NewButtonFromIconName("view-refresh-symbolic")
	b.AddCSSClass("flat")
	b.SetVAlign(gtk.AlignCenter)
	b.SetTooltipText("Run this job again, with the identical command line.")
	b.ConnectClicked(func() { v.retryJob(&s) })
	slot.Append(b)
	return slot
}

// retrySlotWidth holds the column open on the rows with no button in it.
const retrySlotWidth = 34

// retry re-runs the SELECTED finished job — the toolbar button, which is the
// one that reaches a cancelled or succeeded job as well.
func (v *jobsView) retry() { v.retryJob(v.selected()) }

// retryJob re-runs a finished job with the identical argv, which is what makes
// a transient failure — a rate limit, a flaky network — a one-click recovery.
//
// It is held to the same rules as the first click: the prechecks and the
// OpenCode preflight run again, and a job that bills — metered and not on this
// machine — goes through a confirm naming the backend and model, because the
// toolbar Retry reaches succeeded and cancelled jobs too and one click must
// never re-run a paid extraction.
func (v *jobsView) retryJob(s *jobs.Snapshot) {
	if s == nil || !s.Status.Done() {
		return
	}
	a := v.a
	if s.Kind == gfy.GraftDeepKind {
		// graft's deep argv names an endpoint, not a backend — the loopback
		// proxy's URL among them — so it cannot be replayed or read back. It
		// is rebuilt from the row through run(), which owns the cost gate.
		r := a.row(s.Repo)
		if r == nil {
			a.toastf("%s: the repository is no longer on the board", s.Label)
			return
		}
		a.run(s.Kind, []board.Row{*r}, a.graftDeepParams())
		return
	}
	j := retryJobFrom(*s, a.opts.Store.Overlay(s.Repo), a.opts.Store.Settings().ClaudeAccount)
	backend, model := gfy.ArgvBackend(s.Argv), gfy.ArgvModel(s.Argv)
	if j.Cost == gfy.Metered && !j.Local {
		a.confirmRetry(j, gfy.Params{
			Repo: s.Repo, Out: s.Out, Backend: backend, Model: model,
			ClaudeDir: a.opts.Store.Settings().ClaudeAccount,
		})
		return
	}
	a.submitRetry(j)
}

// retryJobFrom rebuilds a finished job for a retry with every field SubmitCmd
// would have composed for it — the lane (Local), the output directory, the log
// preamble and the full environment overlay chain, graft's credential included
// — from the snapshot's argv alone. Pure, so the composition can be tested
// without a runner.
//
// The identical argv still carries the --max-concurrency the original run was
// sized with, so the overlay that makes graphify honour it has to be rebuilt
// here too. A retry that dropped it would quietly run serially and look like
// the first attempt having been slow. Local is carried over rather than
// re-derived: it is what puts the job in the local lane and gives it the lease
// that keeps the model server up while it runs.
func retryJobFrom(s jobs.Snapshot, overlay gfy.Env, account string) *jobs.Job {
	backend, model := gfy.ArgvBackend(s.Argv), gfy.ArgvModel(s.Argv)
	dir := s.Dir
	if dir == "" {
		dir = s.Repo
	}
	j := &jobs.Job{
		Kind: s.Kind, Repo: s.Repo, Label: s.Label, Cost: s.Cost,
		Local: s.Local,
		Argv:  append([]string(nil), s.Argv...),
		Env: gfy.GraftDeepEnv(
			gfy.ClaudeAccountEnv(
				gfy.ClaudeCLIModelEnv(
					gfy.ClaudeCLIEnv(gfy.LocalEnv(gfy.JobEnv(overlay), backend), backend),
					backend, model),
				account),
			s.Kind, backend),
		Dir: dir,
		Out: s.Out,
	}
	if note := gfy.AccountNote(s.Kind, backend, account); note != "" {
		j.Notes = []string{note}
	}
	return j
}

// submitRetry runs the checks SubmitCmd runs and queues the job.
func (a *App) submitRetry(j *jobs.Job) {
	backend, model := gfy.ArgvBackend(j.Argv), gfy.ArgvModel(j.Argv)
	overlay := a.opts.Store.Overlay(j.Repo)
	if err := gfy.PreflightOpenCode(backend, overlay, model); err != nil {
		a.toastf("%s: %v", j.Label, err)
		return
	}
	if _, _, err := gfy.EnsureOpenCodeProvider(backend, overlay, model); err != nil {
		a.toastf("%s: cannot register the %s provider: %v", j.Label, backend, err)
		return
	}
	if a.precheck != nil {
		if err := a.precheck(j); err != nil {
			a.submitRefused(j.Label, err)
			return
		}
	}
	a.runner.Submit(j)
	a.toastf("re-queued %s", j.Label)
}

// confirmRetry is the cost gate for a retry: the same notice confirm() shows,
// over the literal argv that will run again.
func (a *App) confirmRetry(j *jobs.Job, sample gfy.Params) {
	body := j.Label + "\n" + j.Repo + "\n\n" + a.meteredNotice(sample)
	dlg := adw.NewAlertDialog("Retry "+gfy.Title(j.Kind), body)
	dlg.SetPreferWideLayout(true)
	cmdLabel := monoLabel("$ " + gfy.Quote(j.Argv))
	cmdLabel.SetMarginTop(8)
	cmdLabel.SetMarginBottom(8)
	cmdLabel.SetMarginStart(8)
	cmdLabel.SetMarginEnd(8)
	frame := gtk.NewFrame("")
	frame.SetChild(cmdLabel)
	dlg.SetExtraChild(frame)
	dlg.AddResponse("cancel", "Cancel")
	dlg.AddResponse("run", "Run again")
	dlg.SetResponseAppearance("run", adw.ResponseDestructive)
	dlg.SetDefaultResponse("cancel")
	dlg.SetCloseResponse("cancel")
	dlg.ConnectResponse(func(resp string) {
		if resp == "run" {
			a.submitRetry(j)
		}
	})
	dlg.Present(a.win)
}

// --- the global graph -------------------------------------------------------

// showGlobal puts the Global screen on screen; G toggles back to the board.
//
// It used to be a preferences dialog with three buttons in it. Membership of
// the cross-repo graph turned out to be a thing you MANAGE — two lists, a
// filter, twenty repositories at a time — and that does not fit in something
// you open, read and dismiss. See globalpane.go.
func (a *App) showGlobal() {
	if a.onGlobalPage() {
		a.setMainPage(pageBoard)
		return
	}
	a.setMainPage(pageGlobalName)
}

// mergeGraphs is `graphify merge-graphs`: one file out of several graphs,
// leaving the global graph alone. Both the board's selection and the Global
// screen's tick boxes funnel through here so the two cannot disagree about
// what the command needs.
func (a *App) mergeGraphs(graphs []string, out *gtk.TextView) {
	if len(graphs) < 2 {
		a.toast("merging needs at least two repositories with a graph")
		return
	}
	p := gfy.Params{Graphs: graphs, OutFile: "merged-graph.json"}
	job, err := a.runner.SubmitCmd("merge-graphs", "", "Merge "+plural(len(graphs), "graph", "graphs"), p, nil)
	if err != nil {
		a.toastf("%v", err)
		return
	}
	a.watchInto(job.ID, out)
}

// watchInto streams a job's output into a text view until it finishes. It is
// the one place the board polls rather than listening, because these are
// one-shot dialogs whose lifetime is shorter than a subscription's.
func (a *App) watchInto(id uint64, view *gtk.TextView) {
	view.Buffer().SetText("running…\n")
	var (
		lastGen uint64
		sync    textSync
	)
	tick := func() bool {
		s, ok := a.runner.Get(id)
		if !ok {
			return false
		}
		done := s.Status.Done()
		if gen := s.Log.Gen(); gen != lastGen || done {
			lastGen = gen
			if done {
				// Prettified once, at the end, when the output is whole: a
				// JSON attempt on a half-written log every 400 ms only ever
				// failed, and SetText of the whole log each time was the cost.
				view.Buffer().SetText(strings.TrimRight(prettyIfJSON(s.Log.String()), "\n"))
			} else {
				sync.update(view.Buffer(), s.Log.String())
			}
		}
		return !done
	}
	timeoutAdd(400, tick)
}
