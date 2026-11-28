package graphstate

import (
	"strconv"
	"strings"
)

// Issue is one concrete thing wrong with a repository's graph, in the terms a
// remedy can be chosen from.
//
// The board's State is a headline — one word for a row. An issue is the
// detail behind it, and a graph can have several at once: a stale manifest AND
// unnamed communities AND no report is three separate commands, not one.
type Issue struct {
	// Code is the stable machine name, matched on by the remediation planner.
	Code string
	// What is the one-line statement of the defect, as the UI shows it.
	What string
	// Why is what it costs you to leave it — the reason it is on the list at
	// all rather than a matter of taste.
	Why string
}

// Issue codes. A repository with none of these is healthy.
const (
	IssueNoGraph     = "no-graph"      // never extracted
	IssueBroken      = "broken"        // graph.json missing or unreadable
	IssueNeedsUpdate = "needs-extract" // graphify's own needs_update flag
	IssueDrift       = "drift"         // the tree has moved since the manifest
	IssueBehind      = "behind"        // built from a commit that is no longer HEAD
	IssueNoCommunity = "no-community"  // clustering has not run
	IssueUnnamed     = "unnamed"       // communities exist with placeholder names
	IssueHubNamed    = "hub-named"     // communities renamed by hub since the last LLM labeling
	IssueNoReport    = "no-report"     // no GRAPH_REPORT.md
)

// Healthy is the definition the Fix button drives towards: a graph that
// exists and parses, a manifest that matches the tree, communities that have
// been detected AND named, and a GRAPH_REPORT.md to read them from.
//
// Deliberately NOT included: graph.html, the wiki, the tree and call-flow
// exports. Those are renderings somebody asks for, and a repository without
// them is not unhealthy — it is just not exported. Adding them here would make
// "fix" mean "regenerate 60 MB of HTML" on every click.
func (g Graph) Healthy() bool { return len(g.Issues()) == 0 }

// Empty reports a graph.json that was read in full and holds no nodes. It is
// not "Nodes == 0": a graph over MaxGraphBytes is never parsed and carries a
// zero count too, and that one is merely uncounted, not empty.
func (g Graph) Empty() bool {
	return g.Err == "" && g.GraphBytes > 0 && g.GraphBytes <= MaxGraphBytes && g.Nodes == 0
}

// Issues lists everything wrong with this graph, worst first.
//
// A graph that does not exist has exactly one issue: it does not exist.
// Listing "no communities" and "no report" underneath would be three ways of
// saying the same thing and would make the fix plan look three times longer
// than the single command it is.
func (g Graph) Issues() []Issue {
	switch g.State {
	case StateNone:
		return []Issue{{
			Code: IssueNoGraph,
			What: "no graph has ever been built here",
			Why:  "every query, export and report reads graph.json, and there is none",
		}}
	case StateBroken:
		what := "the output directory has no readable graph.json"
		if g.Err != "" {
			what = g.Err
		}
		return []Issue{{
			Code: IssueBroken,
			What: what,
			Why:  "this is what a killed or out-of-disk build leaves behind; nothing can read it",
		}}
	}

	var out []Issue
	if g.NeedsUpdate {
		out = append(out, Issue{
			Code: IssueNeedsUpdate,
			What: "graphify has flagged this graph for re-extraction (needs_update)",
			Why:  "the flag is set when files changed in a way the AST pass alone cannot reconcile",
		})
	}
	if n := g.DriftAdded + g.DriftChanged + g.DriftRemoved; n > 0 {
		out = append(out, Issue{
			Code: IssueDrift,
			What: "the tree has moved since the graph was built (" + g.DriftString() + ")",
			Why:  "queries answer from the old code — the worst failure mode, because it looks like an answer",
		})
	}
	if g.Behind() {
		out = append(out, Issue{
			Code: IssueBehind,
			What: "built at " + shortSHA(g.BuiltCommit) + ", HEAD is now " + shortSHA(g.HeadCommit),
			Why:  "commits have landed since the build; the graph answers for code this checkout has moved past",
		})
	}
	switch {
	case g.Empty():
		// An empty graph has no communities because it has nothing to
		// cluster, and naming none is not a fix: platform-chat, a directory
		// holding only a graft/ index, was relabelled on every sweep — each
		// run "ok", 0 communities, and the same issue back on the next scan.
		// Neither half applies: not "clustering has not run", and not
		// "0 communities carry placeholder names" either.
	case g.Communities == 0:
		out = append(out, Issue{
			Code: IssueNoCommunity,
			What: "clustering has not run — the graph has no communities",
			Why:  "community structure is what makes the graph navigable instead of a wall of nodes",
		})
	case !g.Labeled:
		out = append(out, Issue{
			Code: IssueUnnamed,
			What: strconv.Itoa(g.Communities) + " communities carry placeholder names",
			Why:  "\"Community 214\" tells a reader nothing; the names are what the report is for",
		})
	}
	if g.Communities > 0 && g.Labeled && g.HubNamed >= hubThreshold(g.Communities) {
		out = append(out, Issue{
			Code: IssueHubNamed,
			What: strconv.Itoa(g.HubNamed) + " of " + strconv.Itoa(g.Communities) + " communities are named after their hub symbol, not by the LLM",
			Why:  "a rebuild re-clusters and graphify names every changed community after its top symbol (testing.T, .Return) — names that say nothing about what the code does",
		})
	}
	if !g.HasReport {
		out = append(out, Issue{
			Code: IssueNoReport,
			What: "no GRAPH_REPORT.md",
			Why:  "it is the file agents are pointed at for architecture questions",
		})
	}
	return out
}

// hubThreshold is how many hub-named communities make the issue worth a
// metered relabel: at least three, and at least a tenth of them. The floor
// keeps a single changed community from buying a relabel on its own commit.
func hubThreshold(n int) int {
	t := (n + 9) / 10
	if t < 3 {
		return 3
	}
	return t
}

// shortSHA is the seven-character form the UI shows commits in. A commit that
// is already shorter than that is left alone rather than padded.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// IssueSummary is the compact form for a tooltip or a row: the issue codes,
// comma-separated, or "healthy".
func (g Graph) IssueSummary() string {
	issues := g.Issues()
	if len(issues) == 0 {
		return "healthy"
	}
	codes := make([]string, 0, len(issues))
	for _, i := range issues {
		codes = append(codes, i.Code)
	}
	return strings.Join(codes, ", ")
}
