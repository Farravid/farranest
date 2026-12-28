package agent

import (
	"sync"
	"time"
	"unsafe"

	"github.com/farravid/farranest/internal/agentproto"
)

// nvmlAPI is the handful of NVML calls Farranest makes. The library is loaded at
// run time without CGO: absent library means no NVIDIA GPU, not an error.
type nvmlAPI struct {
	init        func() int32
	count       func(*uint32) int32
	handle      func(uint32, *uintptr) int32
	name        func(uintptr, *byte, uint32) int32
	utilization func(uintptr, *nvmlUtilization) int32
	memory      func(uintptr, *nvmlMemory) int32
	memory2     func(uintptr, *nvmlMemory2) int32 // nil on a driver without it
	power       func(uintptr, *uint32) int32
	temperature func(uintptr, uint32, *uint32) int32
}

type nvmlUtilization struct{ GPU, Memory uint32 }
type nvmlMemory struct{ Total, Free, Used uint64 }

// nvmlMemory2 is nvmlMemory_v2_t of nvml.h: Used leaves out the memory the
// driver reserves, as nvidia-smi does, and v1 counts it in.
type nvmlMemory2 struct {
	Version                     uint32
	Total, Reserved, Free, Used uint64
}

// nvmlMemoryV2 is NVML_STRUCT_VERSION(Memory, 2).
const nvmlMemoryV2 = uint32(unsafe.Sizeof(nvmlMemory2{})) | 2<<24

func (api *nvmlAPI) vram(h uintptr) (used, total uint64, ok bool) {
	if api.memory2 != nil {
		m := nvmlMemory2{Version: nvmlMemoryV2}
		if api.memory2(h, &m) == 0 {
			return m.Used, m.Total, true
		}
	}
	var m nvmlMemory
	if api.memory(h, &m) == 0 {
		return m.Used, m.Total, true
	}
	return 0, 0, false
}

// NVIDIA samples every GPU NVML reports.
type NVIDIA struct {
	mu    sync.Mutex
	lib   *nvmlAPI  // the library, once found
	tried time.Time // the last attempt to start it
	api   *nvmlAPI  // the library, once started
}

func (n *NVIDIA) load() *nvmlAPI {
	n.mu.Lock()
	defer n.mu.Unlock()
	// At boot the agent can start before the driver is ready.
	if n.api != nil || time.Since(n.tried) < 5*time.Minute {
		return n.api
	}
	n.tried = time.Now()
	if n.lib == nil {
		n.lib, _ = loadNVML()
	}
	if n.lib != nil && n.lib.init() == 0 {
		n.api = n.lib
	}
	return n.api
}

func (n *NVIDIA) Sample(first int) []agentproto.GPU {
	api := n.load()
	if api == nil {
		return nil
	}
	var c uint32
	if api.count(&c) != 0 {
		return nil
	}
	var out []agentproto.GPU
	for i := uint32(0); i < c; i++ {
		var h uintptr
		if api.handle(i, &h) != 0 {
			continue
		}
		g := agentproto.GPU{Index: first + int(i), Vendor: "nvidia", Name: "NVIDIA GPU"}
		buf := make([]byte, 96)
		if api.name(h, &buf[0], uint32(len(buf))) == 0 {
			for j, b := range buf {
				if b == 0 {
					buf = buf[:j]
					break
				}
			}
			g.Name = string(buf)
		}
		var u nvmlUtilization
		if api.utilization(h, &u) == 0 {
			v := float64(u.GPU)
			g.BusyPct = &v
		}
		if used, total, ok := api.vram(h); ok {
			g.VRAMUsed, g.VRAMTotal = &used, &total
		}
		var mw uint32
		if api.power(h, &mw) == 0 {
			w := float64(mw) / 1000
			g.PowerW = &w
		}
		var t uint32
		if api.temperature(h, 0, &t) == 0 { // NVML_TEMPERATURE_GPU
			v := float64(t)
			g.TempC = &v
		}
		out = append(out, g)
	}
	return out
}
