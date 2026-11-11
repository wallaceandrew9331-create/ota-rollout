package sim

import (
	"math"
	"testing"
)

// quiet has no background crashes or dropouts so tests are exact.
func quiet(p Profiles) Env {
	e := DefaultEnv(p)
	e.CrashPerSec, e.DropoutPerSec = 0, 0
	return e
}

func mustProfiles(t *testing.T, s string) Profiles {
	t.Helper()
	p, err := ParseProfiles(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// run steps a device for secs seconds at 0.5 s ticks, re-sending the desired
// version every 2 s like a check-in would.
func run(d *Device, env Env, from, secs float64, desired string) float64 {
	now := from
	for ; now < from+secs; now += 0.5 {
		d.Step(now, 0.5, env)
		if math.Mod(now, 2) == 0 && d.Reachable() {
			d.SetDesired(now, desired)
		}
	}
	return now
}

func TestParseProfiles(t *testing.T) {
	p := mustProfiles(t, DefaultProfiles+";3.0.0=crashloop:A+B,errors:0.5")
	if !p["2.0.0"].CrashLoopHW["B"] || p["2.0.0"].CrashLoopHW["A"] {
		t.Fatalf("2.0.0: %+v", p["2.0.0"])
	}
	if p["2.1.0"].BrickFraction != 0.15 || p["2.2.0"].ErrorRate != 0.12 {
		t.Fatalf("profiles: %+v", p)
	}
	if !p["3.0.0"].CrashLoopHW["A"] || p["3.0.0"].ErrorRate != 0.5 {
		t.Fatalf("3.0.0: %+v", p["3.0.0"])
	}
	for _, bad := range []string{"x", "1.0=brick", "1.0=brick:2", "1.0=melt:1"} {
		if _, err := ParseProfiles(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestHealthyUpdate(t *testing.T) {
	env := quiet(nil)
	d := NewDevice("d1", "A", "1.0.0", 1)
	run(d, env, 0, 30, "1.1.0")
	if d.Version() != "1.1.0" || d.Phase() != Running || d.Crashes != 0 {
		t.Fatalf("version %s phase %s crashes %d", d.Version(), d.Phase(), d.Crashes)
	}
	if d.bootN != 1 {
		t.Fatalf("boots = %d, want 1", d.bootN)
	}
}

func TestCrashLoopOnlyOnAffectedHardware(t *testing.T) {
	env := quiet(mustProfiles(t, "2.0.0=crashloop:B"))
	a := NewDevice("a", "A", "1.0.0", 1)
	b := NewDevice("b", "B", "1.0.0", 2)
	run(a, env, 0, 90, "2.0.0")
	run(b, env, 0, 90, "2.0.0")
	if a.Crashes != 0 {
		t.Fatalf("hw A crashed %d times", a.Crashes)
	}
	if b.Crashes < 4 {
		t.Fatalf("hw B crashed %d times in 90s, want a loop", b.Crashes)
	}
}

// With A/B slots, rolling a crash-looping device back is a reboot into the
// old slot: no download, so it succeeds between crashes.
func TestRollbackFromCrashLoopUsesOtherSlot(t *testing.T) {
	env := quiet(mustProfiles(t, "2.0.0=crashloop:B"))
	d := NewDevice("b", "B", "1.0.0", 3)
	now := run(d, env, 0, 40, "2.0.0")
	if d.Version() != "2.0.0" {
		t.Fatalf("version %s, want 2.0.0", d.Version())
	}
	run(d, env, now, 30, "1.0.0")
	if d.Version() != "1.0.0" {
		t.Fatalf("version %s after rollback, want 1.0.0", d.Version())
	}
	crashes := d.Crashes
	run(d, env, now+30, 60, "1.0.0")
	if d.Crashes != crashes {
		t.Fatalf("still crashing after rollback")
	}
}

func TestBrickFraction(t *testing.T) {
	env := quiet(mustProfiles(t, "2.1.0=brick:0.15"))
	bricked := 0
	const n = 2000
	for i := 0; i < n; i++ {
		d := NewDevice("d", "A", "1.0.0", uint64(i)+100)
		run(d, env, 0, 30, "2.1.0")
		if d.Phase() == Bricked {
			bricked++
			if d.Reachable() {
				t.Fatal("bricked device is reachable")
			}
		}
	}
	if got := float64(bricked) / n; math.Abs(got-0.15) > 0.03 {
		t.Fatalf("bricked %.3f, want ~0.15", got)
	}
}

func TestErrorRate(t *testing.T) {
	env := quiet(mustProfiles(t, "2.2.0=errors:0.12"))
	d := NewDevice("d", "A", "2.2.0", 7)
	run(d, env, 0, 600, "")
	rate := float64(d.Errors) / float64(d.Ops)
	if d.Ops < 2900 || math.Abs(rate-0.12) > 0.02 {
		t.Fatalf("ops %d error rate %.3f, want ~0.12", d.Ops, rate)
	}
}

func TestBackgroundNoiseIsSmall(t *testing.T) {
	env := DefaultEnv(nil)
	offline, crashes := 0, int64(0)
	const n = 1000
	for i := 0; i < n; i++ {
		d := NewDevice("d", "A", "1.0.0", uint64(i)+5000)
		run(d, env, 0, 120, "")
		if !d.Reachable() {
			offline++
		}
		crashes += d.Crashes
	}
	if offline > n/20 || crashes > n/10 {
		t.Fatalf("too noisy: %d offline, %d crashes across %d devices", offline, crashes, n)
	}
	if offline == 0 && crashes == 0 {
		t.Fatal("no background noise at all")
	}
}
