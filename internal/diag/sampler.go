package diag

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Sampler measures PC host load for the adaptive quality engine: busy CPU
// percent (delta of GetSystemTimes samples) and memory-in-use percent. The
// receiver calls Sample once per quality-poll tick; CPUPercent returns 0 on
// the first call because a baseline is needed. Windows-only, like the rest of
// this package.
type Sampler struct {
	mu                             sync.Mutex
	hasPrev                        bool
	prevIdle, prevKernel, prevUser uint64
}

var procGetSystemTimes = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")

// CPUPercent returns the busy-CPU percentage since the previous call, or 0 on
// the first call (baseline) or when the query fails.
func (s *Sampler) CPUPercent() float64 {
	var idle, kernel, user windows.Filetime
	r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r1 == 0 {
		return 0
	}
	i, k, u := ftToU64(idle), ftToU64(kernel), ftToU64(user)

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPrev {
		s.prevIdle, s.prevKernel, s.prevUser = i, k, u
		s.hasPrev = true
		return 0
	}
	dIdle := i - s.prevIdle
	dKernel := k - s.prevKernel
	dUser := u - s.prevUser
	s.prevIdle, s.prevKernel, s.prevUser = i, k, u

	// Kernel time includes idle time on Windows; busy = (kernel+user) - idle.
	total := dKernel + dUser
	if total == 0 {
		return 0
	}
	busy := 100 * float64(total-dIdle) / float64(total)
	if busy < 0 {
		busy = 0
	}
	if busy > 100 {
		busy = 100
	}
	return busy
}

// RAMPercent returns the physical-memory-in-use percentage, or 0 when the
// query fails or total memory is unavailable.
func (s *Sampler) RAMPercent() float64 {
	var ms memoryStatus
	ms.length = uint32(unsafe.Sizeof(ms))
	procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if ms.totalPhys == 0 {
		return 0
	}
	used := float64(ms.totalPhys - ms.availPhys)
	return 100 * used / float64(ms.totalPhys)
}

// ftToU64 converts a FILETIME (100ns ticks since 1601) to a uint64.
func ftToU64(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}
