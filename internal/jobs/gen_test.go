package jobs

import (
	"testing"

	"github.com/dns/ggraphify/internal/gfy"
)

// TestGenMovesOnTransitions pins W22: Gen moves on a job's lifecycle and on a
// lane change, so a poller can skip Snapshot while it stands still, and does
// not move on its own.
func TestGenMovesOnTransitions(t *testing.T) {
	fakeGraphify(t, `echo hi; exit 0`)
	r := New(Options{})
	defer r.Close()

	g0 := r.Gen()
	if r.Gen() != g0 {
		t.Fatal("Gen moved with nothing happening")
	}
	repo := repoDir(t)
	job, err := r.SubmitCmd("update", repo, "Update · repo", gfy.Params{Repo: repo}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r, job.ID)
	g1 := r.Gen()
	if g1 <= g0 {
		t.Fatalf("Gen did not move across a job's lifecycle: %d -> %d", g0, g1)
	}
	r.SetLanes(3, 0, 0)
	if r.Gen() == g1 {
		t.Fatal("Gen did not move on a lane change")
	}
}
