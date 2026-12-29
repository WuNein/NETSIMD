package dataplane

import (
	"sync/atomic"
	"time"
)

// ImpairmentConfig defines synthetic link impairments for RL fault/chaos testing.
type ImpairmentConfig struct {
	DelayMs       int     `json:"delay_ms" xml:"delay_ms,attr,omitempty"`
	JitterMs      int     `json:"jitter_ms" xml:"jitter_ms,attr,omitempty"`
	LossPct       float64 `json:"loss_pct" xml:"loss_pct,attr,omitempty"`
	BandwidthKbps int     `json:"bandwidth_kbps" xml:"bandwidth_kbps,attr,omitempty"`
	DropAll       bool    `json:"drop_all" xml:"drop_all,attr,omitempty"`
}

// LinkStats holds live packet and byte counters for a virtual wire or bridge.
type LinkStats struct {
	AToBPkts    uint64 `json:"a_to_b_pkts"`
	BToAPkts    uint64 `json:"b_to_a_pkts"`
	AToBBytes   uint64 `json:"a_to_b_bytes"`
	BToABytes   uint64 `json:"b_to_a_bytes"`
	DroppedPkts uint64 `json:"dropped_pkts"`
}

// PortKind classifies the underlying transport of a PatchPanel port.
type PortKind string

const (
	PortKindQemuUDP   PortKind = "qemu_udp"
	PortKindUnixDgram PortKind = "unix_dgram"
	PortKindRemoteUDP PortKind = "remote_udp"
	PortKindTapBridge PortKind = "tap_bridge"
	PortKindNatCloud  PortKind = "nat_cloud"
)

// Endpoint is a single virtual Ethernet port managed by the PatchPanel.
type Endpoint interface {
	ID() string
	Kind() PortKind
	Meta() map[string]string
	Send(frame []byte) error
	SetHandler(fn func(portID string, frame []byte))
	Close() error
}

// atomicStats wraps counters for lock-free increments on the data path.
type atomicStats struct {
	aToBPkts    atomic.Uint64
	bToAPkts    atomic.Uint64
	aToBBytes   atomic.Uint64
	bToABytes   atomic.Uint64
	droppedPkts atomic.Uint64
}

func (s *atomicStats) snapshot() LinkStats {
	return LinkStats{
		AToBPkts:    s.aToBPkts.Load(),
		BToAPkts:    s.bToAPkts.Load(),
		AToBBytes:   s.aToBBytes.Load(),
		BToABytes:   s.bToABytes.Load(),
		DroppedPkts: s.droppedPkts.Load(),
	}
}

// PacketSummary is a human/agent-readable decoded L2/L3 packet preview.
type PacketSummary struct {
	Timestamp time.Time `json:"timestamp"`
	Direction string    `json:"direction"`
	Length    int       `json:"length"`
	SrcMAC    string    `json:"src_mac"`
	DstMAC    string    `json:"dst_mac"`
	VLAN      uint16    `json:"vlan,omitempty"`
	EtherType string    `json:"ether_type"`
	Summary   string    `json:"summary"`
}
