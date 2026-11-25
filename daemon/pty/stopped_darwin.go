package pty

// Check Darwin's process stop state after our SIGSTOP syscall. XNU's
// task_wait_locked(FALSE) waits for threads to leave CPUs, not for every blocked
// kernel operation to finish. The verified-private root-group sweep is retained;
// this observation alone is not claimed as proof against every in-flight fork.
func stoppedState(one Proc) (bool, error) {
	current := readProcessState(one.PID)
	if current.Dead || (current.Birth != "" && current.Birth != one.Identity.Birth) {
		return true, nil
	}
	if current.Err != nil {
		return false, current.Err
	}
	return current.Stopped, nil
}
