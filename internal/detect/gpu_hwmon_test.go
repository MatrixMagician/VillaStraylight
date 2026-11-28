package detect

import (
	"os"
	"path/filepath"
	"testing"
)

// hwmonFixture builds an AMD card (vendor 0x1002) with one hwmon node holding files.
func hwmonFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	dev := filepath.Join(root, "card1", "device")
	hw := filepath.Join(dev, "hwmon", "hwmon3")
	if err := os.MkdirAll(hw, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "vendor"), []byte("0x1002\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(hw, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestGPUHwmonPresentValuesKeepRawUnits guards that temp (millidegrees C), power
// (microwatts) and clock (Hz) parse to exactly the sysfs figures, with
// power1_average preferred over power1_input.
func TestGPUHwmonPresentValuesKeepRawUnits(t *testing.T) {
	root := hwmonFixture(t, map[string]string{
		"name":           "amdgpu\n",
		"temp1_input":    "45000\n",
		"power1_average": "12345000\n",
		"power1_input":   "99000000\n",
		"freq1_input":    "800000000\n",
	})
	got := gpuHwmon(root)
	if !got.TempMilliC.Known || got.TempMilliC.Value != 45000 {
		t.Errorf("temp = %+v, want 45000", got.TempMilliC)
	}
	if !got.PowerMicroW.Known || got.PowerMicroW.Value != 12345000 {
		t.Errorf("power = %+v, want power1_average 12345000", got.PowerMicroW)
	}
	if !got.ClockHz.Known || got.ClockHz.Value != 800000000 {
		t.Errorf("clock = %+v, want 800000000", got.ClockHz)
	}
}

// TestGPUHwmonPowerFallsBackToInput guards that power1_input is read when
// power1_average is absent.
func TestGPUHwmonPowerFallsBackToInput(t *testing.T) {
	root := hwmonFixture(t, map[string]string{"power1_input": "7000000"})
	got := gpuHwmon(root)
	if !got.PowerMicroW.Known || got.PowerMicroW.Value != 7000000 {
		t.Errorf("power = %+v, want 7000000", got.PowerMicroW)
	}
}

// TestGPUHwmonMissingAndGarbageAreUnknown guards that an absent file and an
// unparseable or negative one each yield Unknown, never a zero reading.
func TestGPUHwmonMissingAndGarbageAreUnknown(t *testing.T) {
	root := hwmonFixture(t, map[string]string{
		"temp1_input":    "N/A",
		"power1_average": "-5",
	})
	got := gpuHwmon(root)
	if got.TempMilliC.Known || got.PowerMicroW.Known || got.ClockHz.Known {
		t.Errorf("want all Unknown, got %+v", got)
	}
}

// TestGPUHwmonNoNodeIsUnknown guards that a card without a hwmon directory is Unknown.
func TestGPUHwmonNoNodeIsUnknown(t *testing.T) {
	got := gpuHwmon(t.TempDir())
	if got.TempMilliC.Known || got.PowerMicroW.Known || got.ClockHz.Known {
		t.Errorf("want all Unknown, got %+v", got)
	}
}

// TestGPUHwmonSkipsNonAmdgpuNode guards that a hwmon node named something else
// (a sibling sensor chip) is not read as the GPU.
func TestGPUHwmonSkipsNonAmdgpuNode(t *testing.T) {
	root := hwmonFixture(t, map[string]string{"name": "nvme\n", "temp1_input": "30000"})
	if got := gpuHwmon(root); got.TempMilliC.Known {
		t.Errorf("temp = %+v, want Unknown for a non-amdgpu node", got.TempMilliC)
	}
}
