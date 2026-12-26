//go:build windows

package proc

import (
	"context"
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// jobs holds the job object of each running command. A job has no process group's signals: the whole
// tree is ended by terminating the job, and a job closed with the limit set ends it too, so the tree does
// not outlive this process.
var jobs sync.Map // *exec.Cmd -> windows.Handle

func ownGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return stopJob(cmd) }
}

func shareGroup(context.Context, *exec.Cmd) {}

// adopt puts the started command in a new job. A command that cannot be adopted is stopped alone.
// The command may start a child before it is adopted; that child is then outside the job.
func adopt(cmd *exec.Cmd) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)),
	); err != nil || assign(job, cmd) != nil {
		_ = windows.CloseHandle(job)
		return
	}
	jobs.Store(cmd, job)
}

func assign(job windows.Handle, cmd *exec.Cmd) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(proc)
	return windows.AssignProcessToJobObject(job, proc)
}

// release closes the job without ending what is left in it: the caller has already stopped the tree when
// it wants that.
func release(cmd *exec.Cmd) {
	v, ok := jobs.LoadAndDelete(cmd)
	if !ok {
		return
	}
	job := v.(windows.Handle)
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	_, _ = windows.SetInformationJobObject(
		job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)),
	)
	_ = windows.CloseHandle(job)
}

// There is no interrupt or terminate for a tree here: both end it at once.
func terminate(cmd *exec.Cmd) { _ = stopJob(cmd) }

func kill(cmd *exec.Cmd) { _ = stopJob(cmd) }

func stopJob(cmd *exec.Cmd) error {
	if v, ok := jobs.Load(cmd); ok {
		return windows.TerminateJobObject(v.(windows.Handle), 1)
	}
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
