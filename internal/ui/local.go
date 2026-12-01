package ui

import (
	"strconv"
	"strings"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/dns/ggraphify/internal/applog"
	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/jobs"
	"github.com/dns/ggraphify/internal/store"
)

// The local-model group: run the metered commands against a model on this
// machine instead of against a vendor API.
//
// It is its own group rather than three more rows in "LLM defaults" because it
// answers a different question. The LLM group asks which backend to use; this
// one asks whether the machine can host one at all — is a server installed, is
// it running, has a model been pulled — and those are facts about hardware and
// disk, not about a preference. Each of the three fails independently, and
// each has a different fix.
//
// It also carries the one piece of good news the rest of the settings page
// cannot give: against a local model the metered commands are not metered.
// They are still slow — the metered lane runs one at a time, and a run is
// bounded by how many requests the server answers at once — but the bill is
// zero, and the slot count is on the server row so that the second of those
// two is a number the user can change rather than a fact they must accept.

func (a *App) settingsLocal() *adw.PreferencesGroup {
	g := adw.NewPreferencesGroup()
	g.SetTitle("Local model")
	g.SetDescription("A model served from this machine — ollama, or any OpenAI-compatible " +
		"server (llama.cpp's llama-server, vLLM, LM Studio) named by " + gfy.OpenAIBaseURLVar + ". " +
		"Extraction against one costs no money and sends nothing off this machine; it is slower " +
		"and weaker than a frontier model, which is the trade. Select it as the backend above, " +
		"or leave the backend on auto-detect and it is what a machine with no API key and no " +
		"Claude Code login falls back to.")

	server := adw.NewActionRow()
	server.SetTitle("ollama")
	server.SetSubtitleLines(0)
	server.SetSubtitle("Checking…")

	// The one-word status, beside the buttons that change it. The row's
	// subtitle already says everything — where the server is, what it serves,
	// how wide its context — but it says it in four lines of prose, and the
	// question asked most often here is the shortest one there is: is it up?
	state := gtk.NewLabel("")
	state.SetVAlign(gtk.AlignCenter)
	server.AddSuffix(state)

	refresh := gtk.NewButtonWithLabel("Refresh")
	refresh.AddCSSClass("flat")
	refresh.SetVAlign(gtk.AlignCenter)
	refresh.SetTooltipText("Re-probe the local server for its model list.")
	refresh.ConnectClicked(func() { a.checkLocalLLM(true) })
	server.AddSuffix(refresh)

	start := gtk.NewButtonWithLabel("Start")
	start.AddCSSClass("suggested-action")
	start.SetVAlign(gtk.AlignCenter)
	start.SetSensitive(false)
	start.SetTooltipText("Start the ollama server — its systemd unit when there is one, " +
		"otherwise a detached `ollama serve`.")
	start.ConnectClicked(func() { a.startOllama() })
	server.AddSuffix(start)

	// Stop is the other half of Start, and it is shown only while there is
	// something to stop. It stays visible-but-insensitive for a server this
	// board did not start, because "you cannot stop this one, and here is
	// why" is the answer to the question the button asks; hiding it would
	// leave somebody looking for a control that exists.
	stop := gtk.NewButtonWithLabel("Stop")
	stop.AddCSSClass("destructive-action")
	stop.SetVAlign(gtk.AlignCenter)
	stop.SetVisible(false)
	stop.ConnectClicked(func() { a.stopOllama() })
	server.AddSuffix(stop)
	g.Add(server)

	// The model row is a combo when the server has models and a plain row when
	// it has none, so it is never a picker with nothing to pick. adw has no
	// way to swap a row's type in place, so both exist and one is hidden.
	models := adw.NewComboRow()
	models.SetTitle("Model on this machine")
	models.SetListFactory(&wideTextFactory(nil).ListItemFactory)
	models.SetFactory(&valueFactory().ListItemFactory)
	models.SetSubtitleLines(0)
	models.SetVisible(false)
	models.NotifyProperty("selected", func() {
		if a.localFilling || a.localModelNames == nil {
			return
		}
		i := int(models.Selected())
		if i < 0 || i >= len(a.localModelNames) {
			return
		}
		s := a.opts.Store.Settings()
		if s.Model == a.localModelNames[i] {
			return
		}
		s.Model = a.localModelNames[i]
		a.opts.Store.SetSettings(s)
		a.toastf("model set to %s", s.Model)
		a.checkBackend()
	})
	g.Add(models)

	pull := adw.NewActionRow()
	pull.SetTitle("No model pulled")
	pull.SetSubtitleLines(0)
	pull.SetVisible(false)

	copyBtn := gtk.NewButtonWithLabel("Copy command")
	copyBtn.AddCSSClass("flat")
	copyBtn.SetVAlign(gtk.AlignCenter)
	copyBtn.SetTooltipText("A pull is gigabytes over your network; the board hands you the " +
		"command rather than starting a download it could not show progress for.")
	copyBtn.ConnectClicked(func() {
		cmd := gfy.PullOllamaCommand(a.opts.Store.Settings().Model)
		a.win.Clipboard().SetText(cmd)
		a.toastf("copied: %s", cmd)
	})
	pull.AddSuffix(copyBtn)
	g.Add(pull)

	// The OpenAI-compatible row is informational only: whether OPENAI_BASE_URL
	// points at a local server is a property of the environment the board was
	// launched in, and the overlay editor below is where it is changed.
	compat := adw.NewActionRow()
	compat.SetTitle("OpenAI-compatible server")
	compat.SetSubtitleLines(0)
	g.Add(compat)

	// The lifecycle rows. They sit at the bottom of this group, below the
	// facts about the machine, because they are the one thing here that is a
	// preference rather than a property of the hardware.
	set := a.opts.Store.Settings()

	auto := adw.NewSwitchRow()
	auto.SetTitle("Start and stop the server automatically")
	auto.SetSubtitleLines(0)
	auto.SetSubtitle(escapeMarkup("On: the board starts ollama when a job needs it and stops " +
		"it again once no job does, so a model's weights are not resident between sweeps. It " +
		"only ever stops a server it started itself — an ollama that was already running when " +
		"the first job asked for one is left alone, including when the board quits."))
	auto.SetActive(set.AutoOllama())
	auto.NotifyProperty("active", func() {
		s := a.opts.Store.Settings()
		// Stored inverted: see store.Settings.NoAutoOllama. The switch shows
		// the positive, the file records the departure from the default.
		s.NoAutoOllama = !auto.Active()
		a.opts.Store.SetSettings(s)
		if s.AutoOllama() {
			a.toast("the board will start and stop ollama as jobs need it")
		} else {
			a.toast("ollama is yours to start and stop now")
		}
		a.updateLocalIdleRow()
	})
	g.Add(auto)

	idle := adw.NewSpinRow(gtk.NewAdjustment(set.OllamaIdle().Seconds(), 10, 3600, 10, 60, 0), 10, 0)
	idle.SetTitle("Stop after idle (seconds)")
	idle.SetSubtitleLines(0)
	idle.NotifyProperty("value", func() {
		s := a.opts.Store.Settings()
		s.OllamaIdleStop = int(idle.Value())
		a.opts.Store.SetSettings(s)
		a.updateLocalIdleRow()
	})
	g.Add(idle)

	a.localGroup = g
	a.localIdleRow = idle
	a.updateLocalIdleRow()
	a.localServerRow = server
	a.localStateLbl = state
	a.localStartBtn = start
	a.localStopBtn = stop
	a.localModelsRow = models
	a.localPullRow = pull
	a.localCompatRow = compat

	a.checkLocalLLM(false)
	return g
}

// warmLocalProbe fills gfy.ProbeLocal's cache for both local endpoints, once,
// at startup and off the main thread. Only a COLD probe blocks — a stale one
// is handed back and refreshed behind the caller — and several readers ask on
// the GTK thread: the Settings dialog's auto-fix and local-lane subtitles,
// which are built when it first opens, and the diagnostics' auto-fix line.
// With nothing else having probed ollama yet (auto-fix off, or a ready
// backend), the first Settings open paid ~200 ms of HTTP and systemctl.
func warmLocalProbe() {
	gfy.ProbeLocal(gfy.OllamaBackend)
	gfy.ProbeLocal(gfy.OpenAIBackend)
}

// checkLocalLLM probes both local endpoints off the main thread — each is one
// HTTP request with a two-second timeout, which is two seconds too many to
// spend on the thread that draws — and folds the answer back in.
func (a *App) checkLocalLLM(announce bool) {
	if a.localGroup == nil {
		return
	}
	model := a.opts.Store.Settings().Model
	go func() {
		if announce {
			gfy.InvalidateLocalProbe()
		}
		ollama := gfy.ProbeLocal(gfy.OllamaBackend)
		compat := gfy.ProbeLocal(gfy.OpenAIBackend)
		idle(func() {
			a.fillLocalLLM(ollama, compat, model)
			if announce {
				ok, why := gfy.LocalReady(gfy.OllamaBackend, model)
				applog.Infof("probed local model server: %s", why)
				if ok {
					a.toastf("%s — %d model(s)", ollama.BaseURL, len(ollama.Models))
				} else {
					a.toast(why)
				}
			}
		})
	}()
}

// ollamaState answers the shortest question the local group is asked — is the
// server up? — as a word and the state class that colours it.
//
// Three answers, not two, because "nothing is answering" splits into a server
// that could be started from here and one that is not on the machine at all,
// and those have different next actions. A stopped-but-installed server is
// warning-coloured rather than error-coloured: it is not broken, it is off,
// and the Start button beside the word is the whole fix.
func ollamaState(reach, installed bool) (word, class string) {
	switch {
	case reach:
		return "Running", "st-fresh"
	case installed:
		return "Stopped", "st-stale"
	default:
		return "Not installed", "st-none"
	}
}

// ollamaStopButton decides what the Stop button does about a server that is
// up. It is separate from the fill so the ownership rule — the board only
// stops what it started — is testable without a GTK main loop.
func ollamaStopButton(reach, ours bool) (visible, sensitive bool, tip string) {
	if !reach {
		return false, false, ""
	}
	if !ours {
		return true, false, "This ollama was not started by the board, so it is not the " +
			"board's to stop. Stop it the way you started it."
	}
	return true, true, "Stop the ollama server this board started, freeing the memory its " +
		"loaded models hold."
}

// setStateClass gives a label exactly one of the state classes, so a second
// fill does not leave the previous colour behind it.
func setStateClass(l *gtk.Label, class string) {
	for _, c := range []string{"st-fresh", "st-stale", "st-broken", "st-running", "st-none"} {
		l.RemoveCSSClass(c)
	}
	l.AddCSSClass(class)
}

// fillLocalLLM renders one probe into the four rows. Main thread.
func (a *App) fillLocalLLM(ollama, compat gfy.LocalProbe, model string) {
	if a.localGroup == nil {
		return
	}

	// ollama: installed / running / serving what.
	bin := gfy.Ollama()

	word, class := ollamaState(ollama.Reach, bin != "")
	a.localStateLbl.SetText(word)
	setStateClass(a.localStateLbl, class)

	vis, sens, tip := ollamaStopButton(ollama.Reach, gfy.StartedOllama())
	a.localStopBtn.SetVisible(vis)
	a.localStopBtn.SetSensitive(sens)
	a.localStopBtn.SetTooltipText(tip)

	switch {
	case ollama.Reach:
		sub := "Running at " + ollama.BaseURL + " — " +
			plural(len(ollama.Models), "model", "models") + " served"
		if bin != "" {
			sub += ", binary at " + bin
		}
		sub += ". Requests are free and never leave this machine."
		// The context slot, whenever a model is loaded and it could be
		// measured. It belongs on this row rather than in a tooltip because it
		// is the one property of a local server that decides whether an
		// extraction produces a graph or produces prose.
		if ollama.Ctx > 0 {
			sub += " Serving " + ollama.CtxModel + " in a " + strconv.Itoa(ollama.Ctx) +
				"-token context"
			if ollama.CtxMax > 0 {
				sub += " of a possible " + strconv.Itoa(ollama.CtxMax)
			}
			sub += "."
		}
		// And how many of those requests it takes at once, which is the
		// difference between an extraction that uses this machine and one that
		// uses a corner of it. It sits next to the context slot because the
		// two are one setting in practice: ollama divides the configured
		// context across the slots.
		if ollama.Slots > 0 {
			sub += " Answering " + plural(ollama.Slots, "request", "requests") +
				" at a time (" + ollama.SlotsWhy + ")"
			if n := gfy.LocalConcurrency(gfy.OllamaBackend); n > 1 {
				sub += ", so the board sends " + strconv.Itoa(n) + " chunks at once"
			}
			sub += "."
		}
		if adv := ollama.ContextAdvice(); adv != "" {
			sub += " ⚠ " + adv
		}
		if adv := ollama.ThroughputAdvice(); adv != "" {
			sub += " ⚡ " + adv
		}
		a.localServerRow.SetSubtitle(escapeMarkup(sub))
		a.localStartBtn.SetVisible(false)
	case bin != "":
		a.localServerRow.SetSubtitle(escapeMarkup("Installed at " + bin +
			", but nothing is answering at " + ollama.BaseURL + " (" + ollama.Err + ")."))
		a.localStartBtn.SetVisible(true)
		a.localStartBtn.SetSensitive(true)
	default:
		a.localServerRow.SetSubtitle(escapeMarkup("Not installed on this machine, and nothing " +
			"is answering at " + ollama.BaseURL + ". Install it from https://ollama.com/download, " +
			"or set " + gfy.OllamaHostVar + " in the overlay below to a server elsewhere."))
		a.localStartBtn.SetVisible(false)
	}

	// The model picker, and the pull hint that replaces it when there is
	// nothing to pick.
	a.localModelNames = append([]string(nil), ollama.Models...)
	if len(ollama.Models) > 0 {
		a.localFilling = true
		a.localModelsRow.SetModel(gtk.NewStringList(ollama.Models))
		want := gfy.LocalModel(gfy.OllamaBackend, model)
		for i, m := range ollama.Models {
			if m == want || strings.TrimSuffix(m, ":latest") == want {
				a.localModelsRow.SetSelected(uint(i))
				break
			}
		}
		a.localFilling = false
		sub := "Sets the Model field above. "
		if want != "" && !ollama.Has(want) {
			sub += "The board is currently set to " + want + ", which this server does not have."
		} else {
			sub += "These are the models this server can serve right now."
		}
		a.localModelsRow.SetSubtitle(escapeMarkup(sub))
		a.localModelsRow.SetVisible(true)
		a.localPullRow.SetVisible(false)
	} else {
		a.localModelsRow.SetVisible(false)
		if ollama.Reach || bin != "" {
			want := gfy.LocalModel(gfy.OllamaBackend, model)
			a.localPullRow.SetSubtitle(escapeMarkup("Nothing to run yet. " +
				gfy.PullOllamaCommand(want) + " fetches graphify's default coding model " +
				"(a few gigabytes); the board copies the command rather than downloading for you."))
			a.localPullRow.SetVisible(true)
		} else {
			a.localPullRow.SetVisible(false)
		}
	}

	// The OpenAI-compatible half.
	switch {
	case compat.Reach:
		a.localCompatRow.SetSubtitle(escapeMarkup(gfy.OpenAIBaseURLVar + " points at " +
			compat.BaseURL + ", which is answering with " + plural(len(compat.Models), "model", "models") +
			". The openai backend is therefore local here: free, and billed to nobody."))
	case compat.BaseURL != "":
		a.localCompatRow.SetSubtitle(escapeMarkup(gfy.OpenAIBaseURLVar + " points at " +
			compat.BaseURL + ", but nothing is answering there (" + compat.Err + ")."))
	default:
		a.localCompatRow.SetSubtitle(escapeMarkup("Unset, so the openai backend is the OpenAI API " +
			"and is billed. Set " + gfy.OpenAIBaseURLVar + " in the overlay below to a loopback " +
			"address — llama-server's http://127.0.0.1:8080/v1, LM Studio's " +
			"http://127.0.0.1:1234/v1 — to point it at a model here instead."))
	}
}

// updateLocalIdleRow keeps the grace-period row's subtitle and sensitivity in
// step with the switch above it. A number nobody will act on is worse than no
// number, so the row goes insensitive when the lifecycle is switched off.
func (a *App) updateLocalIdleRow() {
	if a.localIdleRow == nil {
		return
	}
	set := a.opts.Store.Settings()
	a.localIdleRow.SetSensitive(set.AutoOllama())
	sub := "How long a server the board started stays up after the last job that " +
		"used it finished. Default " + strconv.Itoa(int(store.DefaultOllamaIdleStop.Seconds())) +
		": a sweep is a run of short jobs with gaps between them, and every gap shorter " +
		"than this costs nothing, where stopping too eagerly is paid twice — a cold start " +
		"and the weights read from disk again."
	if !set.AutoOllama() {
		sub += " The lifecycle is switched off, so nothing is stopped on a timer."
	} else if n := a.ollama.Leases(); n > 0 {
		sub += " Right now " + plural(n, "job", "jobs") + " holding the server up."
	}
	a.localIdleRow.SetSubtitle(escapeMarkup(sub))
}

// leaseOllama is the runner's LocalLease hook: it decides whether a job about
// to start needs this machine's ollama, and if so keeps the server up for as
// long as that job runs.
//
// Two conditions, and the second is the one that is easy to miss. j.Local is
// true for ANY local backend, which includes the openai backend repointed at
// a loopback llama-server, vLLM or LM Studio — servers this board did not
// start, cannot start, and has no business stopping. So the argv is asked
// which backend it was actually built for, and only ollama is managed.
//
// The argv rather than the settings, because a job's backend was fixed when
// it was submitted: a queued job restored from the previous session, or one
// submitted before somebody changed the backend, must be leased against the
// server IT will talk to and not against the current preference.
func (a *App) leaseOllama(j *jobs.Job) jobs.Lease {
	if j == nil || !j.Local {
		return nil
	}
	// ArgvOllama rather than ArgvBackend: a graft deep build names the same
	// server with --base-url and has no --backend at all, and the two queue
	// for the same slots.
	if !gfy.ArgvOllama(j.Argv) {
		return nil
	}
	return a.ollama.Acquire()
}

// startOllama runs the start off the main thread: it waits for the port to
// answer, which is up to ten seconds of a cold start.
func (a *App) startOllama() {
	a.localStartBtn.SetSensitive(false)
	go func() {
		how, err := gfy.StartOllama()
		idle(func() {
			// A system-wide unit is not a failure, it is a command the board
			// is not allowed to run. Put it on the clipboard rather than
			// reporting an error the user can do nothing with.
			if gfy.NeedsRoot(err) {
				applog.Infof("ollama is owned by a system unit; offering %q", gfy.SudoStartOllama)
				a.win.Clipboard().SetText(gfy.SudoStartOllama)
				a.toastf("needs root — copied: %s", gfy.SudoStartOllama)
				a.localStartBtn.SetSensitive(true)
				return
			}
			if err != nil {
				applog.Errorf("start ollama (%s): %v", how, err)
				a.toastf("could not start ollama: %v", err)
				a.localStartBtn.SetSensitive(true)
				return
			}
			// A server somebody asked for by hand outlives the lifecycle's
			// idle timer and the board itself: the click was for a running
			// ollama, not for one that disappears when a timer nobody saw
			// runs down. Stopping it again is a manual act too.
			gfy.PinOllama()
			applog.Infof("started ollama via %s", how)
			a.toastf("ollama started (%s)", how)
			a.checkLocalLLM(false)
		})
	}()
}

// stopOllama is Start's mirror. It runs off the main thread for the same
// reason: the systemctl route waits for the unit to actually go down.
//
// errNotOurs is not reported as a failure, because it is not one — it is the
// ownership rule answering, and the button that produced it was already
// insensitive for exactly that case, so reaching here at all means the server
// changed hands between the last probe and the click.
func (a *App) stopOllama() {
	a.localStopBtn.SetSensitive(false)
	go func() {
		how, err := gfy.StopOllama()
		idle(func() {
			switch {
			case gfy.NotOurs(err):
				applog.Infof("not stopping ollama: %v", err)
				a.toast("that ollama was not started by the board, so it is not ours to stop")
			case err != nil:
				applog.Errorf("stop ollama (%s): %v", how, err)
				a.toastf("could not stop ollama: %v", err)
			default:
				applog.Infof("stopped ollama via %s", how)
				a.toastf("ollama stopped (%s)", how)
			}
			// Either way the truth about the port is now stale: re-probe, and
			// let the fill decide what the buttons and the word should say.
			a.checkLocalLLM(false)
		})
	}()
}

// The local extraction sweep: force a full LLM extraction, against the model on
// this machine, on every repository currently listed on the board.
//
// It exists because the local backend changes what a fan-out over a hundred
// checkouts *means*. Against an API key this is the single most expensive
// thing this application can do, and no button should make it one click.
// Against a local model it costs nothing but time, so the sweep that was never
// safe to offer becomes the one worth having — one overnight pass that leaves
// every row on the board fully extracted.
//
// It is the blunt instrument, and it is blunt in both directions on purpose:
// `--force` is passed, and NO row is skipped for already being healthy. A
// graph that is fresh, labelled and reported is re-extracted from scratch
// along with the ones that were never built. That is hours of CPU spent
// rebuilding what was already correct, and it is only defensible because the
// local backend charges nothing for it. The free Fix sweep (Ctrl+H) plans the
// minimum command each row actually needs and remains the right first choice;
// this one is for "redo everything, I do not care what it costs in time".
//
// What bounds it is the board's own listing. It takes visibleRows — what the
// folder filter, the state filter and the search box currently admit, in sort
// order — and not every checkout on the machine. That is what makes a sweep
// this heavy usable at all: narrow the board to one folder and the sweep is
// that folder, with the count in the confirm to prove it. With no filter set
// the listing IS the whole board, so "everything" remains one Esc away.
//
// Two exclusions survive, and both are the user's own instruction rather than
// a judgement about state:
//
//   - rows flagged to stay out of batch actions (⊘), which means exactly this;
//   - rows with a job already in flight, because the runner serializes
//     mutating commands per repository and a second extract would only queue
//     an hours-long job to redo what is already running.
//
// Three things keep it honest:
//
//   - Readiness is checked before anything is queued. A hundred jobs each
//     failing against a stopped server is a log nobody can read.
//   - It pins the backend to the local one explicitly rather than relying on
//     auto-detect, so an exported API key cannot turn a sweep the user asked
//     to run locally into a bill. The pinned name is in the argv the confirm
//     dialog prints.
//   - It goes through the ordinary confirm, which at this batch size means the
//     typed-count gate as well.
func (a *App) actExtractLocalAll() {
	backend := gfy.OllamaBackend
	model := a.opts.Store.Settings().Model

	// Refuse before queueing rather than after. A hundred jobs that each fail
	// on a server that is not running is a log nobody can read and a board
	// full of red rows, when the answer was one sentence.
	if ok, why := gfy.LocalReady(backend, model); !ok {
		a.toast(why)
		applog.Errorf("local sweep refused: %s", why)
		return
	}

	listed := a.visibleRows()
	if len(listed) == 0 {
		a.toast("nothing is listed — clear the filter first")
		return
	}

	var rows []board.Row
	var running, excluded int
	for _, r := range listed {
		// One read of the job table per row: jobFor takes the lock, and asking
		// it twice in one switch would both cost double and let the answer
		// change between the two arms.
		job := a.jobFor(r.Path)
		switch {
		case r.Excluded:
			excluded++
		case job != nil && !job.Status.Done():
			running++
		default:
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		a.toastf("nothing to extract in %s: %d running, %d kept out of batches",
			a.sweepScopeName(), running, excluded)
		return
	}

	applog.Infof("local sweep over %s: forced extract on %d of %d listed repositories (%d running, %d excluded) — backend %s, model %s",
		a.sweepScopeName(), len(rows), len(listed), running, excluded, backend, gfy.LocalModel(backend, model))
	// Worth one line in the log at the top of a sweep that will run for hours:
	// a stock 4096-token slot is why every chunk of the last one came back as
	// prose, and the number the board is about to cap chunks at is the reason
	// this one will not. The cap bounds a chunk the packer builds and not a
	// file it cannot split, so on a narrow slot the advice below is a warning
	// about files that will go missing, not about speed.
	if p := gfy.ProbeLocal(backend); p.Ctx > 0 {
		applog.Infof("local sweep chunk budget: %d-token context slot on %s, --token-budget %d",
			p.Ctx, p.CtxModel, gfy.LocalTokenBudget(backend))
		if adv := p.ContextAdvice(); adv != "" {
			applog.Infof("local sweep: %s", adv)
			a.toast("narrow context slot — files larger than the chunk cap will be dropped; see the log")
		}
	}

	a.run("extract", rows, func(p *gfy.Params) {
		p.Backend = backend
		if model != "" {
			p.Model = model
		}
		// Force, because this sweep rebuilds graphs that already exist as well
		// as building the ones that do not. Without it graphify declines to
		// overwrite a graph.json whose rebuild came out smaller.
		p.Force = true
	})
}

// sweepScopeName says what the sweep is currently bounded to, for the log and
// the toasts. The folder filter is the one people set deliberately and the one
// they forget, so it is named; a search or state filter narrowing the listing
// further is reported as "the current listing" rather than quoted back, since
// the confirm dialog lists the repositories by name anyway.
func (a *App) sweepScopeName() string {
	if a.groupID == "" {
		return "the whole board"
	}
	return board.Tilde(a.groupID)
}
