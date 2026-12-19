package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// HostStats is a machine's self-reported health snapshot: agents attach it to
// registration and (refreshed) to heartbeats; the server collects its own for
// the dashboard's control-center panel. Everything is best-effort — a field a
// platform can't provide is simply omitted.
type HostStats struct {
	OSVersion   string     `json:"os_version,omitempty"`
	MemTotal    uint64     `json:"mem_total,omitempty"` // bytes
	MemFree     uint64     `json:"mem_free,omitempty"`  // bytes (available)
	NumCPU      int        `json:"num_cpu,omitempty"`
	Load        []float64  `json:"load,omitempty"`        // 1/5/15-minute averages
	HostUptime  int64      `json:"host_uptime,omitempty"` // seconds since machine boot
	Disks       []DiskStat `json:"disks,omitempty"`
	CollectedAt int64      `json:"collected_at,omitempty"`
}

// DiskStat is one mounted filesystem backed by a real device.
type DiskStat struct {
	Mount string `json:"mount"`
	Total uint64 `json:"total"` // bytes
	Free  uint64 `json:"free"`  // bytes
}

func collectHostStats() HostStats {
	st := HostStats{CollectedAt: time.Now().Unix(), NumCPU: runtime.NumCPU()}
	switch runtime.GOOS {
	case "darwin":
		if v := runOut("sw_vers", "-productVersion"); v != "" {
			st.OSVersion = "macOS " + v
		}
		if v, err := strconv.ParseUint(runOut("sysctl", "-n", "hw.memsize"), 10, 64); err == nil {
			st.MemTotal = v
		}
		st.MemFree = darwinMemFree()
		st.Load = darwinLoad()
		st.HostUptime = darwinUptime()
		st.Disks = unixDisks()
	case "linux":
		st.OSVersion = linuxOSVersion()
		st.MemTotal, st.MemFree = linuxMem()
		st.Load = linuxLoad()
		st.HostUptime = linuxUptime()
		st.Disks = unixDisks()
	case "windows":
		st.OSVersion = runOut("cmd", "/c", "ver")
		st.MemTotal, st.MemFree = windowsMem()
		st.Disks = windowsDisks()
	}
	return st
}

// darwinLoad parses `sysctl -n vm.loadavg` → "{ 2.48 5.11 5.53 }".
func darwinLoad() []float64 {
	fields := strings.Fields(strings.Trim(runOut("sysctl", "-n", "vm.loadavg"), "{} "))
	return parseLoads(fields)
}

// darwinUptime parses `sysctl -n kern.boottime` → "{ sec = 1752986413, usec = … }".
func darwinUptime() int64 {
	out := runOut("sysctl", "-n", "kern.boottime")
	m := regexp.MustCompile(`sec\s*=\s*(\d+)`).FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	boot, _ := strconv.ParseInt(m[1], 10, 64)
	if boot == 0 {
		return 0
	}
	return time.Now().Unix() - boot
}

func linuxLoad() []float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(b))
	return parseLoads(fields)
}

func linuxUptime() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	up, _ := strconv.ParseFloat(fields[0], 64)
	return int64(up)
}

func parseLoads(fields []string) []float64 {
	var loads []float64
	for _, f := range fields {
		if len(loads) == 3 {
			break
		}
		if v, err := strconv.ParseFloat(f, 64); err == nil {
			loads = append(loads, v)
		}
	}
	if len(loads) != 3 {
		return nil
	}
	return loads
}

// runOut runs a command with a short timeout and returns trimmed stdout ("" on
// any failure).
func runOut(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// darwinMemFree approximates available memory from vm_stat: free + inactive
// pages (inactive is reclaimable, matching how Activity Monitor thinks).
func darwinMemFree() uint64 {
	out := runOut("vm_stat")
	if out == "" {
		return 0
	}
	pageSize := uint64(4096)
	var free, inactive uint64
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(line, "page size of"):
			for _, f := range strings.Fields(line) {
				if n, err := strconv.ParseUint(f, 10, 64); err == nil {
					pageSize = n
				}
			}
		case strings.HasPrefix(line, "Pages free:"):
			free = vmStatValue(line)
		case strings.HasPrefix(line, "Pages inactive:"):
			inactive = vmStatValue(line)
		}
	}
	return (free + inactive) * pageSize
}

func vmStatValue(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return 0
	}
	v := strings.TrimSuffix(fields[len(fields)-1], ".")
	n, _ := strconv.ParseUint(v, 10, 64)
	return n
}

func linuxOSVersion() string {
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				return strings.Trim(v, `"`)
			}
		}
	}
	return runOut("uname", "-sr")
}

func linuxMem() (total, free uint64) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	kb := func(line string) uint64 {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		n, _ := strconv.ParseUint(fields[1], 10, 64)
		return n << 10
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			total = kb(line)
		} else if strings.HasPrefix(line, "MemAvailable:") {
			free = kb(line)
		}
	}
	return total, free
}

// unixDisks parses POSIX `df -Pk`, keeping filesystems backed by /dev/* and
// deduplicating mounts that share a device (APFS exposes one container many
// times — keep the shortest mount path).
func unixDisks() []DiskStat {
	out := runOut("df", "-Pk")
	if out == "" {
		return nil
	}
	byDevice := map[string]DiskStat{}
	var order []string
	for i, line := range strings.Split(out, "\n") {
		if i == 0 {
			continue // header
		}
		fields := strings.Fields(line)
		if len(fields) < 6 || !strings.HasPrefix(fields[0], "/dev/") {
			continue
		}
		blocks, _ := strconv.ParseUint(fields[1], 10, 64)
		avail, _ := strconv.ParseUint(fields[3], 10, 64)
		mount := strings.Join(fields[5:], " ")
		// Skip macOS system mounts: APFS volumes mirroring the container "/"
		// already reports, and Xcode simulator images. External drives land
		// under /Volumes and are kept.
		if strings.HasPrefix(mount, "/System/Volumes/") ||
			strings.HasPrefix(mount, "/private/") ||
			strings.HasPrefix(mount, "/Library/Developer/") {
			continue
		}
		d := DiskStat{Mount: mount, Total: blocks << 10, Free: avail << 10}
		prev, seen := byDevice[fields[0]]
		if !seen {
			order = append(order, fields[0])
			byDevice[fields[0]] = d
		} else if len(mount) < len(prev.Mount) {
			byDevice[fields[0]] = d
		}
	}
	disks := make([]DiskStat, 0, len(order))
	for _, dev := range order {
		disks = append(disks, byDevice[dev])
	}
	return disks
}

func windowsMem() (total, free uint64) {
	out := runOut("powershell", "-NoProfile", "-Command",
		"Get-CimInstance Win32_OperatingSystem | Select-Object TotalVisibleMemorySize,FreePhysicalMemory | ConvertTo-Json")
	var v struct {
		TotalVisibleMemorySize uint64
		FreePhysicalMemory     uint64
	}
	if out == "" || json.Unmarshal([]byte(out), &v) != nil {
		return 0, 0
	}
	return v.TotalVisibleMemorySize << 10, v.FreePhysicalMemory << 10 // reported in KB
}

func windowsDisks() []DiskStat {
	out := runOut("powershell", "-NoProfile", "-Command",
		"Get-CimInstance Win32_LogicalDisk | Where-Object {$_.Size -gt 0} | Select-Object DeviceID,Size,FreeSpace | ConvertTo-Json")
	if out == "" {
		return nil
	}
	type disk struct {
		DeviceID  string
		Size      uint64
		FreeSpace uint64
	}
	var arr []disk
	if json.Unmarshal([]byte(out), &arr) != nil {
		var one disk
		if json.Unmarshal([]byte(out), &one) != nil {
			return nil
		}
		arr = []disk{one}
	}
	disks := make([]DiskStat, 0, len(arr))
	for _, d := range arr {
		disks = append(disks, DiskStat{Mount: d.DeviceID, Total: d.Size, Free: d.FreeSpace})
	}
	return disks
}
