package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/el-j/run-zero/pkg/state"
)

type registrationTokenResponse struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

// RunnerRegistration represents a runner registered with GitHub Actions API.
type RunnerRegistration struct {
	// ID Unique registered runner identifier.
	ID int64 `json:"id"`
	// Name Registered runner name.
	Name string `json:"name"`
	// OS Operating system reported by the runner.
	OS string `json:"os,omitempty"`
	// Status Current registration status.
	Status string `json:"status"`
	// Busy Whether the runner is executing a job.
	Busy bool `json:"busy"`
	// Labels Labels assigned to the runner.
	Labels []string `json:"labels,omitempty"`
	// Scope Repository or organization scope of the registration.
	Scope string `json:"scope,omitempty"`
}

type actionsRunnersResponse struct {
	TotalCount int `json:"total_count"`
	Runners    []struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		OS     string `json:"os"`
		Status string `json:"status"`
		Busy   bool   `json:"busy"`
		Labels []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"labels"`
	} `json:"runners"`
}

// CreateRegistrationToken generates a short-lived runner registration token.
func (c *Client) CreateRegistrationToken(ctx context.Context, repo, org string) (string, error) {
	var endpoint string
	if repo != "" {
		endpoint = fmt.Sprintf("/repos/%s/actions/runners/registration-token", repo)
	} else if org != "" {
		endpoint = fmt.Sprintf("/orgs/%s/actions/runners/registration-token", org)
	} else {
		return "", fmt.Errorf("must provide either repo or org to create registration token")
	}

	var resp registrationTokenResponse
	if _, err := c.DoRequest(ctx, "POST", endpoint, nil, &resp); err != nil {
		return "", fmt.Errorf("failed creating runner registration token: %w", err)
	}

	if resp.Token == "" {
		return "", fmt.Errorf("received empty registration token from GitHub")
	}
	return resp.Token, nil
}

// GetActionsBilling retrieves current GitHub Actions billing statistics and
// derives the remaining minutes. It is GetActionsBillingWithAllowance with no
// plan allowance override.
func (c *Client) GetActionsBilling(ctx context.Context, owner, org string) (*state.ActionsBilling, error) {
	return c.GetActionsBillingWithAllowance(ctx, owner, org, 0)
}

type usageSummaryResponse struct {
	UsageItems []struct {
		Product       string  `json:"product"`
		UnitType      string  `json:"unitType"`
		GrossQuantity float64 `json:"grossQuantity"`
		DiscountQty   float64 `json:"discountQuantity"`
		NetQuantity   float64 `json:"netQuantity"`
	} `json:"usageItems"`
}

// GetActionsBillingWithAllowance is like GetActionsBilling but accepts the
// plan's included minutes (includedOverride, 0 = unset). The legacy
// /settings/billing/actions endpoint is tried first; if it fails the enhanced
// billing usage summary endpoint is used. The usage endpoint exposes no
// allowance, so MinutesKnown is true there only when includedOverride is set
// or net (paid) minutes show the allowance is exhausted.
func (c *Client) GetActionsBillingWithAllowance(ctx context.Context, owner, org string, includedOverride int) (*state.ActionsBilling, error) {
	var base, name string
	if org != "" {
		base, name = "/orgs/"+org, org
	} else if owner != "" {
		base, name = "/users/"+owner, owner
	} else {
		return nil, fmt.Errorf("must provide either owner or org to query actions billing")
	}

	var billing state.ActionsBilling
	_, legacyErr := c.DoRequest(ctx, "GET", base+"/settings/billing/actions", nil, &billing)
	var legacyResult *state.ActionsBilling
	if legacyErr == nil {
		if billing.IncludedMinutes == 0 && includedOverride > 0 {
			billing.IncludedMinutes = includedOverride
		}
		billing.Source = "legacy"
		billing.MinutesKnown = billing.IncludedMinutes > 0
		if billing.MinutesKnown {
			billing.MinutesRemaining = max(0, billing.IncludedMinutes-billing.TotalMinutesUsed)
		}
		billing.AsOf = c.now().UTC()
		if billing.MinutesKnown {
			return &billing, nil
		}
		// Legacy answered but reported no allowance (included_minutes == 0)
		// and no override is set: the enhanced usage endpoint may know better.
		// If it cannot help, return the legacy result as "unknown" rather than
		// fabricating numbers or failing a call that did succeed.
		legacyResult = &billing
	}
	if ctx.Err() != nil {
		if legacyResult != nil {
			return legacyResult, nil
		}
		return nil, fmt.Errorf("failed fetching actions billing: %w", errors.Join(legacyErr, ctx.Err()))
	}

	// Enhanced billing platform: /organizations/{org}/... or /users/{name}/...
	usageBase := "/users/" + name
	if org != "" {
		usageBase = "/organizations/" + name
	}
	now := c.now().UTC()
	endpoint := fmt.Sprintf("%s/settings/billing/usage/summary?product=Actions&year=%d&month=%d", usageBase, now.Year(), int(now.Month()))
	var usage usageSummaryResponse
	if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &usage); err != nil {
		if legacyResult != nil {
			return legacyResult, nil
		}
		return nil, fmt.Errorf("failed fetching actions billing: %w", errors.Join(legacyErr, err))
	}

	var used, net float64
	exhausted := false
	for _, it := range usage.UsageItems {
		if strings.EqualFold(it.Product, "Actions") && strings.EqualFold(it.UnitType, "minutes") {
			used += it.GrossQuantity
			net += it.NetQuantity
			// Free minutes were consumed and usage was still charged: the
			// allowance is spent. Paid-only SKUs (no discount) say nothing.
			if it.DiscountQty > 0 && it.NetQuantity > 0 {
				exhausted = true
			}
		}
	}
	out := &state.ActionsBilling{
		Source:           "usage",
		AsOf:             now,
		TotalMinutesUsed: int(used),
		IncludedMinutes:  includedOverride,
	}
	switch {
	case includedOverride > 0:
		out.MinutesKnown = true
		out.MinutesRemaining = max(0, includedOverride-out.TotalMinutesUsed)
	case exhausted:
		out.MinutesKnown = true // allowance exhausted, remaining stays 0
	}
	out.TotalPaidMinutesUsed = int(net)
	return out, nil
}

// ListRunners retrieves live runner registrations for a repository or organization.
func (c *Client) ListRunners(ctx context.Context, repo, org string) ([]RunnerRegistration, error) {
	var endpoint string
	var scope string
	if repo != "" {
		endpoint = fmt.Sprintf("/repos/%s/actions/runners?per_page=100", repo)
		scope = "repos/" + repo
	} else if org != "" {
		endpoint = fmt.Sprintf("/orgs/%s/actions/runners?per_page=100", org)
		scope = "orgs/" + org
	} else {
		return nil, fmt.Errorf("must provide either repo or org to list runners")
	}

	var resp actionsRunnersResponse
	if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &resp); err != nil {
		return nil, fmt.Errorf("failed listing GitHub runners: %w", err)
	}

	results := make([]RunnerRegistration, len(resp.Runners))
	for i, r := range resp.Runners {
		labels := make([]string, len(r.Labels))
		for j, l := range r.Labels {
			labels[j] = l.Name
		}
		results[i] = RunnerRegistration{
			ID:     r.ID,
			Name:   r.Name,
			OS:     r.OS,
			Status: r.Status,
			Busy:   r.Busy,
			Labels: labels,
			Scope:  scope,
		}
	}
	return results, nil
}

// ConvertToRunnerInfo maps a GitHub RunnerRegistration to the unified RunZero RunnerInfo model.
func (c *Client) ConvertToRunnerInfo(r RunnerRegistration) state.RunnerInfo {
	providerName := "github"
	instanceHost := "github.com"

	origin := "external"
	isCloud := false
	nameLower := strings.ToLower(r.Name)

	if strings.HasPrefix(nameLower, "runzero-") {
		origin = "local"
		isCloud = false
	} else if strings.Contains(nameLower, "github actions") || strings.Contains(nameLower, "hosted") {
		origin = "cloud"
		isCloud = true
	} else {
		for _, lbl := range r.Labels {
			lblLower := strings.ToLower(lbl)
			if strings.Contains(lblLower, "ubuntu-latest") || strings.Contains(lblLower, "macos-") || strings.Contains(lblLower, "windows-") {
				origin = "cloud"
				isCloud = true
				break
			}
		}
	}

	status := r.Status
	if r.Busy {
		status = "busy"
	}

	stateVal := "active"
	if status == "offline" {
		stateVal = "offline"
	}

	backend := "cloud-hosted"
	switch origin {
	case "local":
		backend = "docker"
	case "external":
		backend = "github-runner"
	}

	targetArch := "amd64"
	for _, lbl := range r.Labels {
		lblLower := strings.ToLower(lbl)
		if strings.Contains(lblLower, "arm64") || strings.Contains(lblLower, "aarch64") {
			targetArch = "arm64"
			break
		}
	}

	return state.RunnerInfo{
		ID:           fmt.Sprintf("gh-%d", r.ID),
		Name:         r.Name,
		Status:       status,
		State:        stateVal,
		TargetRepo:   r.Scope,
		TargetArch:   targetArch,
		Backend:      backend,
		Provider:     &providerName,
		ProviderInst: &instanceHost,
		Origin:       &origin,
		IsCloud:      isCloud,
		Tags:         r.Labels,
	}
}

// DeleteRunner removes a registered runner from a repository or organization.
func (c *Client) DeleteRunner(ctx context.Context, repo, org string, runnerID int64) error {
	var endpoint string
	if repo != "" {
		endpoint = fmt.Sprintf("/repos/%s/actions/runners/%d", repo, runnerID)
	} else if org != "" {
		endpoint = fmt.Sprintf("/orgs/%s/actions/runners/%d", org, runnerID)
	} else {
		return fmt.Errorf("must provide either repo or org to delete runner")
	}

	_, err := c.DoRequest(ctx, "DELETE", endpoint, nil, nil)
	return err
}
