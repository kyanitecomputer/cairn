// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"
	"fmt"
	"net/http"
	"reflect"

	"src.kyanite.computer/cairn/pkg/bmcdev"
	"src.kyanite.computer/redfish/auth"
	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/odata"
	"src.kyanite.computer/redfish/server"
	"src.kyanite.computer/redfish/task"
	"src.kyanite.computer/redfish/update"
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

func redfishPower(s bmcdev.PowerState) gen.ResourcePowerState {
	switch s {
	case bmcdev.PowerOn:
		return gen.ResourcePowerStateOn
	case bmcdev.PowerOff:
		return gen.ResourcePowerStateOff
	case bmcdev.PoweringOn:
		return gen.ResourcePowerStatePoweringOn
	case bmcdev.PoweringOff:
		return gen.ResourcePowerStatePoweringOff
	}
	return ""
}

func (p *provider) power() gen.ResourcePowerState {
	if p.cfg.Chassis == nil {
		return ""
	}
	return redfishPower(p.cfg.Chassis.Power())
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
		Id:                 chassisID,
		Name:               "Chassis",
		ChassisType:        p.cfg.ChassisType,
		Manufacturer:       id.Manufacturer,
		Model:              id.Model,
		PartNumber:         id.PartNumber,
		SerialNumber:       id.SerialNumber,
		AssetTag:           id.AssetTag,
		PowerState:         p.power(),
		Status:             enabled(),
		ThermalSubsystem:   odata.Link(base + "/ThermalSubsystem"),
		PowerSubsystem:     odata.Link(base + "/PowerSubsystem"),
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
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetChassis(ctx, prm)
}

const (
	managerLink = odata.Link("/redfish/v1/Managers/" + managerID)
	systemLink  = odata.Link("/redfish/v1/Systems/" + systemID)
)

// The chassis subsystems exist for the Redfish clients that expect them, and
// say nothing about health: the BMC has no sensor or power drivers yet.

func (p *provider) hasChassis(prm server.Params) bool { return prm.Get("ChassisId") == chassisID }

func (p *provider) GetThermalSubsystem(_ context.Context, prm server.Params) (*gen.ThermalSubsystem, error) {
	if !p.hasChassis(prm) {
		return nil, nil
	}
	return &gen.ThermalSubsystem{Id: "ThermalSubsystem", Name: "Thermal Subsystem", Status: enabled()}, nil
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

func (p *provider) ListSensor(context.Context, server.Params) ([]string, error) {
	return []string{}, nil
}
func (p *provider) ListControl(context.Context, server.Params) ([]string, error) {
	return []string{}, nil
}

func (p *provider) GetEnvironmentMetrics(_ context.Context, prm server.Params) (*gen.EnvironmentMetrics, error) {
	if !p.hasChassis(prm) {
		return nil, nil
	}
	return &gen.EnvironmentMetrics{Id: "EnvironmentMetrics", Name: "Environment Metrics"}, nil
}

// --- ComputerSystem -----------------------------------------------------------

// hasSystem is whether id names the host. A BMC without one has no system.
func (p *provider) hasSystem(id string) bool { return p.cfg.Chassis != nil && id == systemID }

func (p *provider) systems() []odata.Link {
	if p.cfg.Chassis == nil {
		return nil
	}
	return []odata.Link{systemLink}
}

func (p *provider) ListComputerSystem(context.Context) ([]string, error) {
	if p.cfg.Chassis == nil {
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
		Links: &gen.ComputerSystemLinks{
			Chassis:   []odata.Link{"/redfish/v1/Chassis/" + chassisID},
			ManagedBy: []odata.Link{managerLink},
		},
	}
	if s.PowerState != "" {
		s.Status = enabled()
	}
	if p.cfg.PowerControl {
		s.Actions = &gen.ComputerSystemActions{
			Reset: &odata.ActionTarget{Target: "/redfish/v1/Systems/" + systemID + "/Actions/ComputerSystem.Reset"},
		}
	}
	return s, nil
}

func (p *provider) PatchComputerSystem(ctx context.Context, prm server.Params, patch *gen.ComputerSystemPatch) (*gen.ComputerSystem, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetComputerSystem(ctx, prm)
}

// ResetComputerSystem drives the chassis power. Only the transitions the
// Chassis interface has are offered: on, and off at once. It cannot ask the
// host to shut down, and it has no restart.
func (p *provider) ResetComputerSystem(ctx context.Context, prm server.Params, params *gen.ComputerSystemResetParameters) (*server.ActionResult, error) {
	if !p.hasSystem(prm.Get("ComputerSystemId")) {
		return nil, notFound(prm)
	}
	rt := gen.ResourceResetTypeForceRestart
	if params.ResetType != nil {
		rt = *params.ResetType
	}
	var on bool
	switch rt {
	case gen.ResourceResetTypeOn, gen.ResourceResetTypeForceOn:
		on = true
	case gen.ResourceResetTypeForceOff:
	default:
		return nil, badResetType("ComputerSystem", rt)
	}
	if err := p.cfg.Chassis.SetPower(on); err != nil {
		return nil, &server.Error{Status: http.StatusInternalServerError, MessageID: odata.MsgInternalError, Message: "The power change failed: " + err.Error()}
	}
	p.log(ctx, "system reset ("+string(rt)+")")
	return nil, nil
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
		Status:             healthy(),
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
		m.Actions = &gen.ManagerActions{Reset: &odata.ActionTarget{Target: base + "/Actions/Manager.Reset"}}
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
	if restart, ok := ctx.Value(restartKey{}).(*bool); ok {
		*restart = true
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
