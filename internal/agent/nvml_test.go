package agent

import "testing"

// A driver with 391 MiB in use and 203 reserved: v1 adds them up.
func TestNVMLMemory(t *testing.T) {
	const mib = 1 << 20
	v1 := func(_ uintptr, m *nvmlMemory) int32 {
		m.Total, m.Used = 8192*mib, 594*mib
		return 0
	}
	v2 := func(_ uintptr, m *nvmlMemory2) int32 {
		if m.Version != 0x02000028 { // nvmlMemory_v2 of nvml.h
			return 25 // NVML_ERROR_ARGUMENT_VERSION_MISMATCH
		}
		m.Total, m.Reserved, m.Used = 8192*mib, 203*mib, 391*mib
		return 0
	}
	fails := func(uintptr, *nvmlMemory2) int32 { return 3 } // NVML_ERROR_NOT_SUPPORTED
	for _, c := range []struct {
		name string
		v2   func(uintptr, *nvmlMemory2) int32
		used uint64
	}{{"v2", v2, 391}, {"no v2", nil, 594}, {"v2 refused", fails, 594}} {
		n := &NVIDIA{api: &nvmlAPI{
			count:       func(n *uint32) int32 { *n = 1; return 0 },
			handle:      func(uint32, *uintptr) int32 { return 0 },
			name:        func(uintptr, *byte, uint32) int32 { return 1 },
			utilization: func(uintptr, *nvmlUtilization) int32 { return 1 },
			memory:      v1,
			memory2:     c.v2,
			power:       func(uintptr, *uint32) int32 { return 1 },
			temperature: func(uintptr, uint32, *uint32) int32 { return 1 },
		}}
		n.once.Do(func() {})
		g := n.Sample(0)
		if len(g) != 1 || g[0].VRAMUsed == nil || *g[0].VRAMUsed != c.used*mib || *g[0].VRAMTotal != 8192*mib {
			t.Errorf("%s: %+v", c.name, g)
		}
	}
}
