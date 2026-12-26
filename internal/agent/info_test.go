package agent

import (
	"context"
	"testing"
	"time"
)

func TestInfoIsQuick(t *testing.T) {
	for name, a := range All() {
		start := time.Now()
		in := a.Info(context.Background())
		took := time.Since(start)
		t.Logf("%-8s %v %+v", name, took.Round(time.Millisecond), in)
		if in.Name != name || took > 2500*time.Millisecond {
			t.Errorf("%s: took %v, name %q", name, took, in.Name)
		}
		if (!in.Installed || !in.SignedIn) && in.Fix == "" {
			t.Errorf("%s: not ready, but no command to fix it", name)
		}
	}
}
