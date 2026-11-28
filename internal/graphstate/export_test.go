package graphstate

import (
	"encoding/json"

	"github.com/dns/ggraphify/internal/fsutil"
)

// skipRest consumes the remainder of the composite value whose opening
// delimiter has just been read.
func skipRest(dec *json.Decoder) error {
	for dec.More() {
		if err := fsutil.SkipValue(dec); err != nil {
			return err
		}
	}
	_, err := dec.Token() // the closing delimiter
	return err
}

// readLabels counts communities from .graphify_labels.json.
//
// "Labeled" means the file exists and names at least one community with a
// non-placeholder name: graphify writes `community_0`-style placeholders
// before the LLM labelling pass has run, and a row that claimed to be labelled
// on the strength of those would be lying about the expensive step.
func readLabels(out string) (n int, labeled bool) {
	m, ok := readLabelFile(out)
	if !ok {
		return 0, false
	}
	return countLabels(m)
}

// readHubNamed counts the communities whose current name was chosen by
// graphify's hub fallback rather than by the LLM.
//
// When ggraphify has a record of a previous successful LLM labeling, the
// signature files are the authority: graphify's .graphify_labels.json.sig
// carries one signature per community, and a community whose current signature
// differs from (or is missing from) the snapshot has been re-clustered and
// renamed by hub since that labeling. Without a snapshot we fall back to the
// shape of the name itself: graphify's hub fallback is a single symbol or path
// ("testing.T", ".Return"), so any name with no whitespace in it is one.
func readHubNamed(out string) int {
	m, ok := readLabelFile(out)
	if !ok {
		return 0
	}
	return countHubNamed(out, m)
}

// Percent is the semantic share, rounded, for a report line.
func (c Coverage) Percent() int {
	if c.Files == 0 {
		return 0
	}
	return c.Semantic * 100 / c.Files
}

// cached reports whether c holds an entry for repo.
func cached(c *Cache, repo string) bool {
	_, ok, _ := c.s.Get(repo)
	return ok
}
