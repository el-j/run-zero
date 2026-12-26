package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/el-j/run-zero/pkg/state"
)

// ListRunners queries GET /api/drivers/{backend}/runners on the bridge.
func (b *BridgeDriver) ListRunners(ctx context.Context) ([]state.RunnerInfo, error) {
	url := fmt.Sprintf("%s/api/drivers/%s/runners", b.baseURL, b.backend)
	req, err := b.newRequest(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var res struct {
		Runners []state.RunnerInfo `json:"runners"`
		Error   string             `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || res.Error != "" {
		return nil, fmt.Errorf("bridge list returned status %d: %s", resp.StatusCode, res.Error)
	}
	return res.Runners, nil
}

// WorkerActive asks POST /api/drivers/{backend}/worker on the bridge, which
// probes the VM on the host. A bridge without that endpoint knows nothing.
func (b *BridgeDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	body, _ := json.Marshal(runner)
	req, err := b.newRequest(ctx, http.MethodPost, fmt.Sprintf("%s/api/drivers/%s/worker", b.baseURL, b.backend), body)
	if err != nil {
		return false, false
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _ = resp.Body.Close() }()
	var res struct {
		Active bool `json:"active"`
		Known  bool `json:"known"`
	}
	if json.NewDecoder(resp.Body).Decode(&res) != nil || resp.StatusCode != http.StatusOK {
		return false, false
	}
	return res.Active, res.Known
}

// StopRunner calls POST /api/drivers/{backend}/stop on the bridge.
func (b *BridgeDriver) StopRunner(ctx context.Context, runnerID string) error {
	url := fmt.Sprintf("%s/api/drivers/%s/stop", b.baseURL, b.backend)
	body, _ := json.Marshal(map[string]string{"runner_id": runnerID})
	req, err := b.newRequest(ctx, http.MethodPost, url, body)
	if err != nil {
		return err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		if errBody.Error != "" {
			return fmt.Errorf("bridge stop returned status %d: %s", resp.StatusCode, errBody.Error)
		}
		return fmt.Errorf("bridge stop returned status %d", resp.StatusCode)
	}

	if b.store != nil {
		b.store.Unregister(runnerID)
	}
	return nil
}

// CleanupAll calls POST /api/drivers/{backend}/cleanup on the bridge.
func (b *BridgeDriver) CleanupAll(ctx context.Context) error {
	url := fmt.Sprintf("%s/api/drivers/%s/cleanup", b.baseURL, b.backend)
	req, err := b.newRequest(ctx, http.MethodPost, url, nil)
	if err != nil {
		return err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return nil
}
