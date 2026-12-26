// Gigabyte MJ11-EC1 BMC hardware target for cairn.
//
// This binary targets the ASPEED AST2500 baseboard management controller of
// the Gigabyte MJ11-EC1 (ARM1176JZ-S), booted by fstart, which trains DRAM
// and enters this ELF. It is console-first: the shared microkernel substrate
// (core/operator supervision, core/telemetry, core/cfgstore + pkg/config,
// pkg/bmcdev) with the interactive serial console and the management ports:
// MAC2 with an RTL8211E PHY, and MAC1 on the NC-SI sideband of the host NIC,
// with DHCP on the one the configuration picks, the configuration on the boot
// flash, and Redfish over post-quantum HTTPS, which listens only once an
// administrator exists (user add on the console).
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

	// Chassis driver: the power state of the host.
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/chassis"

	// Supply rails and fan speed.
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sensors"

	// The host's ways into the BMC, closed at the start.
	"src.kyanite.computer/aspeed-go/hal/hostbridge"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/hostlink"

	// Watchdog timer, and the crash record kept across its resets.
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/crash"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/watchdog"

	// Fallback MAC from the chip unique ID.
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/chipid"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"

	// Management ports: MAC2 with its RTL8211E PHY, and MAC1 on the NC-SI
	// sideband of the host NIC.
	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"

	// Interactive serial console (core/console engine over UART5).
	sercon "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/console"

	// Redfish over HTTPS, and the local accounts it needs.
	"src.kyanite.computer/cairn/pkg/redfishbmc"

	// Configuration management (Scree-backed KV store on the boot flash).
	"src.kyanite.computer/cairn/pkg/banner"
	"src.kyanite.computer/cairn/pkg/config"

	// slog/telemetry.
	"src.kyanite.computer/core/telemetry"
	"src.kyanite.computer/core/telemetry/keys"

	// Microkernel assembly: declarative service set supervised together.
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/supervise"
	cwatchdog "src.kyanite.computer/core/watchdog"
)

// cairnMemoryLimit is the soft heap limit applied via the operator: a quarter
// of the 424 MiB the loader leaves usable.
const cairnMemoryLimit = 106 * 1024 * 1024

// mj11Defaults is the MJ11-EC1 BMC factory-default system identity.
var mj11Defaults = config.Defaults{
	Hostname: "mj11-ec1-bmc",
	MgmtIP:   netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, 0, 2}), 24),
	MgmtMAC:  [6]byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x02},

	MgmtInterface:  "dedicated",
	MgmtInterfaces: mjnet.ModeNames(),
}

// supervisorHeartbeat is how often an idle supervisor loop proves that it
// lives. It is well below the watchdog feeder's check of five seconds.
const supervisorHeartbeat = time.Second

// serviceInterrupts runs the goroutine that handles the VIC interrupts, it
// does not return.
func serviceInterrupts(context.Context) error {
	irqUp.Store(true)
	board.ARM.ServiceInterrupts(board.VIC.Service)
	return nil
}

// startNet prepares the management ports with the configured station
// addresses and the port that carries the management address, or returns nil
// and logs why the BMC runs without a network.
func startNet(cfg *config.Manager, ident sku.Identity) *mjnet.Net {
	mode, err := mjnet.ParseMode(cfg.MgmtInterface())
	if err != nil {
		slog.Warn("net: using the dedicated port", slog.String(keys.Component, "net"), "err", err)
	}
	dedicated := cfg.MgmtMAC()
	shared := mjnet.SharedMAC(dedicated, ident.MAC1)

	netCfg := mjnet.DefaultConfig()
	netCfg.Mode = mode
	netCfg.MAC = mode.StackMAC(dedicated, shared)
	netCfg.DedicatedMAC = dedicated
	netCfg.SidebandMAC = shared
	netCfg.Hostname = cfg.Hostname()
	netCfg.Static = cfg.MgmtIP()
	netCfg.DMA = board.DMA()
	mgmt, err := mjnet.Start(netCfg)
	if err != nil {
		slog.Error("net: management port unavailable", slog.String(keys.Component, "net"), "err", err)
		return nil
	}
	slog.Info("net: management interface",
		slog.String(keys.Component, "net"),
		slog.String("mode", mode.String()),
		slog.String("mac", sku.FormatMAC(netCfg.MAC)),
		slog.String("shared_mac", sku.FormatMAC(shared)))
	return mgmt
}

// fallbackMAC is the management address for a board whose EEPROM gives none:
// one derived from the chip's unique ID, so that two BMCs on a network differ,
// or the shared placeholder if the chip ID reads empty.
func fallbackMAC() [6]byte {
	mac, ok := chipid.MAC(board.ChipID())
	if !ok {
		slog.Warn("chip unique ID is empty, the fallback MAC is the shared placeholder",
			slog.String(keys.Component, "sku"))
		return mj11Defaults.MgmtMAC
	}
	return mac
}

func main() {
	start := time.Now()

	// The watchdog is armed first, so that a hang during the boot is caught,
	// and the crash record next, so that a crash during it is kept.
	wdTimer := watchdog.Arm(board.WDT1, watchdog.DefaultTimeout)
	crashStore, prevCrash, err := crash.Install(board.TakeReset())
	if err != nil {
		panic(err) // the region is a fixed part of the board
	}

	// The host loses its ways into the BMC before the store is read and before
	// the network starts.
	link := hostlink.Setup(hostlink.Config{Bridges: hostbridge.DefaultConfig(), Open: openBridges})

	// Telemetry comes first so every later log call is captured; its queues
	// drain inline until the operator runs the logger. The console sink writes
	// to the UART, whose output is what the crash record keeps.
	logCfg := telemetry.DefaultConfig()
	logCfg.ServiceName = "cairn"
	// The Redfish log is the last records in RAM until there is a stored journal.
	logbook := redfishbmc.NewLogbook(0)
	logCfg.Journal = logbook
	logCfg.Console = board.Console
	logger, err := telemetry.Init(logCfg)
	if err != nil {
		panic(err) // DefaultConfig is valid; only a code change can break it
	}
	console := logger.Console()

	info := banner.Current(board.Model(), board.SOC())
	banner.Header(console, info)
	slog.Info("telemetry ready")
	link.Log(slog.Default())
	crashStore.Report(context.Background(), slog.Default(), console, prevCrash)

	flashStore, store := openStore(wdTimer)
	ident, eeprom := loadIdentity(fallbackMAC())
	defaults := mj11Defaults
	defaults.MgmtMAC = ident.Mgmt
	cfg := config.New(store, defaults)
	logMgmtMAC(cfg, ident)
	slog.LogAttrs(context.Background(), slog.LevelInfo, "system config",
		append([]slog.Attr{slog.String(keys.Component, "cfg")}, cfg.LogAttrs()...)...)

	chassisCfg := chassis.DefaultConfig()
	chassisCfg.Model, chassisCfg.PowerGood = board.Model(), board.PowerGood()
	chassisDrv, err := chassis.New(chassisCfg)
	if err != nil {
		panic(err) // the configuration is built here; only a code change can break it
	}
	slog.Info("chassis driver ready",
		slog.String(keys.Component, "bmc"),
		slog.String("model", chassisDrv.Model()),
		slog.String("power", chassisDrv.Power().String()))

	senseCfg := sensors.DefaultConfig()
	senseCfg.Host = chassisDrv.Power
	sense, err := sensors.New(senseCfg)
	if err != nil {
		panic(err) // the list of the sensors is a constant
	}

	banner.System(console, info)

	if err := ast2500.RNGError(); err != nil {
		slog.Error("rng: startup health test failed, key generation is refused", "err", err)
	}

	// The feeder kicks the watchdog only while the supervisor loop ticks. The
	// operator exists after the services, which need the feeder and the
	// operator's controls.
	var op *operator.Operator
	feeder, err := cwatchdog.New(cwatchdog.Config{
		Timer: wdTimer,
		Pulse: cwatchdog.PulseFunc(func() uint64 { return op.Ticks() }),
	})
	if err != nil {
		panic(err) // the timing is a constant
	}
	labSvcs, lab := labSetup(func() *operator.Operator { return op })

	mgmt := startNet(cfg, ident)
	redfish := startRedfish(cfg, store, flashStore != nil && flashStore.KV() != nil, mgmt, eeprom, ident, logbook, chassisDrv)

	svcs := []operator.Service{
		operator.Permanent(logger),
		operator.PermanentFunc("irq", serviceInterrupts),
		operator.Permanent(feeder),
		operator.PermanentFunc("chassis", chassisDrv.Run),
		operator.PermanentFunc("rails", sense.RunRails),
		operator.PermanentFunc("fans", sense.RunFans),
	}
	svcs = append(svcs, labSvcs...)
	svcs = append(svcs,
		operator.PermanentFunc("console", sercon.Service(sercon.Options{
			Cfg:      cfg,
			Store:    flashStore,
			Chassis:  chassisDrv,
			Start:    start,
			Watchdog: wdTimer,
			Feeder:   feeder,
			Lab:      lab,
			Tree:     func() supervise.Tree { return op.Tree() },
			Crash:    crashStore,
			Restart:  crash.Restart,
			Identity: ident,
			EEPROM:   eeprom,
			Net:      mgmt,
			Sensors:  sense.Readings,
			Commands: redfish.Commands(),
		})))
	if mgmt != nil {
		svcs = append(svcs, mgmt.Services()...)
		svcs = append(svcs, operator.PermanentFunc("redfish", redfish.Service.Run))
		if redfish.Redirect != nil {
			svcs = append(svcs, operator.PermanentFunc("http-redirect", redfish.Redirect.Run))
		}
	}

	if redfish.Eraser != nil {
		svcs = append(svcs, operator.PermanentFunc("eraser", redfish.Eraser.Run))
	}
	svcs = append(svcs, storeServices(flashStore)...)

	// Assemble the microkernel. The context is never cancelled on hardware,
	// so Run blocks forever.
	opCfg := operator.DefaultConfig()
	opCfg.Name = "cairn"
	opCfg.MemoryLimit = cairnMemoryLimit
	opCfg.Supervise.Heartbeat = supervisorHeartbeat
	opCfg.Services = svcs
	op, err = operator.New(opCfg)
	if err != nil {
		panic(err) // the services are fixed in code; only a code change can break them
	}

	banner.Services(console, op.Tree())
	slog.Info("all services started", "after", time.Since(start).Round(time.Millisecond))

	err = op.Run(context.Background())

	// Run only returns when the supervisor failed: a service it cannot stop
	// holds hardware, or one fails faster than it may restart.
	slog.Error("supervisor failed", "err", err)
	logger.Flush()
	crash.Fail(err)
}
