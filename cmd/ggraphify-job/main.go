// Command ggraphify-job runs one supervised graphify job and streams it to
// stdout.
//
// It is the job runner without the GUI: the same argv builders, the same
// process-group supervision, the same cost policy. Use it to check what the
// board *would* run (-n), to reproduce a failure outside the GUI, or from a
// script that wants ggraphify's confirm discipline without a display.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/discover"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/graphstate"
	"github.com/dns/ggraphify/internal/jobs"
	"github.com/dns/ggraphify/internal/knowledge"
)

func main() { os.Exit(run()) }

// supervisor is the local model server's lifecycle as run() consumes it: take
// a lease per job, and put the server back at exit.
//
// It is an interface, and newSupervisor a var, for exactly one reason: the bug
// this file shipped was teardown that never ran, and the only assertion that
// catches that class is one made from outside, on every terminal status. A
// recorder substituted here proves the defers are reached; nothing else does.
type supervisor interface {
	Acquire() jobs.Lease
	Shutdown()
}

// autoOllama adapts gfy.AutoOllama to that interface — Acquire returns a
// concrete *gfy.OllamaLease, which is already everything jobs.Lease asks for.
type autoOllama struct{ *gfy.AutoOllama }

func (a autoOllama) Acquire() jobs.Lease { return a.AutoOllama.Acquire() }

var newSupervisor = func(enabled func() bool, logf func(string, ...any)) supervisor {
	return autoOllama{&gfy.AutoOllama{
		Enabled: enabled,
		OneShot: true,
		Logf:    logf,
	}}
}

// run is main's body, returning the exit code rather than calling os.Exit.
//
// The split is not style. This tool owns a local model server it may have
// started (-auto-ollama) and a runner holding a live subprocess, and both are
// given back by deferred calls — which os.Exit does not run. Every terminal
// path used to leave through an os.Exit inside the event loop, so the ollama
// the job started stayed resident forever on a machine with nothing to say
// where it came from. One return per outcome, and main's os.Exit is the last
// statement in the program.
func run() int {
	var (
		kind    = flag.String("kind", "", "what to run (see -list)")
		repo    = flag.String("repo", ".", "checkout to run it against")
		list    = flag.Bool("list", false, "list the commands this build knows and exit")
		dry     = flag.Bool("n", false, "print the command line and exit without running it")
		yes     = flag.Bool("y", false, "run a metered (LLM-backed, billed) command without asking")
		backend = flag.String("backend", "", "LLM backend for metered commands (blank: auto-detect from an API key, else opencode, else the local claude-cli)")
		model   = flag.String("model", "", "model override (for -backend opencode-go: an OpenCode Go model id; blank keeps the one registered in ~/.graphify/providers.json)")
		force   = flag.Bool("force", false, "pass --force")
		ask     = flag.String("q", "", "the question/node for query|explain|affected")
		nodeB   = flag.String("to", "", "the second node for `path`")
		outName = flag.String("out-name", "", "directory name graphify's knowledge lives in inside the checkout (default: $GRAPHIFY_OUT_NAME, else graphify-out)")
		outBase = flag.String("out-base", "", "keep the graph under this directory instead, in a subdirectory named after the checkout")
		out     = flag.String("out", "", "this checkout's output directory outright, absolute or relative to it")
		account = flag.String("claude-account", "", "Claude Code configuration directory to run as, for the claude-cli backend and for `install` (blank: $CLAUDE_CONFIG_DIR, else ~/.claude)")
		accts   = flag.Bool("claude-accounts", false, "list the Claude Code logins found on this machine and exit")
		autoOll = flag.Bool("auto-ollama", true, "start this machine's ollama when the job needs it, and stop it again on the way out if we were the ones who started it")
	)
	flag.Parse()

	if *list {
		kinds := make([]string, 0, len(gfy.Known))
		for k := range gfy.Known {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		for _, k := range kinds {
			s := gfy.Known[k]
			fmt.Printf("%-16s %-8s %s\n", k, s.Cost, s.Title)
		}
		return 0
	}
	if *accts {
		for _, a := range gfy.ClaudeAccounts(*account) {
			mark := " "
			if a.Dir == gfy.ClaudeDirFor(*account) {
				mark = "*"
			}
			fmt.Printf("%s %-12s %s\n", mark, a.Name, a.Label())
		}
		return 0
	}
	if *kind == "" {
		fmt.Fprintln(os.Stderr, "ggraphify-job: -kind is required (see -list)")
		return 2
	}
	if _, ok := gfy.Known[*kind]; !ok {
		fmt.Fprintf(os.Stderr, "ggraphify-job: unknown kind %q (see -list)\n", *kind)
		return 2
	}

	abs, err := filepath.Abs(*repo)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ggraphify-job:", err)
		return 1
	}
	// The same resolver the board goes through, so -out/-out-base/-out-name
	// here and the equivalent settings there land on one directory.
	spec := discover.OutSpec{Name: *outName, Base: *outBase, Repo: *out}
	p := gfy.Params{
		Repo:      abs,
		Out:       spec.For(abs),
		Backend:   gfy.EffectiveBackend(*backend),
		Model:     *model,
		Force:     *force,
		ClaudeDir: *account,
		Question:  *ask,
		NodeA:     *ask,
		NodeB:     *nodeB,
	}
	// The same sizing the board applies before it submits: without it a local
	// backend gets graphify's 60_000-token default chunks, which an ollama
	// context slot silently truncates from the front.
	// Only for a kind that talks to a model: sizing is a cold ProbeLocal
	// (~200 ms of HTTP and systemd reads), and an update or export has no
	// chunks to size. Before the -n exit on purpose, so a dry run prints the
	// argv that would really run.
	if gfy.WeightOf(*kind) != gfy.NoLLM {
		gfy.ApplyLocalSizing(&p)
	}
	// graft's deep pass resolves its own backend and model: it runs on a model
	// on this machine or it does not run, so -backend/-model are a preference
	// here rather than the answer, exactly as they are on the board. Refusing
	// with the reason beats emitting an argv with no --base-url in it, which
	// would send the corpus to a vendor on whatever key happens to be exported.
	if *kind == gfy.GraftDeepKind {
		if ok, why := gfy.GraftDeepParams(&p); !ok {
			fmt.Fprintln(os.Stderr, "ggraphify-job:", why)
			return 2
		}
	}
	argv := gfy.Argv(*kind, p)
	if argv == nil {
		fmt.Fprintf(os.Stderr, "ggraphify-job: no command builder for %q\n", *kind)
		return 2
	}

	cost := gfy.CostFor(*kind, p.Backend)
	fmt.Fprintf(os.Stderr, "# %s (%s)\n%s\n", gfy.Title(*kind), cost, gfy.Quote(argv))
	if *dry {
		return 0
	}
	// The same gate the GUI puts on a metered action: this command dispatches
	// LLM requests against the user's own key and costs real money, so it does
	// not run on a typo.
	if cost == gfy.Metered && !*yes {
		if gfy.IsLocalBackend(p.Backend) {
			// Not a bill — a local model spends time, not money. The gate
			// stays, because a local extraction over a large repository is
			// still hours of this machine's CPU and not a thing to start by
			// typo, but it must not claim a charge that will never appear.
			fmt.Fprint(os.Stderr, "\n"+gfy.LocalNotice(p.Backend, p.Model)+
				"Re-run with -y to proceed.\n")
			if ok, why := gfy.LocalReady(p.Backend, p.Model); !ok {
				fmt.Fprintln(os.Stderr, "("+why+")")
			}
			return 3
		}
		if p.Backend == gfy.ClaudeCLIBackend {
			fmt.Fprintf(os.Stderr, "\nThis is a metered command — it dispatches LLM requests through the Claude\n"+
				"Code CLI on this machine, billed to that login's plan. Re-run with -y to proceed.\n")
		} else {
			fmt.Fprintf(os.Stderr, "\nThis is a metered command — it dispatches LLM requests and will be billed\n"+
				"to whichever API key is in this environment. Re-run with -y to proceed.\n")
		}
		if ok, why := gfy.BackendReady(p.Backend); !ok {
			fmt.Fprintln(os.Stderr, "("+why+")")
		}
		return 3
	}

	// The local model server's lifecycle, for the one job this process runs.
	// Defaults rather than the GUI's settings, because this tool deliberately
	// reads no state file — a headless run must behave identically whoever's
	// board last touched which switch.
	//
	// OneShot because there is no next job to wait for: the process exits as
	// soon as this one ends, so a grace period is a timer that can only be
	// cancelled by the exit that follows it. Without it the supervisor logs
	// "stopping ollama in 5m0s unless one arrives" immediately before the
	// stop-at-exit it contradicts.
	auto := newSupervisor(
		func() bool { return *autoOll },
		func(format string, args ...any) { fmt.Fprintf(os.Stderr, "# "+format+"\n", args...) },
	)
	r := jobs.New(jobs.Options{
		// The same pair the board queues behind, with this tool's own
		// -auto-ollama in place of the board's setting: a headless run that
		// spends an hour failing against a server nobody can start is the
		// case for refusing early, not against it.
		Precheck: jobs.Checks(
			jobs.RequireGraph,
			jobs.RequireLocalServer(func() bool { return *autoOll }),
		),
		// The log reaches stdout through the runner's tee, byte for byte as the
		// job writes it. Printing the ring buffer's String() past an offset —
		// what this used to do — assumed an append-only buffer, and the buffer
		// evicts off the front, folds carriage returns and is compacted when
		// the job retires: a log past its cap went silent or printed from the
		// wrong place, and the unprinted tail was lost at retirement.
		Tee: os.Stdout,
		LocalLease: func(j *jobs.Job) jobs.Lease {
			if !needsOllamaLease(j) {
				return nil
			}
			return auto.Acquire()
		},
	})
	defer auto.Shutdown() // after Close: the job must be gone before its server is
	defer r.Close()

	var env gfy.Env
	if spec.Name != "" || spec.Base != "" || spec.Repo != "" {
		env = gfy.Env{"GRAPHIFY_OUT": p.Out}
	}
	job, err := r.SubmitCmd(*kind, abs, gfy.Title(*kind)+" · "+filepath.Base(abs), p, env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ggraphify-job:", err)
		return 1
	}

	// Ctrl-C cancels the job rather than killing this process out from under
	// it, so graphify gets its SIGTERM and its chance to flush graph.json.
	//
	// The watcher selects on its own done channel rather than on a signal
	// context: stop() closes a context's Done too, so a watcher on it woke on
	// every normal exit, printed an interrupt nobody sent and cancelled a job
	// that had already finished. caught is which signal it was, for the exit
	// status — 128 plus the signal number, as a shell reports it.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	var caught atomic.Int32
	done := make(chan struct{})
	defer close(done) // runs before signal.Stop: defers are LIFO
	go func() {
		select {
		case <-done:
			return
		case sig := <-sigs:
			// One signal is a request to cancel; a second is the user
			// insisting. Handing it back to the default action is what lets
			// a second Ctrl-C end this process when the job will not.
			signal.Stop(sigs)
			if s, ok := sig.(syscall.Signal); ok {
				caught.Store(int32(s))
			}
			fmt.Fprintf(os.Stderr, "\n# %s — cancelling the job\n", sig)
			r.Cancel(job.ID)
		}
	}()

	// code survives the loop so the deferred Close/Shutdown/stop all run before
	// main turns it into an exit status. Breaking out rather than returning
	// from inside the switch keeps that single path obvious.
	code := 1
	for ev := range r.Events() {
		// ev.ID, not ev.Job.ID: an output event carries no snapshot, so
		// filtering on the snapshot's ID would discard the whole log stream.
		if ev.ID != job.ID {
			continue
		}
		if !ev.Job.Status.Done() {
			continue
		}
		fmt.Fprintf(os.Stderr, "\n# %s in %s (exit %d)\n",
			ev.Job.Status, ev.Job.Elapsed().Round(time.Millisecond), ev.Job.Exit)
		switch ev.Job.Status {
		case jobs.Succeeded:
			// The graph on disk has just moved, and this process is the only
			// one that knows it: a board in another window will not rescan for
			// up to thirty seconds, and a headless machine has no board at
			// all. Publishing the entry here is what keeps index.json true
			// after a scripted build. See internal/knowledge.
			restampBehind(spec, abs, *kind)
			publishIndex(spec, abs)
			code = 0
		case jobs.Canceled:
			code = 128 + int(syscall.SIGINT)
			if n := caught.Load(); n > 0 {
				code = 128 + int(n)
			}
		default:
			if line := gfy.FirstErrorLine(job.Log.String()); line != "" {
				fmt.Fprintln(os.Stderr, "#", strings.TrimSpace(line))
			}
			code = 1
		}
		break
	}
	return code
}

// restampBehind advances the graph's commit stamp after a headless rescan that
// found nothing to rebuild — the same write the board performs in ackDrift,
// for the same reason.
//
// `graphify update` cannot do it itself: both of its no-change exits leave
// graph.json untouched on purpose, and the comparison behind them drops
// built_at_commit before comparing. So a commit of files graphify had already
// extracted leaves the graph stamped at the old commit and every reader —
// this process's own index entry included — calls it stale for good.
//
// The guards are the board's: a tree with changed files graphify walked and
// did not rebuild from is not a tree this graph answers for, and neither is one
// flagged for re-extraction.
func restampBehind(spec discover.OutSpec, repo, kind string) {
	if !gfy.Rescans(kind) {
		return
	}
	_, sha := discover.HeadOf(repo)
	if sha == "" {
		return
	}
	out := spec.For(repo)
	if graphstate.NeedsUpdateFlag(out) {
		return
	}
	if d := graphstate.DriftOf(repo, out, nil, graphstate.Baseline{}); len(d.Changed) > 0 {
		return
	}
	ok, err := graphstate.Restamp(out, sha)
	switch {
	case err != nil && !errors.Is(err, graphstate.ErrNoStamp) && !errors.Is(err, fs.ErrNotExist):
		fmt.Fprintln(os.Stderr, "# commit stamp:", err)
	case ok:
		fmt.Fprintln(os.Stderr, "# commit stamp advanced to", sha[:7],
			"— the rebuild found nothing to change")
	}
}

// publishIndex records one repository's graph in <out-base>/index.json after a
// build that changed it.
//
// Only a central out-base has an index — a graph that lives inside its own
// checkout needs no lookup table to be found — and a failure to write one is
// reported and then let go: the job itself succeeded, and refusing to report
// that because a derived file could not be updated would be the tail wagging
// the dog.
func publishIndex(spec discover.OutSpec, repo string) {
	base := discover.Expand(strings.TrimSpace(spec.Base))
	if base == "" || !spec.Central() {
		return
	}
	_, sha := discover.HeadOf(repo)
	out := spec.For(repo)
	g, err := graphstate.Read(graphstate.Options{
		Repo: repo, Out: out, Head: sha,
		// The drift walk is the expensive half of a read and the index does
		// not carry drift: what it publishes is where the graph is and what
		// was built into it.
		SkipDrift: true,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "# knowledge index:", err)
		return
	}
	row := board.Row{
		Repo:   discover.Repo{Path: repo, Name: filepath.Base(repo), HeadSHA: sha, Out: out},
		Graph:  g,
		Behind: g.Behind(),
	}
	e, ok := knowledge.FromRow(row, knowledge.Entry{}, false)
	if !ok {
		return
	}
	if err := knowledge.Put(base, repo, e); err != nil {
		fmt.Fprintln(os.Stderr, "# knowledge index:", err)
		return
	}
	fmt.Fprintln(os.Stderr, "# knowledge index updated:", knowledge.Path(base))
}

// needsOllamaLease reports whether a job will talk to this machine's ollama
// and so must hold the lease that auto-starts and stops it. ArgvOllama rather
// than ArgvBackend: a graft deep build names ollama through --base-url, not
// --backend, the same reason RequireLocalServer and the board's leaseOllama
// use it.
func needsOllamaLease(j *jobs.Job) bool {
	return j != nil && j.Local && gfy.ArgvOllama(j.Argv)
}
