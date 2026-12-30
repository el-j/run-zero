package reaper

// Classify decides what action to apply to a runner based on its age, how long
// it has been idle or busy, whether anything shows that it is working on a job,
// and its GitHub registration status.
// Pure function: no I/O, strict age checks (>).
//
// GitHub's runner list is not reliable: it has shown busy runners as offline, or
// not at all, for many minutes (#154). A working runner is therefore never
// reaped as unregistered or idle; only the busy timeout applies to it.
func Classify(ageSeconds, idleSeconds, busySeconds float64, working bool, reg *Registration, registryConclusive bool, timeouts Timeouts) Action {
	if working || (reg != nil && reg.Busy && reg.Status != "offline") {
		if busySeconds > float64(timeouts.BusySeconds) {
			return ActionCheckStaleBusy
		}
		return ActionKeep
	}

	if reg == nil {
		if registryConclusive && ageSeconds > float64(timeouts.UnregisteredSeconds) {
			return ActionReapUnregistered
		}
		return ActionKeep
	}

	if reg.Status == "offline" && ageSeconds > float64(timeouts.UnregisteredSeconds) {
		return ActionReapUnregistered
	}

	if !reg.Busy && idleSeconds > float64(timeouts.IdleSeconds) {
		return ActionReapIdle
	}

	return ActionKeep
}
