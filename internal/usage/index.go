package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dns/ggraphify/internal/fsutil"
)

// Version is the rollup file's schema version. A file written by a newer
// board is discarded rather than half-read: the whole thing can be rebuilt
// from the transcripts in one pass, so there is nothing to salvage.
const Version = 3

// Retain is how much history the rollup keeps. Three months is long enough to
// see a habit form and short enough that the file stays a few hundred
// kilobytes on a machine with a hundred repositories.
const Retain = 90 * 24 * time.Hour

// oldAge and oldRestat: a transcript whose last write is older than oldAge is
// re-statted only every oldRestat (see Update). Accepting up to a minute of lag
// for a resumed old session saves ~3k stats per tick.
const (
	oldAge    = 24 * time.Hour
	oldRestat = 60 * time.Second
)

// MaxRecent bounds the tail of individual events kept for the activity list.
const MaxRecent = 400

// Index is the rollup: per-day, per-repository counters, plus the bookkeeping
// that makes the next scan incremental.
//
// It is safe for concurrent use. The board updates it on a worker goroutine
// and renders from the main thread on the same tick.
type Index struct {
	mu sync.RWMutex

	Ver        int                     `json:"version"`
	Files      map[string]FileState    `json:"files"`
	GraftFiles map[string]SessionState `json:"graft_files"`
	Days       map[string]*Day         `json:"days"`
	// Pending is the calls whose result has not been read yet, by tool_use
	// id. It is persisted because a call and its answer are routinely written
	// to the transcript in different scans — see failure.go.
	Pending map[string]pendingCall `json:"pending"`
	// Owners maps a session id to the account whose transcript carried it,
	// so graft's own counter files — which do not name an account — can be
	// attributed to the login that paid for them.
	Owners map[string]string `json:"owners"`
	// Sessions is the per-session rollup, by session id — see session.go. It
	// is keyed globally rather than under a day because a sitting spans
	// midnight and splitting one in half would make every derived share wrong
	// on both sides of it.
	Sessions  map[string]*SessionRoll `json:"sessions"`
	Recent    []Event                 `json:"recent"`
	UpdatedAt time.Time               `json:"updated_at"`
	// Scanned is how many transcripts the last update actually opened, as
	// opposed to skipped on a stat. It is shown in the UI because "this
	// number did not move" and "nothing was read" are different answers.
	Scanned int `json:"-"`

	// scan is the state that only Update touches, behind its own mutex so two
	// updates never share it: directory listings cached by mtime, and buffers
	// reused from one tick to the next. None of it is persisted.
	scan scanCache

	// gen counts updates that changed anything Save would write; savedGen and
	// savedPath are what the file on disk was last written from. Together they
	// let Save skip rewriting a rollup that has not moved — UpdatedAt aside,
	// which is a clock reading and not a change.
	gen       uint64
	savedGen  uint64
	savedPath string

	// ownersSwept is set once prune has swept Owners against a full live
	// set. After that the sweep reruns only when a Day or Session was
	// deleted — the only way an owner can lose its last reference — instead
	// of rebuilding a set over every session on every 2 s tick.
	ownersSwept bool
	// cutKey is DayKey of the last prune's since, and cutYD that day's
	// year*1000+yearday: the key is a Format, and the window's start moves
	// once a day, not once a tick.
	cutKey string
	cutYD  int
}

// scanCache is Update's private working state. See Index.scan.
type scanCache struct {
	mu       sync.Mutex
	accounts map[string]*acctListing
	sessDirs map[string]*dirStamp
	paths    []string
	spareF   map[string]FileState
	keepG    []keptState
	present  map[string]struct{}
	listed   []string
	st       syscall.Stat_t // statFile's reused buffer
	// oldStatAt is when Update last statted the transcripts older than
	// oldAge; until oldRestat has passed it carries them over unstatted.
	oldStatAt time.Time
}

// keptState is one graft session file whose state changed this tick.
type keptState struct {
	path string
	st   SessionState
}

// Day is one calendar day's usage, by repository.
type Day struct {
	Repos map[string]*RepoDay `json:"repos"`
}

// RepoDay is what happened in one repository on one day.
type RepoDay struct {
	// Counts is keyed by tool/kind/verb — see counterKey.
	Counts   map[string]int `json:"counts"`
	Accounts map[string]int `json:"accounts"`
	Sessions []string       `json:"sessions"`
	// Fails is the subset of those calls that came back unusable, keyed by
	// tool/reason/verb — see failKey. It is a separate map rather than a
	// variant of Counts because a failure is learnt AFTER the call it belongs
	// to has already been counted: the result arrives in a later line, often
	// in a later scan, and a total that had to be moved between buckets at
	// that point could not be folded incrementally at all.
	Fails map[string]int `json:"fails,omitempty"`

	// The graft counter half. These come from graft's own per-session files
	// and are never derived from transcripts, so they are not double counted.
	GraftReads   int   `json:"graft_reads"`
	SourceReads  int   `json:"source_reads"`
	Nudges       int   `json:"nudges"`
	SavedTokens  int64 `json:"saved_tokens"`
	CostMicros   int64 `json:"cost_micros"`
	BilledTokens int64 `json:"billed_tokens"`
}

// Options configures one update.
type Options struct {
	// Accounts are the Claude Code configuration directories to read.
	Accounts []Account
	// Repos are the checkouts whose graft session counters to read. The board
	// passes every row it has; a repository with no graft directory costs one
	// failed ReadDir.
	Repos []string
	// Since bounds how far back events are recorded. Zero means Retain before
	// Now. Transcripts are still read past it — the offset has to advance —
	// but nothing older is counted.
	Since time.Time
	// Now is the clock, for tests. Zero means time.Now.
	Now time.Time
}

// New returns an empty index.
func New() *Index {
	return &Index{
		Ver:        Version,
		Files:      map[string]FileState{},
		GraftFiles: map[string]SessionState{},
		Days:       map[string]*Day{},
		Owners:     map[string]string{},
		Sessions:   map[string]*SessionRoll{},
		Pending:    map[string]pendingCall{},
	}
}

// Load reads a rollup from disk. A missing, unreadable or differently
// versioned file yields an empty index and no error: this is a derived cache,
// and the only cost of losing it is one slow scan.
//
// An OLDER file is discarded as well as a newer one, which is the one place
// this package pays for a schema change. A v1 rollup carries the offsets that
// say every transcript has already been read, and no failures at all — so
// keeping it would leave every repository looking like it had never had a call
// come back empty until the next time an agent happened to use it. One cold
// pass over the corpus is the cheaper wrong answer to avoid.
func Load(path string) *Index {
	x := New()
	b, err := os.ReadFile(path)
	if err != nil {
		return x
	}
	var in Index
	if err := json.Unmarshal(b, &in); err != nil || in.Ver != Version {
		return x
	}
	if in.Files != nil {
		x.Files = in.Files
	}
	if in.GraftFiles != nil {
		x.GraftFiles = in.GraftFiles
	}
	if in.Days != nil {
		x.Days = in.Days
	}
	if in.Owners != nil {
		x.Owners = in.Owners
	}
	if in.Sessions != nil {
		x.Sessions = in.Sessions
	}
	if in.Pending != nil {
		x.Pending = in.Pending
	}
	x.Recent = in.Recent
	x.UpdatedAt = in.UpdatedAt
	// What is in memory is what is on disk, so the first Save before anything
	// changes has nothing to write.
	x.savedPath = path
	return x
}

// DefaultPath is the rollup's place beside the rest of the sidecar state.
func DefaultPath(dir string) string { return filepath.Join(dir, "usage.json") }

// saveBufs holds the encode buffer between saves. The rollup runs to a couple
// of megabytes; marshalling it into a fresh slice every five minutes was the
// largest single allocation the board made while idle.
var saveBufs = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// Save writes the rollup atomically. It writes nothing when the rollup has
// not changed since it was last saved to — or loaded from — the same path and
// that file is still there.
func (x *Index) Save(path string) error {
	x.mu.RLock()
	clean := x.savedPath == path && x.savedGen == x.gen
	x.mu.RUnlock()
	if clean {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
	}

	buf := saveBufs.Get().(*bytes.Buffer)
	buf.Reset()
	defer saveBufs.Put(buf)
	x.mu.RLock()
	gen := x.gen
	err := json.NewEncoder(buf).Encode(x.alias())
	x.mu.RUnlock()
	if err != nil {
		return err
	}
	// Encode terminates the value with a newline Marshal never wrote; drop it
	// so the file is byte-for-byte what it always was.
	buf.Truncate(buf.Len() - 1)
	// Same directory and the same reasoning as the state file beside it: this
	// is per-user state, and it records which repositories on this machine the
	// user works on.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(path, buf.Bytes(), 0o600); err != nil {
		return err
	}
	x.mu.Lock()
	if gen >= x.savedGen || x.savedPath != path {
		x.savedGen, x.savedPath = gen, path
	}
	x.mu.Unlock()
	return nil
}

// indexJSON is the on-disk shape of the rollup.
type indexJSON struct {
	Ver        int                     `json:"version"`
	Files      map[string]FileState    `json:"files"`
	GraftFiles map[string]SessionState `json:"graft_files"`
	Days       map[string]*Day         `json:"days"`
	Owners     map[string]string       `json:"owners"`
	Sessions   map[string]*SessionRoll `json:"sessions"`
	Pending    map[string]pendingCall  `json:"pending"`
	Recent     []Event                 `json:"recent"`
	UpdatedAt  time.Time               `json:"updated_at"`
}

// alias is the rollup in its on-disk shape. Caller holds a lock.
func (x *Index) alias() indexJSON {
	return indexJSON{
		Ver: Version, Files: x.Files, GraftFiles: x.GraftFiles,
		Days: x.Days, Owners: x.Owners, Sessions: x.Sessions,
		Pending: x.Pending, Recent: x.Recent, UpdatedAt: x.UpdatedAt,
	}
}

// MarshalJSON serialises the rollup in its on-disk shape. Save does not go
// through it; callers that do are responsible for holding the read lock.
func (x *Index) MarshalJSON() ([]byte, error) {
	return json.Marshal(x.alias())
}

// Update folds everything that has happened since the last update into the
// rollup. It is the expensive call and belongs off the main thread; ctx
// cancels it between lines, leaving the offsets consistent with what was
// actually counted.
func (x *Index) Update(ctx context.Context, opts Options) error {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	since := opts.Since
	if since.IsZero() {
		since = now.Add(-Retain)
	}
	// stale is the age past which a file cannot hold anything this update
	// would count: its newest line is older than both the window and the
	// retention period. Such a file is neither read nor remembered — see prune.
	stale := since
	if r := now.Add(-Retain); r.Before(stale) {
		stale = r
	}

	sc := &x.scan
	sc.mu.Lock()
	defer sc.mu.Unlock()

	// Only Update writes Files and GraftFiles, and sc.mu makes it the only
	// one running, so both are read here without a copy: readers elsewhere
	// hold the read lock, and every write below happens under the write lock.
	x.mu.Lock()
	files := x.Files
	graftFiles := x.GraftFiles
	prevPending := len(x.Pending)
	// The calls still waiting on a result, carried over from the last scan.
	// Anything older than the TTL is dropped here rather than re-persisted: a
	// session that was interrupted mid-call never produces the answer.
	pend := newPendingSet(x.Pending, now.Add(-pendingTTL))
	x.mu.Unlock()

	// nextF is built into the map the previous update replaced, so the
	// per-tick cost of "which transcripts exist" is a clear, not a new map.
	nextF := sc.spareF
	if nextF == nil {
		nextF = make(map[string]FileState, len(files))
	}
	clear(nextF)
	sc.keepG = sc.keepG[:0]
	sc.listed = sc.listed[:0]
	if sc.present == nil {
		sc.present = map[string]struct{}{}
	}
	clear(sc.present)

	var (
		events  []Event
		fails   []failure
		deltas  []delta
		scans   []sessionScan
		scanned int
		emitE   = func(e Event) { events = append(events, e); pend.add(e, now) }
		emitD   = func(d delta) { deltas = append(deltas, d) }
		// Only a state that moved is recorded; an unchanged one is already
		// in GraftFiles and writing it back would be a no-op.
		keepSess = func(p string, s SessionState) {
			sc.present[p] = struct{}{}
			if old, ok := graftFiles[p]; !ok || old != s {
				sc.keepG = append(sc.keepG, keptState{p, s})
			}
		}
		// A result resolves the call it answers: a failing one is recorded,
		// a successful one simply stops being waited on.
		emitR = func(id string, f Fail) {
			e, ok := pend.take(id)
			if !ok {
				return
			}
			if f != FailNone {
				fails = append(fails, failure{Event: e, Reason: f})
			}
		}
	)

	sc.paths = sc.paths[:0]
	staleNS := stale.UnixNano()
	// A transcript untouched for a day is a finished session, and re-statting
	// all ~3k of them every 2 s tick to learn that was most of a warm
	// update. They are re-statted every oldRestat instead, so a resumed old
	// session is picked up within that.
	oldNS := now.Add(-oldAge).UnixNano()
	statOld := now.Sub(sc.oldStatAt) >= oldRestat || now.Before(sc.oldStatAt)
	if statOld {
		sc.oldStatAt = now
	}
	carried := 0 // entries of files already in nextF
	for _, acct := range opts.Accounts {
		start := len(sc.paths)
		var err error
		sc.paths, err = sc.transcripts(acct.Dir, sc.paths)
		if err != nil {
			continue
		}
		for _, p := range sc.paths[start:] {
			if err := ctx.Err(); err != nil {
				return err
			}
			st, known := files[p]
			if known && !statOld && st.ModNS < oldNS {
				nextF[p] = st
				carried++
				continue
			}
			size, modNS, ok := statFile(p, &sc.st)
			if !ok || modNS < staleNS {
				continue
			}
			if known {
				carried++
			}
			if st.Size == size && st.ModNS == modNS {
				nextF[p] = st
				continue
			}
			off := st.Offset
			fileSince := since
			if size < off || (st.Tail != 0 && tailPrint(p, off) != st.Tail) {
				// The file shrank, or grew but no longer carries what was read
				// up to the old offset: it was rotated or rewritten, and that
				// offset points into the middle of a different file. Start over
				// rather than parse garbage — but only what is newer than this
				// file already contributed: a rewrite that kept its earlier
				// lines would otherwise count every one of them again.
				off = 0
				if !st.Through.IsZero() && !fileSince.After(st.Through) {
					fileSince = st.Through.Add(time.Nanosecond)
				}
			}
			scanned++
			first := len(events)
			end, ss, err := scanTranscript(ctx, p, acct.Name, off, fileSince, pend, emitE, emitR)
			if err != nil && ctx.Err() != nil {
				return err
			}
			through := st.Through
			for _, e := range events[first:] {
				if e.At.After(through) {
					through = e.At
				}
			}
			if off == 0 && st.Tools > 0 {
				// Re-read from the start: this pass counted the whole file, so
				// what the old one contributed has to come back off. The result
				// is the new file's count, not the sum of both.
				ss.Tools -= st.Tools
			}
			scans = append(scans, ss)
			nextF[p] = FileState{
				Size: size, ModNS: modNS, Offset: end,
				Tools: st.Tools + ss.Tools, Tail: tailPrint(p, end), Through: through,
			}
		}
	}
	// A transcript this update did not reach keeps its offset: its account
	// may be missing for a tick (ReadDir($HOME) failing, a ~/.claude-* dir
	// moved and restored, EACCES) or its listing may have failed. Dropping
	// the state restarted the file at offset 0 when it came back and counted
	// every line in the window a second time. A transcript is forgotten here
	// only when its own directory was listed this update and it was not
	// carried — deleted, or stale; anything else is left to prune's stale rule.
	if carried < len(files) {
		listed := map[string]bool{}
		for _, acct := range opts.Accounts {
			if a := sc.accounts[acct.Dir]; a != nil && a.root.ok {
				for _, pl := range a.projects {
					if pl.ok {
						listed[pl.path] = true
					}
				}
			}
		}
		for p, st := range files {
			if _, ok := nextF[p]; !ok && !listed[filepath.Dir(p)] {
				nextF[p] = st
			}
		}
	}
	sc.forgetAccounts(opts.Accounts)
	sc.forgetRepos(opts.Repos)

	for _, repo := range opts.Repos {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, changed := sc.sessionDirChanged(repo)
		if !changed {
			continue
		}
		sc.listed = append(sc.listed, dir)
		scanGraftSessions(repo, graftFiles, since, stale, emitD, keepSess)
	}

	x.mu.Lock()
	defer x.mu.Unlock()
	dirty := scanned > 0 || len(sc.keepG) > 0 || len(nextF) != len(files) || len(pend.byID) != prevPending
	x.Ver = Version
	sc.spareF, x.Files = x.Files, nextF
	if x.GraftFiles == nil {
		x.GraftFiles = map[string]SessionState{}
	}
	// A repository the board no longer lists keeps its state: dropping it
	// would make every counter in it look new the next time it is boarded,
	// and re-emit a whole session's worth of deltas. A file that is gone from
	// a directory this update did list, though, is gone.
	for _, k := range sc.keepG {
		x.GraftFiles[k.path] = k.st
	}
	if len(sc.listed) > 0 {
		for p := range x.GraftFiles {
			if _, ok := sc.present[p]; ok {
				continue
			}
			if i := strings.LastIndexByte(p, filepath.Separator); i >= 0 && contains(sc.listed, p[:i]) {
				delete(x.GraftFiles, p)
				dirty = true
			}
		}
	}
	// The session registry is folded before the events, so a roll already
	// knows its working directory and its start by the time a call is counted
	// into it. It also covers the sessions no event will ever name — the ones
	// that used neither tool, which are the denominator.
	for _, s := range scans {
		x.addScan(s)
	}
	for _, e := range events {
		x.add(e)
	}
	// Failures are folded after the calls, never instead of them: a call that
	// failed is still a call an agent chose to make, and the moment it stops
	// being counted as one the "used with no index" gap this package exists to
	// find disappears from the totals.
	for _, f := range fails {
		x.addFail(f)
	}
	for _, d := range deltas {
		x.addDelta(d)
	}
	x.Pending = pend.snapshot()
	if x.prune(since, stale) {
		dirty = true
	}
	if dirty {
		x.gen++
	}
	x.UpdatedAt = now
	x.Scanned = scanned
	return nil
}

// add folds one event in. Caller holds the lock.
func (x *Index) add(e Event) {
	rd := x.repoDay(DayKey(e.At), e.Repo)
	rd.Counts[counterKey(e.Tool, e.Kind, e.Verb)]++
	if e.Account != "" {
		rd.Accounts[e.Account]++
	}
	if e.Session != "" {
		if !contains(rd.Sessions, e.Session) {
			rd.Sessions = append(rd.Sessions, e.Session)
		}
		if e.Account != "" {
			x.Owners[e.Session] = e.Account
		}
		r := x.session(e.Session)
		r.Counts[counterKey(e.Tool, e.Kind, e.Verb)]++
		if r.Account == "" {
			r.Account = e.Account
		}
		if r.Repo == "" {
			r.Repo = e.Repo
		}
		if r.Branch == "" {
			r.Branch = e.Branch
		}
		if r.Start.IsZero() || e.At.Before(r.Start) {
			r.Start = e.At
		}
		if e.At.After(r.Last) {
			r.Last = e.At
		}
	}
	// Hooks fire on their own, dozens of times a session; putting them in the
	// activity list would bury every command an agent actually ran.
	if e.Kind != Hook {
		x.Recent = append(x.Recent, e)
		if len(x.Recent) > MaxRecent*2 {
			sort.SliceStable(x.Recent, func(i, j int) bool { return x.Recent[i].At.Before(x.Recent[j].At) })
			x.Recent = x.Recent[len(x.Recent)-MaxRecent:]
		}
	}
}

// addFail folds one failed call in: the counter for the day the CALL was
// made — not the day its result arrived — and the mark on the event in the
// activity list, so "Latest" can say which of those calls came back empty.
// Caller holds the lock.
func (x *Index) addFail(f failure) {
	e := f.Event
	rd := x.repoDay(DayKey(e.At), e.Repo)
	if rd.Fails == nil {
		rd.Fails = map[string]int{}
	}
	key := failKey(e.Tool, f.Reason, e.Verb)
	rd.Fails[key]++
	if e.Session != "" {
		r := x.sessionRoll(e.Session)
		if r.Fails == nil {
			r.Fails = map[string]int{}
		}
		r.Fails[key]++
	}
	if e.ID == "" {
		return
	}
	for i := len(x.Recent) - 1; i >= 0; i-- {
		if x.Recent[i].ID == e.ID {
			x.Recent[i].Fail = f.Reason
			return
		}
	}
}

// addDelta folds one graft counter movement in. Caller holds the lock.
func (x *Index) addDelta(d delta) {
	rd := x.repoDay(DayKey(d.At), d.Repo)
	rd.GraftReads += d.Reads
	rd.SourceReads += d.Source
	rd.Nudges += d.Nudges
	rd.SavedTokens += d.Saved
	rd.CostMicros += d.Cost
	rd.BilledTokens += d.Billed
	if d.Session == "" {
		return
	}
	if !contains(rd.Sessions, d.Session) {
		rd.Sessions = append(rd.Sessions, d.Session)
	}
	r := x.sessionRoll(d.Session)
	r.GraftReads += d.Reads
	r.SourceReads += d.Source
	r.Nudges += d.Nudges
	r.SavedTokens += d.Saved
	r.CostMicros += d.Cost
	r.BilledTokens += d.Billed
	if r.Repo == "" {
		r.Repo = d.Repo
	}
	// graft's counter files name no account. Owners is the join that fixes
	// that, and it is the only thing it is for.
	if r.Account == "" {
		r.Account = x.Owners[d.Session]
	}
	if r.Start.IsZero() || d.At.Before(r.Start) {
		r.Start = d.At
	}
	if d.At.After(r.Last) {
		r.Last = d.At
	}
}

// addScan folds one transcript pass's view of its session in: the metadata
// every session has whether or not it ever reached for either tool, and the
// total tool-call count that makes the per-session shares mean anything.
// Caller holds the lock.
func (x *Index) addScan(sc sessionScan) {
	if sc.Session == "" {
		return
	}
	r := x.sessionRoll(sc.Session)
	if sc.Account != "" {
		r.Account = sc.Account
		x.Owners[sc.Session] = sc.Account
	}
	// The newest line wins for the mutable pair: a session that changed
	// directory or switched branch mid-sitting is reported as where it ended
	// up, which is what the board can still match against a row.
	if sc.Repo != "" {
		r.Repo = sc.Repo
	}
	if sc.Branch != "" {
		r.Branch = sc.Branch
	}
	if !sc.Start.IsZero() && (r.Start.IsZero() || sc.Start.Before(r.Start)) {
		r.Start = sc.Start
	}
	if sc.Last.After(r.Last) {
		r.Last = sc.Last
	}
	if r.Tools += sc.Tools; r.Tools < 0 {
		// Only reachable through the rotation correction above, and only if the
		// replacement file is shorter than what the old one contributed. A
		// negative denominator is worse than a low one.
		r.Tools = 0
	}
}

// session returns the roll for one session id, creating it if this is the
// first thing ever seen from it, with its Counts map ready to write. Caller
// holds the lock.
func (x *Index) session(id string) *SessionRoll {
	r := x.sessionRoll(id)
	if r.Counts == nil {
		r.Counts = map[string]int{}
	}
	return r
}

// sessionRoll is session without the Counts map. Most sessions never call
// either tool — they are in the registry as the denominator — and an empty
// map apiece was a few hundred kilobytes of nothing; Counts is omitted from
// the file when empty, so nil and empty read back the same. Caller holds the
// lock.
func (x *Index) sessionRoll(id string) *SessionRoll {
	if x.Sessions == nil {
		x.Sessions = map[string]*SessionRoll{}
	}
	r := x.Sessions[id]
	if r == nil {
		r = &SessionRoll{Session: id}
		x.Sessions[id] = r
	}
	return r
}

func (x *Index) repoDay(day, repo string) *RepoDay {
	d := x.Days[day]
	if d == nil {
		d = &Day{Repos: map[string]*RepoDay{}}
		x.Days[day] = d
	}
	if d.Repos == nil {
		d.Repos = map[string]*RepoDay{}
	}
	rd := d.Repos[repo]
	if rd == nil {
		rd = &RepoDay{Counts: map[string]int{}, Accounts: map[string]int{}}
		d.Repos[repo] = rd
	}
	if rd.Counts == nil {
		rd.Counts = map[string]int{}
	}
	if rd.Accounts == nil {
		rd.Accounts = map[string]int{}
	}
	return rd
}

// prune drops days that have fallen out of the retention window, the events
// that belong to them, and the session-to-account mapping nothing references.
// It also forgets the transcripts and graft counter files older than stale:
// Update no longer reads them, so their offsets would only ever grow the map.
// It reports whether it removed anything.
func (x *Index) prune(since, stale time.Time) bool {
	changed := false
	dropped := false // a Day or a Session went, so an owner may be orphaned
	sl := since.Local()
	if yd := sl.Year()*1000 + sl.YearDay(); yd != x.cutYD || x.cutKey == "" {
		x.cutKey, x.cutYD = DayKey(since), yd
	}
	cut := x.cutKey
	for day := range x.Days {
		if day < cut {
			delete(x.Days, day)
			changed, dropped = true, true
		}
	}
	// A session is dropped on its last line of activity, not on the day it
	// started: a sitting that ran across the edge of the window still has
	// counters inside it.
	for id, r := range x.Sessions {
		if r == nil || r.Last.Before(since) {
			delete(x.Sessions, id)
			changed, dropped = true, true
		}
	}
	staleNS := stale.UnixNano()
	for p, st := range x.Files {
		if st.ModNS < staleNS {
			delete(x.Files, p)
			changed = true
		}
	}
	for p, st := range x.GraftFiles {
		if st.ModNS < staleNS {
			delete(x.GraftFiles, p)
			changed = true
		}
	}
	if dropped || !x.ownersSwept {
		if x.sweepOwners() {
			changed = true
		}
		x.ownersSwept = true
	}
	// Recent is appended in scan order, which is almost always time order:
	// checking is one pass with no allocation, where an unconditional stable
	// sort was a reflection swapper and a scratch buffer every tick.
	byAt := func(a, b Event) int { return a.At.Compare(b.At) }
	if !slices.IsSortedFunc(x.Recent, byAt) {
		slices.SortStableFunc(x.Recent, byAt)
	}
	before := len(x.Recent)
	keep := x.Recent[:0]
	for _, e := range x.Recent {
		if !e.At.Before(since) {
			keep = append(keep, e)
		}
	}
	x.Recent = keep
	if len(x.Recent) > MaxRecent {
		x.Recent = x.Recent[len(x.Recent)-MaxRecent:]
	}
	if len(x.Recent) != before {
		changed = true
	}
	for id, c := range x.Pending {
		if c.Seen.Before(since) {
			delete(x.Pending, id)
			changed = true
		}
	}
	return changed
}

// sweepOwners drops the session-to-account entries no Day or Session refers
// to any more, and reports whether it dropped any.
func (x *Index) sweepOwners() bool {
	live := make(map[string]struct{}, len(x.Sessions))
	for _, d := range x.Days {
		for _, rd := range d.Repos {
			for _, s := range rd.Sessions {
				live[s] = struct{}{}
			}
		}
	}
	for id := range x.Sessions {
		live[id] = struct{}{}
	}
	changed := false
	for s := range x.Owners {
		if _, ok := live[s]; !ok {
			delete(x.Owners, s)
			changed = true
		}
	}
	return changed
}

func contains(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

// RepoMatch reports whether a session's working directory belongs to a
// checkout. An agent run from a subdirectory is still that repository's usage,
// which is why this is a prefix test and not equality.
func RepoMatch(repo, cwd string) bool {
	if repo == "" || cwd == "" {
		return false
	}
	if repo == cwd {
		return true
	}
	// The same test as HasPrefix(cwd, TrimSuffix(repo, sep)+sep), without
	// building the prefix: this runs per day x directory x checkout.
	root := strings.TrimSuffix(repo, string(filepath.Separator))
	return len(cwd) > len(root) && cwd[len(root)] == filepath.Separator && cwd[:len(root)] == root
}
