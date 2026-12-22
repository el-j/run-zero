# Spike: local `actions/cache` server

Date: 2026-12-22 · Input for Task 8 of `docs/superpowers/plans/2026-12-09-minutes-fallback-and-actions-cache.md`.

**Status: experimental, opt-in (`ACTIONS_CACHE_ENABLED=false` by default). Works without GitHub in the loop; not yet run in a real GitHub job.** The open points are at the end.

## Choice

[falcondev-oss/github-actions-cache-server](https://github.com/falcondev-oss/github-actions-cache-server) 10.1.0 (MIT, amd64 and arm64), pinned by tag and digest in `docker-compose.yml`. Docs: <https://gha-cache-server.falcondev.io>.

| Question | Answer | Source |
|---|---|---|
| Protocol | Cache service v2 (Twirp), used by `actions/cache` v4+, `setup-*`, BuildKit `type=gha` | docs |
| Other requests to the same address (artifacts) | forwarded to `results-receiver.actions.githubusercontent.com` | docs, source |
| Repository scoping | `repository_id` and branch scopes from the job token; two repositories with the same key do not see each other | source, `make cache-e2e` |
| Upload and download links | work without a job token for whoever holds them | source |
| Token check | signature, issuer and expiry against GitHub's keys; a malformed token gets 401 | source, tried |
| Storage | plain files in one directory, metadata in SQLite | source, tried |
| Eviction | total size (least recently used first) and age | docs, source; not tried |
| Files deleted under the running server | become misses; on a macOS bind mount up to a few seconds later | source, `make cache-e2e` |

Because the server scopes keys itself, run-zero adds no namespace.

## Pointing a runner at it

An environment variable is not enough. In runner 2.339.1, `NodeScriptActionHandler` and `ContainerActionHandler` set `ACTIONS_RESULTS_URL` from the job message for every step. The server's docs offer two ways round that: their fork of the runner, or changing the variable's name inside `Runner.Worker.dll` to a same-length dummy. Ours is stricter than the documented command: the exact string has to occur once, or the runner stays stock.

We patch. A fork would put a third-party binary in charge of every job's secrets, and it was at 2.339.0 when we ship 2.339.1. The patch is made when a runner starts (`docker/actions-cache.sh`), not baked into images, so a runner stays stock when the cache is off or the server does not answer.

What the patch alone breaks: steps in `container:` jobs and container actions get only variables the runner names on the `docker` command line, and after the patch that is the dummy. `ACTIONS_RESULTS_URL` would be missing there, and `upload-artifact` needs it. The script therefore puts a small `docker` wrapper first in the runner's `PATH` that restores the name.

## Address

The port is published on `127.0.0.1` (`ACTIONS_CACHE_PUBLISH_ADDR`). The OrbStack rows below were tried with a loopback-bound port. Whether other engines reach one is unverified; if not, their runners stay stock.

The server builds upload and download links from one fixed address (`API_BASE_URL`), so every client must reach it under the same name. Default: `http://host.orb.internal:49508`.

| Client | Default address works? |
|---|---|
| Container on the host network, default bridge or a user network (OrbStack) | yes, tried |
| OrbStack VM | yes, tried |
| Container on a user network inside an OrbStack VM | yes, tried |
| Multipass, WSL2, Tart, Linux Docker Engine | name should not resolve; the script maps it to loopback or the default gateway in the hosts file. Not tried on real systems |
| Windows guests | same idea in PowerShell; never executed. In Parallels the default gateway may not be the host, in which case the runner stays stock |

Where the hosts file is used, job containers cannot resolve the name, so the wrapper gives them GitHub's address and they use GitHub's cache.

## Checked on 2026-12-22

- The variable name occurs exactly once in the 2.339.1 worker for linux-x64, linux-arm64 and osx-arm64.
- On linux-arm64 the script changes one byte, the patched worker still loads (it stops at the same argument check as the stock one), and turning the cache off restores the original file.
- Save, restore, repository scoping and purge against the pinned image (`make cache-e2e`), with unsigned tokens and signature checks off in the throwaway container.

## Not verified

1. A real GitHub job using the server through a patched runner, and GitHub's real job token passing the signature check.
2. The real `actions/cache` client against this server. Its compatibility is the upstream project's claim.
3. Artifact upload and download through the forwarding, including in `container:` jobs through the `docker` wrapper.
4. Anything in the table above marked as not tried, and the patch on macOS and Windows runners.
5. Whether GitHub objects to a changed runner binary. It does not support changing the cache address.
6. The `actions-cache` compose service started by `make start`, and the new checks in `make cache-smoke`. Only the compose file's validity and the target's dry run were checked: OrbStack restarted when the smoke test was tried, for a reason its logs do not show.
7. A rebuilt runner image and golden VM with the new start script. The script ran in a plain Debian container and in tests with stubbed commands.

To close 1–3, run `examples/workflows/runzero-cache-canary.yml` twice in a throwaway private repository. Expect `actions_cache_hit=true` in the second run, and `cache_requests_total` at `http://localhost:49508/metrics` to go up during both. Then upload an artifact once from a normal job and once from a `container:` job.
