package routing

import (
	"regexp"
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

// Decision reasons.
const (
	ReasonSelfHosted     = "self-hosted-only"
	ReasonCustomLabel    = "custom-label"
	ReasonModeZero       = "mode:zero"
	ReasonModeGitHub     = "mode:github"
	ReasonPublicRepo     = "public-repo"
	ReasonBillingUnknown = "billing-unknown"
	ReasonMinutesLow     = "minutes-low"
	ReasonMinutesOK      = "minutes-ok"
)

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
// Jobs that do not ask for a GitHub-hosted runner are always taken, and so are
// jobs that also ask for a custom label: no GitHub-hosted runner carries it, so
// leaving them would strand them.
func Decide(p Policy, j Job) Decision {
	if !AsksForHosted(j.Labels) {
		return Decision{Take: true, Reason: ReasonSelfHosted}
	}
	label := HostedLabel(j.Labels)
	if hasCustomLabel(j.Labels) {
		return Decision{Take: true, HostedLabel: label, Reason: ReasonCustomLabel}
	}
	switch p.Mode {
	case ModeZero:
		return Decision{Take: true, HostedLabel: label, Reason: ReasonModeZero}
	case ModeGitHub:
		return Decision{Reason: ReasonModeGitHub}
	}
	// auto (and any unrecognised mode)
	if !j.Private {
		return Decision{Reason: ReasonPublicRepo}
	}
	if billingUnknown(p) {
		if strings.EqualFold(p.OnUnknown, "leave") {
			return Decision{Reason: ReasonBillingUnknown}
		}
		return Decision{Take: true, HostedLabel: label, Reason: ReasonBillingUnknown}
	}
	limit := p.Threshold
	if p.WasZero {
		limit += margin(p.Billing.IncludedMinutes, p.Threshold, p.MarginPercent)
	}
	if p.Billing.MinutesRemaining <= limit {
		return Decision{Take: true, HostedLabel: label, Reason: ReasonMinutesLow}
	}
	return Decision{Reason: ReasonMinutesOK}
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
	}
	return max(base*pct/100, 1)
}

// hostedShape matches the label names GitHub uses for its own runners, such as
// ubuntu-latest, ubuntu-24.04-arm or macos-15-xlarge. It is strict, so custom
// names like macos-mini are not mistaken for hosted ones.
var hostedShape = regexp.MustCompile(`(?i)^(ubuntu|macos|windows)-(latest|slim|\d+(\.\d+)*)(-arm|-arm64|-intel|-xlarge|-large)?$`)

// HostedLabel returns the first GitHub-hosted runner label (case-insensitive,
// original casing preserved), or "" if none.
func HostedLabel(labels []string) string {
	for _, l := range labels {
		if hostedShape.MatchString(l) {
			return l
		}
	}
	return ""
}

// AsksForHosted reports whether a job with these labels asks for a
// GitHub-hosted runner: a hosted label without self-hosted.
func AsksForHosted(labels []string) bool {
	return HostedLabel(labels) != "" && !hasLabel(labels, "self-hosted")
}

// standardLabels are the OS and architecture labels GitHub itself assigns.
var standardLabels = []string{"linux", "windows", "macos", "x64", "x86", "arm", "arm64"}

// hasCustomLabel reports whether any label is neither GitHub-hosted nor standard.
func hasCustomLabel(labels []string) bool {
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if l != "" && HostedLabel([]string{l}) == "" && !hasLabel(standardLabels, l) {
			return true
		}
	}
	return false
}

// Serves reports whether GitHub can hand a job asking for jobLabels to a runner
// registered with runnerLabels: the runner must carry every one of them.
func Serves(runnerLabels, jobLabels []string) bool {
	for _, l := range jobLabels {
		if !hasLabel(runnerLabels, l) {
			return false
		}
	}
	return true
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}
