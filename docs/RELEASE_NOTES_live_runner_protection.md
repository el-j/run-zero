# Release notes: live runners are never stopped, golden VM builds clean up

`.github/workflows/release.yml` only lists commits. Copy these notes into the GitHub release.

## Fixed

- **Busy runners were stopped and their runs cancelled** when GitHub's runner list showed them as offline or
  not at all ([#154](https://github.com/el-j/run-zero/issues/154)). run-zero now also asks GitHub's job list
  and looks for the runner's worker process. A runner that works is kept, and a run is cancelled only once
  its runner verifiably no longer exists on the host. The rules are in the
  [README](../README.md#when-a-runner-is-stopped). This was tested against a simulated GitHub only.
- **Failed golden VM builds left VMs running**, up to several named `runzero-vm-base-<arch>-building`. They
  are now deleted after every build and when the bridge or the daemon starts.
- **A starting bridge, or another build that finished, stopped the VM of a build in progress**, which failed
  with nothing but `exit status 1`. Builds now run one at a time, and errors show the end of the
  provisioning log.
- **`RUNNER_CPUS` and `RUNNER_MEMORY` had no effect on OrbStack VMs**: the command that set them was invalid.
- Running the Go tests on a host with OrbStack no longer touches its VMs and containers.

## What changes when you upgrade

- **Restart the host bridge too.** An older bridge cannot look into VMs, and still stops builds when it starts.
- **All runner images are rebuilt once**, because the provisioning script changed. At start-up this waits up
  to 30 minutes for running jobs; the old images stay in use until then.
- OrbStack VMs now get the CPU and memory limits you configured. If VM jobs become slow or run out of memory,
  raise them.
- A dead runner that GitHub still calls busy is stopped after about 5 minutes instead of 3.
- After a daemon restart, a runner GitHub does not list is stopped 3 minutes later instead of at once.
- A failed image build is not repeated at every start. Use *Retry* in the dashboard to repeat it at once.
