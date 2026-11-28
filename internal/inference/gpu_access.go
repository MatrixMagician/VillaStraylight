package inference

// gpu_access.go is the shape of a rootless container's iGPU access, shared by the
// backends and by the managed GPU services. Each backend file holds its own set
// (vulkanGPUAccess, rocmGPUAccess); a managed service such as villa-image asks the
// seam for one instead of re-typing a device literal, so the chat unit and the
// service cannot drift apart on the rootless device contract.

// GPUAccess is the device access a rootless container needs to reach the iGPU.
type GPUAccess struct {
	// Devices are Quadlet AddDevice= / podman --device values.
	Devices []string
	// Groups are Quadlet GroupAdd= / podman --group-add values.
	Groups []string
	// SecurityOpts are podman --security-opt values.
	SecurityOpts []string
	// Env are KEY=VALUE pairs the runtime needs to target the device, in order:
	// Quadlet Environment= / podman --env values.
	Env []string
}

// clone copies g so a caller cannot append to the seam's own slices.
func (g GPUAccess) clone() GPUAccess {
	return GPUAccess{
		Devices:      append([]string(nil), g.Devices...),
		Groups:       append([]string(nil), g.Groups...),
		SecurityOpts: append([]string(nil), g.SecurityOpts...),
		Env:          append([]string(nil), g.Env...),
	}
}

// deviceArgs renders a GPUAccess as podman run flags: devices, groups, security
// options, then the environment.
func (g GPUAccess) deviceArgs() []string {
	var args []string
	for _, d := range g.Devices {
		args = append(args, "--device", d)
	}
	for _, grp := range g.Groups {
		args = append(args, "--group-add", grp)
	}
	for _, opt := range g.SecurityOpts {
		args = append(args, "--security-opt", opt)
	}
	for _, kv := range g.Env {
		args = append(args, "--env", kv)
	}
	return args
}
