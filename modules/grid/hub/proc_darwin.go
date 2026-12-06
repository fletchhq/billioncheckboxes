package hub

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// proc_info(PROC_INFO_CALL_PIDINFO, pid, PROC_PIDTASKINFO, 0, buf, size)
// fills a struct proc_taskinfo, whose second field is pti_resident_size.
// It is the call libproc's proc_pidinfo makes, issued directly so the build
// stays cgo-free.
const (
	procInfoCallPIDInfo = 2
	procPIDTaskInfo     = 4
	procTaskInfoSize    = 96
)

// processRSS is the resident set size, from the kernel's task info.
func processRSS() uint64 {
	var buf [procTaskInfoSize]byte
	//nolint:staticcheck // SA1019: the libSystem wrapper needs cgo; macOS is a dev host only.
	n, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, procInfoCallPIDInfo, uintptr(os.Getpid()),
		procPIDTaskInfo, 0, uintptr(unsafe.Pointer(&buf[0])), procTaskInfoSize)
	if errno != 0 || n != procTaskInfoSize {
		return 0
	}
	return *(*uint64)(unsafe.Pointer(&buf[8]))
}
