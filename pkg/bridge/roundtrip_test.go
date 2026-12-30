package bridge

import (
	"context"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/state"
)

// capturingDriver records the spec the bridge hands to a VM driver.
type capturingDriver struct {
	mockDriver
	spec driver.RunnerSpec
}

func (c *capturingDriver) SpawnRunner(_ context.Context, spec driver.RunnerSpec) (*state.RunnerInfo, error) {
	c.spec = spec
	return &state.RunnerInfo{ID: "vm-1", Name: spec.Name}, nil
}

// The daemon's BridgeDriver and the bridge server must carry every field a VM
// driver needs: sizing, cache mounts, proxies and image, not only identity.
func TestBridgeRoundTrip_ForwardsTheWholeSpec(t *testing.T) {
	vm := &capturingDriver{mockDriver: mockDriver{backend: "multipass"}}
	s := newTestServer(t, "tok", map[string]driver.RunnerDriver{"multipass": vm})
	ts := httptest.NewServer(s)
	defer ts.Close()

	sent := driver.RunnerSpec{
		Name: "runzero-j1-r2-amd64-o__r-abc", Repo: "o/r", Arch: "amd64", Backend: "multipass",
		Labels: []string{"self-hosted", "vm"}, Token: "reg", Env: map[string]string{"A": "1"},
		CPUs: 3, MemoryMB: 4096, Mounts: map[string]string{"/host/npm": "/home/runner/.npm"},
		Proxies: true, ImageName: "22.04",
	}
	if _, err := driver.NewBridgeDriver(ts.URL, "multipass", "tok", ts.Client()).SpawnRunner(context.Background(), sent); err != nil {
		t.Fatalf("spawn through bridge: %v", err)
	}
	if !reflect.DeepEqual(vm.spec, sent) {
		t.Fatalf("spec changed in transit:\n got %+v\nwant %+v", vm.spec, sent)
	}
}

// The bridge protocol has one label list, so extra labels must be merged into it.
func TestBridgeRoundTrip_ForwardsExtraLabels(t *testing.T) {
	vm := &capturingDriver{mockDriver: mockDriver{backend: "multipass"}}
	ts := httptest.NewServer(newTestServer(t, "tok", map[string]driver.RunnerDriver{"multipass": vm}))
	defer ts.Close()

	spec := driver.RunnerSpec{Name: "n", Repo: "o/r", Labels: []string{"self-hosted"}, ExtraLabels: []string{"ubuntu-latest"}}
	if _, err := driver.NewBridgeDriver(ts.URL, "multipass", "tok", ts.Client()).SpawnRunner(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if want := []string{"self-hosted", "ubuntu-latest"}; !reflect.DeepEqual(vm.spec.Labels, want) {
		t.Fatalf("labels = %v, want %v", vm.spec.Labels, want)
	}
}

type workingDriver struct {
	mockDriver
	asked []string
}

func (d *workingDriver) WorkerActive(_ context.Context, r state.RunnerInfo) (active, known bool) {
	d.asked = append(d.asked, r.Name)
	return true, true
}

func (d *workingDriver) SpawnRunner(context.Context, driver.RunnerSpec) (*state.RunnerInfo, error) {
	return &state.RunnerInfo{ID: "vm-1", Name: "runzero-machine"}, nil
}

func TestBridgeRoundTrip_LivenessAndMachineName(t *testing.T) {
	vm := &workingDriver{}
	ts := httptest.NewServer(newTestServer(t, "tok", map[string]driver.RunnerDriver{"orbstack": vm, "docker": &mockDriver{}}))
	defer ts.Close()
	ctx := context.Background()
	b := driver.NewBridgeDriver(ts.URL, "orbstack", "tok", ts.Client())
	if info, err := b.SpawnRunner(ctx, driver.RunnerSpec{Name: "asked"}); err != nil || info.Name != "runzero-machine" {
		t.Errorf("%+v %v", info, err)
	}
	if active, known := b.WorkerActive(ctx, state.RunnerInfo{Name: "runzero-machine"}); !active || !known {
		t.Error("a working runner must be reported through the bridge")
	}
	for _, name := range []string{"", "x; rm -rf /"} {
		if _, known := b.WorkerActive(ctx, state.RunnerInfo{Name: name}); known {
			t.Errorf("%q: nothing can be known", name)
		}
	}
	if len(vm.asked) != 1 {
		t.Errorf("asked about %q", vm.asked)
	}
	for _, unable := range []string{"docker", "nope"} {
		if _, known := driver.NewBridgeDriver(ts.URL, unable, "tok", ts.Client()).WorkerActive(ctx, state.RunnerInfo{Name: "r"}); known {
			t.Errorf("%s cannot know", unable)
		}
	}
	if _, known := driver.NewBridgeDriver(ts.URL, "orbstack", "", ts.Client()).WorkerActive(ctx, state.RunnerInfo{Name: "r"}); known {
		t.Error("unauthorized")
	}
}
