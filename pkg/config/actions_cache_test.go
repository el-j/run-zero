package config

import (
	"strings"
	"testing"
)

// The local cache patches the runner binary, so it is off unless asked for by name.
func TestActionsCacheIsOptIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  MapEnv
		want bool
	}{
		{"off by default", MapEnv{}, false},
		{"not implied by CACHE_ENABLED", MapEnv{"CACHE_ENABLED": "true"}, false},
		{"blank counts as unset", MapEnv{"CACHE_ENABLED": "true", "ACTIONS_CACHE_ENABLED": ""}, false},
		{"explicitly off", MapEnv{"ACTIONS_CACHE_ENABLED": "no"}, false},
		{"explicitly on", MapEnv{"ACTIONS_CACHE_ENABLED": "1"}, true},
		{"on without the package caches", MapEnv{"CACHE_ENABLED": "false", "ACTIONS_CACHE_ENABLED": "true"}, true},
	} {
		cfg, err := LoadConfig(tc.env)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cfg.ActionsCacheEnabled != tc.want {
			t.Errorf("%s: ActionsCacheEnabled = %v, want %v", tc.name, cfg.ActionsCacheEnabled, tc.want)
		}
	}
	if _, err := LoadConfig(MapEnv{"ACTIONS_CACHE_ENABLED": "maybe"}); err == nil || !strings.Contains(err.Error(), "ACTIONS_CACHE_ENABLED") {
		t.Errorf("want an error naming ACTIONS_CACHE_ENABLED, got %v", err)
	}
}

func TestActionsCacheServerURL(t *testing.T) {
	for raw, want := range map[string]string{
		"":                          DefaultActionsCacheServerURL,
		"  http://10.0.0.5:49508 ":  "http://10.0.0.5:49508",
		"http://cache.lan:49508/":   "http://cache.lan:49508",
		"https://cache.example.com": "https://cache.example.com",
	} {
		cfg, err := LoadConfig(MapEnv{"ACTIONS_CACHE_SERVER_URL": raw})
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if cfg.ActionsCacheServerURL != want {
			t.Errorf("%q: got %q, want %q", raw, cfg.ActionsCacheServerURL, want)
		}
	}
	// The value reaches guest scripts and URLs built by the server: host and port only.
	for _, bad := range []string{"cache:49508", "ftp://cache", "http://", "http://h/path", `http://h";x`, "http://h:port", "x http://h", "http://h y"} {
		if _, err := LoadConfig(MapEnv{"ACTIONS_CACHE_SERVER_URL": bad}); err == nil || !strings.Contains(err.Error(), "ACTIONS_CACHE_SERVER_URL") {
			t.Errorf("%q: want an error naming the variable, got %v", bad, err)
		}
	}
}
