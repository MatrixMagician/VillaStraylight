package detect

// Live host paths used by Probe. They are package-level so tests of individual
// probe helpers can supply testdata seams while Probe itself reads the real host.
// Backend-specific paths (device nodes, the GPU ICD) live in gpu_amd.go — the
// seam — so this orchestrator stays backend-neutral.
const (
	liveDRMRoot         = "/sys/class/drm"
	liveTTMPagesLimit   = "/sys/module/ttm/parameters/pages_limit"
	liveProcMeminfo     = "/proc/meminfo"
	liveProcCPUInfo     = "/proc/cpuinfo"
	liveKernelOSRelease = "/proc/sys/kernel/osrelease"
)

// Probe reads the host and assembles a HostProfile. It never errors and never
// panics: any missing tool or unparseable output becomes a typed Unknown field
// This is the compose-and-return orchestrator (cf. server.New).
func Probe() HostProfile {
	cpuModel, arch := cpuInfo()
	totalRAM, memAvail := memInfo(liveProcMeminfo)

	gtt := gttTotalBytes(liveDRMRoot)
	ttm := ttmLimitBytes(liveTTMPagesLimit)
	envelope := usableEnvelope(gtt, ttm)
	vram := biosVRAMBytes(liveDRMRoot)

	// All backend (ROCm/DRI) probing is funneled through the seam in
	// gpu_amd.go, keeping this orchestrator free of backend assumptions.
	gpu := probeGPU()

	kernel := kernelVersion(liveKernelOSRelease)

	// rocm_readiness (v1.1, schema 2): computed from already-bounded facts (gfx-id,
	// kernel, ROCm substrate, probed firmware date) + the resolved ROCm image.
	// Undetectable off-hardware signals stay UNSET; the image policy is
	// config-driven, not a host probe (Pitfall 5). All host I/O (firmwareDateProbe's
	// rpm exec) and the field literals live behind the gpu_amd.go seam — Probe() only
	// wires them, matching how it already threads gpu.gfxID / resolvedROCmImage().
	firmwareDate := firmwareDateProbe()
	rocmReadiness := computeROCmReadiness(gpu.gfxID, kernel, gpu.rocmPresent, firmwareDate, resolvedROCmImage())

	return HostProfile{
		CPUModel:             cpuModel,
		Arch:                 arch,
		TotalRAMBytes:        totalRAM,
		MemAvailableBytes:    memAvail,
		IGPUName:             gpu.name,
		IGPUGfxID:            gpu.gfxID,
		RemovedICDPath:       removedProbe(),
		RemovedDevice:        removedProbe(),
		DRINodes:             gpu.driNodes,
		DRINodeCount:         gpu.driCount,
		ROCmPresent:          gpu.rocmPresent,
		UsableEnvelopeBytes:  envelope,
		GTTTotalBytes:        gtt,
		TTMLimitBytes:        ttm,
		BIOSVRAMBytes:        vram,
		KernelVersion:        kernel,
		RemovedDriverVersion: removedProbe(),
		ROCmReadiness:        rocmReadiness,
		KFDAccess:            gpu.kfdAccess,
		RenderNodeAccess:     gpu.renderAccess,
		FirmwareDate:         firmwareDate,
		SchemaVersion:        hostProfileSchemaVersion,
	}
}
