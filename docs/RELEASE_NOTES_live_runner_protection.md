# Release notes: a runner seen working is not stopped, golden VM builds clean up

`.github/workflows/release.yml` only lists commits. Copy these notes into the GitHub release.

## Fixed

- **Busy runners were stopped and their runs cancelled** when GitHub's runner list showed them as offline or
  not at all ([#154](https://github.com/el-j/run-zero/issues/154)). run-zero now also asks GitHub's job list
  and looks for the runner's worker process, again right before every stop. The rules are in the
  [README](../README.md#when-a-runner-is-stopped). This was tested against a simulated GitHub only.
  - Guaranteed: a runner whose worker process is seen in the look right before the stop is not stopped,
    whatever GitHub's runner list, `IDLE_TTL` or `RUNNER_BUSY_TIMEOUT_SECONDS` say. A job that GitHub lists
    on it protects it too, until 2 minutes of looks showed no worker process.
  - Guaranteed: a run is cancelled only if its runner ran on this host and verifiably no longer exists here.
  - **Not** guaranteed: a runner that cannot be looked into (UTM, an old bridge) is stopped once GitHub has
    shown neither it nor a job on it for 2 hours.
- **Failed golden VM builds left VMs running**, up to several named `runzero-vm-base-<arch>-building`. They
  are now deleted after every build, and when the bridge or the daemon stops or starts.
- **A starting bridge, or another build that finished, stopped the VM of a build in progress**, which failed
  with nothing but `exit status 1`. Builds now run one at a time, and errors show the end of the
  provisioning log.
- **`RUNNER_CPUS` and `RUNNER_MEMORY` had no effect on OrbStack VMs**: the command that set them was invalid.
- **A golden VM without Node.js could be put to use**, because a failed Node install did not fail the build.
- After cancelling a build and starting another, that one could not be cancelled.
- A build started in the dashboard no longer waits for start-up builds that wait for running jobs.
- Running the Go tests on a host with OrbStack no longer touches its VMs and containers.

## What changes when you upgrade

- **Restart the host bridge too.** An older bridge cannot look into VMs, and still stops builds when it starts.
- **All runner images are rebuilt once**, because the provisioning script changed. At start-up this waits up
  to 30 minutes for running jobs; the old images stay in use until then.
- OrbStack VMs now get the CPU and memory limits you configured. If VM jobs become slow or run out of memory,
  raise them.
- `RUNNER_BUSY_TIMEOUT_SECONDS` no longer stops a job that still runs. GitHub's own `timeout-minutes` does.
- Runs whose runner died before the upgrade are not cancelled and re-run: run-zero does so only for runners
  it has recorded in `hosted.json` in its state directory, which this version introduces.
- A runner that cannot be looked into and never registered is removed after 2 hours instead of minutes.
- Stopping the daemon or the bridge during a golden VM build can take up to a minute.
- A dead runner that GitHub still calls busy is stopped after about 5 minutes instead of 3.
- After a daemon restart, a runner GitHub does not list is stopped 3 minutes later instead of at once.
- A failed image build is not repeated at every start. Use *Retry* in the dashboard to repeat it at once.
