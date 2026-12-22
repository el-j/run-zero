package config

import (
	"strings"
	"testing"
)

func TestMinutesDefaults(t *testing.T) {
	cfg, err := LoadConfig(MapEnv{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.RunnerMode != "auto" || cfg.MinutesThreshold != 50 || cfg.MinutesOnUnknown != "take" ||
		cfg.MinutesMarginPercent != 10 || cfg.LeaveGrace != 90 || cfg.IdleTTL != 300 || cfg.ActionsIncludedMinutes != 0 {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestMinutesParsed(t *testing.T) {
	cfg, err := LoadConfig(MapEnv{
		"RUNNER_MODE": "GitHub", "MINUTES_THRESHOLD": "0", "MINUTES_ON_UNKNOWN": "leave",
		"MINUTES_MARGIN_PERCENT": "25", "LEAVE_GRACE": "10", "IDLE_TTL": "30", "ACTIONS_INCLUDED_MINUTES": "2000",
	})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.RunnerMode != "github" || cfg.MinutesThreshold != 0 || cfg.MinutesOnUnknown != "leave" ||
		cfg.MinutesMarginPercent != 25 || cfg.LeaveGrace != 10 || cfg.IdleTTL != 30 || cfg.ActionsIncludedMinutes != 2000 {
		t.Errorf("unexpected values: %+v", cfg)
	}
}

func TestMinutesInvalidNamesVariable(t *testing.T) {
	for name, val := range map[string]string{
		"RUNNER_MODE":              "bogus",
		"MINUTES_THRESHOLD":        "-1",
		"MINUTES_ON_UNKNOWN":       "maybe",
		"MINUTES_MARGIN_PERCENT":   "101",
		"LEAVE_GRACE":              "9",
		"IDLE_TTL":                 "29",
		"ACTIONS_INCLUDED_MINUTES": "-5",
	} {
		_, err := LoadConfig(MapEnv{name: val})
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: want error naming variable, got %v", name, val, err)
		}
	}
}
