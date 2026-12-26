package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/el-j/run-zero/pkg/scheduling"
	"github.com/el-j/run-zero/pkg/state"
)

// BridgeDriver proxies runner lifecycle requests over HTTP to the Host VM Bridge.
type BridgeDriver struct {
	baseURL string
	backend string
	token   string
	client  *http.Client
	store   *InstanceStore

	readyMu sync.Mutex
	readyAt time.Time
	ready   bool
}

// NewBridgeDriver creates a client that calls the Host VM Bridge server.
func NewBridgeDriver(baseURL, backend, token string, client *http.Client, store ...*InstanceStore) *BridgeDriver {
	if baseURL == "" {
		baseURL = "http://host.docker.internal:49504"
	}
	if backend == "" {
		backend = "orbstack"
	}
	backend = strings.ToLower(strings.TrimSpace(backend))
	if client == nil {
		client = &http.Client{Timeout: bridgeRequestTimeout}
		if backend == KindTart {
			client.Timeout = tartBootTimeout + bridgeRequestTimeout
		}
	}
	var instStore *InstanceStore
	if len(store) > 0 {
		instStore = store[0]
	}
	return &BridgeDriver{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		backend: backend,
		token:   token,
		client:  client,
		store:   instStore,
	}
}

// Backend returns the target backend name.
func (b *BridgeDriver) Backend() string {
	return b.backend
}

// Supports reports whether the bridge backend can serve the target platform and arch.
func (b *BridgeDriver) Supports(platform, arch string) bool {
	p := strings.ToLower(strings.TrimSpace(platform))
	if b.backend == KindTart {
		a := strings.TrimSpace(arch)
		return p == scheduling.PlatformMacOS && (a == "" || a == "both" || normalizeArch(a) == "arm64") && b.hostReady()
	}
	return p == "" || p == scheduling.PlatformLinux
}

// hostReady reports whether the bridge offers this backend. The answer is kept for a while.
func (b *BridgeDriver) hostReady() bool {
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	if !b.readyAt.IsZero() && time.Since(b.readyAt) < bridgeReadyTTL {
		return b.ready
	}
	b.ready, b.readyAt = b.askReady(), time.Now()
	return b.ready
}

func (b *BridgeDriver) askReady() bool {
	ctx, cancel := context.WithTimeout(context.Background(), bridgeReadyTimeout)
	defer cancel()
	req, err := b.newRequest(ctx, http.MethodGet, b.baseURL+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	var health struct {
		Available []string `json:"available_vm_drivers"`
	}
	return json.NewDecoder(resp.Body).Decode(&health) == nil && slices.Contains(health.Available, b.backend)
}

// SupportedPlatforms returns the platforms supported by the bridge driver.
func (b *BridgeDriver) SupportedPlatforms() []string {
	return []string{b.platform()}
}

// platform is the guest platform of the backend.
func (b *BridgeDriver) platform() string {
	if b.backend == KindTart {
		return scheduling.PlatformMacOS
	}
	return scheduling.PlatformLinux
}

const (
	bridgeReadyTTL     = 30 * time.Second
	bridgeReadyTimeout = 5 * time.Second
)

// bridgeRequestTimeout bounds requests to the host bridge (a spawn waits for the
// VM to boot).
var bridgeRequestTimeout = 60 * time.Second

// newRequest builds a bridge request with the bearer token (when set) and, for
// a body, a JSON content type.
func (b *BridgeDriver) newRequest(ctx context.Context, method, url string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	return req, nil
}

// SpawnRunner invokes POST /api/drivers/{backend}/spawn on the bridge.
func (b *BridgeDriver) SpawnRunner(ctx context.Context, spec RunnerSpec) (*state.RunnerInfo, error) {
	url := fmt.Sprintf("%s/api/drivers/%s/spawn", b.baseURL, b.backend)
	payload := map[string]any{
		"repo":         spec.Repo,
		"arch":         spec.Arch,
		"labels":       strings.Join(spec.RegistrationLabels(), ","),
		"runner_token": spec.Token,
		"name":         spec.Name,
		"extra_env":    spec.Env,
		"cpus":         spec.CPUs,
		"memory_mb":    spec.MemoryMB,
		"mounts":       spec.Mounts,
		"proxies":      spec.Proxies,
		"image_name":   spec.ImageName,
	}
	// The payload holds only strings, numbers, booleans and string maps, so
	// marshaling cannot fail.
	body, _ := json.Marshal(payload)

	req, err := b.newRequest(ctx, http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		if errBody.Error != "" {
			return nil, fmt.Errorf("bridge spawn returned status %d: %s", resp.StatusCode, errBody.Error)
		}
		return nil, fmt.Errorf("bridge spawn returned status %d", resp.StatusCode)
	}

	var res struct {
		RunnerID string `json:"runner_id"`
		Name     string `json:"name"`
		Error    string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, fmt.Errorf("bridge spawn error: %s", res.Error)
	}

	name := res.Name
	if name == "" { // a bridge that does not say; every VM engine names its machines so
		name = orbstackMachineName(spec.Name)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	info := &state.RunnerInfo{
		ID:         res.RunnerID,
		Name:       name,
		Status:     "running",
		State:      "running",
		TargetRepo: spec.Repo,
		TargetArch: spec.Arch,
		Backend:    b.backend,
		Platform:   b.platform(),
		CreatedAt:  &now,
	}
	if b.store != nil {
		b.store.Register(*info)
	}
	return info, nil
}
