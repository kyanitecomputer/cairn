// Gigabyte MJ11-EC1 BMC hardware target for cairn.
//
// This binary targets the ASPEED AST2500 baseboard management controller of
// the Gigabyte MJ11-EC1 (ARM1176JZ-S), booted by fstart, which trains DRAM
// and enters this ELF. It is console-first: the shared microkernel substrate
// (core/operator supervision, core/telemetry, core/cfgstore + pkg/config,
// pkg/bmcdev) with the interactive serial console. Networking, persistent
// storage and the management plane follow once fstart sets up the MACs.
//
// This package is only meant to be used with
// `GOOS=tamago GOARCH=arm GOARM=6,softfloat` as supported by the TamaGo
// framework for bare metal Go, see https://github.com/usbarmory/tamago.

//go:build tamago

package main

import (
	"context"
	"log/slog"
	"net/netip"
	"time"

	"github.com/usbarmory/tamago/soc/aspeed/ast2500"

	// Board import provides the AST2500 bring-up (vectors, timers, console)
	// through the TamaGo board package.
	board "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/board"

	// Baseboard-management driver (stub implementation of pkg/bmcdev.Chassis).
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/chassis"

	// Watchdog timer service.
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/watchdog"

	// Interactive serial console (core/console engine over UART5).
	sercon "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/console"

	// Configuration management (RAM-backed KV store for now).
	"src.kyanite.computer/cairn/pkg/banner"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/core/cfgstore"

	// slog/telemetry.
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"

	// Microkernel assembly: declarative service set supervised together.
	"src.kyanite.computer/core/operator"
)

// cairnMemoryLimit is the soft heap limit applied via the operator: a quarter
// of the 424 MiB the loader leaves usable.
const cairnMemoryLimit = 106 * 1024 * 1024

// mj11Defaults is the MJ11-EC1 BMC factory-default system identity.
var mj11Defaults = config.Defaults{
	Hostname: "mj11-ec1-bmc",
	MgmtIP:   netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, 0, 2}), 24),
	MgmtMAC:  [6]byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x02},
}

// serviceInterrupts runs the goroutine that handles the VIC interrupts, it
// does not return.
func serviceInterrupts(context.Context) error {
	board.ARM.ServiceInterrupts(board.VIC.Service)
	return nil
}

func main() {
	start := time.Now()

	// Telemetry first, so all subsequent log calls are captured. Its queues
	// are drained inline until the operator starts the logger as a service.
	logCfg := telemetry.DefaultConfig()
	logCfg.ServiceName = "cairn"
	logger, err := telemetry.Init(logCfg)
	if err != nil {
		panic(err) // DefaultConfig is valid; only a code change can break it
	}
	console := logger.Console()

	info := banner.Current(board.Model(), board.SOC())
	banner.Header(console, info)
	slog.Info("telemetry ready")

	store, err := cfgstore.OpenRAM(2 * 1024 * 1024)
	if err != nil {
		slog.Error("cfg: RAM store unavailable", "err", err)
	}
	cfg := config.New(store, mj11Defaults)
	slog.LogAttrs(context.Background(), slog.LevelInfo, "system config",
		append([]slog.Attr{slog.String(keys.Component, "cfg")}, cfg.LogAttrs()...)...)

	chassisDrv := chassis.New(board.Model())
	slog.Info("chassis driver ready",
		slog.String(keys.Component, "bmc"),
		slog.String("model", chassisDrv.Model()),
		slog.String("power", chassisDrv.Power().String()))

	banner.System(console, info)

	if err := ast2500.RNGError(); err != nil {
		slog.Error("rng: startup health test failed, key generation is refused", "err", err)
	}

	wd := watchdog.New(board.WDT1)

	svcs := []operator.Service{
		operator.Permanent(logger),
		operator.PermanentFunc("irq", serviceInterrupts),
		operator.PermanentFunc("watchdog", wd.Run),
		operator.PermanentFunc("console", sercon.Service(sercon.Options{
			Cfg:      cfg,
			Chassis:  chassisDrv,
			Start:    start,
			Watchdog: wd,
		})),
	}

	// Assemble the microkernel. The context is never cancelled on hardware,
	// so Run blocks forever.
	opCfg := operator.DefaultConfig()
	opCfg.Name = "cairn"
	opCfg.MemoryLimit = cairnMemoryLimit
	opCfg.Services = svcs
	op, err := operator.New(opCfg)
	if err != nil {
		panic(err) // the services are fixed in code; only a code change can break them
	}

	banner.Services(console, op.Tree())
	slog.Info("all services started", "after", time.Since(start).Round(time.Millisecond))

	_ = op.Run(context.Background())
}
