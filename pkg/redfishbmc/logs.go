// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"
	"strconv"
	"time"

	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/odata"
	"src.kyanite.computer/redfish/server"
)

// logDescription says what the log is and is not, so that a reader does not
// mistake a RAM ring for an audit trail.
const (
	logDescriptionRAM    = "The log of this boot only: records are kept in RAM and are lost when the BMC restarts, and when the log is full, the oldest of the kind there is most of is dropped. The BMC has no real-time clock yet: until its time is set, times count from 1970-01-01 at every start."
	logDescriptionStored = "The log of the BMC. The BMC has no real-time clock yet: until its time is set, times count from 1970-01-01 at every start."
)

func (p *provider) logBase() string {
	return "/redfish/v1/Managers/" + managerID + "/LogServices/" + logID
}

func (p *provider) hasLog(prm server.Params) bool {
	return prm.Get("ManagerId") == managerID && prm.Get("LogServiceId") == logID
}

func (p *provider) ListLogService(_ context.Context, prm server.Params) ([]string, error) {
	if prm.Get("ManagerId") != managerID {
		return []string{}, nil
	}
	return []string{p.logBase()}, nil
}

func (p *provider) GetLogService(_ context.Context, prm server.Params) (*gen.LogService, error) {
	if !p.hasLog(prm) {
		return nil, nil
	}
	persistent := p.cfg.Logs.Persistent()
	desc := logDescriptionRAM
	if persistent {
		desc = logDescriptionStored
	}
	return &gen.LogService{
		Id:              logID,
		Name:            "BMC Log",
		Description:     desc,
		ServiceEnabled:  new(true),
		OverWritePolicy: gen.LogServiceOverWritePolicyWrapsWhenFull,
		LogEntryType:    gen.LogServiceLogEntryTypesEvent,
		Persistency:     new(persistent),
		Status:          enabled(),
		Entries:         odata.Link(p.logBase() + "/Entries"),
		Actions: &gen.LogServiceActions{
			ClearLog: &odata.ActionTarget{Target: p.logBase() + "/Actions/LogService.ClearLog"},
		},
	}, nil
}

func (p *provider) PatchLogService(ctx context.Context, prm server.Params, patch *gen.LogServicePatch) (*gen.LogService, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetLogService(ctx, prm)
}

// ClearLogLogService forgets the log.
func (p *provider) ClearLogLogService(ctx context.Context, prm server.Params, _ *gen.LogServiceClearLogParameters) (*server.ActionResult, error) {
	if !p.hasLog(prm) {
		return nil, notFound(prm)
	}
	p.cfg.Logs.Clear()
	p.log(ctx, "log cleared")
	return nil, nil
}

func (p *provider) entry(e LogEntry) *gen.LogEntry {
	id := strconv.FormatUint(e.ID, 10)
	sev := gen.LogEntryEventSeverityOK
	switch e.Level {
	case SeverityWarning:
		sev = gen.LogEntryEventSeverityWarning
	case SeverityCritical:
		sev = gen.LogEntryEventSeverityCritical
	}
	return &gen.LogEntry{
		ODataID:     p.logBase() + "/Entries/" + id,
		Id:          id,
		Name:        "Log Entry " + id,
		Created:     e.Time.UTC().Format(time.RFC3339),
		EntryType:   gen.LogEntryTypeEvent,
		Severity:    sev,
		Message:     e.Message,
		Originator:  e.Component,
		Persistency: new(p.cfg.Logs.Persistent()),
	}
}

// ListLogEntry returns the whole log, newest last: the collection expands
// its members.
func (p *provider) ListLogEntry(_ context.Context, prm server.Params) ([]*gen.LogEntry, error) {
	if !p.hasLog(prm) {
		return nil, nil
	}
	entries := p.cfg.Logs.Entries()
	out := make([]*gen.LogEntry, len(entries))
	for i, e := range entries {
		out[i] = p.entry(e)
	}
	return out, nil
}

func (p *provider) GetLogEntry(_ context.Context, prm server.Params) (*gen.LogEntry, error) {
	if !p.hasLog(prm) {
		return nil, nil
	}
	id, err := strconv.ParseUint(prm.Get("LogEntryId"), 10, 64)
	if err != nil {
		return nil, nil
	}
	for _, e := range p.cfg.Logs.Entries() {
		if e.ID == id {
			return p.entry(e), nil
		}
	}
	return nil, nil
}

func (p *provider) PatchLogEntry(ctx context.Context, prm server.Params, patch *gen.LogEntryPatch) (*gen.LogEntry, error) {
	if err := readOnly(patch); err != nil {
		return nil, err
	}
	return p.GetLogEntry(ctx, prm)
}
