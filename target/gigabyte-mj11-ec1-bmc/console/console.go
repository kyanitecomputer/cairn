// Package console wires the shared core/console shell onto the MJ11-EC1 BMC
// serial console (UART5) and registers the cairn BMC command set.
//
// The shell engine (line editing, history, completion, dispatch) lives in
// src.kyanite.computer/core/console; this package supplies the board transport
// (a blocking reader over the polled UART) and the domain commands (system
// info, chassis power, raw register access for bring-up, reboot).
//
// This package is only compiled for GOOS=tamago.

//go:build tamago

package console

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
	"github.com/usbarmory/tamago/soc/aspeed/ast2500"
	"src.kyanite.computer/aspeed-go/reg"
	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/configcmd"
	"src.kyanite.computer/cairn/pkg/pwprompt"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/eeprom"
	mjnet "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/net"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/sku"
	mjstore "src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/store"
	"src.kyanite.computer/cairn/target/gigabyte-mj11-ec1-bmc/watchdog"
	"src.kyanite.computer/core/crashrec"
	"src.kyanite.computer/core/supervise"
	cwatchdog "src.kyanite.computer/core/watchdog"
)

// mdMaxWords caps a single md read so a typo cannot dump megabytes of MMIO.
const mdMaxWords = 64

// AST2500 SPI flash windows: an AHB write there becomes a NOR page program
// while the flash controller is write-enabled.
var flashWindows = [][2]uint64{
	{0x0000_0000, 0x1000_0000},
	{0x2000_0000, 0x3000_0000},
}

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
	// Faults runs the faults that the console injects.
	Faults *Faults
	// Stall blocks the supervisor loop for a while.
	Stall func(time.Duration) error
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
	// Commands are further commands of the target, such as the one that
	// manages the accounts.
	Commands []console.Command
}

// NewShell builds a cairn BMC console shell from opt. Each call returns an
// independent shell instance carrying its own line-editing and history state.
func NewShell(opt Options) *console.Shell {
	return console.New(console.Config{
		Prompt: "cairn# ",
		Banner: "Cairn BMC console",
		Commands: append([]console.Command{
			showCmd(opt),
			configcmd.Command(opt.Cfg.NewEditor(), configcmd.Options{Persistent: opt.Store != nil && opt.Store.KV() != nil}),
			storeCmd(opt),
			eepromCmd(opt),
			netCmd(opt.Net),
			ncsiCmd(opt.Net),
			powerCmd(opt),
			mdCmd(),
			mwCmd(),
			wdtCmd(opt),
			faultCmd(opt),
			retainCmd(opt),
			rngCmd(),
			hashbenchCmd(),
			irqCmd(),
			sleepCmd(),
		}, opt.Commands...),
		Reset: opt.Restart,
	})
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

func showCmd(opt Options) console.Command {
	return console.Command{
		Name: "show",
		Help: "show system|tree|sku|net — system info (hostname, uptime, memory), supervision tree, board identity, management ports",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"system", "tree", "sku", "net"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) == 1 && args[0] == "tree" {
				return showTree(opt.Tree()), nil
			}
			if len(args) == 1 && args[0] == "sku" {
				return showSKU(opt.Identity), nil
			}
			if len(args) == 1 && args[0] == "net" {
				return netText(opt.Net), nil
			}
			if len(args) == 0 || args[0] != "system" && args[0] != "sys" {
				return "usage: show system|tree|sku|net", nil
			}
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			var b strings.Builder
			fmt.Fprintf(&b, "Hostname:    %s\n", opt.Cfg.Hostname())
			fmt.Fprintf(&b, "Chassis:     %s (power %s)\n", opt.Chassis.Model(), opt.Chassis.Power())
			fmt.Fprintf(&b, "Boot:        #%d, reset by %s\n", opt.Crash.Boot(), resetWords(opt.Crash.Reset()))
			fmt.Fprintf(&b, "Uptime:      %s\n", time.Since(opt.Start).Round(time.Second))
			fmt.Fprintf(&b, "CPU idle:    %s of %s\n", time.Duration(ast2500.IdleTime()).Round(time.Millisecond), time.Since(opt.Start).Round(time.Millisecond))
			fmt.Fprintf(&b, "Heap:        %d KiB in use, %d KiB from the system\n", ms.HeapInuse>>10, ms.Sys>>10)
			fmt.Fprintf(&b, "Runtime:     %s/%s %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
			return b.String(), nil
		},
	}
}

// resetWords describes why the BMC started.
func resetWords(r crashrec.Reset) string {
	if r.Source == "" {
		return r.Reason.String()
	}
	return fmt.Sprintf("%s (%s)", r.Reason, r.Source)
}

// showTree lists the supervised children with their state and starts.
func showTree(t supervise.Tree) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s)", t.Name, t.Strategy)
	for _, c := range t.Children {
		fmt.Fprintf(&b, "\n  %-10s %-9s %-9s starts %d", c.Name, c.State, c.Restart, c.Starts)
	}
	return b.String()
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

func powerCmd(opt Options) console.Command {
	return console.Command{
		Name: "power",
		Help: "power on|off|status — host chassis power control",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"on", "off", "status"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) != 1 {
				return "usage: power on|off|status", nil
			}
			switch args[0] {
			case "status":
				return fmt.Sprintf("chassis power: %s", opt.Chassis.Power()), nil
			case "on":
				if err := opt.Chassis.SetPower(true); err != nil {
					return "", err
				}
				return "chassis power on requested", nil
			case "off":
				if err := opt.Chassis.SetPower(false); err != nil {
					return "", err
				}
				return "chassis power off requested", nil
			default:
				return "usage: power on|off|status", nil
			}
		},
	}
}

// mdCmd implements md <hex-addr> [words]: 32-bit memory/MMIO display. This is a
// bring-up tool (register inspection over the console).
func mdCmd() console.Command {
	return console.Command{
		Name: "md",
		Help: "md <hex-addr> [words] — display 32-bit words (bring-up tool)",
		Run: func(args []string) (string, error) {
			if len(args) < 1 || len(args) > 2 {
				return "usage: md <hex-addr> [words]", nil
			}
			addr, err := parseHex(args[0])
			if err != nil {
				return "", err
			}
			words := 1
			if len(args) == 2 {
				words, err = strconv.Atoi(args[1])
				if err != nil || words < 1 || words > mdMaxWords {
					return fmt.Sprintf("words must be 1..%d", mdMaxWords), nil
				}
			}
			if addr%4 != 0 {
				return "address must be 4-byte aligned", nil
			}
			if addr+uint64(words)*4 > 1<<32 {
				return "range must lie below 4 GiB", nil
			}
			var b strings.Builder
			for i := range words {
				a := addr + uint64(i)*4
				if i%4 == 0 {
					if i > 0 {
						b.WriteByte('\n')
					}
					fmt.Fprintf(&b, "%08x:", a)
				}
				fmt.Fprintf(&b, " %08x", read32(a))
			}
			return b.String(), nil
		},
	}
}

// mwCmd implements mw <hex-addr> <hex-value>: 32-bit memory/MMIO write. It
// refuses the SPI flash windows.
func mwCmd() console.Command {
	return console.Command{
		Name: "mw",
		Help: "mw <hex-addr> <hex-value> — write a 32-bit word (bring-up tool)",
		Run: func(args []string) (string, error) {
			if len(args) != 2 {
				return "usage: mw <hex-addr> <hex-value>", nil
			}
			addr, err := parseHex(args[0])
			if err != nil {
				return "", err
			}
			if addr%4 != 0 {
				return "address must be 4-byte aligned", nil
			}
			if addr >= 1<<32 {
				return "address must lie below 4 GiB", nil
			}
			for _, w := range flashWindows {
				if addr >= w[0] && addr < w[1] {
					return "refusing to write the SPI flash window", nil
				}
			}
			val, err := parseHex(args[1])
			if err != nil {
				return "", err
			}
			if val > 0xffffffff {
				return "value must fit in 32 bits", nil
			}
			write32(addr, uint32(val))
			return fmt.Sprintf("%08x: %08x", addr, read32(addr)), nil
		},
	}
}

func parseHex(s string) (uint64, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid hex %q", s)
	}
	return v, nil
}

//go:nosplit
func read32(addr uint64) uint32 {
	return reg.Read32(uintptr(addr))
}

//go:nosplit
func write32(addr uint64, val uint32) {
	reg.Write32(uintptr(addr), val)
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
