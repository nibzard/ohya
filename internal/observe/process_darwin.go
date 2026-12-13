package observe

import (
	"syscall"
	"unsafe"
)

const (
	procInfoCallPIDInfo = 0x2
	procPIDTaskInfo     = 0x4
)

type procTaskInfo struct {
	virtualSize      uint64
	residentSize     uint64
	totalUser        uint64
	totalSystem      uint64
	threadsUser      uint64
	threadsSystem    uint64
	policy           int32
	faults           int32
	pageins          int32
	cowFaults        int32
	messagesSent     int32
	messagesReceived int32
	syscallsMach     int32
	syscallsUnix     int32
	csw              int32
	threadnum        int32
	numrunning       int32
	priority         int32
}

func SelfCPUSeconds() (float64, bool) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, false
	}
	user := float64(ru.Utime.Sec) + float64(ru.Utime.Usec)/1e6
	sys := float64(ru.Stime.Sec) + float64(ru.Stime.Usec)/1e6
	return user + sys, true
}

func SelfRSSBytes() (float64, bool) {
	var info procTaskInfo
	size := unsafe.Sizeof(info)
	written, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoCallPIDInfo,
		uintptr(syscall.Getpid()), procPIDTaskInfo, 0, uintptr(unsafe.Pointer(&info)), size)
	if errno != 0 || written != size {
		return 0, false
	}
	return float64(info.residentSize), true
}
