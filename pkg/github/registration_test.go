package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient_CreateRegistrationToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/owner/repo/actions/runners/registration-token" && r.Method == "POST" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token": "secret-token-123", "expires_at": "2026-10-06T22:00:00Z"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := NewClient("token", server.URL, server.Client())
	token, err := client.CreateRegistrationToken(context.Background(), "owner/repo", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if token != "secret-token-123" {
		t.Errorf("expected 'secret-token-123', got %s", token)
	}
}

func TestClient_GetActionsBilling(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/test-user/settings/billing/actions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_minutes_used": 142, "included_minutes": 2000, "total_paid_minutes_used": 0}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := NewClient("token", server.URL, server.Client())
	billing, err := client.GetActionsBilling(context.Background(), "test-user", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if billing.TotalMinutesUsed != 142 || billing.IncludedMinutes != 2000 {
		t.Errorf("unexpected billing data: %+v", billing)
	}
}

func TestClient_ListRunners(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/owner/repo/actions/runners" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"total_count": 1,
				"runners": [{"id": 42, "name": "runner-1", "os": "Linux", "status": "online", "busy": true}]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := NewClient("token", server.URL, server.Client())
	runners, err := client.ListRunners(context.Background(), "owner/repo", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(runners) != 1 || runners[0].Name != "runner-1" || !runners[0].Busy {
		t.Errorf("unexpected runners: %+v", runners)
	}
}

func billingServer(t *testing.T, legacy, usage string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/users/u/settings/billing/actions":
			if legacy == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(legacy))
		case "/users/u/settings/billing/usage/summary":
			if usage == "" {
				http.NotFound(w, r)
				return
			}
			if r.URL.Query().Get("product") != "Actions" || r.URL.Query().Get("year") == "" || r.URL.Query().Get("month") == "" {
				t.Errorf("unexpected query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(usage))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestGetActionsBilling_LegacyFirst(t *testing.T) {
	srv := billingServer(t, `{"total_minutes_used":142,"included_minutes":2000}`, "")
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", "")
	if err != nil {
		t.Fatal(err)
	}
	if !b.MinutesKnown || b.MinutesRemaining != 1858 || b.Source != "legacy" || b.AsOf.IsZero() {
		t.Fatalf("unexpected %+v", b)
	}
}

func TestGetActionsBilling_RemainingFloorsAtZero(t *testing.T) {
	srv := billingServer(t, `{"total_minutes_used":2500,"included_minutes":2000}`, "")
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", "")
	if err != nil || b.MinutesRemaining != 0 || !b.MinutesKnown {
		t.Fatalf("b=%+v err=%v", b, err)
	}
}

func TestGetActionsBilling_LegacyZeroIncludedUsesOverride(t *testing.T) {
	srv := billingServer(t, `{"total_minutes_used":100,"included_minutes":0}`, "")
	defer srv.Close()
	c := NewClient("t", srv.URL, srv.Client())
	b, _ := c.GetActionsBillingWithAllowance(context.Background(), "u", "", 500)
	if !b.MinutesKnown || b.MinutesRemaining != 400 || b.IncludedMinutes != 500 {
		t.Fatalf("unexpected %+v", b)
	}
	b, _ = c.GetActionsBilling(context.Background(), "u", "")
	if b.MinutesKnown {
		t.Fatalf("zero included without override must be unknown: %+v", b)
	}
}

const usageExhausted = `{"usageItems":[
 {"product":"Actions","sku":"actions_linux","unitType":"minutes","grossQuantity":1500,"discountQuantity":1000,"netQuantity":500},
 {"product":"Actions","sku":"actions_storage","unitType":"GigabyteHours","grossQuantity":9,"discountQuantity":0,"netQuantity":9}]}`

func TestGetActionsBilling_FallsBackToUsage_Exhausted(t *testing.T) {
	srv := billingServer(t, "", usageExhausted)
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Source != "usage" || !b.MinutesKnown || b.MinutesRemaining != 0 || b.TotalMinutesUsed != 1500 {
		t.Fatalf("unexpected %+v", b)
	}
}

func TestGetActionsBilling_UsageNoAllowance_Unknown(t *testing.T) {
	srv := billingServer(t, "", `{"usageItems":[{"product":"Actions","unitType":"minutes","grossQuantity":300,"discountQuantity":300,"netQuantity":0}]}`)
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", "")
	if err != nil || b.MinutesKnown || b.MinutesRemaining != 0 || b.Source != "usage" {
		t.Fatalf("b=%+v err=%v", b, err)
	}
}

func TestGetActionsBilling_UsageWithOverride(t *testing.T) {
	srv := billingServer(t, "", `{"usageItems":[{"product":"Actions","unitType":"minutes","grossQuantity":300,"discountQuantity":300,"netQuantity":0}]}`)
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBillingWithAllowance(context.Background(), "u", "", 2000)
	if err != nil || !b.MinutesKnown || b.MinutesRemaining != 1700 || b.IncludedMinutes != 2000 {
		t.Fatalf("b=%+v err=%v", b, err)
	}
}

func TestGetActionsBilling_BothFail_ReturnsError(t *testing.T) {
	srv := billingServer(t, "", "")
	defer srv.Close()
	if _, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", ""); err == nil {
		t.Fatal("expected error")
	}
}

func TestGetActionsBilling_PaidOnlySKU_NotExhaustion(t *testing.T) {
	srv := billingServer(t, "", `{"usageItems":[
 {"product":"Actions","sku":"actions_linux_larger","unitType":"minutes","grossQuantity":50,"discountQuantity":0,"netQuantity":50},
 {"product":"Actions","sku":"actions_linux","unitType":"minutes","grossQuantity":300,"discountQuantity":300,"netQuantity":0}]}`)
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", "")
	if err != nil || b.MinutesKnown || b.MinutesRemaining != 0 {
		t.Fatalf("paid-only SKU must not imply exhaustion: b=%+v err=%v", b, err)
	}
}

func TestGetActionsBilling_MixedDiscountedAndCharged_Exhausted(t *testing.T) {
	srv := billingServer(t, "", `{"usageItems":[
 {"product":"Actions","sku":"actions_linux_larger","unitType":"minutes","grossQuantity":50,"discountQuantity":0,"netQuantity":50},
 {"product":"Actions","sku":"actions_linux","unitType":"minutes","grossQuantity":1500,"discountQuantity":1000,"netQuantity":500}]}`)
	defer srv.Close()
	b, err := NewClient("t", srv.URL, srv.Client()).GetActionsBilling(context.Background(), "u", "")
	if err != nil || !b.MinutesKnown || b.MinutesRemaining != 0 {
		t.Fatalf("b=%+v err=%v", b, err)
	}
}
