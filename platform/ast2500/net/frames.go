// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package net

import "encoding/binary"

// Frame layout constants. The helpers below build and read the frames that net
// ping sends by itself, next to the network stack: ICMP echo requests.
const (
	ethHeaderLen  = 14
	ipv4HeaderLen = 20
	icmpHeaderLen = 8

	etherTypeIPv4 = 0x0800

	protoICMP = 1

	icmpEchoReply   = 0
	icmpEchoRequest = 8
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
