package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"phenix/tmpl"
	"phenix/types"
	"phenix/util/notes"
	"phenix/util/plog"

	ifaces "phenix/types/interfaces"
)

const appNameSerial = "serial"

type Serial struct{}

func (Serial) Init(...Option) error {
	return nil
}

func (Serial) Name() string {
	return appNameSerial
}

func (Serial) Configure(ctx context.Context, exp *types.Experiment) error {
	// loop through nodes
	for _, node := range exp.Spec.Topology().Nodes() {
		if node.External() || !defaultAppsEnabled(node) {
			continue
		}

		// TODO: handle rhel and centos OS types.
		switch node.Hardware().OSType() {
		case osLinux:
		case osWindows:
			configureWindowsSerial(exp, node)

			continue
		default:
			continue
		}

		var serial bool

		// Loop through interface type to see if any of the interfaces are serial.
		for _, iface := range node.Network().Interfaces() {
			if iface.Type() == appNameSerial {
				serial = true

				break
			}
		}

		if serial {
			// update injections to include serial type (src and dst)
			serialFile := exp.Spec.BaseDir() + "/startup/" + node.General().
				Hostname() +
				"-serial.bash"

			node.AddInject(serialFile, "/etc/phenix/serial-startup.bash", "0755", "")

			node.AddInject(
				exp.Spec.BaseDir()+"/startup/serial-startup.service",
				"/etc/systemd/system/serial-startup.service",
				"", "",
			)

			node.AddInject(
				exp.Spec.BaseDir()+"/startup/symlinks/serial-startup.service",
				"/etc/systemd/system/multi-user.target.wants/serial-startup.service",
				"", "",
			)
		}
	}

	return nil
}

func (Serial) PreStart(ctx context.Context, exp *types.Experiment) error {
	// loop through nodes
	for _, node := range exp.Spec.Topology().Nodes() {
		if node.External() || !defaultAppsEnabled(node) {
			continue
		}

		// TODO: handle rhel and centos OS types.
		switch node.Hardware().OSType() {
		case osLinux:
		case osWindows:
			if err := preStartWindowsSerial(ctx, exp, node); err != nil {
				return err
			}

			continue
		default:
			continue
		}

		var serial []ifaces.NodeNetworkInterface

		// Loop through interface type to see if any of the interfaces are serial.
		for _, iface := range node.Network().Interfaces() {
			if iface.Type() == appNameSerial {
				serial = append(serial, iface)
			}
		}

		if serial != nil {
			startupDir := exp.Spec.BaseDir() + "/startup"

			err := os.MkdirAll(startupDir, 0o750)
			if err != nil {
				return fmt.Errorf("creating experiment startup directory path: %w", err)
			}

			serialFile := startupDir + "/" + node.General().Hostname() + "-serial.bash"

			err = tmpl.CreateFileFromTemplate("serial_startup.tmpl", serial, serialFile)
			if err != nil {
				return fmt.Errorf("generating serial script: %w", err)
			}

			err = tmpl.RestoreAsset(startupDir, "serial-startup.service")
			if err != nil {
				return fmt.Errorf("restoring serial-startup.service: %w", err)
			}

			symlinksDir := startupDir + "/symlinks"

			err = os.MkdirAll(symlinksDir, 0o750)
			if err != nil {
				return fmt.Errorf("creating experiment startup symlinks directory path: %w", err)
			}

			err = os.Symlink("../serial-startup.service", symlinksDir+"/serial-startup.service")
			if err != nil {
				// Ignore the error if it was for the symlinked file already existing.
				if !strings.Contains(err.Error(), "file exists") {
					return fmt.Errorf("creating symlink for serial-startup.service: %w", err)
				}
			}
		}
	}

	return nil
}

func (Serial) PostLaunch(context.Context, *types.Experiment) error {
	return nil
}

func (Serial) PostStart(ctx context.Context, exp *types.Experiment) error {
	return nil
}

func (Serial) Running(ctx context.Context, exp *types.Experiment) error {
	return nil
}

func (Serial) Cleanup(ctx context.Context, exp *types.Experiment) error {
	return nil
}

// A Windows VM gets two 16550 UARTs joined back to back by a unix socket
// inside its own QEMU process: the application opens COM2 and
// serial-bridge.ps1 forwards COM3 to the multicast bus. COM1 hangs Windows 7
// at boot, and COM4 shares irq 3 with COM2, so neither is used.
const (
	windowsSerialBridgeCOM   = "COM3"
	windowsSerialAppArgs     = "-device isa-serial,chardev=phxser0a,index=1,iobase=0x2f8,irq=3"
	windowsSerialBridgeArgs  = "-device isa-serial,chardev=phxser0b,index=2,iobase=0x3e8,irq=4"
	windowsSerialArgID       = "phxser"
	windowsSerialLauncherDst = "/phenix/startup/30-serial.ps1"
	windowsSerialBridgeAsset = "serial-bridge.ps1"
	windowsSerialBridgeDst   = "/phenix/" + windowsSerialBridgeAsset
	qemuAppendKey            = "qemu-append"
	serialPortsKey           = "serial-ports"
)

// windowsSerialPort is the data of serial_windows.tmpl.
type windowsSerialPort struct {
	Iface     ifaces.NodeNetworkInterface
	BridgeCOM string
}

// firstSerialInterface returns the first serial interface of node, or nil.
func firstSerialInterface(node ifaces.NodeSpec) ifaces.NodeNetworkInterface {
	for _, iface := range node.Network().Interfaces() {
		if iface.Type() == appNameSerial {
			return iface
		}
	}

	return nil
}

// windowsSerialSocket returns the host-local unix socket path that joins the
// two UARTs of a Windows VM. It is generated from a hash of the experiment and
// VM names, so it is unique per VM, short enough for a unix socket, and has no
// character that could break the QEMU or minimega argument.
func windowsSerialSocket(exp, vm string) string {
	sum := sha256.Sum256([]byte(exp + "\x00" + vm))

	return "/tmp/phenix-serial-" + hex.EncodeToString(sum[:8]) + ".sock"
}

// windowsSerialQEMUArgs returns the QEMU arguments of the two joined UARTs,
// separated by single spaces.
func windowsSerialQEMUArgs(socket string) string {
	return strings.Join([]string{
		"-chardev socket,id=phxser0a,path=" + socket + ",server=on,wait=off",
		windowsSerialAppArgs,
		"-chardev socket,id=phxser0b,path=" + socket + ",reconnect=1",
		windowsSerialBridgeArgs,
	}, " ")
}

// withoutWindowsSerialArgs removes the arguments an earlier configure added
// from a qemu-append value, keeping the user's own arguments.
func withoutWindowsSerialArgs(value string) []string {
	fields := strings.Fields(value)
	kept := make([]string, 0, len(fields))

	for i := 0; i < len(fields); i++ {
		if (fields[i] == "-chardev" || fields[i] == "-device") && i+1 < len(fields) &&
			strings.Contains(fields[i+1], windowsSerialArgID) {
			i++

			continue
		}

		kept = append(kept, fields[i])
	}

	return kept
}

// windowsSerialConflicts returns the advanced settings of node that add serial
// ports of their own, which can take the I/O ports of the serial app's UARTs:
// a serial-ports value, or -serial or isa-serial arguments in qemu-append.
func windowsSerialConflicts(node ifaces.NodeSpec) []string {
	var conflicts []string

	advanced := node.Advanced()

	if v := strings.TrimSpace(advanced[serialPortsKey]); v != "" && v != "0" {
		conflicts = append(conflicts, serialPortsKey+": "+v)
	}

	for _, field := range withoutWindowsSerialArgs(advanced[qemuAppendKey]) {
		if field == "-serial" || strings.Contains(field, "isa-serial") {
			conflicts = append(conflicts, qemuAppendKey+": "+field)
		}
	}

	return conflicts
}

// removeWindowsSerialConfig removes the UART arguments and the injects that
// configureWindowsSerial adds. A qemu-append value with none of the arguments
// is left as it is, and one with nothing else is removed.
func removeWindowsSerialConfig(node ifaces.NodeSpec) {
	advanced := node.Advanced()

	if value, ok := advanced[qemuAppendKey]; ok {
		kept := withoutWindowsSerialArgs(value)

		switch {
		case len(kept) == len(strings.Fields(value)):
		case len(kept) == 0:
			rest := make(map[string]string, len(advanced))

			for k, v := range advanced {
				if k != qemuAppendKey {
					rest[k] = v
				}
			}

			node.SetAdvanced(rest)
		default:
			node.AddAdvanced(qemuAppendKey, strings.Join(kept, " "))
		}
	}

	removeInjectionDestinations(node, map[string]struct{}{
		windowsSerialLauncherDst: {},
		windowsSerialBridgeDst:   {},
	})
}

// configureWindowsSerial adds the UARTs and the injects of the first serial
// interface of a Windows node.
func configureWindowsSerial(exp *types.Experiment, node ifaces.NodeSpec) {
	// Remove what an earlier configure added first, so a node that no longer
	// has a serial interface, or now uses C2 delivery, keeps none of it.
	removeWindowsSerialConfig(node)

	iface := firstSerialInterface(node)
	if iface == nil || startupC2DeliveryEnabled(node) {
		return
	}

	args := withoutWindowsSerialArgs(node.Advanced()[qemuAppendKey])
	args = append(args, windowsSerialQEMUArgs(windowsSerialSocket(exp.Metadata.Name, node.General().Hostname())))
	node.AddAdvanced(qemuAppendKey, strings.Join(args, " "))

	startupDir := exp.Spec.BaseDir() + "/startup"

	node.AddInject(startupDir+"/"+node.General().Hostname()+"-serial.ps1", windowsSerialLauncherDst, "0755", "")
	node.AddInject(startupDir+"/"+windowsSerialBridgeAsset, windowsSerialBridgeDst, "0755", "")
}

// preStartWindowsSerial writes the launcher and the bridge of a Windows node.
// The launcher runs from the startup app's wrapper, which C2 delivery does not
// inject, so a node with C2 delivery is skipped with a warning.
func preStartWindowsSerial(ctx context.Context, exp *types.Experiment, node ifaces.NodeSpec) error {
	iface := firstSerialInterface(node)
	if iface == nil {
		return nil
	}

	host := node.General().Hostname()

	if startupC2DeliveryEnabled(node) {
		plog.Warn(plog.TypeSystem, "skipping Windows serial setup: startup scripts are delivered by C2", "node", host)
		notes.AddWarnings(ctx, false, fmt.Errorf(
			"node %q: serial interface %q is not configured, because phenix supports Windows serial interfaces "+
				"only when startup scripts are injected, not delivered by C2", host, iface.Name(),
		))

		return nil
	}

	if conflicts := windowsSerialConflicts(node); len(conflicts) > 0 {
		plog.Warn(plog.TypeSystem, "Windows serial interface may conflict with other serial ports",
			"node", host, "settings", conflicts)
		notes.AddWarnings(ctx, false, fmt.Errorf(
			"node %q: serial interface %q may conflict with serial ports set in the advanced settings (%s); "+
				"remove them and use the serial interface only", host, iface.Name(), strings.Join(conflicts, ", "),
		))
	}

	startupDir := exp.Spec.BaseDir() + "/startup"

	if err := os.MkdirAll(startupDir, 0o750); err != nil {
		return fmt.Errorf("creating experiment startup directory path: %w", err)
	}

	port := windowsSerialPort{Iface: iface, BridgeCOM: windowsSerialBridgeCOM}

	err := tmpl.CreateFileFromTemplate("serial_windows.tmpl", port, startupDir+"/"+host+"-serial.ps1")
	if err != nil {
		return fmt.Errorf("generating Windows serial script for node %s: %w", host, err)
	}

	if err := tmpl.RestoreAsset(startupDir, windowsSerialBridgeAsset); err != nil {
		return fmt.Errorf("restoring %s: %w", windowsSerialBridgeAsset, err)
	}

	return nil
}
