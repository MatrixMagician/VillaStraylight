// Package detect: the amdgpu hwmon reader. It reports what the GPU is doing
// (temperature, power, shader clock) so a throughput figure can be read next to
// it. Every value is a typed Optional in the sysfs unit; absent or unparseable is
// Unknown, never a zero reading.
package detect

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// GPUHwmonReading is one point-in-time amdgpu hwmon sample, in raw sysfs units.
type GPUHwmonReading struct {
	TempMilliC  Int // temp1_input, millidegrees Celsius
	PowerMicroW Int // power1_average, else power1_input, microwatts
	ClockHz     Int // freq1_input (sclk), Hz
}

// GPUHwmon reads the live host's amdgpu hwmon node.
func GPUHwmon() GPUHwmonReading { return gpuHwmon(liveDRMRoot) }

// GPUHwmonForTest reads against an injected drmRoot. Test-only.
func GPUHwmonForTest(drmRoot string) GPUHwmonReading { return gpuHwmon(drmRoot) }

// gpuHwmon finds the first hwmon node under an AMD card (vendor 0x1002, never
// hard-coded card0) whose name is absent or "amdgpu", and reads the three files.
func gpuHwmon(drmRoot string) GPUHwmonReading {
	dirs := append(amdSysfsCardDirs(drmRoot), drmRoot) // flat-fixture fallback
	for _, dir := range dirs {
		nodes, _ := filepath.Glob(filepath.Join(dir, "hwmon", "hwmon*"))
		for _, node := range nodes {
			if name, err := os.ReadFile(filepath.Join(node, "name")); err == nil &&
				strings.TrimSpace(string(name)) != "amdgpu" {
				continue
			}
			power := readHwmonInt(node, "power1_average")
			if !power.Known {
				power = readHwmonInt(node, "power1_input")
			}
			return GPUHwmonReading{
				TempMilliC:  readHwmonInt(node, "temp1_input"),
				PowerMicroW: power,
				ClockHz:     readHwmonInt(node, "freq1_input"),
			}
		}
	}
	return GPUHwmonReading{
		TempMilliC:  UnknownInt("hwmon node not found", ""),
		PowerMicroW: UnknownInt("hwmon node not found", ""),
		ClockHz:     UnknownInt("hwmon node not found", ""),
	}
}

// readHwmonInt reads one non-negative integer hwmon file; a missing file, a
// non-number or a negative value is Unknown.
func readHwmonInt(node, file string) Int {
	p := filepath.Join(node, file)
	b, err := os.ReadFile(p)
	if err != nil {
		return UnknownInt("hwmon "+file+" not found", "")
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || v < 0 {
		return UnknownInt("hwmon "+file+" unparseable", string(b))
	}
	return KnownInt(v, p)
}
