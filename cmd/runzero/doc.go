// Command runzero is the RunZero engine CLI. It runs the autoscaling daemon
// and provides the following subcommands:
//
//	doctor        check the host for the prerequisites of the stack
//	bridge        run the bridge between GitHub and the local runners
//	build-vm-base build the base VM image used by the runners
//	mode          show or change the runner routing mode via the daemon API
//	              (runzero mode [status|auto|zero|github] [--threshold N]
//	              [--on-unknown take|leave] [--included-minutes N])
//	              (that GitHub hands ubuntu-latest jobs to a self-hosted runner
//	              carrying that label is unverified until the label-claim
//	              runbook in docs/superpowers/spikes is run)
//	parity        check the autoscaler's scheduling decisions against the
//	              baseline scenarios and exit 1 on any drift
package main
