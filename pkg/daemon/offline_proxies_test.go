package daemon

import (
	"errors"
	"net/http"

	"github.com/el-j/run-zero/pkg/cachehealth"
)

// offlineProxies refuses every proxy probe, so no daemon test reaches a real proxy.
type offlineProxies struct{}

func (offlineProxies) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("offline in tests")
}

func init() { cachehealth.SetDefaultClient(offlineProxies{}) }
