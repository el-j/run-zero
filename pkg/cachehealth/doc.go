// Package cachehealth reports whether the local dependency proxies (Verdaccio,
// Athens, apt-cacher-ng, the Docker registry mirror, devpi, kellnr) are
// reachable and how large the persistent cache folders are.
//
// Everything here is read-only and cheap: proxy probes are cached for 30
// seconds, folder sizes for five minutes under a hard time and entry budget.
// A number the proxy does not expose is reported as unknown, never guessed.
package cachehealth
