// Package diag implements the PC self-diagnostics / system test surfaced on
// the companion dashboard (SPEC §15.1). It measures what the pipeline actually
// depends on: ffmpeg on PATH, the virtual camera ring, CPU/RAM headroom, data
// disk space, and every active network adapter.
//
// Windows-only. Building this package on non-Windows platforms is unsupported.
package diag

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/mycam/mycam/internal/virtualcam"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// CPUInfo is a snapshot of the host processor.
type CPUInfo struct {
	Name    string `json:"name"`
	Threads int    `json:"threads"`
}

// RAMInfo is a snapshot of physical memory from GlobalMemoryStatusEx.
type RAMInfo struct {
	TotalGB     float64 `json:"total_gb"`
	AvailableGB float64 `json:"available_gb"`
}

// FFmpegInfo reports whether the H.264 decode pipeline's ffmpeg is on PATH.
type FFmpegInfo struct {
	Found   bool   `json:"found"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Err     string `json:"err,omitempty"`
}

// VCamInfo reports whether the virtual camera ring can be created and written.
type VCamInfo struct {
	OK  bool   `json:"ok"`
	Err string `json:"err,omitempty"`
}

// DiskInfo reports free space in the data directory.
type DiskInfo struct {
	Path   string  `json:"path"`
	FreeGB float64 `json:"free_gb"`
}

// NICInfo is one network adapter: link state, nominal speed, and addresses.
// Nominal speed is informational only; the real budget is measured by the E2E
// handshake and WebRTC congestion control, never assumed (SPEC §6).
type NICInfo struct {
	Name   string   `json:"name"`
	Up     bool     `json:"up"`
	TXMbps int64    `json:"tx_mbps,omitempty"`
	RXMbps int64    `json:"rx_mbps,omitempty"`
	IPs    []string `json:"ips"`
}

// PCReport is the full self-test result.
type PCReport struct {
	OS         string     `json:"os"`
	CPU        CPUInfo    `json:"cpu"`
	RAM        RAMInfo    `json:"ram"`
	FFmpeg     FFmpegInfo `json:"ffmpeg"`
	VCam       VCamInfo   `json:"vcam"`
	Disk       DiskInfo   `json:"disk"`
	NICs       []NICInfo  `json:"nics"`
	DecodeTier string     `json:"decode_tier"`
	Verdict    string     `json:"verdict"` // pass | warn | fail
	Issues     []string   `json:"issues"`
	Generated  time.Time  `json:"generated"`
}

// DecodeTier estimates the largest source resolution this CPU can decode in
// software based on thread count. It is an estimate and a floor, not a
// ceiling: phones do their own hardware encoding, so the PC decode tier only
// gates how high the session ladder may start (SPEC §3, ADR-003).
func DecodeTier(threads int) string {
	switch {
	case threads >= 12:
		return "4K capable"
	case threads >= 6:
		return "1080p capable"
	default:
		return "720p capable"
	}
}

// verdictFor folds the self-test facts into a verdict and issue list.
func verdictFor(f FFmpegInfo, v VCamInfo, diskGB float64, anyUp bool) (string, []string) {
	var issues []string
	if !f.Found {
		issues = append(issues, "ffmpeg not found on PATH: "+f.Err)
	}
	if !v.OK {
		issues = append(issues, "virtual camera ring failed: "+v.Err)
	}
	if diskGB < 2 {
		issues = append(issues, fmt.Sprintf("less than 2 GB free on data disk (%.1f GB)", diskGB))
	}
	if !anyUp {
		issues = append(issues, "no network adapter is up")
	}
	if !f.Found {
		return "fail", issues
	}
	if len(issues) > 0 {
		return "warn", issues
	}
	return "pass", nil
}

// RunPC runs the full self-test and returns the report.
func RunPC(dataDir string) PCReport {
	rep := PCReport{
		OS:         runtime.GOOS,
		CPU:        cpuInfo(),
		RAM:        ramInfo(),
		FFmpeg:     ffmpegInfo(),
		VCam:       vcamInfo(),
		Disk:       diskInfo(dataDir),
		NICs:       nicInfo(),
		DecodeTier: DecodeTier(runtime.NumCPU()),
		Generated:  time.Now(),
	}
	anyUp := false
	for _, n := range rep.NICs {
		if n.Up {
			anyUp = true
			break
		}
	}
	rep.Verdict, rep.Issues = verdictFor(rep.FFmpeg, rep.VCam, rep.Disk.FreeGB, anyUp)
	return rep
}

// cpuInfo reads the processor name from the registry and reports the logical
// thread count from runtime.
func cpuInfo() CPUInfo {
	name := os.Getenv("PROCESSOR_IDENTIFIER")
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err == nil {
		if v, _, err := k.GetStringValue("ProcessorNameString"); err == nil {
			name = strings.TrimSpace(v)
		}
		k.Close()
	}
	return CPUInfo{Name: name, Threads: runtime.NumCPU()}
}

// memoryStatus mirrors the legacy MEMORYSTATUS struct (GlobalMemoryStatus).
// SIZE_T is 8 bytes on the amd64 targets this project builds for.
type memoryStatus struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

var procGlobalMemoryStatus = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatus")

// ramInfo reads physical memory totals via GlobalMemoryStatus. The modern
// GlobalMemoryStatusEx returns ERROR_INVALID_PARAMETER on some systems, so the
// legacy (but still exported) variant is used here.
func ramInfo() RAMInfo {
	var ms memoryStatus
	ms.length = uint32(unsafe.Sizeof(ms))
	procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if ms.totalPhys == 0 {
		return RAMInfo{}
	}
	return RAMInfo{
		TotalGB:     float64(ms.totalPhys) / 1e9,
		AvailableGB: float64(ms.availPhys) / 1e9,
	}
}

// ffmpegInfo resolves ffmpeg on PATH and grabs its version banner.
func ffmpegInfo() FFmpegInfo {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return FFmpegInfo{Found: false, Err: err.Error()}
	}
	out, err := exec.Command(path, "-version").Output()
	if err != nil {
		return FFmpegInfo{Found: true, Path: path, Err: "version check: " + err.Error()}
	}
	first := strings.SplitN(string(out), "\n", 2)[0]
	return FFmpegInfo{Found: true, Path: path, Version: strings.TrimSpace(first)}
}

// vcamInfo creates a throwaway ring with a distinct name (so the live
// "MyCamVcam" feed is never touched) and writes one frame.
func vcamInfo() VCamInfo {
	w, err := virtualcam.New("MyCamDiagProbe", virtualcam.Config{Width: 128, Height: 64, FPS: 1})
	if err != nil {
		return VCamInfo{OK: false, Err: err.Error()}
	}
	defer w.Close()
	if err := w.Write(make([]byte, w.FrameBytes())); err != nil {
		return VCamInfo{OK: false, Err: err.Error()}
	}
	return VCamInfo{OK: true}
}

// diskInfo reports free space for the data directory (defaults to cwd).
func diskInfo(dir string) DiskInfo {
	if dir == "" {
		dir, _ = os.Getwd()
	}
	dirp, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return DiskInfo{Path: dir}
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(dirp, &free, &total, &totalFree); err != nil {
		return DiskInfo{Path: dir}
	}
	return DiskInfo{Path: dir, FreeGB: float64(free) / 1e9}
}

// nicInfo enumerates adapters via GetAdaptersAddresses: friendly name, link
// state, nominal speed, and unicast addresses.
func nicInfo() []NICInfo {
	out := make([]NICInfo, 0, 4)
	size := uint32(0)
	// Sizing call: returns ERROR_BUFFER_OVERFLOW and sets size. Any other
	// error, or a zero size, means the enumeration is unavailable.
	if err := windows.GetAdaptersAddresses(0, windows.GAA_FLAG_INCLUDE_PREFIX, 0, nil, &size); err != nil && size == 0 {
		return out
	}
	if size == 0 {
		return out
	}
	buf := make([]byte, size)
	aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
	if err := windows.GetAdaptersAddresses(0, windows.GAA_FLAG_INCLUDE_PREFIX, 0, aa, &size); err != nil {
		return out
	}
	for ; aa != nil; aa = aa.Next {
		n := NICInfo{Name: windows.UTF16PtrToString(aa.FriendlyName)}
		n.Up = aa.OperStatus == windows.IfOperStatusUp
		if n.Up {
			n.TXMbps = int64(aa.TransmitLinkSpeed) / 1e6
			n.RXMbps = int64(aa.ReceiveLinkSpeed) / 1e6
		}
		for ua := aa.FirstUnicastAddress; ua != nil; ua = ua.Next {
			if ua.Address.Sockaddr == nil {
				continue
			}
			sa, err := ua.Address.Sockaddr.Sockaddr()
			if err != nil {
				continue
			}
			switch s := sa.(type) {
			case *syscall.SockaddrInet4:
				n.IPs = append(n.IPs, net.IP(s.Addr[:]).String())
			case *syscall.SockaddrInet6:
				n.IPs = append(n.IPs, net.IP(s.Addr[:]).String())
			}
		}
		out = append(out, n)
	}
	return out
}
