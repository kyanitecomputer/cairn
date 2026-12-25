// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"src.kyanite.computer/dmtf/ncsi"
	"src.kyanite.computer/dmtf/ncsi/rbt"
)

var testSharedMAC = [6]byte{0xd8, 0x5e, 0xd3, 0x12, 0x3f, 0x14}

// fakeNIC answers the sideband's frames like the NC of a one-channel NIC and
// delivers its answers back to the sideband under test.
type fakeNIC struct {
	mu      sync.Mutex
	sb      *Sideband
	link    uint32
	silent  bool
	sendErr error
	cmds    []ncsi.Type
	filter  [6]byte
	enabled bool
}

const fakeLinkUp = ncsi.LinkStatusUp | 0x7<<1

func (n *fakeNIC) send(frame []byte) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.sendErr != nil {
		return n.sendErr
	}
	pkt, _, err := rbt.Parse(frame)
	if err != nil {
		return err
	}
	h, payload, err := ncsi.ParseCommand(pkt)
	if err != nil {
		return err
	}
	n.cmds = append(n.cmds, h.Type)
	if n.silent {
		return nil
	}
	var data []byte
	switch h.Type {
	case ncsi.TypeGetVersionID:
		data = make([]byte, 36)
		copy(data, []byte{0xf1, 0xf2, 0xf0})
		copy(data[8:], "fake NIC")
		binary.BigEndian.PutUint16(data[26:], 0x8086)
	case ncsi.TypeGetCapabilities:
		data = make([]byte, 28)
		binary.BigEndian.PutUint32(data[0:], ncsi.CapAllMulticast)
		binary.BigEndian.PutUint32(data[4:], 0xf)
		binary.BigEndian.PutUint32(data[16:], 7)
		data[23], data[27] = 1, 1
	case ncsi.TypeGetLinkStatus:
		data = binary.BigEndian.AppendUint32(nil, n.link)
		data = append(data, make([]byte, 8)...)
	case ncsi.TypeSetMACAddress:
		copy(n.filter[:], payload[:6])
	case ncsi.TypeEnableChannel:
		n.enabled = true
	}
	resp, err := ncsi.AppendResponse(nil, h.Channel, h.MCID, h.IID, h.Type, ncsi.CodeCompleted, ncsi.ReasonNone, data)
	if err != nil {
		return err
	}
	n.sb.Deliver(rbt.AppendFrame(nil, rbt.Broadcast, resp))
	return nil
}

func (n *fakeNIC) setLink(link uint32) {
	n.mu.Lock()
	n.link = link
	n.mu.Unlock()
}

func (n *fakeNIC) aen(t ncsi.AENType, data []byte) {
	pkt, err := ncsi.AppendAEN(nil, 0, 0, t, data)
	if err != nil {
		panic(err)
	}
	n.sb.Deliver(rbt.AppendFrame(nil, rbt.Broadcast, pkt))
}

func newTestSideband(t *testing.T, nic *fakeNIC) *Sideband {
	t.Helper()
	cfg := ncsi.DefaultConfig()
	cfg.MAC = testSharedMAC
	sb, err := NewSideband(cfg, nic.send)
	if err != nil {
		t.Fatal(err)
	}
	nic.sb = sb
	return sb
}

func TestSidebandBringsTheLinkUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: fakeLinkUp}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		synctest.Wait()

		st := sb.State()
		if !st.Up || st.Link.SpeedMbps != 1000 || !st.Link.FullDuplex || st.UpCount != 1 || st.Changes != 1 || !st.PHYFound {
			t.Fatalf("state %+v", st)
		}
		if nic.filter != testSharedMAC || !nic.enabled {
			t.Errorf("channel not configured: filter %x, enabled %v", nic.filter, nic.enabled)
		}
		status := sb.Status()
		if status.State != ncsi.StateActive || len(status.Channels) != 1 || status.Channels[0].Version.Name() != "fake NIC" {
			t.Errorf("status %+v", status)
		}
		if got := FormatChannel(status.Channels[0]); got != `NC-SI 1.2.0, firmware "fake NIC" 00.00.00.00, PCI 8086:0000, IANA 0` {
			t.Errorf("FormatChannel = %q", got)
		}
		select {
		case <-sb.Changes():
		default:
			t.Error("no change notification")
		}
		cancel()
		synctest.Wait()
	})
}

func TestSidebandFollowsTheLAN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: fakeLinkUp}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		synctest.Wait()

		// An AEN reports the unplugged cable at once.
		nic.aen(ncsi.AENTypeLinkStatusChange, make([]byte, 8))
		synctest.Wait()
		st := sb.State()
		if st.Up || st.Changes != 2 {
			t.Fatalf("after the AEN: %+v", st)
		}
		// A link change without an AEN is found by the poll.
		nic.setLink(ncsi.LinkStatusUp | 0x5<<1)
		time.Sleep(ncsi.DefaultLinkPoll + time.Millisecond)
		synctest.Wait()
		st = sb.State()
		if !st.Up || st.Link.SpeedMbps != 100 || st.UpCount != 2 {
			t.Fatalf("after the poll: %+v", st)
		}
		cancel()
		synctest.Wait()
	})
}

// captureLog returns a function that gives the log lines written since its
// last call.
func captureLog(t *testing.T) func() []string {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() []string {
		lines := strings.Split(buf.String(), "\n")
		buf.Reset()
		return lines[:len(lines)-1]
	}
}

// The I210 of the board changes link status bits that the log does not show,
// about once a minute for one poll while its port has no cable.
func TestSidebandLogsOnlyWhatChanged(t *testing.T) {
	lines := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: ncsi.LinkStatusAutoNegotiate}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		synctest.Wait()
		if got := lines(); len(got) != 2 || !strings.Contains(got[1], "state=active") || !strings.Contains(got[1], "link_up=false") {
			t.Fatalf("log of the start: %q", got)
		}
		poll := func(link uint32) {
			nic.setLink(link)
			time.Sleep(ncsi.DefaultLinkPoll + time.Millisecond)
			synctest.Wait()
		}

		for range 50 {
			poll(ncsi.LinkStatusAutoNegotiate | ncsi.LinkStatusAutoNegDone)
			poll(ncsi.LinkStatusAutoNegotiate)
		}
		if got := lines(); len(got) != 0 {
			t.Errorf("%d lines without a change in them, the first: %s", len(got), got[0])
		}
		st := sb.Status()
		if want := (OtherChanges{Count: 100, Bits: ncsi.LinkStatus{Status: ncsi.LinkStatusAutoNegDone}}); st.Other != want || st.LinkChanges != 0 {
			t.Errorf("other changes %+v, want %+v; link changes %d", st.Other, want, st.LinkChanges)
		}
		if got, want := st.Format(), "100 changes not logged, of the bits status 00000040 other 00000000 OEM 00000000\n"; !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}

		// A link that flaps is logged and counted every time.
		for range 5 {
			poll(fakeLinkUp)
			poll(ncsi.LinkStatusAutoNegotiate)
		}
		got := lines()
		if len(got) != 10 || !strings.Contains(got[0], "link_up=true speed_mbps=1000") || !strings.Contains(got[1], "link_up=false") {
			t.Errorf("log of the flapping link: %q", got)
		}
		if st := sb.Status(); st.LinkChanges != 10 || st.Other.Count != 100 {
			t.Errorf("link changes %d, other %d", st.LinkChanges, st.Other.Count)
		}

		// So is a NIC that lost its configuration, although it ends as before.
		nic.aen(ncsi.AENTypeConfigRequired, nil)
		time.Sleep(ncsi.DefaultConfigDelay + time.Second)
		synctest.Wait()
		if got := lines(); len(got) != 2 || !strings.Contains(got[0], "state=configuring") || !strings.Contains(got[1], "state=active") {
			t.Errorf("log of the new configuration: %q", got)
		}
		cancel()
		synctest.Wait()
	})
}

func TestSidebandWithoutANIC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: fakeLinkUp, silent: true}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		time.Sleep(time.Second)
		synctest.Wait()
		st := sb.State()
		if st.Up || st.PHYFound || st.Err == "" {
			t.Fatalf("state %+v", st)
		}
		// The NIC powers up later, as the host does: the next probe finds it.
		nic.mu.Lock()
		nic.silent = false
		nic.mu.Unlock()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if st := sb.State(); !st.Up || st.Err != "" {
			t.Fatalf("state after the NIC appeared: %+v", st)
		}
		cancel()
		synctest.Wait()
	})
}

func TestSidebandReportsSendFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: fakeLinkUp, sendErr: errors.New("ring busy")}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := sb.Status().SendErr; got == "" {
			t.Error("send failure not reported")
		}
		nic.mu.Lock()
		nic.sendErr = nil
		nic.mu.Unlock()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if sb.Status().SendErr != "" || !sb.State().Up {
			t.Errorf("status %+v", sb.Status())
		}
		cancel()
		synctest.Wait()
	})
}

func TestSidebandDeliverNeverBlocks(t *testing.T) {
	sb := newTestSideband(t, &fakeNIC{})
	for range 10 * sidebandQueue {
		sb.Deliver([]byte{1, 2, 3})
	}
	if len(sb.rx) != sidebandQueue {
		t.Errorf("queued %d frames", len(sb.rx))
	}
	// Frames that are no NC-SI control frames are ignored.
	sb.receive([]byte{1, 2, 3})
}

func TestSidebandStatusFormat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: fakeLinkUp}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		synctest.Wait()
		got := sb.Status().Format()
		for _, want := range []string{
			"State:     active, package 0 channel 0",
			"Link:      up, 1000 Mbit/s full duplex; host NIC driver not running; 1 changes",
			"Link raw:  status 0000000f other 00000000 OEM 00000000; 0 changes not logged\n",
			"Channel:   package 0 channel 0 (in use), up, 1000 Mbit/s full duplex",
			`NIC:       NC-SI 1.2.0, firmware "fake NIC"`,
			"Offers:    1 unicast, 0 multicast, 0 mixed MAC filters, 0 VLAN filters, 1 channels; global multicast filter true",
			"broadcast filters ARP+DHCP client+DHCP server+NetBIOS",
			"AENs link status+configuration required+host driver status",
			"Filters:   unicast d8:5e:d3:12:3f:14, broadcast ARP+DHCP client, multicast none",
			"AENs:      link 0, configuration required 0, host driver 0, other 0, ignored 0",
			"Probes:    1, failures 0",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("output lacks %q:\n%s", want, got)
			}
		}
		cancel()
		synctest.Wait()

		down := &fakeNIC{silent: true}
		sb = newTestSideband(t, down)
		ctx, cancel = context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		time.Sleep(time.Second)
		synctest.Wait()
		got = sb.Status().Format()
		if !strings.Contains(got, "State:     waiting") || !strings.Contains(got, "Error:     ncsi: no network controller answered") || strings.Contains(got, "Filters:") {
			t.Errorf("silent NIC:\n%s", got)
		}
		cancel()
		synctest.Wait()
	})
}

func TestSidebandRescan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nic := &fakeNIC{link: fakeLinkUp}
		sb := newTestSideband(t, nic)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = sb.Run(ctx) }()
		synctest.Wait()
		before := sb.Status().Stats.Probes
		sb.Rescan()
		synctest.Wait()
		st := sb.Status()
		if st.Stats.Probes != before+1 || st.State != ncsi.StateActive {
			t.Errorf("probes %d (was %d), state %v", st.Stats.Probes, before, st.State)
		}
		cancel()
		synctest.Wait()
	})
}
