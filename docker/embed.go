package docker

import _ "embed"

// ProvisionToolchainScript contains the shared toolchain provisioning bash script.
//
//go:embed provision-toolchain.sh
var ProvisionToolchainScript string

// ActionsCacheScript defines runzero_use_actions_cache, which points an unpacked
// runner at the local actions/cache server.
//
//go:embed actions-cache.sh
var ActionsCacheScript string
