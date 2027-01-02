// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package cairn is the BMC that every board runs. A board has a main.go with a
// [Config], which says what the board has and what drives it, and calls [Main].
// Console, SSH, Redfish, web UI, accounts and the internal bus come from here
// and are the same everywhere.
//
// A Config is only data: building one touches no hardware. Main opens the parts
// in an order of its own. A part that is left out is not there: no service, no
// command and no Redfish resource exists for it. A part that is given but does
// not start is logged, and the BMC runs without it.
//
// Others may build on this package, but it can still change.
package cairn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

	"src.kyanite.computer/cairn/pkg/bmccmd"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/control"
	"src.kyanite.computer/cairn/pkg/hostconsole"
	"src.kyanite.computer/cairn/pkg/hostpower"
	"src.kyanite.computer/cairn/pkg/indicator"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/sensor"
	"src.kyanite.computer/core/cfgstore"
	"src.kyanite.computer/core/console"
	"src.kyanite.computer/core/cryptopolicy"
	"src.kyanite.computer/core/operator"
	"src.kyanite.computer/core/pqtls"
	"src.kyanite.computer/core/watchdog"
	"src.kyanite.computer/redfish/gen"
)

// ErrConfig reports an unusable [Config].
var ErrConfig = errors.New("cairn: invalid config")

// Config describes a board.
type Config struct {
	Board Board
	// Defaults are the factory settings.
	Defaults config.Defaults
	// Platform is the chip. It is required.
	Platform Platform
	// Store keeps the settings, the accounts and the keys. Without one they
	// are lost at every restart.
	Store Store
	// Identity is where this unit says who it is, such as an EEPROM.
	Identity Identity
	// Network is the management network. Without one the BMC has only its
	// serial console.
	Network Network
	// Host is the computer that the BMC manages.
	Host Host
	// Indicators are the LEDs. A board without them has none.
	Indicators Indicators
	// Control has the sensors, in groups. The platform has to be a
	// [Measurer] for them.
	Control []Control
	// WeakKeys says that earlier images for this board made predictable keys.
	// They are deleted once, see package weakkeys.
	WeakKeys bool
	// Ports is for a system that shares its network with others. A board
	// leaves it empty.
	Ports Ports
}

// Ports says how Redfish and SSH are offered, where that is not up to Cairn
// alone.
type Ports struct {
	// HTTPS is the port of Redfish and the web UI. The default is 443.
	HTTPS int
	// Listen opens it. The default listens on all addresses.
	Listen func(port int) (net.Listener, error)
	// NoRedirect leaves port 80 closed, and NoSSH the ports 22 and 2200.
	NoRedirect, NoSSH bool
	// Certs keeps the certificates instead of the store.
	Certs pqtls.Store
	// Hosts are the names in the certificates. The default is the host name.
	Hosts func() []string
	// TLSLevel is the level to start at. Above 0 it admits clients without
	// post-quantum cryptography.
	TLSLevel cryptopolicy.Level
}

// Board has the names of the board.
type Board struct {
	// ID is the name of the target, in lower case letters, digits and dashes.
	ID string
	// Manufacturer and Model are for people.
	Manufacturer, Model string
	// Chassis is the form of the enclosure. The default is Other.
	Chassis gen.ChassisType
}

// Host is the computer that the BMC manages.
type Host struct {
	// Lines is the wiring to it. Without it the BMC has no host.
	Lines HostLines
	// Console is its serial console, if the BMC has a line to it.
	Console HostConsole
	// Timing is filled from [hostpower.DefaultTiming] where it is zero.
	Timing hostpower.Timing

	settle time.Duration // of the front panel, for tests
}

// HostLines is the wiring to the host. It may also have [Services], [Commands]
// and [Sections].
type HostLines interface {
	// Open sets up the lines without an effect on the host. If only a part of
	// them works, it returns the driver of that part and the error. If the
	// driver is also panel.Lines and a [hostpower.Panel], the BMC handles the
	// buttons of the front panel.
	Open() (hostpower.Driver, error)
}

// HostConsole is the serial console of the host. It may also have [Services],
// [Commands] and [Sections].
type HostConsole interface {
	// Open starts to listen. What the host prints goes to received, and lost
	// says that characters are missing right after it. The connector on the
	// board has the input.
	Open(received func(data []byte, lost bool)) (hostconsole.Driver, error)
}

// Indicators are the LEDs and the location button of the enclosure. They may also
// have [Services], [Commands] and [Sections].
type Indicators interface {
	// Open takes the pins.
	Open() (indicator.Driver, error)
}

// Control is a group of sensors that are read one after the other. A slow one,
// such as a fan that may stand still, belongs into a group of its own.
type Control struct {
	// Name is the name of the service that reads them.
	Name    string
	Sensors []Sensor
	// Fans follow a temperature of this group. Their tachometers belong to it
	// as well, and a fan has the name of its tachometer.
	Fans []control.Fan
}

// Sensor is a sensor and what its value means.
type Sensor struct {
	control.Sensor
	// Limits are in volts, turns per minute or degrees Celsius.
	Limits sensor.Limits
}

// Platform is what a chip gives to every board that has it. It may also be a
// [Starter], a [Restarter], a [Measurer] and more, and have [Services],
// [Commands] and [Sections].
type Platform interface {
	// Name names the chip.
	Name() string
	// Console is the serial console. Its Read waits for a key.
	Console() io.ReadWriter
	// Entropy says why no keys can be made, nil if they can.
	Entropy() error
	// Watchdog is the armed hardware watchdog, nil without one.
	Watchdog() watchdog.Timer
	// MemoryLimit is the soft limit of the heap in bytes, 0 for none.
	MemoryLimit() int64
	// Fail is called when the services cannot go on. It resets the BMC if the
	// chip can, and does not return then.
	Fail(err error)
}

// Restarter is a [Platform] that can restart the BMC. Without it neither the
// console nor Redfish offers a restart.
type Restarter interface {
	// Restart does not return.
	Restart()
}

// Starter is a [Platform] with something to do before anything else.
type Starter interface {
	// Start runs first. There is no log yet.
	Start()
	// Report logs what Start did and found. Long texts go to w.
	Report(w io.Writer)
}

// Measurer is a [Platform] that can read sensors.
type Measurer interface {
	// Measure starts what the sensors and fans need. The driver is used for them
	// only. No fan is driven yet.
	Measure(sensors []control.Sensor, fans []control.Fan) (control.Driver, error)
}

// Unique is a [Platform] whose chips can be told apart.
type Unique interface {
	// MAC returns an address that only this chip has, and false if it cannot
	// tell.
	MAC() (mac [6]byte, ok bool)
}

// Vitals is a [Platform] that knows more for show system.
type Vitals interface {
	// Boot says which start this is and why the BMC started.
	Boot() string
}

// PowerMemory is a [Platform] that can tell a power loss from other restarts.
// Without it the host is never switched on by itself.
type PowerMemory interface {
	// PowerLost reports whether the power was lost before this start. If the
	// chip cannot tell, it was not.
	PowerLost() bool
}

// Idler is a [Platform] that counts for how long its CPU was idle.
type Idler interface {
	// CPUIdle is that time since the start.
	CPUIdle() time.Duration
}

// Store opens the store of the board. It may also have [Services], [Commands]
// and [Sections].
type Store interface {
	Open() (*cfgstore.Store, error)
}

// Identity reads what the unit says about itself. After an error the facts that
// it could still tell hold. It may also have [Commands] and [Sections].
type Identity interface {
	Read() (Facts, error)
}

// Facts are what is known about one unit. Each may be missing.
type Facts struct {
	// MAC is the address of the management port, and SharedMAC that of the
	// one that is shared with the host.
	MAC, SharedMAC [6]byte
	// Manufacturer and Model replace those of the [Board] in Redfish.
	Manufacturer, Model                string
	PartNumber, SerialNumber, AssetTag string
	// Unique is something that no other unit has and that never changes. The
	// UUIDs of the BMC come from it.
	Unique string
}

// Network starts the management network of the board, and the sockets of Go
// with it.
type Network interface {
	Start(NetworkConfig) (Link, error)
}

// NetworkConfig is what the settings say about the network.
type NetworkConfig struct {
	Hostname string
	MAC      [6]byte
	// SharedMAC is the address of the port that is shared with the host, zero
	// if the unit does not say.
	SharedMAC [6]byte
	// Interface names the port to use, one of the MgmtInterfaces of the
	// board's defaults.
	Interface string
	// Static is the address to use when there is no DHCP server.
	Static netip.Prefix
}

// Link is a network that runs. It may also have [Services], [Commands] and
// [Sections].
type Link interface {
	Interfaces() []redfishbmc.Interface
	// WaitReady waits for an address. It returns the zero one if ctx ends.
	WaitReady(ctx context.Context) netip.Addr
}

// The optional methods of the parts.
type (
	// Services has services to supervise. A [Store] or a [Link] is asked for
	// them after it has started.
	Services interface{ Services() []operator.Service }
	// Commands has commands for the console.
	Commands interface{ Commands() []console.Command }
	// Sections has topics for the show command.
	Sections interface{ Sections() []bmccmd.Section }
)

// Normalize fills defaults and reports whether the configuration is usable. It
// touches no hardware, so that a test of the board can call it.
func (c *Config) Normalize() error {
	if c.Platform == nil {
		return fmt.Errorf("%w: no platform", ErrConfig)
	}
	if c.Board.Model == "" || c.Board.Manufacturer == "" {
		return fmt.Errorf("%w: the board has no name", ErrConfig)
	}
	if c.Board.ID == "" || strings.ContainsFunc(c.Board.ID, notInID) {
		return fmt.Errorf("%w: board ID %q", ErrConfig, c.Board.ID)
	}
	if c.Ports.HTTPS < 0 || c.Ports.HTTPS > 65535 {
		return fmt.Errorf("%w: port %d", ErrConfig, c.Ports.HTTPS)
	}
	for i := range c.Control {
		if err := c.Control[i].normalize(c.Platform); err != nil {
			return err
		}
	}
	if c.Board.Chassis == "" {
		c.Board.Chassis = gen.ChassisTypeOther
	}
	c.Defaults.Normalize()
	return nil
}

// notInID says whether r may not be in the ID of a board, which is part of the
// subjects on the bus.
func notInID(r rune) bool {
	return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
}
