package routing

import (
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

// Mode selects how jobs asking for a GitHub-hosted label are routed.
type Mode string

const (
	ModeAuto   Mode = "auto"
	ModeZero   Mode = "zero"
	ModeGitHub Mode = "github"
)

// DefaultMarginPercent is the hysteresis margin used when Policy.MarginPercent <= 0.
const DefaultMarginPercent = 10

// Policy is the routing configuration plus current billing knowledge.
type Policy struct {
	Mode          Mode
	Threshold     int
	MarginPercent int
	OnUnknown     string // "take" (default) or "leave"
	Billing       *state.ActionsBilling
	Now           time.Time
	BillingMaxAge time.Duration // 0 disables the staleness check
	WasZero       bool          // previous decision was Take, for hysteresis
}

// Job is the routing-relevant view of a queued job.
type Job struct {
	Private bool
	Labels  []string
}

// Decision is the outcome. Reason is always a short stable lowercase token.
type Decision struct {
	Take        bool
	HostedLabel string // set only on Take for jobs that asked for a hosted label
	Reason      string
}

// Decide returns whether run-zero should take the job or leave it to GitHub.
// Jobs without a hosted label, or that also carry self-hosted, are always taken.
func Decide(p Policy, j Job) Decision {
	label := HostedLabel(j.Labels)
	if label == "" || hasLabel(j.Labels, "self-hosted") {
		return Decision{Take: true, Reason: "self-hosted-only"}
	}
	switch p.Mode {
	case ModeZero:
		return Decision{Take: true, HostedLabel: label, Reason: "mode:zero"}
	case ModeGitHub:
		return Decision{Reason: "mode:github"}
	}
	// auto (and any unrecognised mode)
	if !j.Private {
		return Decision{Reason: "public-repo"}
	}
	if billingUnknown(p) {
		if strings.EqualFold(p.OnUnknown, "leave") {
			return Decision{Reason: "billing-unknown"}
		}
		return Decision{Take: true, HostedLabel: label, Reason: "billing-unknown"}
	}
	limit := p.Threshold
	if p.WasZero {
		limit += margin(p.Billing.IncludedMinutes, p.Threshold, p.MarginPercent)
	}
	if p.Billing.MinutesRemaining <= limit {
		return Decision{Take: true, HostedLabel: label, Reason: "minutes-low"}
	}
	return Decision{Reason: "minutes-ok"}
}

func billingUnknown(p Policy) bool {
	b := p.Billing
	if b == nil || !b.MinutesKnown || b.AsOf.IsZero() {
		return true
	}
	return p.BillingMaxAge > 0 && p.Now.Sub(b.AsOf) > p.BillingMaxAge
}

// margin is the hysteresis band above the threshold: pct% (DefaultMarginPercent
// when pct <= 0) of the plan's included minutes, or of max(threshold,1) when the
// plan size is unknown (included == 0). Integer division, never less than 1.
func margin(included, threshold, pct int) int {
	if pct <= 0 {
		pct = DefaultMarginPercent
	}
	base := included
	if base <= 0 {
		base = threshold
		if base < 1 {
			base = 1
		}
	}
	m := base * pct / 100
	if m < 1 {
		m = 1
	}
	return m
}

// HostedLabel returns the first label matching ubuntu-*, macos-* or windows-*
// (case-insensitive, original casing preserved), or "" if none.
func HostedLabel(labels []string) string {
	for _, l := range labels {
		lo := strings.ToLower(l)
		for _, pre := range []string{"ubuntu-", "macos-", "windows-"} {
			if strings.HasPrefix(lo, pre) {
				return l
			}
		}
	}
	return ""
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}
