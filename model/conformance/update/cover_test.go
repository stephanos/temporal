package conformance

import (
	"testing"

	core "temporal.local/umpire/update/update"
	"temporal.local/umpire/update/update/harness"
)

// TestCover drives the package along a transition cover of the whole Model: every edge of its
// reached graph, accepted or rejected. The Model has no World, so the World is empty. RunCover logs
// the cover's size, and fails on any case the Model does not explain.
func TestCover(t *testing.T) {
	world, err := core.NewWorld()
	if err != nil {
		t.Fatal(err)
	}
	harness.RunCover(t, &subject{}, world)
}
