// Package console wires the shared core/console shell onto the AST2700 DC-SCM
// serial console (UART12) and registers the cairn BMC command set.
//
// The shell engine (line editing, history, completion, dispatch) lives in
// src.kyanite.computer/core/console; this package supplies the board transport
// (a blocking reader over the polled UART) and the domain commands (system
// info, chassis power).
//
// This package is only compiled for GOOS=tamago.

//go:build tamago

package console

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	tboard "github.com/usbarmory/tamago/board/aspeed/ast2700dcscm"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/flashstore"
	"src.kyanite.computer/cairn/pkg/pwprompt"
)

// Options carries the target surfaces the console commands operate on.
type Options struct {
	Cfg     *config.Manager
	Chassis bmcdev.Chassis
	Start   time.Time // process start, for uptime

	// ConfigStore is the persistent Scree config volume, if available. When
	// set, the `ls` command lists its stored files (config keys + TLS cert).
	ConfigStore *cfgstore.Store

	// Format erases and formats the named flash volume, for storefmt. Nil
	// leaves the command out.
	Format func(volume string) error

	// Extra registers additional target commands.
	Extra []console.Command
}

// NewShell builds a cairn BMC console shell from opt. Each call returns an
// independent shell instance carrying its own line-editing and history state;
// callers that serve concurrent transports (e.g. one shell per SSH session)
// must build a fresh shell per connection, as [console.Shell] is not safe to
// share across concurrent sessions.
func NewShell(opt Options) *console.Shell {
	cmds := []console.Command{
		showCmd(opt),
		powerCmd(opt),
		lsCmd(opt),
		storeCmd(opt),
		storefmtCmd(opt),
	}
	cmds = append(cmds, opt.Extra...)
	return console.New(console.Config{
		Prompt:   "cairn# ",
		Banner:   "Cairn BMC console",
		Commands: cmds,
	})
}

// Service returns a supervised service function that runs the interactive
// console on UART12. It never returns under normal operation.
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
		Help: "show system — system info (hostname, IP, MAC, uptime)",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return []string{"system"}
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if len(args) == 0 || args[0] != "system" && args[0] != "sys" {
				return "usage: show system", nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Hostname:    %s\n", opt.Cfg.Hostname())
			fmt.Fprintf(&b, "Mgmt IP:     %s\n", opt.Cfg.MgmtIP())
			mac := opt.Cfg.MgmtMAC()
			fmt.Fprintf(&b, "Mgmt MAC:    %02x:%02x:%02x:%02x:%02x:%02x\n",
				mac[0], mac[1], mac[2], mac[3], mac[4], mac[5])
			fmt.Fprintf(&b, "Chassis:     %s (power %s)\n", opt.Chassis.Model(), opt.Chassis.Power())
			fmt.Fprintf(&b, "Uptime:      %s\n", time.Since(opt.Start).Round(time.Second))
			fmt.Fprintf(&b, "Runtime:     %s/%s %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
			return b.String(), nil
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

// lsCmd lists the files stored in the persistent Scree config volume (config
// keys and the web TLS certificate/key), with size and a content-kind hint —
// an `ls`-style view of what lives in the flash filesystem.
func lsCmd(opt Options) console.Command {
	return console.Command{
		Name: "ls",
		Help: "ls — list files in the persistent Scree config store (name, size, kind)",
		Run: func(_ []string) (string, error) {
			if opt.ConfigStore == nil {
				return "no persistent config store (running on RAM fallback)", nil
			}
			keys, err := opt.ConfigStore.Keys()
			if err != nil {
				return "", err
			}
			if len(keys) == 0 {
				return "config store is empty", nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%-24s %8s  %s\n", "NAME", "SIZE", "KIND")
			total := 0
			for _, k := range keys {
				v, err := opt.ConfigStore.Get(k)
				if err != nil {
					fmt.Fprintf(&b, "%-24s %8s  %s\n", k, "?", "err")
					continue
				}
				total += len(v)
				fmt.Fprintf(&b, "%-24s %8d  %s\n", k, len(v), contentKind(v))
			}
			fmt.Fprintf(&b, "%d file(s), %d bytes\n", len(keys), total)
			return b.String(), nil
		},
	}
}

// storeCmd reports on the config volume.
func storeCmd(opt Options) console.Command {
	return console.Command{
		Name: "store",
		Help: "store — config volume: journal use, and what the mount found damaged",
		Run: func(args []string) (string, error) {
			if len(args) != 0 {
				return "usage: store", nil
			}
			if opt.ConfigStore == nil {
				return "no config store", nil
			}
			return flashstore.Report(opt.ConfigStore.Stats()), nil
		},
	}
}

// storefmtCmd formats a flash volume that did not mount. The store never
// formats a volume it cannot read, since the data on it may be recoverable, so
// this is how an operator gives up on it.
func storefmtCmd(opt Options) console.Command {
	volumes := []string{"config", "jetstream"}
	return console.Command{
		Name: "storefmt",
		Help: "storefmt config|jetstream — erase and format a flash volume that did not mount (used after a reboot)",
		Complete: func(prev []string, _ string) []string {
			if len(prev) == 0 {
				return volumes
			}
			return nil
		},
		Run: func(args []string) (string, error) {
			if opt.Format == nil || len(args) != 1 || !slices.Contains(volumes, args[0]) {
				return "usage: storefmt config|jetstream", nil
			}
			if err := opt.Format(args[0]); err != nil {
				return "", err
			}
			return args[0] + " volume formatted; reboot to use it", nil
		},
	}
}

// contentKind classifies a stored value for the ls listing: "pem" for a
// PEM-encoded blob, "text" for otherwise-printable data, else "binary".
func contentKind(v []byte) string {
	if strings.HasPrefix(string(v), "-----BEGIN") {
		return "pem"
	}
	for _, c := range v {
		if c != '\t' && c != '\n' && c != '\r' && (c < 0x20 || c > 0x7e) {
			return "binary"
		}
	}
	return "text"
}

// --- transport ----------------------------------------------------------------

// uartRW adapts the polled UART12 into the blocking io.ReadWriter the console
// engine expects. Read blocks until a byte arrives, yielding to the scheduler
// between polls; Write transmits synchronously.
type uartRW struct{}

func (uartRW) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c, ok := tboard.UART12.Rx(); ok {
			p[0] = c
			return 1, nil
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
}

func (uartRW) Write(p []byte) (int, error) {
	tboard.UART12.Write(p)
	return len(p), nil
}

// SecretPrompt reads a line from the console without echoing it, for commands
// that ask for a password. It is called from a command, while the shell is not
// reading, so that it has the UART to itself.
func SecretPrompt(prompt string) (string, error) {
	return pwprompt.Read(uartRW{}, uartRW{}, prompt)
}

// Say writes a line to the console at once, for a command that wants to show
// progress before it returns its output.
func Say(line string) {
	_, _ = uartRW{}.Write([]byte(line + "\r\n"))
}
