package room

import (
	"testing"
	"time"
)

func TestEffectiveTime(t *testing.T) {
	base := time.Unix(100, 0)
	state := State{CurrentTime: 12, UpdatedAt: base}

	if got := state.EffectiveTime(base.Add(10 * time.Second)); got != 12 {
		t.Fatalf("paused time moved: got %v", got)
	}

	state.IsPlaying = true
	if got := state.EffectiveTime(base.Add(3 * time.Second)); got != 15 {
		t.Fatalf("playing time mismatch: got %v", got)
	}
}
