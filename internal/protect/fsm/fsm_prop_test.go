package fsm

import (
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

var allKinds = []InputKind{
	AppsRunning, AppsGone, Verdict, Verdict, Verdict, TunnelDown, NetChange, Sleep, Wake,
	UserPause, UserResume, CloseNow, Tick, Tick, Disable, Enable, Trusted, Untrusted, Adopt, Keep,
}

var allVerdicts = []rules.Verdict{rules.OK, rules.Bad, rules.Unknown}

func TestEveryStateHasExit(t *testing.T) {
	seed := int64(20261203)
	if v := os.Getenv("ZATVOR_FSM_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("bad ZATVOR_FSM_SEED: %v", err)
		}
		seed = n
	}
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewSource(seed))

	for run := 0; run < 10000; run++ {
		g := New(time.Duration(10+rng.Intn(60))*time.Second, rng.Intn(4) == 0)
		now := t0
		outstanding := 0
		for step := 0; step < 40; step++ {
			now = now.Add(time.Duration(rng.Intn(20000)) * time.Millisecond)
			in := Input{Kind: allKinds[rng.Intn(len(allKinds))], At: now}
			switch in.Kind {
			case Verdict:
				in.Verdict = allVerdicts[rng.Intn(3)]
				in.Gen = g.View().Gen
				if rng.Intn(5) == 0 && in.Gen > 0 {
					in.Gen -= uint64(1 + rng.Intn(int(in.Gen)))
				}
			case UserPause:
				in.Until = now.Add(time.Duration(1+rng.Intn(120)) * time.Second)
			}
			before := g.View()
			acts := g.Step(in)
			after := g.View()

			for _, a := range acts {
				switch a.Kind {
				case Freeze:
					outstanding++
				case Resume, Close:
					outstanding--
				}
			}
			if outstanding < 0 || outstanding > 1 {
				t.Fatalf("seed %d run %d step %d: outstanding freezes %d after %+v (%s->%s)", seed, run, step, outstanding, in, before.State, after.State)
			}
			if (outstanding == 1) != (after.State == StateSuspect) {
				t.Fatalf("seed %d run %d step %d: outstanding %d but state %s", seed, run, step, outstanding, after.State)
			}
			if after.State == StatePaused && outstanding != 0 {
				t.Fatalf("seed %d run %d: frozen while paused", seed, run)
			}
			if after.State == StateOK && before.State != StateOK {
				if in.Kind == Verdict && (in.Gen != before.Gen || in.Verdict != rules.OK) {
					t.Fatalf("seed %d run %d: ok from stale or non-ok verdict %+v", seed, run, in)
				}
			}
			if in.Kind == Verdict && in.Verdict == rules.Unknown && after.State == StateOK && before.State != StateOK {
				t.Fatalf("seed %d run %d: unknown produced ok", seed, run)
			}
			if after.State == StateSuspect && before.State != StateSuspect && !has(acts, Freeze) {
				t.Fatalf("seed %d run %d: suspect without Freeze", seed, run)
			}
			if after.CloseAt != nil && (after.State != StateSuspect || g.keepFrozen || g.keepEp) {
				t.Fatalf("seed %d run %d: CloseAt outside a closable freeze", seed, run)
			}

			// Exit: from any state but off, a fresh ok verdict then AppsRunning
			// reaches ok within 2 steps. A paused group first needs its pause to
			// end (Tick at Until), the only way out of it.
			if after.State != StateOff {
				c := *g
				x := now
				if c.state == StatePaused {
					x = c.until
					c.Step(Input{Kind: Tick, At: x})
				}
				c.Step(Input{Kind: Verdict, At: x.Add(time.Second), Gen: c.View().Gen, Verdict: rules.OK})
				c.Step(Input{Kind: AppsRunning, At: x.Add(2 * time.Second)})
				if c.View().State != StateOK {
					t.Fatalf("seed %d run %d: no exit to ok from %s, ended in %s", seed, run, after.State, c.View().State)
				}
			}
		}
	}
}
