// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"time"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/cairn/pkg/busview"
	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/odata"
	"src.kyanite.computer/redfish/server"
	"src.kyanite.computer/redfish/task"
	"src.kyanite.computer/redfish/update"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// provider implements the provider interfaces of the generated resources
// with the data of the platform.
type provider struct {
	*Handler
}

func enabled() *gen.ResourceStatus {
	return &gen.ResourceStatus{State: gen.ResourceStateEnabled}
}

func healthy() *gen.ResourceStatus {
	return &gen.ResourceStatus{State: gen.ResourceStateEnabled, Health: gen.ResourceHealthOK}
}

func notFound(p server.Params) error {
	return &server.Error{
		Status:    http.StatusNotFound,
		MessageID: odata.MsgResourceMissingAtURI,
		Message:   "The resource at URI '" + p.Path() + "' was not found.",
	}
}

// readOnly is the answer to a PATCH of a resource that has nothing to
// change yet. A PATCH that sets nothing is a no-op and passes.
func readOnly(patch any) error {
	if reflect.ValueOf(patch).Elem().IsZero() {
		return nil
	}
	return &server.Error{
		Status:    http.StatusBadRequest,
		MessageID: odata.MsgPropertyNotWritable,
		Message:   "The properties of this resource cannot be changed on this BMC yet.",
	}
}

// location is the state of the location LED, nil without one.
func (p *provider) location() *bool {
	if i := p.cfg.States.Indicators(); i != nil {
		return new(i.GetLocationActive())
	}
	return nil
}

// setLocation carries out a PATCH of the location LED. on is its field in patch. If
// anything else is in there, which nothing can change, all of it is refused.
func (p *provider) setLocation(ctx context.Context, patch any, on **bool) (*bool, error) {
	want := *on
	if want != nil && p.location() != nil {
		*on = nil
	}
	if err := readOnly(patch); err != nil || *on != nil || want == nil {
		return nil, err
	}
	if err := p.cfg.States.SetLocation(ctx, *want, actor(ctx), "redfish"); err != nil {
		return nil, &server.Error{Status: http.StatusInternalServerError, MessageID: odata.MsgInternalError, Message: "The location LED was not switched: " + err.Error()}
	}
	return want, nil
}

// actor names the account of a request, for the log.
func actor(ctx context.Context) string {
	if p, ok := auth.PrincipalFrom(ctx); ok {
		return p.Account.UserName
	}
	return "unknown"
}

// log writes what the user of the request did. The message has the name, as
// the [Logbook] keeps nothing else.
func (p *provider) log(ctx context.Context, what string) {
	user := actor(ctx)
	p.cfg.Log(fmt.Sprintf("redfish: %s by %q", what, user), logUser, user)
}

// --- ServiceRoot ----------------------------------------------------------

func (p *provider) GetServiceRoot(context.Context) (*gen.ServiceRoot, error) {
	return &gen.ServiceRoot{
		Id:             "RootService",
		Name:           "Root Service",
		RedfishVersion: "1.21.0",
		UUID:           UUID(p.cfg.Identity.UUID, "service"),
		Systems:        odata.Link("/redfish/v1/Systems"),
		Chassis:        odata.Link("/redfish/v1/Chassis"),
		Managers:       odata.Link("/redfish/v1/Managers"),
		SessionService: odata.Link(auth.SessionServiceURI),
		AccountService: odata.Link(auth.AccountServiceURI),
		UpdateService:  odata.Link(update.ServiceURI),
		Tasks:          odata.Link(task.ServiceURI),
		Links:          gen.ServiceRootLinks{Sessions: odata.Link(auth.SessionsURI)},
	}, nil
}

// --- Chassis ----------------------------------------------------------------

// power is the state of the host, empty if it is not known.
func (p *provider) power() gen.ResourcePowerState {
	switch p.cfg.States.Host().GetPowerState() {
	case v1.PowerState_POWER_STATE_ON:
		return gen.ResourcePowerStateOn
	case v1.PowerState_POWER_STATE_OFF:
		return gen.ResourcePowerStateOff
	case v1.PowerState_POWER_STATE_POWERING_ON:
		return gen.ResourcePowerStatePoweringOn
	case v1.PowerState_POWER_STATE_POWERING_OFF:
		return gen.ResourcePowerStatePoweringOff
	}
	return ""
}

func (p *provider) ListChassis(context.Context) ([]string, error) {
	return []string{"/redfish/v1/Chassis/" + chassisID}, nil
}

func (p *provider) GetChassis(_ context.Context, prm server.Params) (*gen.Chassis, error) {
	if prm.Get("ChassisId") != chassisID {
		return nil, nil
	}
	id := p.cfg.Identity
	base := "/redfish/v1/Chassis/" + chassisID
	return &gen.Chassis{
		Id:               chassisID,
		Name:             "Chassis",
		ChassisType:      p.cfg.ChassisType,
		Manufacturer:     id.Manufacturer,
		Model:            id.Model,
		PartNumber:       id.PartNumber,
		SerialNumber:     id.SerialNumber,
		AssetTag:         id.AssetTag,
		PowerState:       p.power(),
		Status:           p.chassisStatus(),
		ThermalSubsystem: odata.Link(base + "/ThermalSubsystem"),
		PowerSubsystem:   odata.Link(base + "/PowerSubsystem"),

		LocationIndicatorActive: p.location(),

		Sensors:            odata.Link(base + "/Sensors"),
		Controls:           odata.Link(base + "/Controls"),
		EnvironmentMetrics: odata.Link(base + "/EnvironmentMetrics"),
		Links: &gen.ChassisLinks{
			ManagedBy:       []odata.Link{managerLink},
			ComputerSystems: p.systems(),
		},
	}, nil
}

func (p *provider) PatchChassis(ctx context.Context, prm server.Params, patch *gen.ChassisPatch) (*gen.Chassis, error) {
	c, err := p.GetChassis(ctx, prm)
	if c == nil || err != nil {
		return nil, err
	}
	on, err := p.setLocation(ctx, patch, &patch.LocationIndicatorActive)
	if err != nil {
		return nil, err
	}
	if on != nil {
		c.LocationIndicatorActive = on // The bus may tell it a moment later.
	}
	return c, nil
}

const (
	managerLink = odata.Link("/redfish/v1/Managers/" + managerID)
	systemLink  = odata.Link("/redfish/v1/Systems/" + systemID)
)

// The power subsystem exists for the Redfish clients that expect it.

func (p *provider) hasChassis(prm server.Params) bool { return prm.Get("ChassisId") == chassisID }

func (p *provider) GetThermalSubsystem(_ context.Context, prm server.Params) (*gen.ThermalSubsystem, error) {
	if !p.hasChassis(prm) {
		return nil, nil
	}
	return &gen.ThermalSubsystem{
		Id: "ThermalSubsystem", Name: "Thermal Subsystem", Status: enabled(), Fans: odata.Link(fansURI),
	}, nil
}

func (p *provider) PatchThermalSubsystem(ctx context.Context, prm server.Params, patch *gen.ThermalSubsystemPatch) (*gen.ThermalSubsystem, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetThermalSubsystem(ctx, prm)
}

func (p *provider) GetPowerSubsystem(_ context.Context, prm server.Params) (*gen.PowerSubsystem, error) {
	if !p.hasChassis(prm) {
		return nil, nil
	}
	return &gen.PowerSubsystem{Id: "PowerSubsystem", Name: "Power Subsystem", Status: enabled()}, nil
}

func (p *provider) ListControl(context.Context, server.Params) ([]string, error) {
	return []string{}, nil
}

// --- ComputerSystem -----------------------------------------------------------

// hasSystem is whether id names the host. A BMC without one has no system.
func (p *provider) hasSystem(id string) bool { return p.cfg.Host && id == systemID }

func (p *provider) systems() []odata.Link {
	if !p.cfg.Host {
		return nil
	}
	return []odata.Link{systemLink}
}

func (p *provider) ListComputerSystem(context.Context) ([]string, error) {
	if !p.cfg.Host {
		return []string{}, nil
	}
	return []string{string(systemLink)}, nil
}

func (p *provider) GetComputerSystem(_ context.Context, prm server.Params) (*gen.ComputerSystem, error) {
	if !p.hasSystem(prm.Get("ComputerSystemId")) {
		return nil, nil
	}
	id := p.cfg.Identity
	s := &gen.ComputerSystem{
		Id:           systemID,
		Name:         "System",
		SystemType:   gen.ComputerSystemSystemTypePhysical,
		Manufacturer: id.Manufacturer,
		Model:        id.Model,
		PartNumber:   id.PartNumber,
		SerialNumber: id.SerialNumber,
		AssetTag:     id.AssetTag,
		PowerState:   p.power(),

		LocationIndicatorActive: p.location(),

		Links: &gen.ComputerSystemLinks{
			Chassis:   []odata.Link{"/redfish/v1/Chassis/" + chassisID},
			ManagedBy: []odata.Link{managerLink},
		},
	}
	if s.PowerState != "" {
		s.Status = enabled()
	}
	if r := p.cfg.Restore; r != nil {
		s.PowerRestorePolicy = restorePolicies[r.PowerRestore()]
		s.PowerOnDelaySeconds = new(r.PowerOnDelay().Seconds())
	}
	if port := p.cfg.HostSSHPort; port != 0 {
		s.SerialConsole = &gen.ComputerSystemHostSerialConsole{SSH: &gen.ComputerSystemSerialConsoleProtocol{
			ServiceEnabled: new(true), Port: new(int64(port)), SharedWithManagerCLI: new(false),
		}}
	}
	if types := p.systemResets(); len(types) > 0 {
		s.Actions = &gen.ComputerSystemActions{
			Reset: &odata.ActionTarget{
				Target:          string(systemLink) + "/Actions/ComputerSystem.Reset",
				AllowableValues: map[string][]string{"ResetType": types},
			},
		}
	}
	return s, nil
}

func (p *provider) PatchComputerSystem(ctx context.Context, prm server.Params, patch *gen.ComputerSystemPatch) (*gen.ComputerSystem, error) {
	s, err := p.GetComputerSystem(ctx, prm)
	if s == nil || err != nil {
		return nil, err
	}
	policy, delay := patch.PowerRestorePolicy, patch.PowerOnDelaySeconds
	if p.cfg.Restore != nil {
		patch.PowerRestorePolicy, patch.PowerOnDelaySeconds = nil, nil
	}
	rest := *patch
	rest.LocationIndicatorActive = nil
	if err := readOnly(&rest); err != nil {
		return nil, err
	}
	if p.cfg.Restore != nil && (policy != nil || delay != nil) {
		if err := p.setRestore(ctx, s, policy, delay); err != nil {
			return nil, err
		}
	}
	on, err := p.setLocation(ctx, patch, &patch.LocationIndicatorActive)
	if err != nil {
		return nil, err
	}
	if on != nil {
		s.LocationIndicatorActive = on
	}
	return s, nil
}

var restorePolicies = map[string]gen.ComputerSystemPowerRestorePolicyTypes{
	config.RestoreOff:  gen.ComputerSystemPowerRestorePolicyTypesAlwaysOff,
	config.RestoreOn:   gen.ComputerSystemPowerRestorePolicyTypesAlwaysOn,
	config.RestoreLast: gen.ComputerSystemPowerRestorePolicyTypesLastState,
}

// setRestore changes the settings for after a power loss, and s to match. What is
// nil stays as it is.
func (p *provider) setRestore(ctx context.Context, s *gen.ComputerSystem, policy *gen.ComputerSystemPowerRestorePolicyTypes, delay *float64) error {
	if policy != nil {
		s.PowerRestorePolicy = *policy
	}
	if delay != nil {
		s.PowerOnDelaySeconds = delay
	}
	name := string(s.PowerRestorePolicy) // No value of the setting, so it is refused.
	for n, rp := range restorePolicies {
		if rp == s.PowerRestorePolicy {
			name = n
		}
	}
	seconds := *s.PowerOnDelaySeconds
	if seconds != math.Trunc(seconds) || math.Abs(seconds) > math.MaxInt32 {
		seconds = -1
	}
	err := p.cfg.Restore.SetRestore(name, time.Duration(seconds)*time.Second)
	switch {
	case errors.Is(err, config.ErrInvalidValue):
		return &server.Error{Status: http.StatusBadRequest, MessageID: odata.MsgPropertyValueFormatError, Message: "The setting was refused: " + err.Error() + "."}
	case err != nil:
		return &server.Error{Status: http.StatusInternalServerError, MessageID: odata.MsgInternalError, Message: "The setting was not saved: " + err.Error()}
	}
	p.log(ctx, fmt.Sprintf("after a power loss: %s, delay %g s", s.PowerRestorePolicy, *s.PowerOnDelaySeconds))
	return nil
}

// resets are the reset types of a system, in the order that they are offered.
var resets = []struct {
	is     gen.ResourceResetType
	action bmcdev.PowerAction
}{
	{gen.ResourceResetTypeOn, bmcdev.ActionOn},
	{gen.ResourceResetTypeGracefulShutdown, bmcdev.ActionGracefulOff},
	{gen.ResourceResetTypeForceOff, bmcdev.ActionForceOff},
	{gen.ResourceResetTypeForceRestart, bmcdev.ActionReset},
	{gen.ResourceResetTypePowerCycle, bmcdev.ActionCycle},
	{gen.ResourceResetTypeNmi, bmcdev.ActionNMI},
}

// systemResets returns the reset types that the host has now.
func (p *provider) systemResets() []string {
	can := busview.Actions(p.cfg.States.Host())
	var types []string
	for _, r := range resets {
		if slices.Contains(can, r.action) {
			types = append(types, string(r.is))
		}
	}
	return types
}

// ResetComputerSystem asks for an action on the power of the host. It succeeds
// once that was accepted: how it ends is in the PowerState and in the log.
func (p *provider) ResetComputerSystem(ctx context.Context, prm server.Params, params *gen.ComputerSystemResetParameters) (*server.ActionResult, error) {
	if !p.hasSystem(prm.Get("ComputerSystemId")) {
		return nil, notFound(prm)
	}
	if params.ResetType == nil {
		// The type to take then is up to the service, and none is harmless.
		return nil, &server.Error{
			Status: http.StatusBadRequest, MessageID: odata.MsgActionParameterMissing,
			Message: "The action ComputerSystem.Reset requires the parameter ResetType.",
		}
	}
	for _, r := range resets {
		if r.is == *params.ResetType {
			err := p.cfg.States.RequestPower(ctx, bmcdev.PowerRequest{Action: r.action, Actor: actor(ctx), Source: "redfish"})
			return nil, powerError(r.is, err)
		}
	}
	return nil, badResetType("ComputerSystem", *params.ResetType)
}

// powerRetry is when a client may try again while another action runs.
const powerRetry = 10 * time.Second

func powerError(rt gen.ResourceResetType, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bmcdev.ErrPowerUnsupported):
		return badResetType("ComputerSystem", rt)
	case errors.Is(err, bmcdev.ErrPowerState):
		return &server.Error{Status: http.StatusConflict, MessageID: odata.MsgResourceInStandby, Message: "The request was refused: " + err.Error() + "."}
	case errors.Is(err, bmcdev.ErrPowerBusy):
		return &server.Error{
			Status: http.StatusServiceUnavailable, MessageID: odata.MsgServiceTemporarilyUnavailable, RetryAfter: powerRetry,
			Message: "The request was refused: " + err.Error() + ".",
		}
	}
	return &server.Error{Status: http.StatusInternalServerError, MessageID: odata.MsgInternalError, Message: "The power action failed: " + err.Error()}
}

func badResetType(what string, rt gen.ResourceResetType) error {
	return &server.Error{
		Status:    http.StatusBadRequest,
		MessageID: odata.MsgActionParameterValueFormatError,
		Message:   "The value " + string(rt) + " for the parameter ResetType in the action " + what + ".Reset is not supported.",
	}
}

// --- Manager --------------------------------------------------------------------

func (p *provider) ListManager(context.Context) ([]string, error) {
	return []string{"/redfish/v1/Managers/" + managerID}, nil
}

func (p *provider) GetManager(_ context.Context, prm server.Params) (*gen.Manager, error) {
	if prm.Get("ManagerId") != managerID {
		return nil, nil
	}
	base := "/redfish/v1/Managers/" + managerID
	fw := odata.Link(update.FirmwareInventoryURI + "/" + firmwareID)
	m := &gen.Manager{
		Id:                 managerID,
		Name:               "Manager",
		ManagerType:        gen.ManagerTypeBMC,
		UUID:               UUID(p.cfg.Identity.UUID, "manager"),
		Model:              "Cairn",
		FirmwareVersion:    p.cfg.Firmware.Version,
		Status:             p.managerStatus(),
		NetworkProtocol:    odata.Link(base + "/NetworkProtocol"),
		EthernetInterfaces: odata.Link(base + "/EthernetInterfaces"),
		LogServices:        odata.Link(base + "/LogServices"),
		Links: &gen.ManagerLinks{
			ActiveSoftwareImage: fw,
			SoftwareImages:      []odata.Link{fw},
			ManagerForChassis:   []odata.Link{"/redfish/v1/Chassis/" + chassisID},
			ManagerForServers:   p.systems(),
		},
	}
	if p.cfg.Restart != nil {
		m.Actions = &gen.ManagerActions{Reset: &odata.ActionTarget{
			Target: base + "/Actions/Manager.Reset",
			AllowableValues: map[string][]string{"ResetType": {
				string(gen.ResourceResetTypeForceRestart), string(gen.ResourceResetTypeGracefulRestart),
			}},
		}}
	}
	return m, nil
}

func (p *provider) PatchManager(ctx context.Context, prm server.Params, patch *gen.ManagerPatch) (*gen.Manager, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetManager(ctx, prm)
}

// ResetManager restarts the BMC, once the response is out. Only restarts are
// offered; a BMC that powers itself off cannot be turned on again.
func (p *provider) ResetManager(ctx context.Context, prm server.Params, params *gen.ManagerResetParameters) (*server.ActionResult, error) {
	if prm.Get("ManagerId") != managerID {
		return nil, notFound(prm)
	}
	rt := gen.ResourceResetTypeGracefulRestart
	if params.ResetType != nil {
		rt = *params.ResetType
	}
	if rt != gen.ResourceResetTypeForceRestart && rt != gen.ResourceResetTypeGracefulRestart {
		return nil, badResetType("Manager", rt)
	}
	p.log(ctx, "BMC restart requested ("+string(rt)+")")
	if restart, ok := ctx.Value(restartKey{}).(*restartRequest); ok {
		*restart = restartRequest{asked: true, account: actor(ctx)}
	}
	return nil, nil
}

func (p *provider) GetManagerNetworkProtocol(_ context.Context, prm server.Params) (*gen.ManagerNetworkProtocol, error) {
	if prm.Get("ManagerId") != managerID {
		return nil, nil
	}
	host := p.cfg.Network.Hostname()
	on, off := true, false
	port := int64(p.cfg.HTTPSPort)
	return &gen.ManagerNetworkProtocol{
		Id:       "NetworkProtocol",
		Name:     "Manager Network Protocol",
		HostName: host,
		FQDN:     host, // without a domain too, as in ethernetInterface
		Status:   healthy(),
		HTTPS:    &gen.ManagerNetworkProtocolHTTPSProtocol{ProtocolEnabled: &on, Port: &port},
		HTTP:     &gen.ManagerNetworkProtocolProtocol{ProtocolEnabled: &off, Port: new(int64(80))},
		SSH:      &gen.ManagerNetworkProtocolSSHProtocol{ProtocolEnabled: &off, Port: new(int64(22))},
		SSDP:     &gen.ManagerNetworkProtocolSSDProtocol{ProtocolEnabled: &off, Port: new(int64(1900))},
		IPMI:     &gen.ManagerNetworkProtocolProtocol{ProtocolEnabled: &off, Port: new(int64(623))},
	}, nil
}

func (p *provider) PatchManagerNetworkProtocol(ctx context.Context, prm server.Params, patch *gen.ManagerNetworkProtocolPatch) (*gen.ManagerNetworkProtocol, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetManagerNetworkProtocol(ctx, prm)
}
