package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestRedirectPeer(t *testing.T) {
	var p redirectPeer
	now := time.Now()
	f := make([]byte, 34)
	f[5], f[11], f[12], f[14], f[17], f[22] = 1, 3, 8, 0x45, 20, 64
	binary.BigEndian.PutUint16(f[24:], ipv4Checksum(f[14:]))
	if !bytes.Equal(p.forward(f, true, now), f) {
		t.Fatal("unknown peer")
	}
	for i := byte(1); i <= 2; i++ {
		a := make([]byte, 42)
		copy(a[12:], []byte{8, 6, 0, 1, 8, 0, 6, 4, 0, 1})
		a[11], a[27] = i, i
		p.forward(a, i == 1, now)
	}
	g := p.forward(f, true, now)
	if g[5] != 2 || g[11] != 1 || g[22] != 63 || ipv4Checksum(g[14:]) != 0 || f[22] != 64 {
		t.Fatal("rewrite")
	}
	if !bytes.Equal(p.forward(g, true, now), g) || !bytes.Equal(p.forward(f, false, now), f) || !bytes.Equal(p.forward(f, true, now.Add(time.Hour)), f) {
		t.Fatal("unexpected rewrite")
	}
	f[22] = 1
	f[24], f[25] = 0, 0
	binary.BigEndian.PutUint16(f[24:], ipv4Checksum(f[14:]))
	if p.forward(f, true, now) != nil {
		t.Fatal("expired TTL")
	}
}

func TestSharedSegment(t *testing.T) {
	var p redirectPeer
	now := time.Now()
	for i := byte(1); i <= 3; i++ {
		a := make([]byte, 42)
		copy(a[12:], []byte{8, 6, 0, 1, 8, 0, 6, 4, 0, 1})
		a[11], a[27] = i, i
		p.forward(a, i == 1, now)
	}
	f := make([]byte, 34)
	f[5], f[11], f[12], f[14], f[17], f[22] = 1, 4, 8, 0x45, 20, 64
	binary.BigEndian.PutUint16(f[24:], ipv4Checksum(f[14:]))
	if !bytes.Equal(p.forward(f, true, now), f) {
		t.Fatal("rewrote on ambiguous port")
	}
}

func makeTaggedARP(vid uint16, macByte byte) []byte {
	a := make([]byte, 46)
	a[11] = macByte
	binary.BigEndian.PutUint16(a[12:14], 0x8100)
	binary.BigEndian.PutUint16(a[14:16], vid)
	copy(a[16:], []byte{8, 6, 0, 1, 8, 0, 6, 4, 0, 1})
	a[31] = macByte
	return a
}

func makeTaggedIPv4(vid uint16, dstByte, srcByte byte, srcIP, dstIP [4]byte, ttl byte) []byte {
	f := make([]byte, 38)
	f[5], f[11] = dstByte, srcByte
	binary.BigEndian.PutUint16(f[12:14], 0x8100)
	binary.BigEndian.PutUint16(f[14:16], vid)
	binary.BigEndian.PutUint16(f[16:18], 0x0800)
	f[18], f[21], f[26] = 0x45, 20, ttl
	copy(f[30:34], srcIP[:])
	copy(f[34:38], dstIP[:])
	binary.BigEndian.PutUint16(f[28:30], ipv4Checksum(f[18:38]))
	return f
}

func makeTaggedOSPFSummaryLSU(vid uint16, prefix, mask [4]byte) []byte {
	// 18 Eth+VLAN + 20 IPv4 + 24 OSPF hdr + 4 count + 24 Summary LSA = 90 bytes
	f := make([]byte, 90)
	binary.BigEndian.PutUint16(f[12:14], 0x8100)
	binary.BigEndian.PutUint16(f[14:16], vid)
	binary.BigEndian.PutUint16(f[16:18], 0x0800)
	ip := f[18:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], 72)
	ip[8] = 1
	ip[9] = 89 // OSPF
	binary.BigEndian.PutUint16(ip[10:12], ipv4Checksum(ip[:20]))
	ospf := ip[20:]
	ospf[0] = 2 // OSPFv2
	ospf[1] = 4 // LS Update
	binary.BigEndian.PutUint32(ospf[24:28], 1) // 1 LSA
	lsa := ospf[28:]
	lsa[3] = 3 // Summary-LSA
	copy(lsa[4:8], prefix[:])
	binary.BigEndian.PutUint16(lsa[18:20], 24)
	copy(lsa[20:24], mask[:])
	return f
}

func TestTaggedMultiVLANTrunkRedirect(t *testing.T) {
	var p redirectPeer
	now := time.Now()

	// Learn Core (mac=1) and FW1 (mac=2) on BOTH VLAN 204 (Employee) and VLAN 205 (Guest).
	for _, vid := range []uint16{204, 205} {
		p.forward(makeTaggedARP(vid, 1), true, now)
		p.forward(makeTaggedARP(vid, 2), false, now)
	}
	// OSPF LSUs advertise Employee 10.1.53.0/24 + 10.1.60.0/24 on VLAN 204,
	// and Guest 10.1.101.0/24 on VLAN 205.
	p.forward(makeTaggedOSPFSummaryLSU(204, [4]byte{10, 1, 53, 0}, [4]byte{255, 255, 255, 0}), false, now)
	p.forward(makeTaggedOSPFSummaryLSU(204, [4]byte{10, 1, 60, 0}, [4]byte{255, 255, 255, 0}), false, now)
	p.forward(makeTaggedOSPFSummaryLSU(205, [4]byte{10, 1, 101, 0}, [4]byte{255, 255, 255, 0}), false, now)

	// Redirected Employee frame arrives on egress trunk with original VLAN 53 & dstMAC=Core(1).
	emp := makeTaggedIPv4(53, 1, 9, [4]byte{10, 1, 53, 253}, [4]byte{10, 1, 60, 100}, 64)
	outEmp := p.forward(emp, true, now)
	if outEmp[5] != 2 || outEmp[11] != 1 {
		t.Fatalf("emp MAC rewrite failed: dst=%d src=%d", outEmp[5], outEmp[11])
	}
	if vid := binary.BigEndian.Uint16(outEmp[14:16]); vid != 204 {
		t.Fatalf("emp VLAN = %d, want 204", vid)
	}
	if outEmp[26] != 63 || ipv4Checksum(outEmp[18:38]) != 0 {
		t.Fatalf("emp TTL/csum invalid")
	}

	// Redirected Guest frame arrives with VLAN 101 -> must select VLAN 205!
	gst := makeTaggedIPv4(101, 1, 8, [4]byte{10, 1, 101, 10}, [4]byte{10, 1, 60, 100}, 64)
	outGst := p.forward(gst, true, now)
	if vid := binary.BigEndian.Uint16(outGst[14:16]); vid != 205 {
		t.Fatalf("guest VLAN = %d, want 205", vid)
	}

	// Untagged ingress frame redirected onto tagged trunk -> inserts 802.1Q VLAN 204!
	untag := make([]byte, 34)
	untag[5], untag[11], untag[12], untag[14], untag[17], untag[22] = 1, 7, 8, 0x45, 20, 64
	copy(untag[26:30], []byte{10, 1, 60, 100})
	copy(untag[30:34], []byte{10, 1, 53, 253})
	binary.BigEndian.PutUint16(untag[24:26], ipv4Checksum(untag[14:34]))
	outUntag := p.forward(untag, true, now)
	if len(outUntag) != 38 || binary.BigEndian.Uint16(outUntag[12:14]) != 0x8100 || binary.BigEndian.Uint16(outUntag[14:16]) != 204 {
		t.Fatalf("untagged->tagged insert failed: len=%d", len(outUntag))
	}
	if outUntag[5] != 2 || outUntag[11] != 1 || outUntag[26] != 63 || ipv4Checksum(outUntag[18:38]) != 0 {
		t.Fatalf("untagged->tagged rewrite failed")
	}
}
