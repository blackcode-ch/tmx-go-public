//go:build windows

package codex

import (
	"fmt"
	"github.com/blackcode-ch/tmx-go/internal/hiddenexec"
	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
	"golang.org/x/sys/windows"
	"os/exec"
	"time"
	"unsafe"
)

const createNewProcessGroup = 0x00000200

func setProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = hiddenexec.Attributes(cmd.SysProcAttr)
	cmd.SysProcAttr.CreationFlags |= createNewProcessGroup | windows.CREATE_SUSPENDED
}

// Windows has no SIGTERM for console programs; both steps end the tree by PID.
func terminate(cmd *exec.Cmd) { killTree(cmd) }
func kill(cmd *exec.Cmd)      { killTree(cmd) }

// Assign the suspended child before it can create descendants. Closing the last
// job handle ends those descendants even after the original PID is gone.
func ownGroup(cmd *exec.Cmd) (func() error, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	closeJob := func() { _ = windows.CloseHandle(job) }
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err == nil {
		var attachErr error
		err = cmd.Process.WithHandle(func(handle uintptr) {
			attachErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
			if attachErr == nil {
				status, _, _ := windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess").Call(handle)
				if status != 0 {
					attachErr = fmt.Errorf("resume Codex: NTSTATUS %#x", status)
				}
			}
		})
		if err == nil {
			err = attachErr
		}
	}
	if err != nil {
		closeJob()
		return nil, err
	}
	return func() error {
		defer closeJob()
		if err := windows.TerminateJobObject(job, 1); err != nil {
			return err
		}
		// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, as specified by Win32.
		var counts struct {
			TotalUserTime, TotalKernelTime, PeriodUserTime, PeriodKernelTime int64
			PageFaults, TotalProcesses, ActiveProcesses, TerminatedProcesses uint32
		}
		until := time.Now().Add(2 * time.Second)
		for {
			if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&counts)), uint32(unsafe.Sizeof(counts)), nil); err != nil {
				return err
			}
			if counts.ActiveProcesses == 0 {
				return nil
			}
			if time.Now().After(until) {
				return fmt.Errorf("%d processes still active in Codex job", counts.ActiveProcesses)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}, nil
}

func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = sysinfo.KillStarted(cmd.Process)
}
