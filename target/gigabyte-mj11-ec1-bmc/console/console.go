// Package console wires the shared core/console shell onto the MJ11-EC1 BMC
// serial console (UART5) and registers the cairn BMC command set.
//
// The shell engine (line editing, history, completion, dispatch) lives in
// src.kyanite.computer/core/console; this package supplies the board transport
// (a blocking reader over the polled UART) and the domain commands (system
// info, configuration, network, chassis power, reboot; see lab.go for those of the
// lab build).
//
// This package is only compiled for GOOS=tamago.

//go:build tamago

package console

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/pwprompt"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	mjstore "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/store"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/watchdog"
	"src.kyanite.computer/core/crashrec"
	"src.kyanite.computer/core/supervise"
	cwatchdog "src.kyanite.computer/core/watchdog"
)

// Options carries the target surfaces the console commands operate on.
type Options struct {
	Cfg *config.Manager
	// Store is the flash store, nil if the boot flash did not come up.
	Store   *mjstore.Store
	Chassis bmcdev.Chassis
	Start   time.Time // process start, for uptime
	// Watchdog is the armed watchdog timer and Feeder the service that kicks it.
	Watchdog *watchdog.Timer
	Feeder   *cwatchdog.Feeder
	// Lab is what the commands of a lab build operate on, nil in a production
	// build; see [LabOptions].
	Lab any
	// Tree describes the supervision tree.
	Tree func() supervise.Tree
	// Crash is the crash record of this boot.
	Crash *crashrec.Store
	// Restart resets the BMC as a deliberate restart; it does not return.
	Restart func()
	// Identity is what the SKU EEPROM told at boot.
	Identity sku.Identity
	// EEPROM is the whole identity EEPROM, nil if it did not open.
	EEPROM io.ReaderAt
	// Net is the management port, nil if it did not start.
	Net *mjnet.Net
	// Sensors returns the last measurements of the board.
	Sensors func() []sensor.Reading
	// Commands are further commands of the target, such as the one that
	// manages the accounts.
	Commands []console.Command
}

// NewShell builds a cairn BMC console shell from opt. Each call returns an
// independent shell instance carrying its own line-editing and history state.
func NewShell(opt Options) *console.Shell {
	cfg := bmccmd.DefaultConfig()
	cfg.Cfg = opt.Cfg
	cfg.Persistent = opt.Store != nil && opt.Store.KV() != nil
	cfg.Chassis = opt.Chassis
	cfg.Sections = []bmccmd.Section{
		bmccmd.System(func() bmccmd.SystemInfo { return systemInfo(opt) }),
		bmccmd.Tree(opt.Tree),
		bmccmd.Sensors(opt.Sensors),
		{Name: "sku", Help: "board identity", Text: func() string { return showSKU(opt.Identity) }},
		{Name: "net", Help: "management ports", Text: func() string { return netText(opt.Net) }},
	}
	cfg.Commands = append([]console.Command{
		storeCmd(opt),
		eepromCmd(opt),
		netCmd(opt.Net),
		ncsiCmd(opt.Net),
		wdtCmd(opt),
		retainCmd(opt),
		rngCmd(),
		hashbenchCmd(),
		irqCmd(),
		sleepCmd(),
	}, opt.Commands...)
	cfg.Commands = append(cfg.Commands, labCmds(opt)...)
	cfg.Reset = opt.Restart
	sh, err := bmccmd.NewShell(cfg)
	if err != nil {
		panic(err) // the options are filled in by main; only a code change can break them
	}
	return sh
}

// Service returns a supervised service function that runs the interactive
// console on UART5. It never returns under normal operation.
func Service(opt Options) func(ctx context.Context) error {
	sh := NewShell(opt)
	return func(ctx context.Context) error {
		sh.Run(&uartRW{})
		return nil // unreachable on hardware; restart if the loop ever exits
	}
}

// --- commands ----------------------------------------------------------------

// systemInfo is what the system section of show tells.
func systemInfo(opt Options) bmccmd.SystemInfo {
	return bmccmd.SystemInfo{
		Hostname: opt.Cfg.Hostname(),
		Chassis:  opt.Chassis,
		Boot:     fmt.Sprintf("#%d, reset by %s", opt.Crash.Boot(), resetWords(opt.Crash.Reset())),
		Start:    opt.Start,
		CPUIdle:  func() time.Duration { return time.Duration(ast2500.IdleTime()) },
	}
}

// resetWords describes why the BMC started.
func resetWords(r crashrec.Reset) string {
	if r.Source == "" {
		return r.Reason.String()
	}
	return fmt.Sprintf("%s (%s)", r.Reason, r.Source)
}

func showSKU(id sku.Identity) string {
	if id.Err != nil {
		return fmt.Sprintf("SKU EEPROM: unusable (%v)\nMgmt MAC:   %s (%s)", id.Err, sku.FormatMAC(id.Mgmt), id.MgmtSource)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "NIC policy:  %s\n", id.Info.ConfigFile)
	fmt.Fprintf(&b, "MAC1:        %s (%s, NC-SI)\n", sku.FormatMAC(id.MAC1), id.Info.Shared.Mode)
	fmt.Fprintf(&b, "MAC2:        %s (%s, RGMII)\n", sku.FormatMAC(id.MAC2), id.Info.Dedicated.Mode)
	fmt.Fprintf(&b, "Mgmt MAC:    %s (%s)", sku.FormatMAC(id.Mgmt), id.MgmtSource)
	return b.String()
}

// eepromCmd reports what the identity EEPROM holds, to find out what a unit
// really has. It only reads, and leaves serial numbers out.
func eepromCmd(opt Options) console.Command {
	return console.Command{
		Name: "eeprom",
		Help: "eeprom — read-only layout of the identity EEPROM: size, SKU image, IPMI FRU areas",
		Run: func([]string) (string, error) {
			if opt.EEPROM == nil {
				return "identity EEPROM did not open", nil
			}
			var b strings.Builder
			eeprom.Report(&b, opt.EEPROM)
			return strings.TrimRight(b.String(), "\n"), nil
		},
	}
}

// --- transport ----------------------------------------------------------------

// uartRW adapts the polled UART5 into the blocking io.ReadWriter the console
// engine expects. Read blocks until a byte arrives, yielding to the scheduler
// between polls; Write transmits synchronously.
type uartRW struct{}

func (uartRW) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c, ok := tboard.UART5.Rx(); ok {
			p[0] = c
			return 1, nil
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
}

func (uartRW) Write(p []byte) (int, error) {
	tboard.UART5.Write(p)
	return len(p), nil
}

// SecretPrompt reads a line from the console without echoing it, for
// commands that ask for a password. It is called from a command, while the
// shell is not reading, so that it has the UART to itself.
func SecretPrompt(prompt string) (string, error) {
	return pwprompt.Read(uartRW{}, uartRW{}, prompt)
}

// Say writes a line to the console at once, for a command that wants to show
// progress before it returns its output.
func Say(line string) {
	tboard.UART5.Write([]byte(line + "\r\n"))
}
