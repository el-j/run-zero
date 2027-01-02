package config

// Config holds the validated configuration for the RunZero daemon engine.
type Config struct {
	AccessToken       string
	Owner             string
	Org               string
	ReposConfig       string
	AutoDiscover      bool
	ActiveDays        int
	DiscoveryInterval int
	RunnerBackend     string
	AutoRouteVM       bool
	VMTriggerLabels   []string
	RunnerArch        string
	ProxiesEnabled    bool
	CacheEnabled      bool
	HostCacheDir      string
	// ActionsCacheEnabled points runners at the local actions/cache server, which patches
	// the runner binary: experimental, off unless asked for, independent of CacheEnabled.
	ActionsCacheEnabled bool
	// ActionsCacheServerURL is the server's address as runners reach it, without a trailing slash.
	ActionsCacheServerURL         string
	MinRunners                    int
	MaxRunners                    int
	MaxRunnersMacOS               int
	MaxRunnersWindows             int
	PollInterval                  int
	RateLimitRefreshInterval      int
	ActionsBillingRefreshInterval int
	// RunnerMode routes hosted-label jobs: auto, zero or github (see pkg/routing).
	RunnerMode string
	// MinutesThreshold is the remaining Actions minutes at or below which auto mode takes jobs.
	MinutesThreshold int
	// MinutesOnUnknown is "take" or "leave": the auto-mode choice when billing is unknown.
	MinutesOnUnknown string
	// MinutesMarginPercent is the hysteresis margin, in percent of the plan's included minutes.
	MinutesMarginPercent int
	// LeaveGrace is how long (seconds) a left job is given to GitHub before run-zero takes it (auto mode, private repos).
	LeaveGrace int
	// IdleTTL is how long (seconds) a runner may be online without a job before it is reaped.
	IdleTTL int
	// ActionsIncludedMinutes overrides the plan allowance when the billing API cannot report it (0 = unset).
	ActionsIncludedMinutes int
	BusyTimeoutSeconds     int
	CleanupOnShutdown      bool
	NativeArchOverride     string
	DashboardEnabled       bool
	// ImageAutoHeal rebuilds missing runner images periodically (stale ones are only checked at startup).
	ImageAutoHeal       bool
	DashboardPort       int
	DashboardHost       string
	RepoPriority        string
	RunnerCPUs          int
	RunnerMemory        string
	GitLabURL           string
	GitLabToken         string
	GitLabGroup         string
	GitLabProjects      string
	ProvidersConfigFile string
	// RunnerSizing is "auto" (limit each runner's CPUs/memory) or "unlimited"
	// (no limits; every runner may claim every host core).
	RunnerSizing string
	// VMBackend is the VM engine for VM-routed jobs: auto (OrbStack, or the
	// engine RUNNER_BACKEND names), orbstack, wsl2 or multipass.
	VMBackend      string
	MultipassImage string
	WSLDistroBase  string
	WSLBaseTarball string
	WSLRunnerDir   string
}
