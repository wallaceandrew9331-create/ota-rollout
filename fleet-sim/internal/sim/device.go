package sim

import (
	"fmt"
	"math/rand/v2"
)

// Phase is what a device is doing.
type Phase int

const (
	Running     Phase = iota
	Downloading       // fetching an image into the inactive slot; still reachable
	Rebooting         // unreachable until boot completes
	Offline           // link dropout; device is fine but unreachable
	Bricked           // never comes back
)

func (p Phase) String() string {
	return [...]string{"running", "downloading", "rebooting", "offline", "bricked"}[p]
}

// Env is the fleet-wide behaviour shared by every device.
type Env struct {
	Profiles      Profiles
	BaseErrorRate float64 // per-operation failure rate on healthy firmware
	OpsPerSecond  float64
	CrashPerSec   float64 // background chance of a random crash
	DropoutPerSec float64 // background chance of a link dropout
}

// DefaultEnv gives a quiet but not silent background, so the control cohort
// has realistic noise for the gates to see through.
func DefaultEnv(p Profiles) Env {
	return Env{Profiles: p, BaseErrorRate: 0.01, OpsPerSecond: 5, CrashPerSec: 0.0002, DropoutPerSec: 0.0005}
}

// Device is one simulated device with A/B firmware slots: an update is
// written to the inactive slot and the device reboots into it, so rolling
// back to the previous version is a reboot, not a download.
type Device struct {
	ID    string
	HWRev string
	slots [2]string
	boot  int // active slot

	phase Phase
	until float64 // sim time when the current phase ends
	// target is the version being downloaded / booted into.
	target string

	bootN   int
	uptime  float64
	crashAt float64 // uptime at which crash-looping firmware will crash; 0 = never
	Crashes int64
	Errors  int64
	Ops     int64
	opsFrac float64
	rng     *rand.Rand
}

// NewDevice creates a device running version.
func NewDevice(id, hwRev, version string, seed uint64) *Device {
	d := &Device{ID: id, HWRev: hwRev, slots: [2]string{version, version},
		rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
	return d
}

// Version is the firmware the device is running.
func (d *Device) Version() string { return d.slots[d.boot] }

// Phase returns the device's current phase.
func (d *Device) Phase() Phase { return d.phase }

// BootID changes on every boot.
func (d *Device) BootID() string { return fmt.Sprintf("%s-b%d", d.ID, d.bootN) }

// Reachable reports whether the device can check in right now.
func (d *Device) Reachable() bool { return d.phase == Running || d.phase == Downloading }

func (d *Device) uniform(lo, hi float64) float64 { return lo + d.rng.Float64()*(hi-lo) }

// SetDesired is the controller's instruction from the last check-in.
func (d *Device) SetDesired(now float64, want string) {
	if want == "" || want == d.Version() || !d.Reachable() {
		return
	}
	if d.phase == Downloading && d.target == want {
		return
	}
	inactive := 1 - d.boot
	if d.slots[inactive] == want {
		// Already in the other slot (e.g. rolling back): just reboot into it.
		d.target = want
		d.startReboot(now, true)
		return
	}
	d.phase, d.target, d.until = Downloading, want, now+d.uniform(2, 8)
}

func (d *Device) startReboot(now float64, intoTarget bool) {
	if intoTarget {
		d.boot = 1 - d.boot
		d.slots[d.boot] = d.target
	}
	d.phase, d.until = Rebooting, now+d.uniform(2, 5)
}

// Step advances the device by dt seconds of sim time ending at now.
func (d *Device) Step(now, dt float64, env Env) {
	switch d.phase {
	case Bricked:
		return
	case Offline, Rebooting:
		if now < d.until {
			return
		}
		if d.phase == Rebooting {
			d.finishBoot(env)
			if d.phase == Bricked {
				return
			}
		}
		d.phase = Running
	case Downloading:
		if now >= d.until {
			// Image written to the inactive slot; reboot into it.
			d.startReboot(now, true)
			return
		}
	}

	d.uptime += dt
	prof := env.Profiles[d.Version()]
	if d.crashAt > 0 && d.uptime >= d.crashAt {
		d.crash(now)
		return
	}
	if d.rng.Float64() < env.CrashPerSec*dt {
		d.crash(now)
		return
	}
	if d.rng.Float64() < env.DropoutPerSec*dt {
		// A dropout interrupts any download in progress.
		d.phase, d.until = Offline, now+d.uniform(20, 60)
		return
	}

	rate := env.BaseErrorRate
	if prof.ErrorRate > 0 {
		rate = prof.ErrorRate
	}
	d.opsFrac += env.OpsPerSecond * dt
	n := int64(d.opsFrac)
	d.opsFrac -= float64(n)
	for i := int64(0); i < n; i++ {
		d.Ops++
		if d.rng.Float64() < rate {
			d.Errors++
		}
	}
}

func (d *Device) crash(now float64) {
	d.Crashes++
	d.target = ""
	d.startReboot(now, false) // an interrupted download is lost
}

func (d *Device) finishBoot(env Env) {
	d.bootN++
	d.uptime = 0
	d.crashAt = 0
	prof := env.Profiles[d.Version()]
	if d.target != "" && d.target == d.Version() && prof.BrickFraction > 0 && d.rng.Float64() < prof.BrickFraction {
		d.phase = Bricked
		return
	}
	d.target = ""
	if prof.CrashLoopHW[d.HWRev] {
		d.crashAt = d.uniform(3, 8)
	}
}
