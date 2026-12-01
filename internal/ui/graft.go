package ui

import (
	"strconv"
	"strings"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/graftstate"
)

// The graft sweep: bring every repository in the folder currently on the board
// up to date in graft's own index, with the one free command that does it.
//
// It is folder-scoped rather than board-wide because that is the unit people
// actually mean — "the checkouts under ~/git" — and because the folder filter
// is already on screen saying which one is in force. With no folder filter the
// target is the whole board, and the dialog says so in those words.
//
// Everything else here is the same machinery the graphify actions use: one job
// per repository through the runner's free lane, the exact argv on screen
// before anything runs, and the typed-count gate on a large batch.

// graftTargets is what the sync button acts on: every repository in the folder
// in force that batch actions may touch.
//
// Deliberately NOT the visible rows: the search box and the state chips narrow
// what is on screen, and a sweep that silently skipped whatever a half-typed
// filter happened to hide would be a trap. The folder is different — it is a
// statement about which checkouts are in scope, not about which are
// interesting right now.
func (a *App) graftTargets() []board.Row {
	var out []board.Row
	for _, r := range a.allRows() {
		if r.Excluded || !board.InGroup(r, a.groupID) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// graftTargetName is what the dialog calls the target directory.
func (a *App) graftTargetName() string {
	if a.groupID == "" {
		return "every folder on the board"
	}
	return board.Tilde(a.groupID)
}

// liveGraftDeep is every repository that already has a deep graft job
// queued or running, so a sweep never queues the same repository twice.
func (a *App) liveGraftDeep() map[string]bool {
	out := map[string]bool{}
	for _, s := range a.runner.Live() {
		if s.Kind == gfy.GraftDeepKind {
			out[s.Repo] = true
		}
	}
	return out
}

// actSyncGraft is the button. It splits the target into what needs a build and
// what is already in step, then asks.
func (a *App) actSyncGraft() {
	rows := a.graftTargets()
	if len(rows) == 0 {
		a.toast("no repositories in this folder")
		return
	}

	var todo []board.Row
	inStep := 0
	for _, r := range rows {
		if r.Graft.NeedsBuild() {
			todo = append(todo, r)
			continue
		}
		inStep++
	}
	if len(todo) == 0 {
		a.toastf("graft is already in step with all %s in %s",
			plural(inStep, "repo", "repos"), a.graftTargetName())
		return
	}
	a.confirmSyncGraft(todo, inStep)
}

// confirmSyncGraft is the gate. graft build writes a directory *inside* every
// one of these checkouts and appends to their .gitignore, which is the one
// thing about this sweep that is not obvious from its name — so the dialog
// says it before the count, not after.
func (a *App) confirmSyncGraft(rows []board.Row, inStep int) {
	set := a.opts.Store.Settings()

	var body strings.Builder
	body.WriteString("Target: " + a.graftTargetName() + "\n")
	body.WriteString(plural(len(rows), "repository", "repositories") + " to sync")
	if inStep > 0 {
		body.WriteString(" (" + strconv.Itoa(inStep) + " already in step, skipped)")
	}
	body.WriteString("\n\n")
	body.WriteString(graftPlanSummary(rows))
	body.WriteString("\n\nThis is FREE: tree-sitter only, no API key and no LLM request. " +
		"graft's --deep concept pass is the separate deep sweep, which runs on this " +
		"machine's local model.\n\n" +
		"It writes graft/ inside each checkout and adds that directory to the " +
		"repository's .gitignore — graft's own write, the same one `graft build` " +
		"makes from a terminal.")

	if ok, why := gfy.GraftReady(); !ok {
		body.WriteString("\n\n⚠ " + why + "\nEvery one of these runs is likely to fail.")
	}

	dlg := adw.NewAlertDialog("Sync graft", body.String())
	dlg.SetPreferWideLayout(true)

	extra := gtk.NewBox(gtk.OrientationVertical, 8)
	argv := gfy.Argv("graft-build", a.params(rows[0]))
	cmd := "$ " + gfy.Quote(argv)
	if len(rows) > 1 {
		cmd += "\n  …and " + plural(len(rows)-1, "more like it", "more like it")
	}
	frame := gtk.NewFrame("")
	lbl := monoLabel(cmd)
	lbl.SetMarginTop(8)
	lbl.SetMarginBottom(8)
	lbl.SetMarginStart(8)
	lbl.SetMarginEnd(8)
	frame.SetChild(lbl)
	extra.Append(frame)

	// The same typed-count gate every other batch has. Forty subprocesses
	// walking forty trees is not a bill, but it is not a click to make by
	// accident either.
	var entry *gtk.Entry
	typed := len(rows) > 1 && len(rows) >= set.ConfirmBatchAt
	if typed {
		entry = gtk.NewEntry()
		entry.SetPlaceholderText("type " + strconv.Itoa(len(rows)) + " to confirm")
		extra.Append(entry)
	}
	dlg.SetExtraChild(extra)

	dlg.AddResponse("cancel", "Cancel")
	dlg.AddResponse("sync", "Sync "+plural(len(rows), "repo", "repos"))
	dlg.SetResponseAppearance("sync", adw.ResponseSuggested)
	dlg.SetDefaultResponse("cancel")
	dlg.SetCloseResponse("cancel")

	if typed {
		dlg.SetResponseEnabled("sync", false)
		want := strconv.Itoa(len(rows))
		entry.ConnectChanged(func() {
			dlg.SetResponseEnabled("sync", strings.TrimSpace(entry.Text()) == want)
		})
	}

	queue := append([]board.Row(nil), rows...)
	dlg.ConnectResponse(func(resp string) {
		if resp == "sync" {
			a.submit("graft-build", queue, nil)
		}
	})
	dlg.Present(a.win)
}

// actSyncGraftDeep is the deep sweep: graft's LLM tier over every repository in
// the folder in force, on whatever Heavy work is pinned to.
//
// Its target is wider than the free sweep's by exactly one state. NeedsBuild
// skips StateRaw — a wiring graph in step with the tree — because `graft
// build` has genuinely nothing to do there. That is precisely the repository
// this action exists for: current wiring, no prose tier at all.
func (a *App) actSyncGraftDeep() {
	a.sweepGraftDeep(a.graftTargets(), a.graftTargetName(), "no repositories in this folder")
}

// actQueueGraftDeepAll queues the deep graft index on every repository on
// the board that needs it — every folder, regardless of the folder filter —
// skipping the ones that already have a deep job queued or running.
func (a *App) actQueueGraftDeepAll() {
	var rows []board.Row
	for _, r := range a.allRows() {
		if !r.Excluded {
			rows = append(rows, r)
		}
	}
	a.sweepGraftDeep(rows, "every folder on the board", "no repositories on the board")
}

// sweepGraftDeep is what both deep buttons share: keep the rows whose deep
// tier is missing or stale, drop the ones a deep job is already queued or
// running on, and ask.
func (a *App) sweepGraftDeep(rows []board.Row, target, empty string) {
	if len(rows) == 0 {
		a.toast(empty)
		return
	}

	backend, model, ok, why := a.graftDeepPin()
	if !ok {
		// Not a dialog. Nothing about this one is a choice the person still
		// has: there is no model to run it on, and the sentence says which
		// step is missing.
		a.toast(why)
		return
	}

	var todo []board.Row
	inStep, queued := 0, 0
	live := a.liveGraftDeep()
	for _, r := range rows {
		switch {
		case !r.Graft.NeedsDeep():
			inStep++
		case live[r.Path]:
			queued++
		default:
			todo = append(todo, r)
		}
	}
	if len(todo) == 0 {
		if queued > 0 {
			a.toastf("nothing to queue in %s: %s already current, %s already queued or running",
				target, strconv.Itoa(inStep), strconv.Itoa(queued))
		} else {
			a.toastf("graft's deep tier is already current on all %s in %s",
				plural(inStep, "repo", "repos"), target)
		}
		return
	}
	a.confirmSyncGraftDeep(todo, inStep, queued, target, backend, model)
}

// confirmSyncGraftDeep is the gate. It differs from the free sweep's in the
// two things that are actually different: this one dispatches LLM requests,
// and it says where they go — because "free" is a claim about an endpoint and
// not about this command, a reader is entitled to check it, and since the deep
// pass started following the Heavy work pin the claim is sometimes the
// opposite one.
func (a *App) confirmSyncGraftDeep(rows []board.Row, inStep, queued int, target, backend, model string) {
	set := a.opts.Store.Settings()

	var body strings.Builder
	body.WriteString("Target: " + target + "\n")
	body.WriteString(plural(len(rows), "repository", "repositories") + " to index deeply")
	var parts []string
	if inStep > 0 {
		parts = append(parts, strconv.Itoa(inStep)+" already current")
	}
	if queued > 0 {
		parts = append(parts, strconv.Itoa(queued)+" already queued or running")
	}
	if len(parts) > 0 {
		body.WriteString(" (" + strings.Join(parts, ", ") + ", skipped)")
	}
	body.WriteString("\n\n")
	body.WriteString(graftDeepPlanSummary(rows))
	// Where it runs is Heavy work's answer, so what it costs is too — and the
	// two halves of this paragraph are the two answers, never both.
	local := gfy.IsLocalBackend(backend)
	body.WriteString("\n\nThis runs graft's LLM pass — a concept map and a per-symbol " +
		"summary and crux — on " + model + " via the " + backend + " pin under Heavy work")
	if base := gfy.LocalBaseURL(backend); local && base != "" {
		body.WriteString(", at " + base)
	}
	body.WriteString(".\n")
	if local {
		body.WriteString("No key and no bill: the corpus and every request stay on this " +
			"machine. It is far slower than the free wiring build, and it writes graft/ " +
			"inside each checkout the same way that one does.\n\n" +
			"A partial result is kept rather than discarded (--allow-partial): the " +
			"per-symbol crux needs a model that honors tool_choice, which ollama's " +
			"endpoint does not always pass through, and the concept map is worth " +
			"having on its own. A later run resumes from what is cached.")
	} else {
		// One request per file of every checkout listed above, billed to
		// whoever owns that key. Said plainly and in the same place the free
		// case says the opposite, because this dialog used to promise "no
		// bill" unconditionally and that promise is now a pin away from
		// being false.
		body.WriteString("THIS IS METERED: " + backend + " is not a model on this machine, " +
			"so every file of every repository above is a billed request against your own " +
			"key. It writes graft/ inside each checkout the same way the free wiring " +
			"build does.\n\nA run that fails partway is not thrown away — graft caches " +
			"what it computed and a later run resumes from there.")
	}

	dlg := adw.NewAlertDialog("Deep graft sweep", body.String())
	dlg.SetPreferWideLayout(true)

	extra := gtk.NewBox(gtk.OrientationVertical, 8)
	p := a.params(rows[0])
	p.Backend, p.Model = backend, model
	gfy.GraftDeepParams(&p)
	cmd := "$ " + gfy.Quote(gfy.Argv(gfy.GraftDeepKind, p))
	if len(rows) > 1 {
		cmd += "\n  …and " + plural(len(rows)-1, "more like it", "more like it")
	}
	frame := gtk.NewFrame("")
	lbl := monoLabel(cmd)
	lbl.SetMarginTop(8)
	lbl.SetMarginBottom(8)
	lbl.SetMarginStart(8)
	lbl.SetMarginEnd(8)
	frame.SetChild(lbl)
	extra.Append(frame)

	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, board.Tilde(r.Path))
	}
	sw := gtk.NewScrolledWindow()
	sw.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)
	sw.SetPropagateNaturalHeight(true)
	sw.SetMaxContentHeight(200)
	lbl2 := monoLabel(strings.Join(names, "\n"))
	lbl2.SetMarginTop(8)
	lbl2.SetMarginBottom(8)
	lbl2.SetMarginStart(8)
	lbl2.SetMarginEnd(8)
	sw.SetChild(lbl2)
	extra.Append(sw)

	var entry *gtk.Entry
	typed := len(rows) > 1 && len(rows) >= set.ConfirmBatchAt
	if typed {
		entry = gtk.NewEntry()
		entry.SetPlaceholderText("type " + strconv.Itoa(len(rows)) + " to confirm")
		extra.Append(entry)
	}
	dlg.SetExtraChild(extra)

	dlg.AddResponse("cancel", "Cancel")
	dlg.AddResponse("sync", "Index "+plural(len(rows), "repo", "repos"))
	if local {
		dlg.SetResponseAppearance("sync", adw.ResponseSuggested)
	} else {
		// The same appearance every other metered action gets. A sweep that
		// spends money must not look like the free one it sits next to.
		dlg.SetResponseAppearance("sync", adw.ResponseDestructive)
	}
	dlg.SetDefaultResponse("cancel")
	dlg.SetCloseResponse("cancel")

	if typed {
		dlg.SetResponseEnabled("sync", false)
		want := strconv.Itoa(len(rows))
		entry.ConnectChanged(func() {
			dlg.SetResponseEnabled("sync", strings.TrimSpace(entry.Text()) == want)
		})
	}

	queue := append([]board.Row(nil), rows...)
	mutate := a.graftDeepParams()
	dlg.ConnectResponse(func(resp string) {
		if resp != "sync" {
			return
		}
		// The dedupe above ran when the dialog opened; a typed-count confirm
		// can sit open for a while, and another path may have queued a deep
		// job on some of these since. On a metered pin each duplicate is a
		// full per-file bill, so the queue is filtered again at the click.
		q := withoutLive(queue, a.liveGraftDeep())
		if skipped := len(queue) - len(q); skipped > 0 {
			a.toastf("skipped %s queued since the dialog opened",
				plural(skipped, "repo", "repos"))
		}
		if len(q) > 0 {
			a.submit(gfy.GraftDeepKind, q, mutate)
		}
	})
	dlg.Present(a.win)
}

// withoutLive drops the rows a job is already queued or running on.
func withoutLive(rows []board.Row, live map[string]bool) []board.Row {
	out := make([]board.Row, 0, len(rows))
	for _, r := range rows {
		if !live[r.Path] {
			out = append(out, r)
		}
	}
	return out
}

// graftDeepPlanSummary is graftPlanSummary plus the state the free sweep has
// no name for: a current wiring graph with no concept layer over it.
func graftDeepPlanSummary(rows []board.Row) string {
	var raw int
	for _, r := range rows {
		if r.Graft.State == graftstate.StateRaw {
			raw++
		}
	}
	parts := graftPlanSummary(rows)
	if raw == 0 {
		return parts
	}
	rawPart := plural(raw, "has wiring but no concept layer", "have wiring but no concept layer")
	if parts == "" {
		return rawPart + "."
	}
	return strings.TrimSuffix(parts, ".") + ", " + rawPart + "."
}

// graftPlanSummary says what the sweep is actually about to do, in the terms
// the Graft column already showed: how many have no index at all, how many
// have one the tree has moved under, how many are unreadable.
func graftPlanSummary(rows []board.Row) string {
	var none, stale, broken int
	for _, r := range rows {
		switch r.Graft.State {
		case graftstate.StateNone:
			none++
		case graftstate.StateStale:
			stale++
		case graftstate.StateBroken:
			broken++
		}
	}
	var parts []string
	if none > 0 {
		parts = append(parts, plural(none, "has no index yet", "have no index yet"))
	}
	if stale > 0 {
		parts = append(parts, plural(stale, "has drifted", "have drifted"))
	}
	if broken > 0 {
		parts = append(parts, plural(broken, "is unreadable", "are unreadable"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ") + "."
}
