// Package routing decides whether run-zero should TAKE a queued job (spawn a
// runner carrying the GitHub-hosted label) or LEAVE it to GitHub-hosted
// runners, based on the runner mode and remaining Actions minutes. It is pure
// logic and runs before the container-vs-VM policy in pkg/scheduling.
package routing
