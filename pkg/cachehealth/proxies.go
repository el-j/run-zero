package cachehealth

import (
	"net"
	"strconv"
)

// Proxy describes one local caching proxy and how to probe it.
type Proxy struct {
	Name        string // what it caches, e.g. "npm"
	Software    string // e.g. "Verdaccio"
	Port        int    // published on the host
	Service     string // compose service name on runner-network
	ServicePort int    // port inside runner-network
	Path        string // read-only GET that proves it serves
	// RunnerFacing is whether runners are pointed at it (docker/start.sh and the
	// VM guest setup). The registry mirror serves Docker daemon pulls only.
	RunnerFacing bool
}

// DefaultProxies lists the proxies docker-compose.yml starts, with the ports
// and probe paths docker/start.sh uses.
func DefaultProxies() []Proxy {
	return []Proxy{
		{Name: "npm", Software: "Verdaccio", Port: 49501, Service: "verdaccio", ServicePort: 4873, Path: "/", RunnerFacing: true},
		{Name: "go", Software: "Athens", Port: 49500, Service: "athens", ServicePort: 3000, Path: "/", RunnerFacing: true},
		{Name: "apt", Software: "apt-cacher-ng", Port: 49503, Service: "apt-cacher", ServicePort: 3142, Path: "/acng-report.html", RunnerFacing: true},
		{Name: "docker", Software: "registry mirror", Port: 49502, Service: "docker-mirror", ServicePort: 5000, Path: "/v2/"},
		{Name: "pip", Software: "devpi", Port: 49507, Service: "devpi", ServicePort: 3141, Path: "/+api", RunnerFacing: true},
		{Name: "cargo", Software: "kellnr", Port: 49506, Service: "kellnr", ServicePort: 8000, Path: "/api/v1/cratesio/config.json", RunnerFacing: true},
	}
}

// bases returns the base URLs to try, in order. A non-empty host (the
// CACHE_PROXY_HOST override) is the only candidate; otherwise the compose
// service name (the autoscaler runs on runner-network), then the Docker host
// alias, then localhost for a daemon running directly on the host.
func (p Proxy) bases(host string) []string {
	port := strconv.Itoa(p.Port)
	if host != "" {
		return []string{"http://" + net.JoinHostPort(host, port)}
	}
	return []string{
		"http://" + p.Service + ":" + strconv.Itoa(p.ServicePort),
		"http://host.docker.internal:" + port,
		"http://localhost:" + port,
	}
}
