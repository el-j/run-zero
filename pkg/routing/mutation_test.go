package routing

import (
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

// Boundary and exact-value pins that kill common mutants (<= vs <, > vs >=).

func TestDecide_ThresholdBoundaries(t *testing.T) {
	mk := func(rem int, was bool) Decision {
		b := &state.ActionsBilling{MinutesRemaining: rem, IncludedMinutes: 1000, MinutesKnown: true, AsOf: now}
		return Decide(Policy{Mode: ModeAuto, Threshold: 50, MarginPercent: 10, Billing: b, Now: now, WasZero: was},
			Job{Private: true, Labels: []string{"ubuntu-latest"}})
	}
	if !mk(50, false).Take || mk(51, false).Take {
		t.Error("take boundary must be remaining <= threshold")
	}
	if !mk(150, true).Take || mk(151, true).Take {
		t.Error("hysteresis boundary must be remaining <= threshold+margin")
	}
}

func TestDecide_StalenessBoundary(t *testing.T) {
	b := &state.ActionsBilling{MinutesRemaining: 1000, IncludedMinutes: 2000, MinutesKnown: true, AsOf: now.Add(-10 * time.Minute)}
	p := Policy{Mode: ModeAuto, Threshold: 50, OnUnknown: "take", Billing: b, Now: now, BillingMaxAge: 10 * time.Minute}
	if d := Decide(p, Job{Private: true, Labels: []string{"ubuntu-latest"}}); d.Reason != "minutes-ok" {
		t.Errorf("age == max must be fresh, got %q", d.Reason)
	}
	p.BillingMaxAge = 10*time.Minute - time.Second
	if d := Decide(p, Job{Private: true, Labels: []string{"ubuntu-latest"}}); d.Reason != "billing-unknown" {
		t.Errorf("age > max must be unknown, got %q", d.Reason)
	}
}

func TestHostedLabel_PrefixIsExact(t *testing.T) {
	for _, l := range []string{"ubuntu", "ubuntulatest", "xubuntu-1", "macos", "windows"} {
		if got := HostedLabel([]string{l}); got != "" {
			t.Errorf("%q must not match, got %q", l, got)
		}
	}
}

func TestDefaultMarginPercent(t *testing.T) {
	if DefaultMarginPercent != 10 {
		t.Fatalf("DefaultMarginPercent=%d", DefaultMarginPercent)
	}
}

// Every label a GitHub-hosted runner could carry is standard; anything else,
// even a near miss, can only be served by a self-hosted runner.
func TestHasCustomLabel(t *testing.T) {
	for _, l := range []string{"linux", "windows", "macos", "x64", "x86", "arm", "arm64", "ARM64", " Linux ", "", " ", "macos-14"} {
		if hasCustomLabel([]string{"ubuntu-latest", l}) {
			t.Errorf("%q must be standard", l)
		}
	}
	for _, l := range []string{"gpu", "local", "amd64", "linux2", "ubuntu"} {
		if !hasCustomLabel([]string{"ubuntu-latest", l}) || !hasCustomLabel([]string{l, "ubuntu-latest"}) {
			t.Errorf("%q must be custom", l)
		}
	}
	if hasCustomLabel(nil) {
		t.Error("no labels means no custom label")
	}
}

func TestAsksForHosted(t *testing.T) {
	for _, c := range []struct {
		labels []string
		want   bool
	}{
		{[]string{"ubuntu-latest"}, true},
		{[]string{"ubuntu-latest", "gpu"}, true},
		{[]string{"ubuntu-latest", "Self-Hosted"}, false},
		{[]string{"gpu"}, false},
		{nil, false},
	} {
		if got := AsksForHosted(c.labels); got != c.want {
			t.Errorf("AsksForHosted(%v) = %v", c.labels, got)
		}
	}
}

// Only the shapes GitHub itself uses are hosted; custom names that merely start
// like one belong to self-hosted runners.
func TestHostedLabel_StrictShapes(t *testing.T) {
	for _, l := range []string{
		"ubuntu-latest", "ubuntu-slim", "ubuntu-24.04", "ubuntu-24.04-arm", "Ubuntu-22.04", "macos-14", "macos-15-intel",
		"macos-latest-xlarge", "macos-14-large", "windows-2022", "windows-11-arm", "windows-latest-arm64",
	} {
		if got := HostedLabel([]string{"x", l}); got != l {
			t.Errorf("%q must be hosted, got %q", l, got)
		}
	}
	for _, l := range []string{
		"macos-mini", "ubuntu-gpu", "windows-", "ubuntu-24.", "ubuntu-.04", "ubuntu-24..04", "ubuntu-24x04", "ubuntu-latest-gpu",
		"ubuntu-latest-", "ubuntu-latest-arm-large", "my-ubuntu-latest", "debian-12", "ubuntu-latest2",
	} {
		if got := HostedLabel([]string{l}); got != "" {
			t.Errorf("%q must not be hosted, got %q", l, got)
		}
		if d := Decide(Policy{Mode: ModeGitHub}, Job{Labels: []string{l}}); !d.Take || d.Reason != ReasonSelfHosted {
			t.Errorf("%q must always be taken: %+v", l, d)
		}
		if !hasCustomLabel([]string{"ubuntu-latest", l}) {
			t.Errorf("%q next to a hosted label must be custom", l)
		}
	}
}
