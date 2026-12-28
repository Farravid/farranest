package agent

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func loadNVML() (*nvmlAPI, error) {
	// Only from System32, where the driver leaves it: the default search also
	// tries folders of the PATH, which other programs can write to.
	dll, err := windows.LoadLibraryEx("nvml.dll", 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return nil, err
	}
	ps := map[string]uintptr{}
	for _, n := range []string{"nvmlInit_v2", "nvmlDeviceGetCount_v2", "nvmlDeviceGetHandleByIndex_v2", "nvmlDeviceGetName",
		"nvmlDeviceGetUtilizationRates", "nvmlDeviceGetMemoryInfo", "nvmlDeviceGetPowerUsage", "nvmlDeviceGetTemperature"} {
		if ps[n], err = windows.GetProcAddress(dll, n); err != nil {
			return nil, err
		}
	}
	call := func(p uintptr, args ...uintptr) int32 {
		r, _, _ := syscall.SyscallN(p, args...)
		return int32(r)
	}
	api := &nvmlAPI{
		init:  func() int32 { return call(ps["nvmlInit_v2"]) },
		count: func(c *uint32) int32 { return call(ps["nvmlDeviceGetCount_v2"], uintptr(unsafe.Pointer(c))) },
		handle: func(i uint32, h *uintptr) int32 {
			return call(ps["nvmlDeviceGetHandleByIndex_v2"], uintptr(i), uintptr(unsafe.Pointer(h)))
		},
		name: func(h uintptr, b *byte, n uint32) int32 {
			return call(ps["nvmlDeviceGetName"], h, uintptr(unsafe.Pointer(b)), uintptr(n))
		},
		utilization: func(h uintptr, u *nvmlUtilization) int32 {
			return call(ps["nvmlDeviceGetUtilizationRates"], h, uintptr(unsafe.Pointer(u)))
		},
		memory: func(h uintptr, m *nvmlMemory) int32 {
			return call(ps["nvmlDeviceGetMemoryInfo"], h, uintptr(unsafe.Pointer(m)))
		},
		power: func(h uintptr, w *uint32) int32 {
			return call(ps["nvmlDeviceGetPowerUsage"], h, uintptr(unsafe.Pointer(w)))
		},
		temperature: func(h uintptr, s uint32, t *uint32) int32 {
			return call(ps["nvmlDeviceGetTemperature"], h, uintptr(s), uintptr(unsafe.Pointer(t)))
		},
	}
	if p, err := windows.GetProcAddress(dll, "nvmlDeviceGetMemoryInfo_v2"); err == nil {
		api.memory2 = func(h uintptr, m *nvmlMemory2) int32 { return call(p, h, uintptr(unsafe.Pointer(m))) }
	}
	return api, nil
}
