package agent

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/farravid/farranest/internal/agentproto"
)

var (
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemTimes    = kernel32.NewProc("GetSystemTimes")
	procGlobalMemStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64    = kernel32.NewProc("GetTickCount64")
	procGetSystemPowerSt  = kernel32.NewProc("GetSystemPowerStatus")
	procGetDriveType      = kernel32.NewProc("GetDriveTypeW")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

// Windows reads kernel32 and iphlpapi, which any account may call. The CPU's
// temperature is not measured: Windows only gives it through a third-party
// kernel driver. Disk I/O rates are not read either.
type Windows struct {
	NVIDIA *NVIDIA

	mu      sync.Mutex
	prevAt  time.Time
	prevCPU [2]uint64 // busy, total (100 ns units)
	prevNet [2]uint64
}

func NewSystem() System { return &Windows{NVIDIA: &NVIDIA{}} }

func ft(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }

// chassisWindows: a server SKU is a server; otherwise a battery means a
// laptop, no battery a desktop (Win32_SystemEnclosure would need WMI).
func chassisWindows() string {
	if windows.RtlGetVersion().ProductType != 1 { // VER_NT_WORKSTATION
		return "server"
	}
	var ps systemPowerStatus
	if r, _, _ := procGetSystemPowerSt.Call(uintptr(unsafe.Pointer(&ps))); r != 0 && ps.BatteryFlag != 128 && ps.BatteryFlag != 255 {
		return "laptop"
	}
	return "desktop"
}

// serverName: every Windows Server since 2016 is version 10.0, so its year only
// comes from the registry. On a workstation that value still says Windows 10
// on Windows 11.
func serverName() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return "Windows Server"
	}
	defer k.Close()
	if s, _, err := k.GetStringValue("ProductName"); err == nil && s != "" {
		return s
	}
	return "Windows Server"
}

func (w *Windows) Inventory() agentproto.Inventory {
	host, _ := os.Hostname()
	v := windows.RtlGetVersion()
	major := v.MajorVersion
	if major == 10 && v.BuildNumber >= 22000 {
		major = 11
	}
	name := fmt.Sprintf("Windows %d (build %d)", major, v.BuildNumber)
	if v.ProductType != 1 {
		name = fmt.Sprintf("%s (build %d)", serverName(), v.BuildNumber)
	}
	ch := chassisWindows()
	return agentproto.Inventory{Hostname: host, OS: "windows", OSVersion: name, Arch: runtime.GOARCH, Chassis: ch, Power: PowerFor(ch)}
}

func (w *Windows) Sample() agentproto.Metrics {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	dt := now.Sub(w.prevAt).Seconds()
	first := w.prevAt.IsZero()
	w.prevAt = now
	m := agentproto.Metrics{At: now.UnixMilli(), Disks: []agentproto.Disk{}, GPUs: []agentproto.GPU{}}
	m.CPU.Cores = runtime.NumCPU()

	var idle, kernel, user windows.Filetime
	if r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); r != 0 {
		total := ft(kernel) + ft(user) // kernel time includes idle
		busy := total - ft(idle)
		if !first && total > w.prevCPU[1] {
			m.CPU.Pct = f64(100 * max(0, float64(busy)-float64(w.prevCPU[0])) / float64(total-w.prevCPU[1]))
		}
		w.prevCPU = [2]uint64{busy, total}
	}
	if r, _, _ := procGetTickCount64.Call(); r != 0 {
		u := int64(r / 1000)
		m.UptimeSeconds = &u
	}
	ms := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if r, _, _ := procGlobalMemStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r != 0 && ms.TotalPhys > 0 {
		used := ms.TotalPhys - ms.AvailPhys
		m.Mem = agentproto.Mem{UsedBytes: used, TotalBytes: ms.TotalPhys, Pct: f64(100 * float64(used) / float64(ms.TotalPhys))}
	}
	// Not from GlobalMemoryStatusEx: its page file figures are memory promised
	// to programs, which they may never touch.
	m.Swap = winSwap()
	buf := make([]uint16, 256)
	if n, err := windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0]); err == nil {
		start := 0
		for i := 0; i < int(n); i++ {
			if buf[i] != 0 {
				continue
			}
			if i > start {
				root := &buf[start]
				if t, _, _ := procGetDriveType.Call(uintptr(unsafe.Pointer(root))); t == 3 { // DRIVE_FIXED
					var free, total, totalFree uint64
					if windows.GetDiskFreeSpaceEx(root, &free, &total, &totalFree) == nil && total > 0 {
						used := total - totalFree
						m.Disks = append(m.Disks, agentproto.Disk{Mount: windows.UTF16ToString(buf[start:i]), UsedBytes: used, TotalBytes: total, Pct: 100 * float64(used) / float64(total)})
					}
				}
			}
			start = i + 1
		}
	}
	if rx, tx, ok := winNet(); ok {
		if !first && dt > 0 && rx >= w.prevNet[0] && tx >= w.prevNet[1] {
			m.Net.RxBps = f64(float64(rx-w.prevNet[0]) / dt)
			m.Net.TxBps = f64(float64(tx-w.prevNet[1]) / dt)
		}
		w.prevNet = [2]uint64{rx, tx}
	}
	m.GPUs = append(m.GPUs, w.NVIDIA.Sample(0)...)
	return m
}

// winSwap is what the page files hold, the figure behind the performance
// counter "Paging File(_Total)\% Usage". Zero without a page file.
func winSwap() agentproto.Mem {
	buf := make([]byte, 4096)
	for {
		var n uint32
		err := windows.NtQuerySystemInformation(windows.SystemPageFileInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH && len(buf) < 1<<20 {
			buf = make([]byte, 2*len(buf))
			continue
		}
		if err != nil {
			return agentproto.Mem{}
		}
		return pageFiles(buf[:n], uint64(os.Getpagesize()))
	}
}

// winNet sums the octets of the network cards. Only hardware: what goes through
// a VPN or a virtual switch leaves through a card too, and would count twice.
// Connected or not: a card that came and went from the sum would show all it
// ever carried as traffic of that moment.
func winNet() (rx, tx uint64, ok bool) {
	var size uint32 = 15000
	for i := 0; i < 3; i++ {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER|windows.GAA_FLAG_INCLUDE_ALL_INTERFACES, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return 0, 0, false
		}
		for a := first; a != nil; a = a.Next {
			row := windows.MibIfRow2{InterfaceLuid: a.Luid}
			const hardware, filter = 1, 2 // bits of InterfaceAndOperStatusFlags
			if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row) == nil && row.InterfaceAndOperStatusFlags&(hardware|filter) == hardware {
				rx += row.InOctets
				tx += row.OutOctets
				ok = true
			}
		}
		return rx, tx, ok
	}
	return 0, 0, false
}
