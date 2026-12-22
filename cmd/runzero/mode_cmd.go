package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/config"
)

const defaultDashboardPort = 49505

// modeBaseURL resolves the daemon API base URL: an explicit --api wins,
// otherwise DASHBOARD_PORT from the environment/.env, otherwise the default.
func modeBaseURL(api, envFile string) string {
	if api != "" {
		return strings.TrimRight(api, "/")
	}
	port := defaultDashboardPort
	if dotEnv, err := config.LoadDotEnvFile(envFile); err == nil {
		env := config.CompositeEnv{Primary: config.OSEnv{}, Secondary: dotEnv}
		if v, ok := env.Lookup("DASHBOARD_PORT"); ok {
			if p, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && p > 0 {
				port = p
			}
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

type modeRouting struct {
	Mode             string `json:"mode"`
	Threshold        int    `json:"threshold"`
	OnUnknown        string `json:"on_unknown"`
	MinutesRemaining int    `json:"minutes_remaining"`
	MinutesKnown     bool   `json:"minutes_known"`
	BillingOK        bool   `json:"billing_ok"`
	// Active is absent (false) on older daemons, which save the mode without acting on it.
	Active    bool   `json:"active"`
	Effective string `json:"effective"`
}

// runMode implements `runzero mode [status|auto|zero|github] [flags]`.
func runMode(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runzero mode", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("config", ".env", "Path to .env configuration file")
	api := fs.String("api", "", "Dashboard API base URL (default http://127.0.0.1:<DASHBOARD_PORT>)")
	threshold := fs.Int("threshold", -1, "Remaining minutes at or below which run-zero takes hosted-label jobs")
	onUnknown := fs.String("on-unknown", "", "Behaviour when minutes are unknown: take|leave")
	included := fs.Int("included-minutes", -1, "Included Actions minutes of the plan")

	// Flags may appear before or after the positional mode argument.
	var positional []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	body, err := buildModeBody(positional, set, *threshold, *onUnknown, *included)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "[Error] %s\nusage: runzero mode [status|auto|zero|github] [--threshold N] [--on-unknown take|leave] [--included-minutes N] [--api URL] [--config FILE]\n", err.Error())
		return 2
	}

	base := modeBaseURL(*api, *envFile)
	client := &http.Client{Timeout: 10 * time.Second}

	if len(body) > 0 {
		if code := postModeSettings(client, base, body, stderr); code != 0 {
			return code
		}
	}
	return printModeStatus(client, base, stdout, stderr)
}

// buildModeBody validates the positional mode and setting flags and returns the
// settings payload; an error carries the usage message.
func buildModeBody(positional []string, set map[string]bool, threshold int, onUnknown string, included int) (map[string]any, error) {
	if len(positional) > 1 {
		return nil, errors.New("too many arguments")
	}
	body := map[string]any{}
	explicitStatus := len(positional) == 1 && positional[0] == "status"
	if len(positional) == 1 && !explicitStatus {
		switch positional[0] {
		case "auto", "zero", "github":
			body["runner_mode"] = positional[0]
		default:
			return nil, fmt.Errorf("invalid mode %q (want auto, zero or github)", positional[0])
		}
	}
	if set["threshold"] {
		if threshold < 0 {
			return nil, errors.New("--threshold must be >= 0")
		}
		body["minutes_threshold"] = threshold
	}
	if set["on-unknown"] {
		if onUnknown != "take" && onUnknown != "leave" {
			return nil, fmt.Errorf("invalid --on-unknown %q (want take or leave)", onUnknown)
		}
		body["minutes_on_unknown"] = onUnknown
	}
	if set["included-minutes"] {
		if included < 0 {
			return nil, errors.New("--included-minutes must be >= 0")
		}
		body["actions_included_minutes"] = included
	}
	if explicitStatus && len(body) > 0 {
		return nil, errors.New("'status' does not take setting flags")
	}
	return body, nil
}

func modeUnreachable(stderr io.Writer, base string, err error) int {
	_, _ = fmt.Fprintf(stderr, "[Error] the run-zero stack does not appear to be running at %s; start it with `make start` (%v)\n", base, err)
	return 1
}

func postModeSettings(client *http.Client, base string, body map[string]any, stderr io.Writer) int {
	payload, _ := json.Marshal(body)
	resp, err := client.Post(base+"/api/settings", "application/json", bytes.NewReader(payload))
	if err != nil {
		return modeUnreachable(stderr, base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return 0
	}
	msg := strings.TrimSpace(string(data))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	_, _ = fmt.Fprintf(stderr, "[Error] settings rejected (HTTP %d): %s\n", resp.StatusCode, msg)
	if resp.StatusCode == http.StatusBadRequest {
		return 2
	}
	return 1
}

func printModeStatus(client *http.Client, base string, stdout, stderr io.Writer) int {
	resp, err := client.Get(base + "/api/status")
	if err != nil {
		return modeUnreachable(stderr, base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = fmt.Fprintf(stderr, "[Error] GET /api/status returned HTTP %d\n", resp.StatusCode)
		return 1
	}
	var st struct {
		Routing *modeRouting `json:"routing"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		_, _ = fmt.Fprintf(stderr, "[Error] unexpected /api/status response: %v\n", err)
		return 1
	}
	if st.Routing == nil || st.Routing.Effective == "" {
		_, _ = fmt.Fprintln(stderr, "[Error] daemon returned no routing info; upgrade the run-zero stack")
		return 1
	}
	r := st.Routing
	remaining := "unknown"
	if r.MinutesKnown {
		remaining = strconv.Itoa(r.MinutesRemaining)
	}
	billing := "unavailable"
	if r.BillingOK {
		billing = "ok"
	}
	effective := "unknown (this daemon only saves the mode; upgrade the run-zero stack)"
	if r.Active {
		effective = "GitHub"
		if r.Effective == "run-zero" {
			effective = "run-zero"
		}
	}
	_, _ = fmt.Fprintf(stdout, "Mode:               %s\n", r.Mode)
	_, _ = fmt.Fprintf(stdout, "Threshold:          %d minutes\n", r.Threshold)
	_, _ = fmt.Fprintf(stdout, "On unknown minutes: %s\n", r.OnUnknown)
	_, _ = fmt.Fprintf(stdout, "Minutes remaining:  %s\n", remaining)
	_, _ = fmt.Fprintf(stdout, "Billing:            %s\n", billing)
	_, _ = fmt.Fprintf(stdout, "Effective runner:   %s\n", effective)
	if effective == "run-zero" {
		_, _ = fmt.Fprintln(stdout, "Note: it is unverified that GitHub hands ubuntu-latest jobs to a self-hosted runner carrying that label; run docs/superpowers/spikes/2026-12-09-label-claim-runbook.md first.")
	}
	return 0
}
