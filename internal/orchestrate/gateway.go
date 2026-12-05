package orchestrate

// gateway.go holds villa-gateway's managed-service constants, view builder and 0600 env
// file (#462, ADR-0049): the one loopback /v1 endpoint that routes by the request's
// model field to the primary and every resident slot. It runs the villa binary in the
// distroless base villa-websafe already pins, so it adds no image literal, no pin row and
// no seam-gate surface, and it joins villa-closed.network and nothing else.
//
// Like villa-inferproxy it does NOT flow through parseContainerArgs (no GPU device, group
// or exec args). Unlike it, it publishes one loopback port, so it holds a credential of
// its own: the gateway bearer reaches the unit only through its 0600 env file, the real
// inference key only through the inference unit's own, and neither reaches a 0644 unit.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

const (
	gatewayContainerUnitName = "villa-gateway.container"

	// GatewayKeyEnv is the environment variable `villa gateway-serve` reads its own
	// bearer from, supplied by the gateway's 0600 EnvironmentFile=. The command tier
	// reads it from here, so the env file and the reader cannot drift.
	GatewayKeyEnv = "VILLA_GATEWAY_KEY"

	// UpstreamKeyEnv is the variable the inference unit's own 0600 env file carries
	// the real api key in; the gateway reads it for the leg it injects it on.
	UpstreamKeyEnv = "LLAMA_API_KEY"

	// gatewayEnvDirName is the directory under $XDG_CONFIG_HOME/villa that holds the
	// 0600 file, and gatewayEnvDirPath is its Quadlet spelling (%h resolves at unit load).
	gatewayEnvDirName = "gateway"
	gatewayEnvDirPath = "%h/.config/villa/" + gatewayEnvDirName + "/"
	gatewayEnvFile    = "gateway.env"
)

// GatewayContainerUnitName returns the villa-gateway .container unit filename Render
// appends only when subsystem.GatewayOn is true.
func GatewayContainerUnitName() string { return gatewayContainerUnitName }

// GatewayUpstreamRoot returns the in-network base URL of one llama-server unit, named
// by its container-DNS name, WITHOUT the /v1 suffix: the gateway forwards the inbound
// path, which already carries it (the LlamaInNetworkRoot reasoning). Every unit shares
// the inference seam's container-internal port, so the port is composed here from the
// seam and never typed in the command tier.
func GatewayUpstreamRoot(unit string) string {
	return fmt.Sprintf("http://%s:%d", unit, inference.ServerPort())
}

// gatewayView is the data gateway.container.tmpl renders: the closed network alone, one
// loopback publish, the two 0600 env files (the inference unit's own, for the upstream
// key, and the gateway's, for its bearer), the read-only binary mount and the Exec that
// carries the whole routing table.
type gatewayView struct {
	ContainerName   string
	Image           string
	Network         string
	PublishPort     string
	UpstreamEnvFile string
	SecretEnvFile   string
	BinaryMount     string
	Exec            string
}

// buildGatewayView assembles villa-gateway. image is the RESOLVED websafe pin (same base
// image and bind-mount contract as villa-inferproxy), primaryPublish the primary
// inference unit's own publish spec, from which the loopback address is taken so the
// gateway can never publish wider than inference does.
func buildGatewayView(in RenderInput, residentNames []string, primaryPublish string) (gatewayView, error) {
	rows, err := gatewayRows(in, residentNames)
	if err != nil {
		return gatewayView{}, err
	}
	publish, err := gatewayPublish(in, primaryPublish)
	if err != nil {
		return gatewayView{}, err
	}
	return gatewayView{
		ContainerName:   config.GatewayAddr,
		Image:           in.pinOr(ComponentWebsafe, websafeImage),
		Network:         closedNetworkAttach,
		PublishPort:     publish,
		UpstreamEnvFile: inferenceSecretEnvFilePath,
		SecretEnvFile:   gatewayEnvDirPath + gatewayEnvFile,
		BinaryMount:     in.HostVillaPath + ":" + websafeBinaryPath + ":ro,z",
		Exec:            buildGatewayExec(rows),
	}, nil
}

// gatewayRows is the routing table: the served model to villa-llama, then each resident
// slot to its unit, in config order. It is built through inference.NewGatewayTable, so
// the rule the process enforces at startup (an id of [A-Za-z0-9._-], no id answered by
// two rows) is the one enforced here, at render, where a hand-edited config is refused
// with a message rather than a unit that crash-loops.
func gatewayRows(in RenderInput, residentNames []string) ([]inference.GatewayRow, error) {
	rows := []inference.GatewayRow{{ID: in.Cfg.ServedModel(), Upstream: containerName}}
	for i, r := range in.Resident {
		rows = append(rows, inference.GatewayRow{ID: r.Model, Upstream: residentNames[i]})
	}
	if _, err := inference.NewGatewayTable(config.ModelIDPrefix, rows); err != nil {
		return nil, fmt.Errorf("orchestrate: %s cannot route this model set: %w — give each model a distinct id of letters, digits, '.', '_' and '-'", gatewayContainerUnitName, err)
	}
	return rows, nil
}

// gatewayPublish is the one loopback publish: the primary unit's address, gateway_port on
// the host, the gateway's container port. It refuses a port a unit already publishes: two
// units on one host port render and then fail to start with an error that names neither.
func gatewayPublish(in RenderInput, primaryPublish string) (string, error) {
	port := in.Cfg.GatewayHostPort()
	primary, err := hostPort(primaryPublish)
	if err != nil {
		return "", err
	}
	if strconv.Itoa(port) == primary {
		return "", fmt.Errorf("orchestrate: gateway_port %d is the primary inference unit's published port — pick another gateway_port", port)
	}
	for _, r := range in.Resident {
		if r.Port == port {
			return "", fmt.Errorf("orchestrate: gateway_port %d is the port resident model %q publishes on — pick another gateway_port", port, r.Model)
		}
	}
	addr, _, _ := strings.Cut(primaryPublish, ":")
	return fmt.Sprintf("%s:%d:%d", addr, port, config.GatewayContainerPort), nil
}

// buildGatewayExec assembles the gateway-serve Exec from fixed tokens joined on a single
// space (no shell interpolation; the ids were validated to one token each). --host
// 0.0.0.0 is container-internal only: the unit's one publish is the loopback one above.
func buildGatewayExec(rows []inference.GatewayRow) string {
	tokens := []string{
		websafeBinaryPath,
		"gateway-serve",
		"--host", "0.0.0.0", // container-internal only; the publish is loopback
		"--port", strconv.Itoa(config.GatewayContainerPort),
	}
	for _, r := range rows {
		tokens = append(tokens, "--route", r.ID+"="+r.Upstream)
	}
	return strings.Join(tokens, " ")
}

// GatewayEnvFile is the gateway's 0600 file: its bare name and its body.
type GatewayEnvFile struct {
	Name string
	Text string
}

// RenderGatewayEnvFile renders the file the gateway unit reads its bearer from, and
// reports false for a config whose gate is off. It is the single source of the file's
// format, and refuses an empty gateway_secret while the gate is on, because an env file
// with no key would start a server the core then refuses.
func RenderGatewayEnvFile(cfg config.VillaConfig) (GatewayEnvFile, bool, error) {
	if !subsystem.GatewayOn(cfg) {
		return GatewayEnvFile{}, false, nil
	}
	if cfg.GatewaySecret == "" {
		return GatewayEnvFile{}, false, fmt.Errorf("orchestrate: %s needs its bearer but gateway_secret is empty", gatewayContainerUnitName)
	}
	return GatewayEnvFile{Name: gatewayEnvFile, Text: GatewayKeyEnv + "=" + cfg.GatewaySecret + "\n"}, true, nil
}

// gatewayEnvDir resolves the villa-owned gateway config dir, $XDG_CONFIG_HOME/villa/gateway:
// the host side of gatewayEnvDirPath.
func gatewayEnvDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("orchestrate: cannot resolve user config dir: %w", err)
	}
	return filepath.Join(base, "villa", gatewayEnvDirName), nil
}

// WriteGatewayEnvFile writes the rendered file atomically, traversal-guarded and 0600 into
// the live gateway config dir (directory 0700). Idempotent: the same bytes again are a
// content swap, never a rotation.
func WriteGatewayEnvFile(name, text string) error {
	dir, err := gatewayEnvDir()
	if err != nil {
		return err
	}
	return WriteGatewayEnvFileTo(dir, name, text)
}

// WriteGatewayEnvFileTo is the explicit-dir seam behind WriteGatewayEnvFile. The body is
// never logged and never wrapped into the error.
func WriteGatewayEnvFileTo(dir, name, text string) error {
	if err := writeSearxngFile(dir, name, text); err != nil {
		return fmt.Errorf("orchestrate: write gateway env %q: %w", name, err)
	}
	return nil
}
