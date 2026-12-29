package main

import (
	"encoding/binary"
	"math/bits"
	"sync"
	"time"
)

const peerTTL = 20 * time.Minute

type vlanPeer struct {
	ambiguous time.Time
	mac       [2][6]byte
	seen      [2]time.Time
}

type routeKey struct {
	vid    uint16
	prefix uint32
	mask   uint32
}

// Redirect relay for a single S5700 port (supports both untagged links and
// 802.1Q VLAN trunks). A (index 0) is the S5700 core; B (index 1) is the peer.
// The emulator emits the original ingress frame on the selected egress without
// rewriting L2 MACs, 802.1Q VLAN tag, or IPv4 TTL.
type redirectPeer struct {
	mu     sync.Mutex
	vlans  map[uint16]*vlanPeer
	routes map[routeKey]time.Time
}

func parseEth(f []byte) (vid uint16, ethType uint16, l3Off int, ok bool) {
	if len(f) < 14 {
		return 0, 0, 0, false
	}
	t := binary.BigEndian.Uint16(f[12:14])
	if t == 0x8100 {
		if len(f) < 18 {
			return 0, 0, 0, false
		}
		return binary.BigEndian.Uint16(f[14:16]) & 0x0FFF, binary.BigEndian.Uint16(f[16:18]), 18, true
	}
	return 0, t, 14, true
}

func (p *redirectPeer) learnRouteLocked(vid uint16, prefix, mask uint32, now time.Time) {
	if vid == 0 || mask == 0 {
		return
	}
	if p.routes == nil {
		p.routes = make(map[routeKey]time.Time)
	}
	if len(p.routes) >= 2048 {
		for k, ts := range p.routes {
			if now.Sub(ts) > 2*time.Hour {
				delete(p.routes, k)
			}
		}
	}
	p.routes[routeKey{vid: vid, prefix: prefix & mask, mask: mask}] = now
}

// learnOSPF extracts advertised IPv4 prefixes from OSPFv2 Link-State Update
// packets on a tagged VLAN so multi-VLAN trunks (e.g. Employee/Guest VSYS links
// to a firewall) can unambiguously pick the right egress VLAN.
func (p *redirectPeer) learnOSPF(vid uint16, ip []byte, now time.Time) {
	if vid == 0 || len(ip) < 20 || ip[0]>>4 != 4 || ip[9] != 89 {
		return
	}
	ihl := int(ip[0]&15) * 4
	total := int(binary.BigEndian.Uint16(ip[2:4]))
	if ihl < 20 || total < ihl || total > len(ip) {
		return
	}
	ospf := ip[ihl:total]
	// OSPFv2 header (24 bytes) + 4-byte LSA count; type 4 = LS Update.
	if len(ospf) < 28 || ospf[0] != 2 || ospf[1] != 4 {
		return
	}
	nLSAs := binary.BigEndian.Uint32(ospf[24:28])
	if nLSAs > 256 {
		nLSAs = 256
	}
	off := 28
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := uint32(0); i < nLSAs && off+20 <= len(ospf); i++ {
		lsType := ospf[off+3]
		lsID := binary.BigEndian.Uint32(ospf[off+4 : off+8])
		lsLen := int(binary.BigEndian.Uint16(ospf[off+18 : off+20]))
		if lsLen < 20 || off+lsLen > len(ospf) {
			break
		}
		switch lsType {
		case 1: // Router-LSA: walk stub links (linkType == 3)
			if off+24 <= off+lsLen {
				nLinks := int(binary.BigEndian.Uint16(ospf[off+22 : off+24]))
				l := off + 24
				for j := 0; j < nLinks && l+12 <= off+lsLen; j++ {
					linkID := binary.BigEndian.Uint32(ospf[l : l+4])
					linkData := binary.BigEndian.Uint32(ospf[l+4 : l+8])
					linkType := ospf[l+8]
					nTOS := int(ospf[l+9])
					if linkType == 3 && linkData != 0 {
						p.learnRouteLocked(vid, linkID, linkData, now)
					}
					l += 12 + nTOS*4
				}
			}
		case 2, 3, 5: // Network / Summary / AS-External LSA: mask at +20
			if lsLen >= 24 {
				mask := binary.BigEndian.Uint32(ospf[off+20 : off+24])
				if mask != 0 {
					p.learnRouteLocked(vid, lsID, mask, now)
				}
			}
		}
		off += lsLen
	}
}

func (p *redirectPeer) bestVLANLocked(eligible []uint16, ipAddr uint32, now time.Time) (uint16, bool) {
	bestLen := -1
	var winner uint16
	tied := false
	for _, vid := range eligible {
		vidBest := -1
		for k, ts := range p.routes {
			if k.vid != vid || now.Sub(ts) > 2*time.Hour {
				continue
			}
			if (ipAddr & k.mask) == k.prefix {
				ml := bits.OnesCount32(k.mask)
				if ml > vidBest {
					vidBest = ml
				}
			}
		}
		if vidBest > bestLen {
			bestLen = vidBest
			winner = vid
			tied = false
		} else if vidBest == bestLen && vidBest >= 0 {
			tied = true
		}
	}
	if bestLen >= 0 && !tied {
		return winner, true
	}
	return 0, false
}

func (p *redirectPeer) forward(f []byte, fromCore bool, now time.Time) []byte {
	inVID, typ, l3Off, ok := parseEth(f)
	if !ok {
		return f
	}
	src := [6]byte(f[6:12])
	dst := [6]byte(f[:6])

	// Learn per-VLAN ARP peers (both untagged vid=0 and 802.1Q tagged vid=1..4094).
	if typ == 0x806 && len(f) >= l3Off+28 &&
		binary.BigEndian.Uint32(f[l3Off:]) == 0x00010800 &&
		binary.BigEndian.Uint16(f[l3Off+4:]) == 0x0604 &&
		(binary.BigEndian.Uint16(f[l3Off+6:]) == 1 || binary.BigEndian.Uint16(f[l3Off+6:]) == 2) &&
		src == [6]byte(f[l3Off+8:l3Off+14]) && src[0]&1 == 0 && src != [6]byte{} {
		i := 0
		if !fromCore {
			i = 1
		}
		p.mu.Lock()
		if p.vlans == nil {
			p.vlans = make(map[uint16]*vlanPeer)
		}
		vp := p.vlans[inVID]
		if vp == nil {
			vp = new(vlanPeer)
			p.vlans[inVID] = vp
		}
		if i == 1 && vp.mac[i] != src && now.Sub(vp.seen[i]) < peerTTL {
			vp.ambiguous = now
		}
		vp.mac[i] = src
		vp.seen[i] = now
		p.mu.Unlock()
		return f
	}

	if typ != 0x800 || len(f) < l3Off+20 || f[l3Off]>>4 != 4 {
		return f
	}
	ip := f[l3Off:]

	// Passively learn per-VLAN OSPF prefixes on tagged trunks in both directions.
	if inVID > 0 && ip[9] == 89 {
		p.learnOSPF(inVID, ip, now)
		return f
	}

	if !fromCore {
		// Learn peer-side normal routed source subnets (/24) on tagged trunks as a secondary hint.
		if inVID > 0 && dst[0]&1 == 0 {
			p.mu.Lock()
			if vp := p.vlans[inVID]; vp != nil && dst == vp.mac[0] {
				srcIP := binary.BigEndian.Uint32(ip[12:16])
				if srcIP>>24 != 0 && srcIP>>24 < 224 {
					p.learnRouteLocked(inVID, srcIP, 0xFFFFFF00, now)
				}
			}
			p.mu.Unlock()
		}
		return f
	}

	// Candidate broken redirected frame: fromCore == true, dst == coreMAC, src != coreMAC.
	p.mu.Lock()
	var eligible []uint16
	eligiblePeers := make(map[uint16]vlanPeer)
	for vid, vp := range p.vlans {
		if now.Sub(vp.ambiguous) < peerTTL || now.Sub(vp.seen[0]) > peerTTL || now.Sub(vp.seen[1]) > peerTTL {
			continue
		}
		if dst == vp.mac[0] && src != vp.mac[0] && vp.mac[0] != vp.mac[1] {
			eligible = append(eligible, vid)
			eligiblePeers[vid] = *vp
		}
	}
	if len(eligible) == 0 {
		p.mu.Unlock()
		return f
	}

	var targetVID uint16
	found := false
	if inVID == 0 {
		if _, hasUntagged := eligiblePeers[0]; hasUntagged {
			targetVID = 0
			found = true
		}
	}
	if !found && len(eligible) == 1 {
		targetVID = eligible[0]
		found = true
	}
	if !found {
		srcIP := binary.BigEndian.Uint32(ip[12:16])
		dstIP := binary.BigEndian.Uint32(ip[16:20])
		if vid, ok := p.bestVLANLocked(eligible, srcIP, now); ok {
			targetVID, found = vid, true
		} else if vid, ok := p.bestVLANLocked(eligible, dstIP, now); ok {
			targetVID, found = vid, true
		} else if _, ok := eligiblePeers[inVID]; ok {
			targetVID, found = inVID, true
		}
	}
	vp := eligiblePeers[targetVID]
	p.mu.Unlock()

	if !found {
		return f
	}

	n := int(ip[0]&15) * 4
	total := int(binary.BigEndian.Uint16(ip[2:4]))
	if n < 20 || total < n || total > len(ip) || ip[8] <= 1 || ipv4Checksum(ip[:n]) != 0 {
		return nil
	}

	var out []byte
	var outL3 int
	if targetVID == 0 {
		outL3 = 14
		out = make([]byte, 14+len(ip))
		copy(out[:6], vp.mac[1][:])
		copy(out[6:12], vp.mac[0][:])
		binary.BigEndian.PutUint16(out[12:14], 0x0800)
		copy(out[14:], ip)
	} else {
		outL3 = 18
		out = make([]byte, 18+len(ip))
		copy(out[:6], vp.mac[1][:])
		copy(out[6:12], vp.mac[0][:])
		binary.BigEndian.PutUint16(out[12:14], 0x8100)
		binary.BigEndian.PutUint16(out[14:16], targetVID&0x0FFF)
		binary.BigEndian.PutUint16(out[16:18], 0x0800)
		copy(out[18:], ip)
	}
	h := out[outL3 : outL3+n]
	h[8]--
	h[10], h[11] = 0, 0
	binary.BigEndian.PutUint16(h[10:], ipv4Checksum(h))
	return out
}

func ipv4Checksum(h []byte) uint16 {
	var sum uint32
	for len(h) >= 2 {
		sum += uint32(binary.BigEndian.Uint16(h))
		h = h[2:]
	}
	for sum>>16 != 0 {
		sum = sum&65535 + sum>>16
	}
	return ^uint16(sum)
}
