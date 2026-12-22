package routing

import (
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

var now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func bill(remaining, included int) *state.ActionsBilling {
	return &state.ActionsBilling{MinutesRemaining: remaining, IncludedMinutes: included, MinutesKnown: true, AsOf: now.Add(-time.Minute)}
}

func pol(mode Mode, b *state.ActionsBilling) Policy {
	return Policy{Mode: mode, Threshold: 100, MarginPercent: 10, OnUnknown: "take", Billing: b, Now: now, BillingMaxAge: 10 * time.Minute}
}

var hosted = Job{Private: true, Labels: []string{"ubuntu-latest"}}

func TestDecide(t *testing.T) {
	stale := bill(5000, 2000)
	stale.AsOf = now.Add(-time.Hour)
	unknownFlag := bill(5, 2000)
	unknownFlag.MinutesKnown = false
	noAsOf := bill(5, 2000)
	noAsOf.AsOf = time.Time{}
	wasZero := func(p Policy) Policy { p.WasZero = true; return p }
	leaveUnknown := func(p Policy) Policy { p.OnUnknown = "leave"; return p }
	weird := func(p Policy) Policy { p.OnUnknown = "bogus"; return p }

	cases := []struct {
		name   string
		p      Policy
		j      Job
		take   bool
		label  string
		reason string
	}{
		{"zero", pol(ModeZero, bill(5000, 2000)), hosted, true, "ubuntu-latest", "mode:zero"},
		{"zero nil billing", pol(ModeZero, nil), hosted, true, "ubuntu-latest", "mode:zero"},
		{"zero public", pol(ModeZero, bill(5000, 2000)), Job{Labels: []string{"ubuntu-latest"}}, true, "ubuntu-latest", "mode:zero"},
		{"github", pol(ModeGitHub, bill(0, 2000)), hosted, false, "", "mode:github"},
		{"github nil billing", pol(ModeGitHub, nil), hosted, false, "", "mode:github"},
		{"auto at threshold", pol(ModeAuto, bill(100, 2000)), hosted, true, "ubuntu-latest", "minutes-low"},
		{"auto above threshold", pol(ModeAuto, bill(101, 2000)), hosted, false, "", "minutes-ok"},
		{"auto zero remaining", pol(ModeAuto, bill(0, 2000)), hosted, true, "ubuntu-latest", "minutes-low"},
		{"hyst stays take at margin", wasZero(pol(ModeAuto, bill(300, 2000))), hosted, true, "ubuntu-latest", "minutes-low"},
		{"hyst leaves above margin", wasZero(pol(ModeAuto, bill(301, 2000))), hosted, false, "", "minutes-ok"},
		{"no hyst when not wasZero", pol(ModeAuto, bill(150, 2000)), hosted, false, "", "minutes-ok"},
		{"hyst fallback margin (included 0)", wasZero(pol(ModeAuto, bill(110, 0))), hosted, true, "ubuntu-latest", "minutes-low"},
		{"hyst fallback margin leave", wasZero(pol(ModeAuto, bill(111, 0))), hosted, false, "", "minutes-ok"},
		{"auto public leave", pol(ModeAuto, bill(0, 2000)), Job{Labels: []string{"ubuntu-latest"}}, false, "", "public-repo"},
		{"self-hosted only", pol(ModeGitHub, bill(5000, 2000)), Job{Private: true, Labels: []string{"self-hosted", "linux"}}, true, "", "self-hosted-only"},
		{"hosted+self-hosted", pol(ModeAuto, bill(5000, 2000)), Job{Private: true, Labels: []string{"self-hosted", "ubuntu-latest"}}, true, "", "self-hosted-only"},
		{"hosted+custom github", pol(ModeGitHub, bill(5000, 2000)), Job{Private: true, Labels: []string{"ubuntu-latest", "gpu"}}, true, "ubuntu-latest", "custom-label"},
		{"custom+hosted auto", pol(ModeAuto, bill(5000, 2000)), Job{Private: true, Labels: []string{"local", "Ubuntu-22.04"}}, true, "Ubuntu-22.04", "custom-label"},
		{"hosted+custom public", pol(ModeAuto, bill(5000, 2000)), Job{Labels: []string{"ubuntu-latest", "gpu"}}, true, "ubuntu-latest", "custom-label"},
		{"hosted+custom zero", pol(ModeZero, nil), Job{Labels: []string{"ubuntu-latest", "gpu"}}, true, "ubuntu-latest", "custom-label"},
		{"hosted+standard labels", pol(ModeAuto, bill(5000, 2000)), Job{Private: true, Labels: []string{"ubuntu-latest", "Linux", "X64"}}, false, "", "minutes-ok"},
		{"two hosted labels", pol(ModeGitHub, nil), Job{Private: true, Labels: []string{"ubuntu-latest", "windows-latest"}}, false, "", "mode:github"},
		{"custom label only", pol(ModeAuto, bill(5000, 2000)), Job{Labels: []string{"gpu"}}, true, "", "self-hosted-only"},
		{"nil billing take", pol(ModeAuto, nil), hosted, true, "ubuntu-latest", "billing-unknown"},
		{"nil billing leave", leaveUnknown(pol(ModeAuto, nil)), hosted, false, "", "billing-unknown"},
		{"stale take", pol(ModeAuto, stale), hosted, true, "ubuntu-latest", "billing-unknown"},
		{"stale leave", leaveUnknown(pol(ModeAuto, stale)), hosted, false, "", "billing-unknown"},
		{"not known flag", leaveUnknown(pol(ModeAuto, unknownFlag)), hosted, false, "", "billing-unknown"},
		{"zero AsOf", leaveUnknown(pol(ModeAuto, noAsOf)), hosted, false, "", "billing-unknown"},
		{"bogus on_unknown is take", weird(pol(ModeAuto, nil)), hosted, true, "ubuntu-latest", "billing-unknown"},
		{"empty on_unknown is take", func() Policy { p := pol(ModeAuto, nil); p.OnUnknown = ""; return p }(), hosted, true, "ubuntu-latest", "billing-unknown"},
		{"max age 0 disables staleness", func() Policy { p := pol(ModeAuto, stale); p.BillingMaxAge = 0; return p }(), hosted, false, "", "minutes-ok"},
		{"public with unknown billing still leaves", pol(ModeAuto, nil), Job{Labels: []string{"ubuntu-latest"}}, false, "", "public-repo"},
		{"default margin when percent 0", func() Policy { p := wasZero(pol(ModeAuto, bill(300, 2000))); p.MarginPercent = 0; return p }(), hosted, true, "ubuntu-latest", "minutes-low"},
		{"unknown mode treated as auto", pol(Mode(""), bill(101, 2000)), hosted, false, "", "minutes-ok"},
	}
	for _, c := range cases {
		got := Decide(c.p, c.j)
		if got.Take != c.take || got.HostedLabel != c.label || got.Reason != c.reason {
			t.Errorf("%s: got %+v, want take=%v label=%q reason=%q", c.name, got, c.take, c.label, c.reason)
		}
		if got.Reason == "" {
			t.Errorf("%s: empty reason", c.name)
		}
	}
}

func TestHostedLabel(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"self-hosted", "linux"}, ""},
		{[]string{"ubuntu"}, ""},
		{[]string{"ubuntu-latest"}, "ubuntu-latest"},
		{[]string{"x", "Ubuntu-22.04"}, "Ubuntu-22.04"},
		{[]string{"macos-14"}, "macos-14"},
		{[]string{"WINDOWS-2022"}, "WINDOWS-2022"},
		{[]string{"windows-latest", "ubuntu-latest"}, "windows-latest"},
	}
	for _, c := range cases {
		if got := HostedLabel(c.in); got != c.want {
			t.Errorf("HostedLabel(%v)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestMargin(t *testing.T) {
	cases := []struct{ inc, thr, pct, want int }{
		{2000, 100, 10, 200}, {0, 100, 10, 10}, {0, 0, 10, 1}, {0, 5, 10, 1}, {2000, 100, 0, 200}, {2000, 100, 50, 1000},
	}
	for _, c := range cases {
		if got := margin(c.inc, c.thr, c.pct); got != c.want {
			t.Errorf("margin(%d,%d,%d)=%d want %d", c.inc, c.thr, c.pct, got, c.want)
		}
	}
}

func TestDecide_NegativeThreshold(t *testing.T) {
	p := pol(ModeAuto, bill(0, 2000))
	p.Threshold = -5
	if got := Decide(p, hosted); got.Take || got.Reason != "minutes-ok" {
		t.Errorf("negative threshold is never reached (remaining >= 0): %+v", got)
	}
	p = pol(ModeAuto, bill(1, 2000))
	p.Threshold = -5
	if got := Decide(p, hosted); got.Take || got.Reason != "minutes-ok" {
		t.Errorf("remaining 1 with negative threshold: %+v", got)
	}
}

func TestDecide_FutureAsOfIsFreshAndKnown(t *testing.T) {
	b := bill(500, 2000)
	b.AsOf = now.Add(time.Hour)
	if got := Decide(pol(ModeAuto, b), hosted); got.Take || got.Reason != "minutes-ok" {
		t.Errorf("future AsOf must count as fresh/known: %+v", got)
	}
	b = bill(5, 2000)
	b.AsOf = now.Add(time.Hour)
	if got := Decide(pol(ModeAuto, b), hosted); !got.Take || got.Reason != "minutes-low" {
		t.Errorf("future AsOf low minutes: %+v", got)
	}
}

func TestServes(t *testing.T) {
	runner := []string{"self-hosted", "Linux", "ARM64"}
	for _, c := range []struct {
		job  []string
		want bool
	}{{nil, true}, {[]string{"Self-Hosted", "linux"}, true}, {[]string{"self-hosted", "gpu"}, false}, {[]string{"ubuntu-latest"}, false}} {
		if got := Serves(runner, c.job); got != c.want {
			t.Errorf("Serves(%v) = %v", c.job, got)
		}
	}
}
