// Package sim models always-on devices that take firmware updates.
package sim

import (
	"fmt"
	"strconv"
	"strings"
)

// Profile is how a firmware version behaves once booted.
type Profile struct {
	// CrashLoopHW lists hardware revisions on which this build crashes a few
	// seconds after every boot (e.g. a driver bug on one board revision).
	CrashLoopHW map[string]bool
	// BrickFraction is the chance a device never comes back from the reboot
	// into this build.
	BrickFraction float64
	// ErrorRate overrides the per-operation failure rate.
	ErrorRate float64
}

// Profiles maps firmware version to behaviour; unknown versions are healthy.
type Profiles map[string]Profile

// DefaultProfiles ships three deliberately bad builds for the gates to catch.
const DefaultProfiles = "2.0.0=crashloop:B;2.1.0=brick:0.15;2.2.0=errors:0.12"

// ParseProfiles parses "ver=kind:arg[,kind:arg];ver=..." where kind is
// crashloop (arg: hardware revisions joined by '+'), brick (fraction) or
// errors (rate).
func ParseProfiles(s string) (Profiles, error) {
	out := Profiles{}
	for _, entry := range strings.Split(s, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		ver, spec, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("profile %q: want version=kind:arg", entry)
		}
		p := out[ver]
		for _, part := range strings.Split(spec, ",") {
			kind, arg, ok := strings.Cut(part, ":")
			if !ok {
				return nil, fmt.Errorf("profile %q: want kind:arg", part)
			}
			switch kind {
			case "crashloop":
				if p.CrashLoopHW == nil {
					p.CrashLoopHW = map[string]bool{}
				}
				for _, hw := range strings.Split(arg, "+") {
					p.CrashLoopHW[hw] = true
				}
			case "brick", "errors":
				f, err := strconv.ParseFloat(arg, 64)
				if err != nil || f < 0 || f > 1 {
					return nil, fmt.Errorf("profile %q: %s needs a fraction in [0,1]", entry, kind)
				}
				if kind == "brick" {
					p.BrickFraction = f
				} else {
					p.ErrorRate = f
				}
			default:
				return nil, fmt.Errorf("profile %q: unknown kind %q", entry, kind)
			}
		}
		out[strings.TrimSpace(ver)] = p
	}
	return out, nil
}
