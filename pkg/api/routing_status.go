package api

import (
	"time"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/routing"
	"github.com/el-j/run-zero/pkg/state"
)

// routingEnforced reports whether the scaler acts on routing.Decide. It is
// false: the setting is saved and displayed but nothing claims or leaves jobs
// based on it. Flip to true when the scaler consults routing.Decide (main plan Task 5).
const routingEnforced = false

// RoutingStatus is the routing block of /api/status and /api/fleet.
type RoutingStatus struct {
	Mode             string `json:"mode"`
	Threshold        int    `json:"threshold"`
	OnUnknown        string `json:"on_unknown"`
	MinutesRemaining int    `json:"minutes_remaining"`
	MinutesKnown     bool   `json:"minutes_known"`
	BillingOK        bool   `json:"billing_ok"`
	// Active is true only when the scaler enforces the routing decision; when
	// false the mode is saved but jobs are not (yet) routed by it.
	Active bool `json:"active"`
	// Effective is "github" or "run-zero": where a private hosted-label job would go
	// under the saved mode. Meaningful only when Active is true.
	Effective string `json:"effective"`
}

// FleetWithRouting is the fleet snapshot plus the routing block.
type FleetWithRouting struct {
	state.FleetState
	Routing RoutingStatus `json:"routing"`
}

func routingStatus(cfg *config.Config, st *state.State) RoutingStatus {
	snap := st.GetSnapshot()
	b := snap.ActionsBilling
	maxAge := time.Duration(cfg.ActionsBillingRefreshInterval) * 3 * time.Second
	now := time.Now()
	rs := RoutingStatus{Active: routingEnforced, Mode: cfg.RunnerMode, Threshold: cfg.MinutesThreshold, OnUnknown: cfg.MinutesOnUnknown}
	if b != nil {
		rs.MinutesRemaining = b.MinutesRemaining
		rs.MinutesKnown = b.MinutesKnown
		rs.BillingOK = b.MinutesKnown && !b.AsOf.IsZero() && (maxAge <= 0 || now.Sub(b.AsOf) <= maxAge)
	}
	d := routing.Decide(routing.Policy{
		Mode:          routing.Mode(cfg.RunnerMode),
		Threshold:     cfg.MinutesThreshold,
		MarginPercent: cfg.MinutesMarginPercent,
		OnUnknown:     cfg.MinutesOnUnknown,
		Billing:       b,
		Now:           now,
		BillingMaxAge: maxAge,
	}, routing.Job{Private: true, Labels: []string{"ubuntu-latest"}})
	rs.Effective = "github"
	if d.Take {
		rs.Effective = "run-zero"
	}
	return rs
}
