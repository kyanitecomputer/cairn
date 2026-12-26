// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import "encoding/binary"

// Frame layout constants. The helpers below build and read the few frames the
// console's diagnostics send by themselves, next to the network stack: ICMP
// echo requests and ARP requests.
const (
	ethHeaderLen  = 14
	ipv4HeaderLen = 20
	icmpHeaderLen = 8

	etherTypeIPv4 = 0x0800
	etherTypeARP  = 0x0806

	protoICMP = 1

	icmpEchoReply   = 0
	icmpEchoRequest = 8

	arpPacketLen = 28
	arpRequest   = 1
	arpReply     = 2
)

// internetChecksum is the one's complement sum of RFC 1071 over b.
func internetChecksum(b []byte) uint16 {
	var sum uint32
	for ; len(b) >= 2; b = b[2:] {
		sum += uint32(binary.BigEndian.Uint16(b))
	}
	if len(b) == 1 {
		sum += uint32(b[0]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// buildEchoRequest returns an Ethernet frame with an IPv4 packet that carries
// an ICMP echo request.
func buildEchoRequest(srcMAC, dstMAC [6]byte, src, dst [4]byte, id, seq uint16, payload []byte) []byte {
	total := ipv4HeaderLen + icmpHeaderLen + len(payload)
	f := make([]byte, ethHeaderLen+total)
	copy(f[0:6], dstMAC[:])
	copy(f[6:12], srcMAC[:])
	binary.BigEndian.PutUint16(f[12:], etherTypeIPv4)

	ip := f[ethHeaderLen:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(total))
	binary.BigEndian.PutUint16(ip[4:], seq) // identification
	binary.BigEndian.PutUint16(ip[6:], 0x4000)
	ip[8] = 64
	ip[9] = protoICMP
	copy(ip[12:16], src[:])
	copy(ip[16:20], dst[:])
	binary.BigEndian.PutUint16(ip[10:], internetChecksum(ip[:ipv4HeaderLen]))

	icmp := ip[ipv4HeaderLen:]
	icmp[0] = icmpEchoRequest
	binary.BigEndian.PutUint16(icmp[4:], id)
	binary.BigEndian.PutUint16(icmp[6:], seq)
	copy(icmp[icmpHeaderLen:], payload)
	binary.BigEndian.PutUint16(icmp[2:], internetChecksum(icmp))
	return f
}

// echoReply is the identity of an ICMP echo reply.
type echoReply struct {
	Src, Dst [4]byte
	ID, Seq  uint16
}

// parseEchoReply decodes an Ethernet frame that carries a valid, unfragmented
// ICMP echo reply with correct IPv4 header and ICMP checksums.
func parseEchoReply(f []byte) (echoReply, bool) {
	var r echoReply
	if len(f) < ethHeaderLen+ipv4HeaderLen+icmpHeaderLen || binary.BigEndian.Uint16(f[12:]) != etherTypeIPv4 {
		return r, false
	}
	ip := f[ethHeaderLen:]
	hl := int(ip[0]&0x0f) * 4
	total := int(binary.BigEndian.Uint16(ip[2:]))
	if ip[0]>>4 != 4 || hl < ipv4HeaderLen || total < hl+icmpHeaderLen || total > len(ip) {
		return r, false
	}
	if ip[9] != protoICMP || binary.BigEndian.Uint16(ip[6:])&0x3fff != 0 || internetChecksum(ip[:hl]) != 0 {
		return r, false
	}
	icmp := ip[hl:total]
	if icmp[0] != icmpEchoReply || icmp[1] != 0 || internetChecksum(icmp) != 0 {
		return r, false
	}
	copy(r.Src[:], ip[12:16])
	copy(r.Dst[:], ip[16:20])
	r.ID, r.Seq = binary.BigEndian.Uint16(icmp[4:]), binary.BigEndian.Uint16(icmp[6:])
	return r, true
}

// buildARPRequest returns a broadcast Ethernet frame asking who has target.
func buildARPRequest(srcMAC [6]byte, src, target [4]byte) []byte {
	f := make([]byte, ethHeaderLen+arpPacketLen)
	for i := range 6 {
		f[i] = 0xff
	}
	copy(f[6:12], srcMAC[:])
	binary.BigEndian.PutUint16(f[12:], etherTypeARP)
	a := f[ethHeaderLen:]
	binary.BigEndian.PutUint16(a[0:], 1) // Ethernet
	binary.BigEndian.PutUint16(a[2:], etherTypeIPv4)
	a[4], a[5] = 6, 4
	binary.BigEndian.PutUint16(a[6:], arpRequest)
	copy(a[8:14], srcMAC[:])
	copy(a[14:18], src[:])
	copy(a[24:28], target[:])
	return f
}

// arpMessage is the sender and target of an ARP packet.
type arpMessage struct {
	Op                   uint16
	SenderMAC, TargetMAC [6]byte
	SenderIP, TargetIP   [4]byte
}

// parseARP decodes an Ethernet frame that carries an ARP packet for IPv4 over
// Ethernet.
func parseARP(f []byte) (arpMessage, bool) {
	var m arpMessage
	if len(f) < ethHeaderLen+arpPacketLen || binary.BigEndian.Uint16(f[12:]) != etherTypeARP {
		return m, false
	}
	a := f[ethHeaderLen:]
	if binary.BigEndian.Uint16(a[0:]) != 1 || binary.BigEndian.Uint16(a[2:]) != etherTypeIPv4 || a[4] != 6 || a[5] != 4 {
		return m, false
	}
	m.Op = binary.BigEndian.Uint16(a[6:])
	copy(m.SenderMAC[:], a[8:14])
	copy(m.SenderIP[:], a[14:18])
	copy(m.TargetMAC[:], a[18:24])
	copy(m.TargetIP[:], a[24:28])
	return m, true
}
