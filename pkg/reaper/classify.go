package reaper

// Classify decides what action to apply to a runner based on its age, how long
// it has been idle or busy and its GitHub registration status.
// Pure function: no I/O, strict age checks (>).
func Classify(ageSeconds, idleSeconds, busySeconds float64, reg *Registration, registryConclusive bool, timeouts Timeouts) Action {
	if reg == nil {
		if registryConclusive && ageSeconds > float64(timeouts.UnregisteredSeconds) {
			return ActionReapUnregistered
		}
		return ActionKeep
	}

	if reg.Status == "offline" && ageSeconds > float64(timeouts.UnregisteredSeconds) {
		return ActionReapUnregistered
	}

	if reg.Busy {
		if busySeconds > float64(timeouts.BusySeconds) {
			return ActionCheckStaleBusy
		}
		return ActionKeep
	}

	if idleSeconds > float64(timeouts.IdleSeconds) {
		return ActionReapIdle
	}

	return ActionKeep
}
