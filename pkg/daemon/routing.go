package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/routing"
	"github.com/el-j/run-zero/pkg/state"
)

const (
	// routeMemory is how long a job unseen in GitHub's queue is remembered, so
	// failed polls do not restart its LEAVE_GRACE clock.
	routeMemory = 10 * time.Minute
	// billingMaxAgeIntervals is how many missed refreshes make billing unknown.
	billingMaxAgeIntervals = 3
	// nearThresholdBillingInterval is the billing refresh interval while the
	// remaining minutes are within twice the threshold.
	nearThresholdBillingInterval = time.Minute
	// billingRetryMin is the first pause after a failed billing request.
	billingRetryMin = time.Minute

	reasonGraceExpired      = "leave-grace-expired"
	reasonVisibilityUnknown = "visibility-unknown"
)

// jobRoute is what the scaler remembers about routing one job. It lives in
// memory only: after a restart the queue is decided afresh, which merely
// restarts the LEAVE_GRACE clock.
type jobRoute struct {
	queuedSince time.Time // first seen queued
	lastSeen    time.Time
	decision    routing.Decision
}

// routingPolicy is the routing configuration and billing currently in effect.
func (s *Scaler) routingPolicy() routing.Policy {
	cfg := s.conf()
	return routing.Policy{
		Mode:          routing.Mode(cfg.RunnerMode),
		Threshold:     cfg.MinutesThreshold,
		MarginPercent: cfg.MinutesMarginPercent,
		OnUnknown:     cfg.MinutesOnUnknown,
		Billing:       s.state.GetSnapshot().ActionsBilling,
		Now:           s.clock(),
		BillingMaxAge: billingMaxAgeIntervals * time.Duration(cfg.ActionsBillingRefreshInterval) * time.Second,
		WasZero:       s.state.RoutedToZero(),
	}
}

// routeJob decides whether run-zero takes a queued job or leaves it to
// GitHub-hosted runners, under the current mode and minutes. It is called for
// every queued job on every cycle, so mode and billing changes apply to jobs
// already waiting. A job auto mode leaves is taken once GitHub has not picked
// it up for LEAVE_GRACE; github mode and known-public repos are left for good.
func (s *Scaler) routeJob(job state.QueuedJob, repo string) routing.Decision {
	now := s.clock()
	private, known := s.visibility[repo]
	d := routing.Decide(s.routingPolicy(), routing.Job{Private: private, Labels: job.Labels})

	route, seen := s.routes[job.ID]
	if !seen {
		route.queuedSince = now
	}
	switch d.Reason {
	case routing.ReasonMinutesLow:
		s.state.SetRoutedToZero(true)
	case routing.ReasonMinutesOK:
		s.state.SetRoutedToZero(false)
	case routing.ReasonPublicRepo:
		if !known {
			d.Reason = reasonVisibilityUnknown
		}
	}
	if !d.Take && graceApplies(d.Reason) && now.Sub(route.queuedSince) >= time.Duration(s.conf().LeaveGrace)*time.Second {
		d = routing.Decision{Take: true, HostedLabel: routing.HostedLabel(job.Labels), Reason: reasonGraceExpired}
	}

	route.lastSeen, route.decision = now, d
	s.routes[job.ID] = route
	return d
}

// graceApplies reports whether a job left for reason may be taken after LEAVE_GRACE.
func graceApplies(reason string) bool {
	switch reason {
	case routing.ReasonMinutesOK, routing.ReasonBillingUnknown, reasonVisibilityUnknown:
		return true
	}
	return false
}

// routeRepoJobs decides every queued job of repo and stamps the reasons on
// jobs. A job already running keeps the reason it was routed by.
func (s *Scaler) routeRepoJobs(ctx context.Context, repo string, jobs []state.QueuedJob) {
	s.learnVisibility(ctx, repo, jobs)
	for i := range jobs {
		j := &jobs[i]
		if j.Status == "queued" {
			j.RouteReason = s.routeJob(*j, repo).Reason
		} else if route, ok := s.routes[j.ID]; ok {
			route.lastSeen = s.clock()
			s.routes[j.ID] = route
			j.RouteReason = route.decision.Reason
		}
	}
}

// learnVisibility records whether repo is private when one of its queued jobs
// asks for a hosted label.
func (s *Scaler) learnVisibility(ctx context.Context, repo string, jobs []state.QueuedJob) {
	for _, j := range jobs {
		if j.Status == "queued" && routing.AsksForHosted(j.Labels) {
			s.readVisibility(ctx, repo)
			return
		}
	}
}

// readVisibility looks up whether repo is private. A failed lookup is logged
// (once per retry window) and keeps the last known answer; without one, the
// repo's jobs are left as visibility-unknown until LEAVE_GRACE.
func (s *Scaler) readVisibility(ctx context.Context, repo string) {
	private, err := s.ghClient.IsPrivate(ctx, repo)
	if err == nil {
		s.visibility[repo] = private
	} else if s.since(s.visibilityLogged[repo]) >= github.VisibilityRetry {
		s.visibilityLogged[repo] = s.clock()
		s.state.AppendLog(fmt.Sprintf("[Autoscaler] ⚠️ Could not read the visibility of %s: %v", repo, err))
	}
}

// forgetOldRoutes drops jobs that have been gone from the queue for a while.
func (s *Scaler) forgetOldRoutes() {
	for id, route := range s.routes {
		if s.since(route.lastSeen) > routeMemory {
			delete(s.routes, id)
		}
	}
}

// splitLeft separates the jobs left to GitHub, which need none of our
// capacity, from the ones run-zero serves.
func (s *Scaler) splitLeft(jobs []state.QueuedJob) (ours, left []state.QueuedJob) {
	for _, j := range jobs {
		if route, ok := s.routes[j.ID]; ok && !route.decision.Take {
			left = append(left, j)
		} else {
			ours = append(ours, j)
		}
	}
	return ours, left
}

// refreshBilling re-reads the Actions minutes when they are due. A failure is
// logged and retried after a minute, then twice as long each time, up to
// ACTIONS_BILLING_REFRESH_INTERVAL.
func (s *Scaler) refreshBilling(ctx context.Context) {
	if s.conf().Owner == "" && s.conf().Org == "" {
		return // no account to ask
	}
	if s.clock().Before(s.billingRetryAt) || !s.lastBilling.IsZero() && s.since(s.lastBilling) < s.billingInterval() {
		return
	}
	billing, err := s.ghClient.GetActionsBillingWithAllowance(ctx, s.conf().Owner, s.conf().Org, s.conf().ActionsIncludedMinutes)
	if err != nil {
		maxDelay := time.Duration(s.conf().ActionsBillingRefreshInterval) * time.Second
		s.billingRetryDelay = min(max(2*s.billingRetryDelay, billingRetryMin), maxDelay)
		s.billingRetryAt = s.clock().Add(s.billingRetryDelay)
		s.state.AppendLog(fmt.Sprintf("[Autoscaler] ⚠️ Could not read the Actions minutes, next try in %s (see ACTIONS_BILLING_HOWTO.md): %s",
			s.billingRetryDelay, strings.ReplaceAll(err.Error(), "\n", "; ")))
		return
	}
	s.billingRetryDelay = 0
	s.lastBilling = s.clock()
	s.state.SetActionsBilling(billing)
}

// billingInterval is ACTIONS_BILLING_REFRESH_INTERVAL, shortened while the
// remaining minutes are close to the threshold.
func (s *Scaler) billingInterval() time.Duration {
	interval := time.Duration(s.conf().ActionsBillingRefreshInterval) * time.Second
	b := s.state.GetSnapshot().ActionsBilling
	if b != nil && b.MinutesKnown && b.MinutesRemaining <= 2*s.conf().MinutesThreshold {
		return min(interval, nearThresholdBillingInterval)
	}
	return interval
}
