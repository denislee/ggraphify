package ui

import "testing"

// The policy, stated as a table: a queue past the threshold is asked about.
// Running jobs never make the difference — the policy does not take them.
func TestCancelAllConfirmPolicy(t *testing.T) {
	cases := []struct {
		name   string
		queued int
		want   bool
	}{
		{"nothing queued", 0, false},
		{"a queue somebody can retype", cancelAllConfirmAt, false},
		{"one past the threshold", cancelAllConfirmAt + 1, true},
		{"the sweep that started this", 137, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := cancelAllNeedsConfirm(c.queued); got != c.want {
				t.Fatalf("cancelAllNeedsConfirm(%d) = %v, want %v", c.queued, got, c.want)
			}
		})
	}
}
