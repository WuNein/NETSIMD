package dataplane

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// PcapWriter writes standard libpcap global + packet headers for Wireshark.
type PcapWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func NewPcapWriter(w io.Writer) (*PcapWriter, error) {
	hdr := make([]byte, 24)
	binary.LittleEndian.PutUint32(hdr[0:4], 0xa1b2c3d4) // magic
	binary.LittleEndian.PutUint16(hdr[4:6], 2)          // major
	binary.LittleEndian.PutUint16(hdr[6:8], 4)          // minor
	binary.LittleEndian.PutUint32(hdr[16:20], 65535)    // snaplen
	binary.LittleEndian.PutUint32(hdr[20:24], 1)        // LINKTYPE_ETHERNET
	if _, err := w.Write(hdr); err != nil {
		return nil, err
	}
	return &PcapWriter{w: w}, nil
}

func (pw *PcapWriter) WritePacket(ts time.Time, frame []byte) error {
	pw.mu.Lock()
	defer pw.mu.Unlock()
	ph := make([]byte, 16)
	binary.LittleEndian.PutUint32(ph[0:4], uint32(ts.Unix()))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(ts.Nanosecond()/1000))
	binary.LittleEndian.PutUint32(ph[8:12], uint32(len(frame)))
	binary.LittleEndian.PutUint32(ph[12:16], uint32(len(frame)))
	if _, err := pw.w.Write(ph); err != nil {
		return err
	}
	_, err := pw.w.Write(frame)
	return err
}

// SummarizeFrame decodes basic L2/L3 headers for RL observation and debugging.
func SummarizeFrame(ts time.Time, direction string, frame []byte) PacketSummary {
	ps := PacketSummary{
		Timestamp: ts,
		Direction: direction,
		Length:    len(frame),
	}
	if len(frame) < 14 {
		ps.Summary = "runt frame"
		return ps
	}
	ps.DstMAC = net.HardwareAddr(frame[0:6]).String()
	ps.SrcMAC = net.HardwareAddr(frame[6:12]).String()

	offset := 12
	etherType := binary.BigEndian.Uint16(frame[offset : offset+2])
	offset += 2
	if etherType == 0x8100 && len(frame) >= offset+4 {
		ps.VLAN = binary.BigEndian.Uint16(frame[offset:offset+2]) & 0x0fff
		etherType = binary.BigEndian.Uint16(frame[offset+2 : offset+4])
		offset += 4
	}

	switch etherType {
	case 0x0806:
		ps.EtherType = "ARP"
		if len(frame) >= offset+28 {
			op := binary.BigEndian.Uint16(frame[offset+6 : offset+8])
			spa := net.IP(frame[offset+14 : offset+18])
			tpa := net.IP(frame[offset+24 : offset+28])
			opName := "REQ"
			if op == 2 {
				opName = "REPLY"
			}
			ps.Summary = fmt.Sprintf("ARP %s %s -> %s", opName, spa, tpa)
		}
	case 0x0800:
		ps.EtherType = "IPv4"
		if len(frame) >= offset+20 {
			proto := frame[offset+9]
			srcIP := net.IP(frame[offset+12 : offset+16])
			dstIP := net.IP(frame[offset+16 : offset+20])
			protoName := ipv4ProtoName(proto)
			ps.Summary = fmt.Sprintf("%s %s -> %s", protoName, srcIP, dstIP)
		}
	case 0x86dd:
		ps.EtherType = "IPv6"
		if len(frame) >= offset+40 {
			srcIP := net.IP(frame[offset+8 : offset+24])
			dstIP := net.IP(frame[offset+24 : offset+40])
			ps.Summary = fmt.Sprintf("IPv6 nh=%d %s -> %s", frame[offset+6], srcIP, dstIP)
		}
	case 0x88cc:
		ps.EtherType = "LLDP"
		ps.Summary = "LLDPDU"
	case 0x8809:
		ps.EtherType = "LACP/Slow"
		ps.Summary = "Slow Protocols (LACP)"
	case 0x8847, 0x8848:
		ps.EtherType = "MPLS"
		ps.Summary = "MPLS frame"
	default:
		if etherType <= 0x05dc {
			ps.EtherType = "802.3/LLC"
			if ps.DstMAC == "01:80:c2:00:00:00" {
				ps.Summary = "STP BPDU"
			} else {
				ps.Summary = fmt.Sprintf("802.3 len=%d", etherType)
			}
		} else {
			ps.EtherType = fmt.Sprintf("0x%04x", etherType)
			ps.Summary = ps.EtherType
		}
	}
	return ps
}

func ipv4ProtoName(p byte) string {
	switch p {
	case 1:
		return "ICMP"
	case 2:
		return "IGMP"
	case 6:
		return "TCP"
	case 17:
		return "UDP"
	case 47:
		return "GRE"
	case 89:
		return "OSPF"
	case 103:
		return "PIM"
	default:
		return fmt.Sprintf("IP(%d)", p)
	}
}
