package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/MatrixMagician/VillaStraylight/internal/pathsafe"
)

// code_gateway.go is the host half of `villa code --model <id>` (#462, ADR-0049): where the
// gateway's crush.json lives and how Crush is pointed at it.
//
// The choice recorded here, as ADR-0049's Consequences require: --model renders into a
// crush.json of villa's own, <config dir>/villa/crush-gateway/crush.json, and launches
// Crush with CRUSH_GLOBAL_CONFIG naming that directory (the variable the workspace task's
// Crush already uses). The operator's ~/.config/crush/crush.json is therefore neither read
// nor written by --model, so an edited one cannot drift against it and plain `villa code`
// keeps working unchanged. The gateway file itself follows ADR-0019 through the same
// agent.Run: first run renders it, a drift whose only differences are values villa derives
// from config.toml (agent.VillaOwnedGatewayDrift) is healed after a .bak, and any other
// edit is reported and never written over.

// crushGatewayConfigDirName is the directory under <config dir>/villa that holds the file.
const crushGatewayConfigDirName = "crush-gateway"

// crushGatewayConfigPath resolves <user config dir>/villa/crush-gateway/crush.json.
func crushGatewayConfigPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("villa code: cannot resolve user config dir: %w", err)
	}
	return filepath.Join(base, "villa", crushGatewayConfigDirName, "crush.json"), nil
}

// readGatewayCrushConfig reads the gateway's crush.json; a not-exist read is the first-run
// trigger (present=false), distinct from a real read error.
func readGatewayCrushConfig() ([]byte, bool, error) {
	path, err := crushGatewayConfigPath()
	if err != nil {
		return nil, false, err
	}
	b, err := os.ReadFile(path) //nolint:gosec // path is villa's own config dir, not user input
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// writeGatewayCrushConfig writes b atomically at 0600, creating the directory at 0700.
func writeGatewayCrushConfig(b []byte) error {
	path, err := crushGatewayConfigPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create gateway crush config dir: %w", err)
	}
	if err := pathsafe.WriteFileAtomic(dir, path, b, 0o600); err != nil {
		return fmt.Errorf("write gateway crush.json: %w", err)
	}
	return nil
}

// backupGatewayCrushConfig keeps onDisk as crush.json.bak beside it, 0600, so a heal can be
// undone by hand.
func backupGatewayCrushConfig(onDisk []byte) error {
	path, err := crushGatewayConfigPath()
	if err != nil {
		return err
	}
	if err := pathsafe.WriteFileAtomic(filepath.Dir(path), path+".bak", onDisk, 0o600); err != nil {
		return fmt.Errorf("back up gateway crush.json: %w", err)
	}
	return nil
}

// gatewayLaunchEnv appends CRUSH_GLOBAL_CONFIG=<dir> to the lockdown env, so Crush reads
// the gateway file instead of the operator's global one.
func gatewayLaunchEnv(env []string, dir string) []string {
	return append(env, "CRUSH_GLOBAL_CONFIG="+dir)
}
