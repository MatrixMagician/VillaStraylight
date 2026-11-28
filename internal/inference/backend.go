package inference

import "fmt"

// backend.go holds BackendFor — the SINGLE polymorphism point that maps a config
// `backend` string to a Backend implementation. It is the only place a caller
// chooses a backend by name; every other site depends on the Backend interface, never
// on the concrete backendROCm.
//
// It FAILS CLOSED (T-6-03): an unknown/typo'd backend value returns an
// actionable error, NEVER a silent fallback. A hand-edited config string is untrusted
// input; silently coercing it would hide a misconfiguration.

// BackendFor resolves a config `backend` string to its Backend implementation. ROCm
// 10.0 is the one GPU runtime villa ships (ADR-0048): the empty string and "rocm"
// select it under the name "rocm" (the default's name, not a version, ADR-0022), and
// "rocm-10.0" names the same image explicitly. Any other value is an error
// (fail-closed) — the caller must surface it, not paper over it with a default. A
// removed backend name never reaches here: config.LoadVilla reads it as "rocm".
func BackendFor(name string) (Backend, error) {
	switch name {
	case "", "rocm":
		return backendROCm{name: "rocm"}, nil
	case "rocm-10.0":
		return backendROCm{name: "rocm-10.0"}, nil
	default:
		return nil, fmt.Errorf("unknown inference backend %q: set backend = "+
			"\"rocm\" (ROCm 10.0) in config.toml", name)
	}
}

// ROCmBackendForTest is BackendFor("rocm") without the error, for test fixtures in
// other packages that need a Backend value.
func ROCmBackendForTest() Backend { return backendROCm{name: "rocm"} }
