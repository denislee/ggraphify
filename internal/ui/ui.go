// Package ui is the only package in ggraphify that imports GTK.
//
// Everything the board knows is computed headlessly in internal/board,
// internal/discover, internal/graphstate, internal/gfy and internal/jobs;
// this turns it into widgets. The discipline that keeps the board responsive
// is inherited from docsboard and is worth restating, because breaking it is
// invisible until the frame budget is already gone:
//
//   - Everything in this package runs on the GTK main thread. Nothing else
//     does. Workers talk back with glib.IdleAdd, one small typed message per
//     update.
//   - No package outside this one imports GTK. cmd/ggraphify-scan and
//     cmd/ggraphify-job exist to prove it.
//   - A scan, a graph.json parse and a subprocess never touch the main
//     thread. The refresh tick dispatches work to a goroutine and folds the
//     result back in.
package ui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/dns/ggraphify/internal/applog"
	"github.com/dns/ggraphify/internal/autofix"
	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/discover"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/globalgraph"
	"github.com/dns/ggraphify/internal/graftstate"
	"github.com/dns/ggraphify/internal/graphstate"
	"github.com/dns/ggraphify/internal/jobs"
	"github.com/dns/ggraphify/internal/open"
	"github.com/dns/ggraphify/internal/store"
	"github.com/dns/ggraphify/internal/usage"
)

// AppID is the Wayland app_id the window carries. sway and fuzzel key their
// rules off it, and packaging/dev.dns.ggraphify.desktop names it in
// StartupWMClass so the running window is associated with the entry.
const AppID = "dev.dns.ggraphify"

// WindowTitle is what the compositor shows.
const WindowTitle = "ggraphify"

// Options configures the board. main.go fills it from flags and the sidecar.
type Options struct {
	Store   *store.Store
	Roots   []string
	Depth   int
	Refresh time.Duration
	Opener  open.Config

	// ShowHidden is the -hidden flag: board the checkouts inside dot-named
	// directories for this run. Only consulted when the flag was given.
	ShowHidden bool

	Dark       bool
	ForceLight bool

	StartWidth  int
	StartHeight int

	// SetFlags is the set of command-line flags that were actually typed, by
	// name. It is what tells a stored preference apart from a pinned one: a
	// settings row whose value came from the command line is shown
	// insensitive and says which flag decided it, rather than silently
	// disagreeing with what the board is actually doing.
	SetFlags map[string]bool

	// Version is ggraphify's own version string, for the About dialog.
	Version string
}

// App is the running board.
type App struct {
	opts Options

	app    *adw.Application
	win    *adw.ApplicationWindow
	toasts *adw.ToastOverlay
	title  *adw.WindowTitle
	split  *gtk.Paned
	banner *adw.Banner
	// backendBanner is the second, separately owned banner: the version one
	// above belongs to graphify's own install, this one to whether a metered
	// job could run at all. Two facts, two lifetimes — multiplexing them onto
	// one widget would mean whichever was set last silently hid the other.
	backendBanner *adw.Banner
	// heldBanner is the third: a queue that will never start on its own.
	// Restoring a session announces itself in a toast, and a toast is gone in
	// five seconds — which is how a queue restored from yesterday's session
	// sat there all afternoon waiting for a click nobody knew was owed. This
	// one stays up for exactly as long as the held queue does.
	heldBanner *adw.Banner
	// heldShown is the count the banner is currently worded for, so the tick
	// rewrites it when the number moves and leaves it alone when it does not.
	heldShown int
	// The last verdict, kept so the banner's button can open a dialog that
	// explains it without re-probing every port while a human waits.
	backendWhy  string
	backendAlts []gfy.BackendChoice
	// backendAt is when the last probe was started, and backendBusy whether
	// one is still in flight: the re-probe rides the one-second tick, and
	// without both of these it would be a port scan per second for as long as
	// the banner is up.
	backendAt   time.Time
	backendBusy bool
	// backendAgain is a check asked for while one was in flight: its verdict
	// is discarded and the check re-run when it lands.
	backendAgain bool

	// vsplit is the horizontal splitter between the board+detail half and the
	// bottom panel; dock is the panel itself. The panel is built whether or
	// not it is enabled — building it lazily would mean its log page missed
	// everything logged before the first time it was shown — and the setting
	// moves its visibility.
	vsplit *gtk.Paned
	dock   *dockPane

	// The board half.
	view   *gtk.ColumnView
	rowsSW *gtk.ScrolledWindow // the board's scroller; page size is measured from it
	model  *gio.ListStore
	sel    *gtk.SingleSelection
	sorted *gtk.SortListModel
	filter *gtk.FilterListModel
	cfilt  *gtk.CustomFilter

	// groupDrop is the folder filter: which scan root, or which directory
	// under one, the board is narrowed to. groupPaths is the dropdown's model
	// in the same order, because a GtkDropDown reports a position and the
	// board needs the path that position stands for.
	groupDrop  *gtk.DropDown
	groupPaths []string
	groupKey   string // what the dropdown was last built from, to avoid rebuilding it every tick
	groupGuard bool

	search *gtk.SearchEntry
	chips  map[string]*gtk.ToggleButton
	// filterID is the state chip in force, "" for all. chipGuard suppresses a
	// chip's own toggled signal while the board is the one setting it.
	filterID  string
	chipGuard bool
	// groupID is the folder filter in force: an absolute directory path, or
	// "" for every folder.
	groupID string
	selBtn  *gtk.ToggleButton
	status  *gtk.Label

	// The header's background-activity indicator: what is running right now,
	// without opening the jobs dialog. activityKey is the live set the
	// popover's rows were last built from; activityLive and its key are the
	// live set as of the runner's activityGen. See currentLive.
	activity        *gtk.MenuButton
	activitySpin    *gtk.Spinner
	activityLbl     *gtk.Label
	activityList    *gtk.Box
	activityPop     *gtk.Popover
	activityKey     string
	activityLive    []jobs.Snapshot
	activityLiveKey string
	activityGen     uint64

	cols map[string]*gtk.ColumnViewColumn
	// sorters is each sortable column's comparator, by column id, so a sort
	// key that changed outside the model can be invalidated. See resortJobs.
	sorters map[string]*gtk.CustomSorter

	// repaints is one closure per column, each re-rendering its own realised
	// cells against the board's current rows. GTK re-binds a cell only when
	// its *item* changes, and the items here are the repository paths — which
	// do not change when a scan lands with a new state, a cleared drift or a
	// finished job. Without this, a board whose repository set is stable
	// repaints nothing between the moment a fix succeeds and the moment
	// somebody scrolls the row out of view and back. See repaintRows.
	repaints []colRepaint
	// tickMinute is the wall-clock minute the tick last repainted the
	// minute-granular columns in. See tickRepaint.
	tickMinute int64

	// The detail half.
	detail   *detailPane
	jobsPage *jobsView
	scheme   *gtk.Button
	settings *adw.PreferencesDialog
	helpDlg  *adw.ShortcutsDialog

	// The settings rows the board itself can move. A column hidden from the
	// dialog and a column hidden by some other route are one state, and the
	// dialog has to stay in step with it while it is open.
	setCols      map[string]*adw.SwitchRow
	overlayGroup *adw.PreferencesGroup
	overlayRows  []*adw.EntryRow

	// The bottom panel's three switches. dockGuard suppresses their own
	// signals while the board is the one setting them, which happens whenever
	// `b` or the panel's hide button moves the same state.
	dockRows  map[string]*adw.SwitchRow
	dockGuard bool

	// The Claude Code integration group: one row per check, rebuilt whenever
	// the inspection is re-run.
	claudeGroup   *adw.PreferencesGroup
	claudeSummary *adw.ActionRow
	claudeRows    []*adw.ActionRow
	claudeFixBtn  *gtk.Button
	claudeSetup   gfy.ClaudeSetup
	claudeGen     launchGen

	// The graft integration group, the same shape one group further down the
	// page: is the Claude Code CLI on this machine configured to use graft?
	graftGroup     *adw.PreferencesGroup
	graftSummary   *adw.ActionRow
	graftSetupRows []*adw.ActionRow
	graftFixBtn    *gtk.Button
	graftSetup     gfy.GraftSetup
	graftGen       launchGen
	// The OpenCode group: the model dropdown for the two backends graphify
	// does not ship. ocApply is how the Backend picker tells it which plan is
	// now selected — a dropdown two groups below the choice that
	// activates it is a dropdown nobody finds.
	ocApply func(backend string)
	// The backend pins below the general one: the two weight classes, and the
	// optional per-command row under each. pinRefresh is one closure per row
	// that restates it, run through refreshPins whenever the Backend picker
	// or any pin moves. None of them touches a dropdown's model or selection,
	// which is what keeps a refresh from reading as a click — see pinRows.
	pinRefresh []func()
	// The local-model group: is there a model server on this machine, is it
	// up, and what has it got. Four rows because the three ways it can be
	// unusable have three different fixes.
	localGroup      *adw.PreferencesGroup
	localServerRow  *adw.ActionRow
	localStateLbl   *gtk.Label
	localStartBtn   *gtk.Button
	localStopBtn    *gtk.Button
	localIdleRow    *adw.SpinRow
	localModelsRow  *adw.ComboRow
	localPullRow    *adw.ActionRow
	localCompatRow  *adw.ActionRow
	localModelNames []string
	// localFilling suppresses the model combo's change handler while the
	// combo is being repopulated. Handing GtkDropDown a new string list
	// selects item 0 and notifies, which without this would overwrite a
	// deliberately-chosen model with whatever the server happens to list
	// first, every time the page is redrawn.
	localFilling bool

	// State. Everything below is touched from the main thread except where a
	// mutex is named, and the mutex exists only because the refresh worker
	// publishes rows from a goroutine.
	mu        sync.RWMutex
	rows      []board.Row
	byPath    map[string]*board.Row
	byPtr     map[uintptr]*board.Row
	items     []*coreglib.Object
	jobByRepo map[string]*jobs.Snapshot
	jobIDs    map[string]uint64
	// rowsGen counts setRows calls: a cheap "the rows may have moved" stamp
	// for views that derive from them without holding a copy (usage page).
	rowsGen uint64
	// jobEntries is persistJobs' cache of finished jobs' sidecar entries, by
	// job id. Main thread only.
	jobEntries map[uint64]store.JobEntry
	// trim returns glibc's freed arena pages to the kernel — see trim.go.
	trim *trimmer
	// pausing is the set of jobs whose pause or resume is still in flight.
	// Both halves run off the main thread and a resume can sit inside
	// lease.Resume for the ten seconds a cold model server takes, so without
	// this a second click reads the same pre-click state as the first and
	// queues an opposite transition behind it. Which of the two wins is then
	// whichever goroutine reaches setPaused first.
	pausing map[uint64]bool

	// The usage rollup: which agents actually ran graphify and graft, and
	// where. It is refreshed on its own goroutine (see usage.go) because a
	// cold read walks gigabytes of transcript, and published into usageUses
	// — the per-row, one-week window the board column renders — when it is
	// done. usageSaved throttles writing it back to disk.
	usage      *usage.Index
	usagePath  string
	usageUses  map[string]usage.RepoUse
	usagePub   usagePubKey
	usageBusy  bool
	usageSaved time.Time
	// The Usage view is a whole page of the window, not a pane inside the
	// board: main switches between the board and it, and usageGuard stops the
	// header toggle and the keyboard from fighting each other over which one
	// set it.
	main      *gtk.Stack
	usagePane *usagePane
	usageBtn  *gtk.ToggleButton
	// The Global screen is the window's third page, on the same footing: it
	// is about one file that spans every repository, so it replaces the board
	// rather than opening over it. pageGuard stops a header toggle and the
	// keyboard from fighting each other over which one set the page — one
	// guard for both toggles, because only one page is ever on screen.
	globalPane *globalPane
	globalBtn  *gtk.ToggleButton
	pageGuard  bool
	filterBar  *gtk.Box

	runner *jobs.Runner
	// precheck is the runner's Precheck, kept so Retry can ask it too.
	precheck func(*jobs.Job) error
	// autofix is the unattended repair loop's memory: which repositories it
	// has already tried, how that went, and which ones it has given up on.
	// The decisions live in internal/autofix; autofix.go in this package is
	// what turns them into chains. autofixBusy guards the one goroutine it is
	// allowed to have in flight, since the loop probes the local model server
	// and must not do that on the main thread.
	autofix     *autofix.Engine
	autofixBusy bool
	// settling is the repositories whose last rescan has finished but whose
	// aftermath — the drift walk, the commit restamp — is still running off
	// the main thread. They count as busy for the loop, which must not plan
	// against, or give up on, a row that is about to change. Main thread only.
	settling map[string]bool
	// ollama is the local model server's lifecycle: the board starts it for
	// a job that needs it and stops it again once nothing does. It is here
	// rather than in the jobs package because the policy — is this switched
	// on, how long is the grace period — is a setting, and the runner is not
	// the thing that reads settings.
	ollama *gfy.AutoOllama
	cache  discover.Cache
	graphs graphstate.Cache
	grafts graftstate.Cache
	// globals is the membership record of graphify's cross-repo graph, read
	// once per scan rather than once per row. See internal/globalgraph.
	globals globalgraph.Cache
	version gfy.Version

	// selectMode is the batch-action mode. `Space` adds a row to selected;
	// an action taken in this mode applies to all of them, behind a confirm
	// that names the count.
	selectMode bool
	selected   map[string]bool

	// refreshing guards against a slow scan and a fast tick overlapping: a
	// second scan while the first is in flight would double the work and
	// deliver its rows out of order.
	refreshing bool
	// dirty is set when a scan was requested while one was already running,
	// so the result is not simply dropped; dirtyFull, when any of those
	// requests was refresh(true).
	dirty     bool
	dirtyFull bool
	// indexing guards the published knowledge index the same way: the write
	// is off the main thread and a tick must not start a second one behind
	// the first. See knowledge.go.
	indexing bool
	// quitConfirmed is set once the user has answered the "this stops the
	// OpenCode gateway" question, so the second close request goes through.
	// See proxyquit.go.
	quitConfirmed bool

	rescanTick rescanTimer
	// jobsFlush and persistSoon coalesce what a job transition used to do
	// inline, per event: the board-wide repaint and the sidecar snapshot.
	// A 300-repo sweep is ~900 transitions; see flushJobs.
	jobsFlush   coalescer
	persistSoon coalescer
	// usageAccts is the Claude logins the last usage refresh read, resolved
	// on its worker. See usageAccounts.
	usageAccts []usage.Account
	// saveErrShown is the store save failure last logged, so the warning on
	// the status bar is logged once per distinct failure, not once a second.
	saveErrShown string
	// searchTerms is the board search, lower-cased and split (see
	// searchTerms), and lowered each row's searchable fields; setRows drops
	// lowered with the rows it was computed from.
	searchTerms []string
	lowered     map[string]lowerRow
	// activityRows and activityTip let the activity indicator repaint in
	// place; see tickActivity.
	activityRows []activityStatus
	activityTip  string
}

// New builds the board.
func New(opts Options) *App {
	if opts.Refresh <= 0 {
		opts.Refresh = 30 * time.Second
	}
	if len(opts.Roots) == 0 {
		opts.Roots = discover.DefaultRoots()
	}
	if opts.Depth <= 0 {
		opts.Depth = discover.DefaultDepth
	}
	if opts.StartWidth <= 0 {
		opts.StartWidth = 1280
	}
	if opts.StartHeight <= 0 {
		opts.StartHeight = 800
	}
	return &App{
		opts:      opts,
		byPath:    map[string]*board.Row{},
		byPtr:     map[uintptr]*board.Row{},
		jobByRepo: map[string]*jobs.Snapshot{},
		jobIDs:    map[string]uint64{},
		pausing:   map[uint64]bool{},
		cols:      map[string]*gtk.ColumnViewColumn{},
		sorters:   map[string]*gtk.CustomSorter{},
		chips:     map[string]*gtk.ToggleButton{},
		setCols:   map[string]*adw.SwitchRow{},
		dockRows:  map[string]*adw.SwitchRow{},
		selected:  map[string]bool{},
		usageUses: map[string]usage.RepoUse{},
		autofix:   autofix.New(),
	}
}

// Run enters the GTK main loop and returns the process exit code.
func (a *App) Run(args []string) int {
	a.app = adw.NewApplication(AppID, gio.ApplicationNonUnique)
	a.app.ConnectActivate(func() { a.activate() })
	code := a.app.Run(args)
	if a.runner != nil {
		// The queue is written down BEFORE Close, which cancels it: the next
		// session is owed the jobs somebody queued, not a list of jobs
		// cancelled by the act of quitting.
		a.persistJobs()
		// A watcher started from the board is a child of the board and must
		// not outlive it. Close cancels everything still in flight and waits
		// for the process groups to go.
		a.runner.Close()
	}
	// After Close, so the last job has already given its lease back: a server
	// stopped while a graphify process was still sending to it would turn a
	// clean shutdown into that job's failure.
	a.ollama.Shutdown()
	if a.opts.Store != nil {
		if err := a.opts.Store.Flush(); err != nil {
			log.Printf("store: %v", err)
		}
	}
	return code
}

func (a *App) activate() {
	a.applyColorScheme()
	a.applyAnimations()
	a.loadCSS()
	a.applyScale()

	set := a.opts.Store.Settings()
	// Both policy funcs read the store at the moment they are asked rather
	// than closing over `set`, so flipping the switch or dragging the grace
	// period takes effect on the next job with nothing to re-apply.
	a.ollama = &gfy.AutoOllama{
		Enabled: func() bool { return a.opts.Store.Settings().AutoOllama() },
		Idle:    func() time.Duration { return a.opts.Store.Settings().OllamaIdle() },
		Logf:    applog.Infof,
	}
	// Two refusals, both before anything is queued: a command that needs
	// a graph there is not, and a local job whose model server is down
	// and unstartable from here. The second is the lifecycle's verdict
	// brought forward — see jobs.RequireLocalServer — and it reads the
	// same setting the lifecycle does, live, for activate's own reason.
	// Kept on the App as well as handed to the runner: Retry resubmits a
	// finished job's argv through Submit, which does not consult it, and a
	// retry must be refused for the same reasons the first click would be.
	a.precheck = jobs.Checks(
		jobs.RequireGraph,
		jobs.RequireLocalServer(func() bool { return a.opts.Store.Settings().AutoOllama() }),
	)
	a.runner = jobs.New(jobs.Options{
		FreeLanes:    set.FreeLanes,
		MeteredLanes: set.MeteredLanes,
		LocalLanes:   set.LocalLanes,
		LogBytes:     set.LogBytes,
		// Precheck: see the note above a.precheck.
		Precheck:   a.precheck,
		LocalLease: a.leaseOllama,
	})
	// Before the pump, because Restore deliberately emits nothing: the views
	// below are built from Snapshot, which already has the restored jobs in
	// it, and an event storm into a channel nobody is draining yet would be
	// dropped anyway.
	restored, held, resumed := a.restoreJobs()
	go a.pumpJobs()
	a.trim = newTrimmer()
	a.trim.start()

	a.win = adw.NewApplicationWindow(&a.app.Application)
	a.win.SetTitle(WindowTitle)
	g, ok := a.opts.Store.Window()
	w := restoreWindow(a.win, g, ok, a.opts.StartWidth, a.opts.StartHeight)

	a.title = adw.NewWindowTitle(WindowTitle, "scanning…")

	toolbar := adw.NewToolbarView()
	toolbar.AddTopBar(a.buildHeader())
	a.filterBar = a.buildFilterBar()
	toolbar.AddTopBar(a.filterBar)

	// The version banner. graphify moves fast and the argv builders in
	// internal/gfy are pinned to one release; a board running against a
	// version it was not written for says so up front rather than failing
	// mysteriously three clicks later.
	a.banner = adw.NewBanner("")
	a.banner.SetRevealed(false)
	toolbar.AddTopBar(a.banner)

	// The backend banner. A dead backend pin is invisible until somebody
	// tries to spend money — see backend.go — so it is asked about on startup
	// and shown here until it is fixed.
	a.backendBanner = adw.NewBanner("")
	a.backendBanner.SetRevealed(false)
	a.backendBanner.ConnectButtonClicked(func() { a.backendDialog() })
	toolbar.AddTopBar(a.backendBanner)

	// The held-queue banner. Work that is waiting for a person is invisible
	// on a board whose rows all look idle — see refreshHeldBanner.
	a.heldBanner = adw.NewBanner("")
	a.heldBanner.SetRevealed(false)
	a.heldBanner.ConnectButtonClicked(func() { a.startAllHeld() })
	toolbar.AddTopBar(a.heldBanner)

	a.split = gtk.NewPaned(gtk.OrientationHorizontal)
	a.split.SetStartChild(a.buildBoard())
	a.detail = a.newDetailPane()
	a.split.SetEndChild(a.detail.widget)
	a.split.SetPosition(w * 3 / 5)
	a.split.SetResizeStartChild(true)
	a.split.SetResizeEndChild(true)
	// Both halves may shrink below their natural size. A tiling compositor
	// hands this window whatever cell it has, and a paned that refuses to
	// shrink turns that into a stream of GTK size warnings and a clipped
	// board rather than a cramped but usable one.
	a.split.SetShrinkStartChild(true)
	a.split.SetShrinkEndChild(true)

	// The bottom panel hangs below both halves rather than inside one of
	// them: what is running, and what the board has to say for itself, are
	// facts about the whole machine and not about the selected row.
	a.dock = a.buildDock()
	a.vsplit = gtk.NewPaned(gtk.OrientationVertical)
	a.vsplit.SetStartChild(a.split)
	a.vsplit.SetEndChild(a.dock.widget)
	a.vsplit.SetVExpand(true)
	a.vsplit.SetResizeStartChild(true)
	a.vsplit.SetResizeEndChild(false)
	a.vsplit.SetShrinkStartChild(true)
	a.vsplit.SetShrinkEndChild(false)
	a.split.SetVExpand(true)

	// The window has two pages, not one. The board — rows, detail pane and
	// bottom dock — is one of them; the Usage dashboard is the other, and it
	// takes the whole window rather than a corner of it, because what it
	// reports is about the machine and not about the selected row.
	a.usagePane = a.newUsagePane()
	a.main = gtk.NewStack()
	a.main.SetTransitionType(gtk.StackTransitionTypeCrossfade)
	a.main.AddNamed(a.vsplit, pageBoard)
	a.main.AddNamed(a.usagePane.widget, pageUsageName)
	a.globalPane = a.newGlobalPane()
	a.main.AddNamed(a.globalPane.widget, pageGlobalName)
	a.main.SetVExpand(true)

	body := gtk.NewBox(gtk.OrientationVertical, 0)
	body.Append(a.main)
	body.Append(a.buildStatusBar())

	toolbar.SetContent(body)

	a.toasts = adw.NewToastOverlay()
	a.toasts.SetChild(toolbar)
	a.win.SetContent(a.toasts)

	a.installKeys()
	a.win.ConnectCloseRequest(func() bool {
		a.saveWindow()
		a.saveUsage()
		// The OpenCode gateway on loopback is served by THIS process, so
		// quitting takes it away from whatever else is using it. See
		// proxyquit.go: a proxy with recent traffic turns the close into a
		// question instead of a silent failure somewhere else.
		if a.holdForProxy() {
			return true
		}
		// Nothing is torn down here: Run's deferred Close does it after the
		// main loop returns, so a job's SIGTERM grace period does not happen
		// with a half-destroyed window on screen.
		return false
	})

	a.win.SetVisible(true)
	a.announceRestored(restored, held, resumed)
	a.announceCorruptState()
	a.applyDockSettings()
	a.restoreFilter()
	a.refresh(true)
	a.startUsage()
	a.startTick()
	go a.probeVersion()
	go warmLocalProbe()
	a.checkBackend()
}

// buildStatusBar is the one-line summary under the board: how many
// repositories there are, how they break down, what is running, and which
// graphify this board is driving.
func (a *App) buildStatusBar() gtk.Widgetter {
	a.status = gtk.NewLabel("")
	a.status.SetXAlign(0)
	a.status.AddCSSClass("dim-label")
	a.status.AddCSSClass("statusbar")
	a.status.SetEllipsize(3) // PANGO_ELLIPSIZE_END
	box := gtk.NewBox(gtk.OrientationHorizontal, 6)
	box.SetMarginStart(12)
	box.SetMarginEnd(12)
	box.SetMarginTop(4)
	box.SetMarginBottom(4)
	a.status.SetHExpand(true)
	box.Append(a.status)
	return box
}

// sizedWindow is the part of the window restoreWindow drives: a seam, so the
// restore is testable without a display.
type sizedWindow interface {
	SetDefaultSize(w, h int)
	Maximize()
}

// restoreWindow applies the saved geometry, or the start size when there is
// none. The size is set either way — it is what un-maximizing returns to — and
// a window saved maximized comes back maximized; saveWindow stored that bit
// and nothing read it. It returns the width it set.
func restoreWindow(win sizedWindow, g store.Geometry, ok bool, w, h int) int {
	if ok {
		w, h = g.Width, g.Height
	}
	win.SetDefaultSize(w, h)
	if ok && g.Maximized {
		win.Maximize()
	}
	return w
}

func (a *App) saveWindow() {
	if a.win == nil || a.opts.Store == nil {
		return
	}
	a.saveDockHeight()
	w, h := a.win.DefaultSize()
	if w > 0 && h > 0 {
		a.opts.Store.SetWindow(store.Geometry{Width: w, Height: h, Maximized: a.win.IsMaximized()})
	}
}

// startTick arms the periodic refresh and the once-a-second repaint.
//
// They are two different cadences on purpose. The scan is expensive — a walk
// plus a streaming parse per repository — and belongs on the user's configured
// interval. The repaint is nearly free and has to be fast: a running job's
// elapsed time and its log are what makes the board feel alive.
func (a *App) startTick() {
	a.rescanTick.add = func(sec uint, f func() bool) coreglib.SourceHandle { return coreglib.TimeoutSecondsAdd(sec, f) }
	a.rescanTick.remove = func(h coreglib.SourceHandle) { coreglib.SourceRemove(h) }
	a.armRescan()
	timeoutAdd(1000, func() bool {
		a.tick()
		return true
	})
}

// armRescan (re)arms the periodic rescan on a.opts.Refresh. The settings row
// calls it after a change, so a new interval applies now rather than at the
// next launch.
func (a *App) armRescan() {
	a.rescanTick.set(a.opts.Refresh, func() bool {
		a.refresh(false)
		// The usage rollup rides the same interval, and it is what keeps the
		// usage column and the dashboard current while the board is left
		// open. After the first read it parses only what changed, but it
		// still stats every tracked transcript and graft counter — about
		// 3,000 files, tens of milliseconds — off the main thread, and a
		// tick that finds the last one still running is dropped.
		a.refreshUsage()
		return true
	})
}

// rescanTimer owns the one periodic rescan source. add and remove are the
// glib calls, a seam so a test can see what is armed without a main loop.
type rescanTimer struct {
	id     coreglib.SourceHandle
	every  uint
	armed  bool
	add    func(uint, func() bool) coreglib.SourceHandle
	remove func(coreglib.SourceHandle)
}

// rescanEvery is the timer period for an interval: whole seconds, never under
// two.
func rescanEvery(d time.Duration) uint {
	every := int(d / time.Second)
	if every < 2 {
		every = 2
	}
	return uint(every)
}

// set arms f every d, replacing the armed source when the period moved and
// leaving it alone when it did not.
func (t *rescanTimer) set(d time.Duration, f func() bool) {
	every := rescanEvery(d)
	if t.armed && t.every == every {
		return
	}
	if t.armed {
		t.remove(t.id)
	}
	t.id, t.every, t.armed = t.add(every, f), every, true
}

// tick is the once-a-second repaint: elapsed times, the status bar, and the
// job log if it has moved.
func (a *App) tick() {
	// The rows first: a running job's cell carries its own elapsed clock, and
	// nothing re-binds it — QueueDraw repaints the widget with the text it
	// already has. This is what "a running job's cell is repainted every
	// second" in jobCell has always meant, and what it now does.
	a.tickRepaint()
	a.refreshStatus()
	// A dead backend can come back — `ollama serve` in another terminal, a
	// key exported into the environment this board inherited on a relaunch —
	// and the banner has to be able to go away on its own. Only while it is
	// showing: a ready backend is not re-probed every second for the sake of
	// a verdict that has not moved.
	if a.backendBanner != nil && a.backendBanner.Revealed() &&
		time.Since(a.backendAt) > backendRecheck {
		a.checkBackend()
	}
	a.detail.tick()
	a.usagePane.tick(a.onUsagePage())
	if a.dock != nil {
		a.dock.tick()
	}
	if a.jobsPage != nil {
		a.jobsPage.tick()
	}
}

// outLocation is where the board looks for every repository's graph: the
// command line when it said, else the stored preference, else blank — which
// leaves graphify's own default and $GRAPHIFY_OUT_NAME in charge.
// outLocation delegates to the store, which is the single resolver: the board
// must read from the directory its jobs write to, and two copies of this rule
// is exactly how they came apart. The flags reach the store through
// SetOutOverride at startup.
func (a *App) outLocation() (name, base string) {
	return a.opts.Store.OutLocation()
}

// refresh scans in a goroutine and folds the result in on the main thread.
//
// full forces the discovery cache to be re-walked; an ordinary tick trusts it.
func (a *App) refresh(full bool) {
	if a.refreshing {
		// A full request folds into the replay: Rescan pressed mid-scan asked
		// for a re-walk, and replaying it as an ordinary tick dropped that.
		a.dirty = true
		a.dirtyFull = a.dirtyFull || full
		return
	}
	a.refreshing = true
	if full {
		a.cache.Invalidate()
		a.graphs.Clear()
		a.grafts.Clear()
	}

	set := a.opts.Store.Settings()
	roots := a.opts.Roots
	if len(set.Roots) > 0 && !a.opts.SetFlags["roots"] {
		roots = set.Roots
	}
	depth := a.opts.Depth
	if set.Depth > 0 && !a.opts.SetFlags["depth"] {
		depth = set.Depth
	}
	showHidden := set.ShowHidden
	if a.opts.SetFlags["hidden"] {
		showHidden = a.opts.ShowHidden
	}
	outName, outBase := a.outLocation()
	st := a.opts.Store
	// Read on the main thread, before the worker starts: the cache is the
	// board's and the scan must not be the thing that decides when it is
	// refreshed. One manifest serves every row of the scan.
	global := a.globals.Load()

	go func() {
		rows, err := board.Scan(board.Options{
			Roots:      roots,
			Depth:      depth,
			OutName:    outName,
			OutBase:    outBase,
			ShowHidden: showHidden,
			// Settings only: there is no command-line flag for it.
			ShowWorktrees: set.ShowWorktrees,
			Cache:         &a.cache,
			Graphs:        &a.graphs,
			Grafts:        &a.grafts,
			Global:        global,
			Override: func(path string) (string, bool, bool) {
				o := st.Override(path)
				return o.Out, o.ExcludeBatch, o.Pinned
			},
			Baseline: st.DriftBaseline,
		})
		if err == nil && st != nil {
			pruneBaselines(st, rows)
		}
		idle(func() {
			a.refreshing = false
			if err != nil {
				applog.Errorf("scan failed: %v", err)
				a.toastf("scan failed: %v", err)
			} else {
				a.setRows(rows)
			}
			if again, full := a.takeDirty(); again {
				a.refresh(full)
			}
		})
	}()
}

// takeDirty reports whether a scan was requested while the last one ran, and
// whether any of those requests was a full one; it clears both.
func (a *App) takeDirty() (again, full bool) {
	again, full = a.dirty, a.dirtyFull
	a.dirty, a.dirtyFull = false, false
	return again, full
}

// setRows folds a completed scan into the model. Main thread only.
func (a *App) setRows(rows []board.Row) {
	a.lowered = nil // the search memo is per scan: names and branches move
	// Splice only when the *set* of repositories moved. When it did not, the
	// existing model objects stay bound at the same index and only the Row
	// behind each pointer is new — which is what lets a 30-second rescan of
	// ~300 repositories repaint without throwing away the scroll position or
	// the selection.
	same := len(rows) == len(a.rows)
	if same {
		for i := range rows {
			if rows[i].Path != a.rows[i].Path {
				same = false
				break
			}
		}
	}

	a.mu.Lock()
	a.rows = rows
	if !same || len(a.items) != len(rows) {
		a.items = make([]*coreglib.Object, len(rows))
		for i := range rows {
			a.items[i] = gtk.NewStringObject(rows[i].Path).Object
		}
	}
	a.byPath = make(map[string]*board.Row, len(rows))
	a.byPtr = make(map[uintptr]*board.Row, len(rows))
	for i := range a.rows {
		r := &a.rows[i]
		a.byPath[r.Path] = r
		if i < len(a.items) {
			a.byPtr[a.items[i].Native()] = r
		}
	}
	a.rowsGen++
	// Forget the last job of every repository that has left the board, once
	// that job is over: the per-repo cache otherwise grows with every
	// checkout ever scanned and pins each one's last Snapshot. A queued or
	// running job is kept even for a path with no row — fleet directories are
	// asked about through jobFor too (busyAt), and a repository that comes
	// back must still show the work in flight, which emits no new event.
	for path, s := range a.jobByRepo {
		if _, ok := a.byPath[path]; ok || (s != nil && !s.Status.Done()) {
			continue
		}
		delete(a.jobByRepo, path)
		delete(a.jobIDs, path)
	}
	for path := range a.jobIDs {
		if _, ok := a.jobByRepo[path]; !ok {
			if _, onBoard := a.byPath[path]; !onBoard {
				delete(a.jobIDs, path)
			}
		}
	}
	keep := make(map[string]bool, len(a.byPath))
	for path := range a.byPath {
		keep[path] = true
	}
	items := a.items
	a.mu.Unlock()

	// The per-repository graph cache only ever added keys: every checkout a
	// scan has seen, agent worktrees above all, stayed in it for the life of
	// the process. A repository dropped here and scanned again is simply
	// re-read.
	a.graphs.Prune(keep)
	// The graft cache also holds the off-board worktrees the auto-fix loop
	// reads (worktreeCandidates), which no row names: with the loop on, it is
	// pruned there against the full candidate set instead, so those entries
	// are not evicted and re-read on every scan.
	if a.opts.Store == nil || !a.opts.Store.Settings().AutoFix() {
		a.grafts.Prune(keep)
	}

	if !same {
		a.model.Splice(0, a.model.NItems(), items)
		a.restoreSelection()
		// A splice tears down and rebuilds every realised cell: the largest
		// single release of C heap the board does, and the moment a trim
		// actually has something to hand back.
		a.trim.soon()
	} else {
		// The rows are the same rows, but their state may have moved across a
		// filter boundary or a sort key — so the filter and sorter are told,
		// and the realised cells are repainted.
		a.cfilt.Changed(gtk.FilterChangeDifferent)
		a.repaintRows()
		a.resortRows()
	}
	// The folder list is derived from the rows, so it is rebuilt here and
	// nowhere else: a root added in settings, a checkout cloned into one, a
	// directory emptied out all reach the dropdown by way of a scan.
	a.refreshGroups(rows)

	a.view.QueueDraw()
	a.refreshStatus()
	a.detail.reload()

	// The scan that just landed is the freshest picture of every repository
	// there is, which makes this — and not a timer of its own — the right
	// moment to ask whether any of them should be repaired. See autofix.go.
	a.autoFixTick()
	// …and the right moment to republish where every one of those graphs is,
	// for the tools outside this process that have no scan of their own. See
	// knowledge.go.
	a.syncIndex(rows)

	// The Global screen is a second view of the same scan — which repositories
	// have a graph, and which of those are in the cross-repo one — so it is
	// repainted from here rather than from a timer of its own.
	if a.onGlobalPage() {
		a.globalPane.reloadIfChanged()
	}
}

// rowFor resolves a model object back to its row.
func (a *App) rowFor(obj *coreglib.Object) *board.Row {
	if obj == nil {
		return nil
	}
	a.mu.RLock()
	if r := a.byPtr[obj.Native()]; r != nil {
		a.mu.RUnlock()
		return r
	}
	a.mu.RUnlock()
	so, ok := obj.Cast().(*gtk.StringObject)
	if !ok {
		return nil
	}
	return a.row(so.String())
}

// row looks a row up by checkout path.
func (a *App) row(path string) *board.Row {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.byPath[path]
}

// current is the selected row, or nil.
func (a *App) current() *board.Row {
	if a.sel == nil {
		return nil
	}
	item := a.sel.SelectedItem()
	if item == nil {
		return nil
	}
	return a.rowFor(item)
}

// allRows is a snapshot of the model, for the batch actions and the settings
// dialog.
func (a *App) allRows() []board.Row {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]board.Row(nil), a.rows...)
}

// visibleRows is what the filter and search currently admit, in sort order —
// which is what a batch action over "everything on screen" has to mean.
func (a *App) visibleRows() []board.Row {
	var out []board.Row
	n := a.sorted.NItems()
	for i := uint(0); i < n; i++ {
		if r := a.rowFor(a.sorted.Item(i)); r != nil {
			out = append(out, *r)
		}
	}
	return out
}

// refreshStatus repaints the summary line. Called on the one-second tick, so
// it must not allocate much and must not touch the filesystem.
func (a *App) refreshStatus() {
	if a.status == nil {
		return
	}
	a.refreshActivity()
	// Rides the same refresh as the status bar's "(N held)" clause, and for
	// the same reason: both are the held queue, and they may not disagree.
	a.refreshHeldBanner()
	// Summarized in place under the read lock: allRows would copy ~300 Rows
	// every second just to count them.
	a.mu.RLock()
	c := board.Summarize(a.rows)
	a.mu.RUnlock()
	queued, running := a.runner.Active()
	free, metered, localLanes := a.runner.Lanes()

	var b strings.Builder
	b.WriteString(plural(c.Repos, "repo", "repos"))
	b.WriteString(" · ")
	b.WriteString(plural(c.Graphed, "graphed", "graphed"))
	if c.Fresh > 0 {
		b.WriteString(" · ")
		b.WriteString(plural(c.Fresh, "fresh", "fresh"))
	}
	if c.Stale > 0 {
		b.WriteString(" · ")
		b.WriteString(plural(c.Stale, "stale", "stale"))
	}
	if c.Raw > 0 {
		b.WriteString(" · ")
		b.WriteString(plural(c.Raw, "unlabeled", "unlabeled"))
	}
	if c.Broken > 0 {
		b.WriteString(" · ")
		b.WriteString(plural(c.Broken, "broken", "broken"))
	}
	if c.Behind > 0 {
		b.WriteString(" · ")
		b.WriteString(plural(c.Behind, "behind HEAD", "behind HEAD"))
	}
	// The graft half of the same summary, kept to one clause: how many
	// checkouts carry a graft index at all, and how many of those the tree has
	// moved under — which is exactly what the sync button acts on.
	if c.Grafted > 0 {
		b.WriteString(" · ")
		b.WriteString(strconv.Itoa(c.Grafted))
		b.WriteString(" grafted")
		if c.GraftStale > 0 {
			b.WriteString(" (")
			b.WriteString(strconv.Itoa(c.GraftStale))
			b.WriteString(" stale)")
		}
	}
	// And the cross-repo half: how many of those checkouts an agent can reach
	// through the one global graph, and how many of those it would reach a
	// superseded extraction of. Both are invisible from inside a checkout.
	if c.InGlobal > 0 {
		b.WriteString(" · ")
		b.WriteString(strconv.Itoa(c.InGlobal))
		b.WriteString(" in global")
		if c.GlobalStale > 0 {
			b.WriteString(" (")
			b.WriteString(strconv.Itoa(c.GlobalStale))
			b.WriteString(" stale)")
		}
	}
	if running > 0 || queued > 0 {
		b.WriteString(" · ")
		b.WriteString(plural(running, "job running", "jobs running"))
		if queued > 0 {
			b.WriteString(", ")
			b.WriteString(plural(queued, "queued", "queued"))
			// A held job is queued but will never start on its own, and a
			// status bar that counted it as queued would leave somebody
			// waiting all afternoon for work that is waiting for them.
			if held := a.runner.HeldCount(); held > 0 {
				b.WriteString(" (")
				b.WriteString(strconv.Itoa(held))
				b.WriteString(" held)")
			}
		}
		b.WriteString(" (")
		b.WriteString(strconv.Itoa(free))
		b.WriteString(" free / ")
		b.WriteString(strconv.Itoa(metered))
		b.WriteString(" metered / ")
		b.WriteString(strconv.Itoa(localLanes))
		b.WriteString(" local lanes)")
	}
	if a.groupID != "" {
		// The counters above are the whole board on purpose — "3 stale" means
		// three on this machine, not three in this folder — so the folder
		// filter says how much of the board is actually on screen.
		b.WriteString(" · folder ")
		b.WriteString(board.Tilde(a.groupID))
		b.WriteString(": ")
		// The filter model already holds the answer; materialising the rows
		// to count them would be a 300-struct copy on every one-second tick.
		b.WriteString(strconv.Itoa(int(a.filter.NItems())))
		b.WriteString(" shown")
	}
	if a.selectMode {
		b.WriteString(" · SELECT: ")
		b.WriteString(plural(len(a.selected), "row", "rows"))
	}
	if a.version.Found {
		b.WriteString(" · graphify ")
		b.WriteString(a.version.Number)
	}
	// A failed debounced save is otherwise invisible until Flush reports it at
	// quit — a session's worth of settings and queue lost to a full disk with
	// nothing said. It stays on the bar until a later save succeeds.
	if w := saveWarning(a.opts.Store); w != "" {
		b.WriteString(" · ")
		b.WriteString(w)
		a.noteSaveError(w)
	} else {
		a.saveErrShown = ""
	}
	a.status.SetText(b.String())

	if a.title != nil {
		// The window title carries the same summary in short form: a tiling
		// compositor may give this window a cell too small for the status bar
		// to be legible, and the title is what the window switcher shows
		// either way.
		sub := plural(c.Repos, "repo", "repos") + " · " + strconv.Itoa(c.Graphed) + " graphed"
		if c.Stale > 0 {
			sub += " · " + strconv.Itoa(c.Stale) + " stale"
		}
		if running > 0 {
			sub += " · " + plural(running, "job", "jobs") + " running"
		}
		if a.filterID != "" {
			sub += " · filtered: " + a.filterID
		}
		if a.groupID != "" {
			sub += " · " + board.Tilde(a.groupID)
		}
		a.title.SetSubtitle(sub)
	}
}

// probeVersion resolves the graphify binary off the main thread and raises the
// banner when the version is not the one the argv builders were written for.
func (a *App) probeVersion() {
	v := gfy.Probe(context.TODO())
	idle(func() {
		a.version = v
		if v.Found {
			applog.Infof("graphify %s at %s", v.Number, v.Bin)
		} else {
			applog.Errorf("graphify not usable: %s", v.Err)
		}
		a.refreshStatus()
		switch {
		case !v.Found:
			a.banner.SetTitle("graphify was not found or would not run: " + v.Err)
			a.banner.SetButtonLabel("")
			a.banner.SetRevealed(true)
		case !v.Supported():
			a.banner.SetTitle("ggraphify's command builders were written against graphify " +
				gfy.BuiltAgainst + "; this machine has " + v.Number + " — commands may have moved")
			a.banner.SetButtonLabel("")
			a.banner.SetRevealed(true)
		case v.SkillSkew != "":
			// Real on this machine right now, and a one-click fix: graphify
			// prints this warning on *every* invocation, so it is in every
			// job log until somebody re-runs the installer.
			a.banner.SetTitle("An installed agent skill is older than graphify: " + v.SkillSkew)
			a.banner.SetButtonLabel("Update agent skills")
			a.banner.ConnectButtonClicked(func() { a.updateSkills() })
			a.banner.SetRevealed(true)
		default:
			a.banner.SetRevealed(false)
		}
	})
}

// pumpJobs forwards runner events onto the main thread.
func (a *App) pumpJobs() {
	for ev := range a.runner.Events() {
		ev := ev
		idle(func() { a.onJobEvent(ev) })
	}
}

// onJobEvent folds one job transition into the board. Main thread.
func (a *App) onJobEvent(ev jobs.Event) {
	s := ev.Job
	if s.Repo != "" {
		a.mu.Lock()
		cur := a.jobIDs[s.Repo]
		// A finished job never displaces a newer one: events can arrive out
		// of order, and a stale completion overwriting a running job would
		// leave the row showing "ok" while a process is still going.
		if s.ID >= cur {
			a.jobIDs[s.Repo] = s.ID
			snap := s
			a.jobByRepo[s.Repo] = &snap
		}
		a.mu.Unlock()
	}

	if ev.Pause {
		// Not a lifecycle transition: the job is Running on both sides of it,
		// so it goes nowhere near the run history and is not a second "job
		// started" line. The views still have to repaint — the row's status
		// word, the spinner and the button that now says the opposite thing.
		if s.Paused {
			applog.Infof("job %d paused: %s", s.ID, s.Label)
			a.toastf("%s paused", s.Label)
		} else {
			applog.Infof("job %d resumed: %s", s.ID, s.Label)
			a.toastf("%s resumed", s.Label)
		}
		a.flushJobsSoon()
		return
	}

	// Every lifecycle transition rewrites the sidecar's job list — a
	// submission, a start, a completion. It is one debounced write of a
	// bounded list, and it is what makes the queue survive a crash rather
	// than only a clean quit, where the handler in Run would have caught it.
	a.persistJobsSoon()
	switch s.Status {
	case jobs.Running:
		applog.Infof("job %d started: %s", s.ID, s.Command())
	case jobs.Succeeded:
		applog.Infof("job %d succeeded in %s: %s", s.ID, shortDur(s.Elapsed()), s.Label)
		a.toastf("%s finished in %s", s.Label, shortDur(s.Elapsed()))
		// A mutating job changed graphify-out/; re-derive that row now rather
		// than waiting up to 30 seconds for the next tick.
		if s.Kind == "install" {
			a.onSkillInstalled()
		}
		if gfy.Rescans(s.Kind) && s.Repo != "" {
			// Deliberately no refresh here: the scan would race the baseline
			// walk below and derive this row from the *old* baseline, which
			// is the whole reason a repository whose only drift was settled
			// by this very run kept showing as stale. ackDrift invalidates
			// and refreshes once the baseline is recorded.
			a.graphs.Invalidate(s.Repo)
			a.ackDrift(s.Repo, s.Started)
		} else {
			a.reDerive(s)
		}
		if s.Kind == "graft-init" {
			// Every check in the settings group just became stale, in the
			// one direction that matters: it was the fix.
			a.checkGraftSetup(false)
		}
	case jobs.Failed:
		// Deliberately not a toast that disappears. A failure pins itself on
		// the row's Job cell and stays there until a later job supersedes it,
		// because "it failed while I was looking elsewhere" is the case that
		// matters.
		line := gfy.FirstErrorLine(s.Log.String())
		applog.Errorf("job %d failed (exit %d): %s — %s", s.ID, s.Exit, s.Command(), firstNonEmpty(line, s.Err))
		if line != "" {
			a.toastf("%s failed: %s", s.Label, ellipsis(line, 90))
		} else {
			a.toastf("%s failed (exit %d)", s.Label, s.Exit)
		}
		// A failed run is not a run that changed nothing: a killed `extract`
		// leaves a half-written graph.json, which is precisely the `broken`
		// the row has to start saying. What it must NOT do is ackDrift —
		// graphify did not finish its walk, so it has had no final word on
		// which files it declines to graph, and recording a baseline from a
		// failure would settle drift that was never adjudicated.
		a.reDerive(s)
	case jobs.Canceled:
		applog.Warnf("job %d cancelled: %s", s.ID, s.Label)
		a.toastf("%s cancelled", s.Label)
		// Same as a failure, and for the same reason: SIGKILL lands in the
		// middle of a write as readily as an error does.
		a.reDerive(s)
	}
	a.flushJobsSoon()
}

// flushJobsSoon schedules one flushJobs for however many transitions arrive
// within jobsFlushDelay.
func (a *App) flushJobsSoon() { a.jobsFlush.mark(jobsFlushDelay, a.flushJobs) }

// persistJobsSoon schedules one persistJobs, so the snapshot is taken when it
// is written rather than once per transition (the store's own debounce only
// ever covered the disk write).
func (a *App) persistJobsSoon() { a.persistSoon.mark(persistJobsDelay, a.persistJobsLive) }

// persistJobsLive is persistJobs while the window is up. The store's run
// history is built from the list it writes, and it lands a coalescer delay
// after the flush that already rebuilt the Jobs page's History for the same
// completion — from the history as it was before the run was in it.
func (a *App) persistJobsLive() {
	a.persistJobs()
	if a.detail != nil {
		a.detail.historyMoved()
	}
}

const (
	jobsFlushDelay   = 100  // ms: a burst of transitions is one repaint
	persistJobsDelay = 1000 // ms: the sidecar is crash insurance, not a log
)

// flushJobs is the board-wide part of a job transition, run once per burst.
// Not QueueDraw alone: a transition — queued to running, running to ok —
// changes what the Job and Status cells should say, and a redraw of a widget
// GTK never re-bound repaints the previous words.
func (a *App) flushJobs() {
	a.repaintColumns(jobColumns...)
	// A transition moves a row's displayed state, which is what the state
	// chips select on: without this a row whose job starts under the Running
	// chip appears only at the next scan, and a finished one stays listed.
	if a.cfilt != nil && jobsMoveFilter(a.activeFilter()) {
		a.cfilt.Changed(gtk.FilterChangeDifferent)
	}
	a.view.QueueDraw()
	a.resortJobs()
	a.refreshStatus()
	a.detail.reloadJobs()
	if a.dock != nil {
		a.dock.reloadJobs()
	}
	if a.jobsPage != nil {
		a.jobsPage.reload()
	}
}

// jobsMoveFilter reports whether the filter chip id selects on something a job
// transition can move: the state chips, which compare displayState. Behind and
// the usage gap are about the scan and the usage index, and "" is every row.
func jobsMoveFilter(id string) bool {
	_, ok := graphstate.ParseState(id)
	return ok
}

// coalescer runs a function once, delay after the first of any number of
// marks; marks while one is pending fold into it. Main thread only. add is the
// glib timeout, a seam for tests.
type coalescer struct {
	pending bool
	add     func(ms uint, f func() bool)
}

func (c *coalescer) mark(ms uint, run func()) {
	if c.pending {
		return
	}
	c.pending = true
	add := c.add
	if add == nil {
		add = timeoutAdd
	}
	add(ms, func() bool {
		c.pending = false
		run()
		return false
	})
}

// deriveScope is how much of the board a finished job invalidates.
type deriveScope int

const (
	// scopeNone is a job that wrote nothing the board derives a row from — a
	// query, a listing, a merge into a file of its own.
	scopeNone deriveScope = iota
	// scopeGraft is a job that rewrote <repo>/graft and nothing else.
	scopeGraft
	// scopeRepo is a job that wrote into one repository's graphify-out/.
	scopeRepo
	// scopeGlobal is a job that changed which repositories are in graphify's
	// cross-repo graph. It writes nothing a row is derived from and
	// everything the Global column is, which is why it is its own scope: the
	// membership memo is what has to be dropped, and the graph caches must
	// not be.
	scopeGlobal
	// scopeBoard is a mutating job with no repository of its own: a rescan,
	// but no memo to drop. Clearing the whole graph cache would be a full
	// re-derivation of every repository — and an unnecessary one, because the
	// graph cache is keyed on each output directory's own identity (graph.json
	// and manifest.json's size and mtime, the needs_update flag), so an output
	// directory a global command wrote into busts its own entry on the next
	// read. What Invalidate buys on top of that is the drift walk, and drift
	// belongs to a repository.
	scopeBoard
)

// deriveScopeOf is the decision on its own, so it can be tested without a
// window. It is deliberately indifferent to whether the job succeeded: a
// half-written output directory is exactly as much a reason to re-derive a row
// as a finished one, and the row is what says so.
func deriveScopeOf(kind, repo string) deriveScope {
	switch {
	case gfy.Global(kind):
		return scopeGlobal
	case gfy.Graft(kind):
		if repo == "" {
			return scopeNone
		}
		return scopeGraft
	case !gfy.Known[kind].Mutates:
		return scopeNone
	case repo == "":
		return scopeBoard
	default:
		return scopeRepo
	}
}

// reDerive drops whatever cached derivation a finished job has invalidated and
// rescans, rather than leaving the board on a memo of the world as it was
// before the job ran. Main thread only.
func (a *App) reDerive(s jobs.Snapshot) {
	switch deriveScopeOf(s.Kind, s.Repo) {
	case scopeNone:
		return
	case scopeGraft:
		a.grafts.Invalidate(s.Repo)
	case scopeGlobal:
		a.globals.Invalidate()
	case scopeRepo:
		a.graphs.Invalidate(s.Repo)
	case scopeBoard:
		// Nothing to drop — see the constant. The scan below is the point.
	}
	a.refresh(false)
}

// ackDrift settles what a successful tree rescan left behind.
//
// graphify has just walked this checkout and written its manifest. Whatever the
// drift walk still reports is therefore not "graphify has not caught up" — it is
// "graphify looked at these files and did not graph them", which it does for
// reasons the board cannot see from outside: a lock file, a credential
// directory, a 24 MB JSON it parsed and found no symbols in, a language whose
// grammar is not installed. Before this, those files pinned the row to `stale`
// forever and made "bring this repository to healthy" an unreachable goal — the
// Fix button would run update, update would succeed, and the number would not
// move.
//
// The walk runs off the main thread: it is the expensive half of a refresh.
func (a *App) ackDrift(repo string, since time.Time) {
	if repo == "" || a.opts.Store == nil {
		return
	}
	if a.settling == nil {
		a.settling = map[string]bool{}
	}
	a.settling[repo] = true
	out := a.opts.Store.Out(repo)
	head := ""
	if r := a.row(repo); r != nil {
		if r.Graph.Out != "" {
			out = r.Graph.Out
		}
		head = r.HeadSHA
	}
	st := a.opts.Store
	go func() {
		// Deliberately the raw walk, with no baseline: the point is to record
		// the whole of what is left, not to add to what was recorded last time.
		d := graphstate.DriftOf(repo, out, nil, graphstate.Baseline{})
		b := graphstate.MakeBaseline(repo, d, since)
		// Before the baseline is recorded, because the decision is about the
		// walk this rescan produced rather than about what the board will
		// derive from it afterwards.
		restampBehind(repo, out, head, d)
		idle(func() {
			delete(a.settling, repo)
			st.SetDriftBaseline(repo, b)
			a.graphs.Invalidate(repo)
			a.refresh(false)
			if n := len(b.Added) + len(b.Removed); n > 0 {
				applog.Infof("drift baseline for %s: %d path(s) graphify declined to graph", repo, n)
			}
		})
	}()
}

// shortCommit is the seven-character commit the logs and the row both name.
func shortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// restampBehind settles the other half of what a successful rescan leaves
// behind: the commit the graph says it was built from.
//
// `graphify update` cannot advance it. Its two no-change exits leave graph.json
// untouched by design, and the comparison that decides "no change" pops
// built_at_commit out of both sides first — so committing files graphify had
// already extracted produces an update that succeeds and changes nothing,
// leaving the row `behind` for good. Fix would then prescribe that same update
// forever and the auto-fix loop would burn its attempts on it, which is the
// same dead end ackDrift exists to close for drift.
//
// The two guards are what keep this honest rather than cosmetic. A tree with
// changed files graphify has just walked and not rebuilt from is NOT a tree the
// graph answers for, and neither is one carrying the needs_update flag, whose
// whole meaning is that the AST pass is not enough. Outside those, graphify has
// just asserted that the graph it holds is what this checkout at this commit
// produces, and the stamp is the only stale thing left in the directory.
//
// Off the main thread, in ackDrift's goroutine: it is a file write.
func restampBehind(repo, out, head string, d graphstate.Drift) bool {
	if out == "" || head == "" || len(d.Changed) > 0 || graphstate.NeedsUpdateFlag(out) {
		return false
	}
	ok, err := graphstate.Restamp(out, head)
	switch {
	case err != nil && !errors.Is(err, graphstate.ErrNoStamp) && !errors.Is(err, fs.ErrNotExist):
		applog.Warnf("could not advance the commit stamp for %s: %v", board.Tilde(repo), err)
	case ok:
		applog.Infof("commit stamp for %s advanced to %s — the rebuild found nothing to change",
			board.Tilde(repo), shortCommit(head))
	}
	return ok
}

// jobFor is the latest job for a repository, or nil.
func (a *App) jobFor(path string) *jobs.Snapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.jobByRepo[path]
}

// displayState is the row's state with a running job folded in, which is what
// the dot actually shows.
func (a *App) displayState(r *board.Row) graphstate.State {
	if s := a.jobFor(r.Path); s != nil && !s.Status.Done() {
		return graphstate.StateRunning
	}
	return r.Graph.State
}

// toast shows a transient message.
//
// Every toast is also an entry in the application log. A toast is by
// definition something the board wanted to say and then took away again; the
// log pane is where it stays long enough to be read, or copied.
func (a *App) toast(msg string) {
	applog.Infof("%s", msg)
	if a.toasts == nil {
		return
	}
	a.toasts.AddToast(adw.NewToast(msg))
	if a.dock != nil {
		a.dock.notifyLog()
	}
}

func (a *App) toastf(format string, args ...any) {
	a.toast(fmt.Sprintf(format, args...))
}

// announceCorruptState says so when state.json could not be parsed at start-up
// and the board is running on defaults: otherwise every override, baseline and
// queued job vanishes without a word.
func (a *App) announceCorruptState() {
	if a.opts.Store == nil {
		return
	}
	aside, err := a.opts.Store.Corrupt()
	if err == nil {
		return
	}
	if aside != "" {
		a.toastf("state file was unreadable — moved to %s; started from defaults", aside)
		return
	}
	a.toastf("state file is unreadable and could not be moved aside — started from defaults, and this session will not save over it")
}

// applyColorScheme pushes the current preference into libadwaita.
func (a *App) applyColorScheme() {
	sm := adw.StyleManagerGetDefault()
	switch a.currentScheme() {
	case "dark":
		sm.SetColorScheme(adw.ColorSchemeForceDark)
	case "light":
		sm.SetColorScheme(adw.ColorSchemeForceLight)
	default:
		// There may be no portal on this desktop, so honour the plain
		// environment variables GTK understands directly before falling back
		// to "whatever the system says".
		v := strings.ToLower(os.Getenv("ADW_DEBUG_COLOR_SCHEME") + " " + os.Getenv("GTK_THEME"))
		if strings.Contains(v, "dark") {
			sm.SetColorScheme(adw.ColorSchemeForceDark)
		} else {
			sm.SetColorScheme(adw.ColorSchemeDefault)
		}
	}
	a.refreshSchemeButton()
}

// baseDPI is gtk-xft-dpi as the desktop set it, so repeated applies multiply
// the system value rather than compounding on their own result. It is
// refreshed whenever the desktop changes it ("Large text", a new monitor)
// while the board is following the session value.
//
// dpiOverridden says the board has installed an application value — which
// GTK then keeps over every later XSETTINGS/portal update until it is reset —
// and dpiWriting marks the board's own writes so the notify handler does not
// mistake them for the desktop's.
var (
	baseDPI       int
	dpiOverridden bool
	dpiWriting    bool
	dpiWatched    bool
)

// dpiAction is what applyScale does to gtk-xft-dpi for a scale.
type dpiAction int

const (
	dpiLeave dpiAction = iota // follow the session value: touch nothing
	dpiReset                  // drop our earlier override and follow the session again
	dpiWrite                  // install base × scale
)

// scaleDPI decides the gtk-xft-dpi write for a scale. At 1.0 the board has
// nothing to say: writing base × 1 would still mark the property as set by
// the application and freeze desktop text scaling for the rest of the run.
func scaleDPI(base int, scale float64, overridden bool) (dpiAction, int) {
	if scale == 1 || scale <= 0 {
		if overridden {
			return dpiReset, 0
		}
		return dpiLeave, 0
	}
	return dpiWrite, int(float64(base) * scale)
}

// applyScale pushes the interface scale preference into GtkSettings.
// gtk-xft-dpi is in 1024ths of a dot per inch; GTK re-lays out every
// window when it changes, so this applies live.
func (a *App) applyScale() {
	s := gtk.SettingsGetDefault()
	if s == nil {
		return
	}
	readDPI := func() int {
		if v, ok := s.ObjectProperty("gtk-xft-dpi").(int); ok && v > 0 {
			return v
		}
		return 96 * 1024
	}
	if baseDPI == 0 {
		baseDPI = readDPI()
	}
	if !dpiWatched {
		dpiWatched = true
		s.NotifyProperty("gtk-xft-dpi", func() {
			if dpiWriting || dpiOverridden {
				return
			}
			baseDPI = readDPI()
		})
	}
	act, v := scaleDPI(baseDPI, a.opts.Store.Scale(), dpiOverridden)
	dpiWriting = true
	defer func() { dpiWriting = false }()
	switch act {
	case dpiReset:
		s.ResetProperty("gtk-xft-dpi")
		dpiOverridden = false
		baseDPI = readDPI()
	case dpiWrite:
		s.SetObjectProperty("gtk-xft-dpi", v)
		dpiOverridden = true
	}
}

// schemePinned reports whether -dark/-light decided the scheme for this run.
func (a *App) schemePinned() bool { return a.opts.Dark || a.opts.ForceLight }

func (a *App) currentScheme() string {
	switch {
	case a.opts.Dark:
		return "dark"
	case a.opts.ForceLight:
		return "light"
	}
	return a.opts.Store.Scheme()
}

var schemeCycle = []string{"system", "light", "dark"}

func schemeLabel(v string) string {
	switch v {
	case "light":
		return "☀"
	case "dark":
		return "☾"
	}
	return "◐"
}

func (a *App) cycleScheme() {
	if a.schemePinned() {
		a.toast("colour scheme is pinned by the -dark/-light flag for this run")
		return
	}
	cur := a.opts.Store.Scheme()
	next := schemeCycle[0]
	for i, v := range schemeCycle {
		if v == cur {
			next = schemeCycle[(i+1)%len(schemeCycle)]
			break
		}
	}
	a.opts.Store.SetScheme(next)
	a.applyColorScheme()
	a.toast("colour scheme: " + next)
}

func (a *App) refreshSchemeButton() {
	if a.scheme == nil {
		return
	}
	a.scheme.SetLabel(schemeLabel(a.currentScheme()))
}

// loadCSS installs the board's own classes. They are deliberately few: the
// board is a libadwaita application and should look like one, so this adds
// only the state colours and the monospace log face, and takes the rest from
// the platform stylesheet.
// boardCSS is the board's own stylesheet. They are deliberately few: the
// board is a libadwaita application and should look like one, so this adds
// only the state colours, the monospace log face and the bottom panel's
// chrome, and takes the rest from the platform stylesheet.
//
// It is a package-level constant rather than a literal inside loadCSS so a
// test can assert that every class the widgets ask for is actually defined
// here — a misspelt class is otherwise invisible until somebody notices a
// mark that never turns red.
const boardCSS = `
.st-fresh   { color: @success_color; }
.st-stale   { color: @warning_color; }
.st-raw     { color: @accent_color; }
.st-broken  { color: @error_color; }
.st-running { color: @accent_color; font-weight: bold; }
.st-none    { opacity: 0.45; }
.behind     { color: @warning_color; }
.joblog     { font-family: monospace; font-size: 0.9em; }
.statusbar  { font-size: 0.9em; }
.cellpad    { padding-left: 6px; padding-right: 6px; }
.dim        { opacity: 0.6; }
.metered    { color: @warning_color; font-weight: bold; }
.local      { color: @success_color; }
.argv       { font-family: monospace; font-size: 0.9em; }
.dockbar    { min-height: 28px; }
.dockhead   { font-size: 0.78em; font-weight: bold; letter-spacing: 0.08em; }
.dockheadrow{ background: alpha(currentColor, 0.04); }
.docknote   { font-size: 0.85em; opacity: 0.55; }
.docklist   { background: transparent; }
.jobprogress{ min-height: 6px; }
.check-ok   { color: @success_color; }
.check-warn { color: @warning_color; }
.check-bad  { color: @error_color; }
`

// loadCSS installs the board's own classes.
func (a *App) loadCSS() {
	css := gtk.NewCSSProvider()
	css.LoadFromString(boardCSS)
	if d := gtk.WidgetGetDefaultDirection(); d == gtk.TextDirRTL {
		_ = d // no RTL-specific rules yet; kept so the lint is honest
	}
	gtk.StyleContextAddProviderForDisplay(
		displayDefault(), css, uint(gtk.STYLE_PROVIDER_PRIORITY_APPLICATION))
}

// pruneBaselines drops the drift baselines of checkouts that are gone: not on
// the board AND no longer on disk. A row hidden by a setting (worktrees,
// dot-directories) or a root that is briefly unmounted keeps its baseline,
// because dropping one turns acknowledged drift back into live drift.
func pruneBaselines(st *store.Store, rows []board.Row) {
	on := make(map[string]bool, len(rows))
	for i := range rows {
		on[rows[i].Path] = true
	}
	if n := st.PruneDriftBaselines(func(repo string) bool {
		if on[repo] {
			return true
		}
		_, err := os.Stat(repo)
		return err == nil || !errors.Is(err, fs.ErrNotExist)
	}); n > 0 {
		applog.Infof("dropped %d drift baseline(s) of deleted checkouts", n)
	}
}

// saveWarning is the status-bar text for a failing state save, or "".
func saveWarning(st *store.Store) string {
	if st == nil {
		return ""
	}
	if err := st.SaveError(); err != nil {
		return "⚠ settings not saved: " + saveCause(err)
	}
	return ""
}

// saveCause is the reason a save failed, without the path: the innermost
// errno of a path or link error ("file exists", "no space left on device").
// The full error names the atomic write's temp file, which is different on
// every attempt — so as the bar text and the dedupe key it made each retry a
// new failure, logged and toasted about once a second, while the ellipsis cut
// the one part worth reading.
func saveCause(err error) string {
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err.Error()
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return ellipsis(err.Error(), 80)
}

// noteSaveError logs and toasts a save failure the first time it shows; the
// log line carries the full error, path and all.
func (a *App) noteSaveError(w string) {
	if w == a.saveErrShown {
		return
	}
	a.saveErrShown = w
	applog.Errorf("store: %v", a.opts.Store.SaveError())
	a.toast(w)
}
