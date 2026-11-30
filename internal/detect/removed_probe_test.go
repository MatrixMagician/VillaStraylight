package detect

import (
	"encoding/json"
	"strings"
	"testing"
)

// frozenRemovedKeys are the three `detect --json` keys whose probes ADR-0048 removed.
// The contract is byte-frozen and append-only, so the keys stay.
var frozenRemovedKeys = []string{"vulkan_icd_path", "vulkan_device", "mesa_version"} // ADR-0048: frozen keys

// TestRemovedProbeKeysStayAsUnknown guards the `detect --json` contract across
// ADR-0048: Probe still emits the three removed probes' keys, each a typed Unknown
// whose source says the probe was removed, and the schema version did not move.
func TestRemovedProbeKeysStayAsUnknown(t *testing.T) {
	raw, err := json.Marshal(Probe())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, key := range frozenRemovedKeys {
		var v struct {
			Value  string `json:"value"`
			Known  bool   `json:"known"`
			Source string `json:"source"`
		}
		if err := json.Unmarshal(doc[key], &v); err != nil {
			t.Fatalf("key %q missing or not an Optional string: %v", key, err)
		}
		if v.Known || v.Value != "" {
			t.Errorf("%s = %+v, want a typed Unknown (a removed probe is never a finding)", key, v)
		}
		if !strings.Contains(v.Source, "ADR-0048") {
			t.Errorf("%s source = %q, want it to say the probe was removed with ADR-0048", key, v.Source)
		}
	}
	if string(doc["schema_version"]) != "4" {
		t.Errorf("schema_version = %s, want 4: nothing a consumer decodes changed", doc["schema_version"])
	}
}
