//go:build !windows

package subagent

type childJob struct{}

func attachChildJob(pid int) *childJob { return nil }

func (j *childJob) terminate() {}

func (j *childJob) close() {}
