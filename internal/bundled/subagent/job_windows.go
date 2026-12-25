//go:build windows

package subagent

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// childJob keeps a subagent child process and everything it starts in a job
// that is terminated when the handle closes, so no child or shell outlives
// the parent g0lite process.
type childJob struct {
	handle windows.Handle
}

func attachChildJob(pid int) *childJob {
	if pid <= 0 {
		return nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil || job == 0 {
		return nil
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil || proc == 0 {
		_ = windows.CloseHandle(job)
		return nil
	}
	// AssignProcessToJobObject fails when nested jobs are unavailable; the
	// child then runs without a job and the normal process kill still applies.
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(proc)
		_ = windows.CloseHandle(job)
		return nil
	}
	_ = windows.CloseHandle(proc)
	return &childJob{handle: job}
}

func (j *childJob) terminate() {
	if j == nil || j.handle == 0 {
		return
	}
	_ = windows.TerminateJobObject(j.handle, 1)
}

func (j *childJob) close() {
	if j == nil || j.handle == 0 {
		return
	}
	_ = windows.TerminateJobObject(j.handle, 1)
	_ = windows.CloseHandle(j.handle)
	j.handle = 0
}
