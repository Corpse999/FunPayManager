//go:build windows

package plugins

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// limiter — Job Object: лимит памяти процесса, запрет порождения процессов
// (ActiveProcessLimit=1) и KILL_ON_JOB_CLOSE (дети умирают вместе с приложением).
type limiter struct {
	job windows.Handle
}

func applyHostAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func newLimiter(memLimit uint64) (*limiter, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE |
		windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	info.BasicLimitInformation.ActiveProcessLimit = 1
	if memLimit > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
		info.ProcessMemoryLimit = uintptr(memLimit)
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return &limiter{job: job}, nil
}

// assign помещает процесс в job.
func (l *limiter) assign(pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(l.job, h); err != nil {
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return nil
}

// info возвращает действующие лимиты job (для тестов).
func (l *limiter) info() (activeLimit uint32, memLimit uint64, killOnClose bool, err error) {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err = windows.QueryInformationJobObject(l.job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return
	}
	f := info.BasicLimitInformation.LimitFlags
	if f&windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS == 0 {
		activeLimit = 0
	} else {
		activeLimit = info.BasicLimitInformation.ActiveProcessLimit
	}
	return activeLimit, uint64(info.ProcessMemoryLimit), f&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE != 0, nil
}

// exceeded: на Windows превышение лимита выявляется по коду завершения (isOOMExit).
func (l *limiter) exceeded() bool { return false }

func (l *limiter) close() {
	if l != nil && l.job != 0 {
		windows.CloseHandle(l.job) // KILL_ON_JOB_CLOSE завершит процесс, если он ещё жив
		l.job = 0
	}
}

// isOOMExit: коды завершения, означающие нехватку памяти под лимитом job.
func isOOMExit(code int) bool {
	c := uint32(code)
	return c == 0xC0000017 /* STATUS_NO_MEMORY */ || c == 0xC000012D /* STATUS_COMMITMENT_LIMIT */
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}
