package dataplane

import (
	"fmt"
	"io"
	"math/rand/v2"
	"sync"
	"time"
)

type captureTap struct {
	id         string
	pcap       *PcapWriter
	flushFn    func()
	summaries  []PacketSummary
	maxSummary int
	mu         sync.Mutex
}

func (c *captureTap) record(ts time.Time, dir string, frame []byte) {
	if c.pcap != nil {
		_ = c.pcap.WritePacket(ts, frame)
		if c.flushFn != nil {
			c.flushFn()
		}
	}
	if c.maxSummary > 0 {
		c.mu.Lock()
		if len(c.summaries) < c.maxSummary {
			c.summaries = append(c.summaries, SummarizeFrame(ts, dir, frame))
		}
		c.mu.Unlock()
	}
}

type p2pWire struct {
	id         string
	portA      string
	portB      string
	impairment ImpairmentConfig
	stats      atomicStats
	captures   map[string]*captureTap
	mu         sync.RWMutex
}

type l2Bridge struct {
	id         string
	ports      map[string]struct{}
	macTable   map[[6]byte]macEntry
	impairment ImpairmentConfig
	stats      atomicStats
	captures   map[string]*captureTap
	mu         sync.RWMutex
}

type macEntry struct {
	portID string
	seenAt time.Time
}

// PatchPanel is a pure-Go, rootless, L2-transparent virtual switch and wire matrix.
type PatchPanel struct {
	mu           sync.RWMutex
	ports        map[string]Endpoint
	portToWire   map[string]*p2pWire
	portToBridge map[string]*l2Bridge
	wires        map[string]*p2pWire
	bridges      map[string]*l2Bridge
}

func NewPatchPanel() *PatchPanel {
	return &PatchPanel{
		ports:        make(map[string]Endpoint),
		portToWire:   make(map[string]*p2pWire),
		portToBridge: make(map[string]*l2Bridge),
		wires:        make(map[string]*p2pWire),
		bridges:      make(map[string]*l2Bridge),
	}
}

// RegisterPort adds an endpoint (QEMU UDP, Container UnixDgram, Remote UDP, or TAP) to the panel.
func (pp *PatchPanel) RegisterPort(ep Endpoint) error {
	pp.mu.Lock()
	defer pp.mu.Unlock()
	if _, exists := pp.ports[ep.ID()]; exists {
		return fmt.Errorf("port %q already registered", ep.ID())
	}
	ep.SetHandler(pp.onFrame)
	pp.ports[ep.ID()] = ep
	return nil
}

// UnregisterPort detaches and closes a port.
func (pp *PatchPanel) UnregisterPort(portID string) {
	pp.mu.Lock()
	ep, ok := pp.ports[portID]
	if ok {
		delete(pp.ports, portID)
	}
	// Clean up any wire or bridge referencing this port
	if w, exists := pp.portToWire[portID]; exists {
		delete(pp.portToWire, w.portA)
		delete(pp.portToWire, w.portB)
		delete(pp.wires, w.id)
	}
	if br, exists := pp.portToBridge[portID]; exists {
		delete(pp.portToBridge, portID)
		br.mu.Lock()
		delete(br.ports, portID)
		br.mu.Unlock()
	}
	pp.mu.Unlock()

	if ok {
		_ = ep.Close()
	}
}

// ConnectP2P hot-wires two registered ports together transparently without restarting VMs.
func (pp *PatchPanel) ConnectP2P(linkID, portA, portB string, imp ImpairmentConfig) error {
	if portA == portB {
		return fmt.Errorf("cannot connect port %q to itself", portA)
	}
	pp.mu.Lock()
	defer pp.mu.Unlock()

	if _, ok := pp.ports[portA]; !ok {
		return fmt.Errorf("port %q not registered", portA)
	}
	if _, ok := pp.ports[portB]; !ok {
		return fmt.Errorf("port %q not registered", portB)
	}
	if _, busy := pp.portToWire[portA]; busy {
		return fmt.Errorf("port %q is already connected to a wire", portA)
	}
	if _, busy := pp.portToWire[portB]; busy {
		return fmt.Errorf("port %q is already connected to a wire", portB)
	}
	if _, busy := pp.portToBridge[portA]; busy {
		return fmt.Errorf("port %q is already connected to a bridge", portA)
	}
	if _, busy := pp.portToBridge[portB]; busy {
		return fmt.Errorf("port %q is already connected to a bridge", portB)
	}
	if _, exists := pp.wires[linkID]; exists {
		return fmt.Errorf("link %q already exists", linkID)
	}

	w := &p2pWire{
		id:         linkID,
		portA:      portA,
		portB:      portB,
		impairment: imp,
		captures:   make(map[string]*captureTap),
	}
	pp.wires[linkID] = w
	pp.portToWire[portA] = w
	pp.portToWire[portB] = w
	return nil
}

// ConnectBridge attaches multiple ports into a single L2 broadcast domain (learning switch).
func (pp *PatchPanel) ConnectBridge(bridgeID string, portIDs []string, imp ImpairmentConfig) error {
	pp.mu.Lock()
	defer pp.mu.Unlock()

	br, exists := pp.bridges[bridgeID]
	if !exists {
		br = &l2Bridge{
			id:         bridgeID,
			ports:      make(map[string]struct{}),
			macTable:   make(map[[6]byte]macEntry),
			impairment: imp,
			captures:   make(map[string]*captureTap),
		}
		pp.bridges[bridgeID] = br
	}

	for _, pid := range portIDs {
		if _, ok := pp.ports[pid]; !ok {
			return fmt.Errorf("port %q not registered", pid)
		}
		if _, busy := pp.portToWire[pid]; busy {
			return fmt.Errorf("port %q already connected to a wire", pid)
		}
		br.mu.Lock()
		br.ports[pid] = struct{}{}
		br.mu.Unlock()
		pp.portToBridge[pid] = br
	}
	return nil
}

// Disconnect removes a P2P wire or L2 bridge immediately.
func (pp *PatchPanel) Disconnect(linkID string) error {
	pp.mu.Lock()
	defer pp.mu.Unlock()

	if w, ok := pp.wires[linkID]; ok {
		delete(pp.portToWire, w.portA)
		delete(pp.portToWire, w.portB)
		delete(pp.wires, linkID)
		return nil
	}
	if br, ok := pp.bridges[linkID]; ok {
		br.mu.RLock()
		for pid := range br.ports {
			delete(pp.portToBridge, pid)
		}
		br.mu.RUnlock()
		delete(pp.bridges, linkID)
		return nil
	}
	return fmt.Errorf("link %q not found", linkID)
}

// UpdateImpairment modifies link delay/jitter/loss/drop live.
func (pp *PatchPanel) UpdateImpairment(linkID string, imp ImpairmentConfig) error {
	pp.mu.RLock()
	w, isWire := pp.wires[linkID]
	br, isBridge := pp.bridges[linkID]
	pp.mu.RUnlock()

	if isWire {
		w.mu.Lock()
		w.impairment = imp
		w.mu.Unlock()
		return nil
	}
	if isBridge {
		br.mu.Lock()
		br.impairment = imp
		br.mu.Unlock()
		return nil
	}
	return fmt.Errorf("link %q not found", linkID)
}

// Stats returns live counters for a wire or bridge.
func (pp *PatchPanel) Stats(linkID string) (LinkStats, error) {
	pp.mu.RLock()
	w, isWire := pp.wires[linkID]
	br, isBridge := pp.bridges[linkID]
	pp.mu.RUnlock()

	if isWire {
		return w.stats.snapshot(), nil
	}
	if isBridge {
		return br.stats.snapshot(), nil
	}
	return LinkStats{}, fmt.Errorf("link %q not found", linkID)
}

// CapturePackets captures frames on a link for the specified duration (up to maxPackets),
// optionally also writing raw PCAP bytes to w.
func (pp *PatchPanel) CapturePackets(linkID string, duration time.Duration, maxPackets int, pcapOut io.Writer) ([]PacketSummary, error) {
	if maxPackets <= 0 {
		maxPackets = 200
	}
	if duration <= 0 {
		duration = 2 * time.Second
	}

	var pw *PcapWriter
	if pcapOut != nil {
		var err error
		pw, err = NewPcapWriter(pcapOut)
		if err != nil {
			return nil, err
		}
	}

	tapID := fmt.Sprintf("cap-%d", time.Now().UnixNano())
	tap := &captureTap{
		id:         tapID,
		pcap:       pw,
		maxSummary: maxPackets,
	}

	pp.mu.RLock()
	w, isWire := pp.wires[linkID]
	br, isBridge := pp.bridges[linkID]
	pp.mu.RUnlock()

	switch {
	case isWire:
		w.mu.Lock()
		w.captures[tapID] = tap
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			delete(w.captures, tapID)
			w.mu.Unlock()
		}()
	case isBridge:
		br.mu.Lock()
		br.captures[tapID] = tap
		br.mu.Unlock()
		defer func() {
			br.mu.Lock()
			delete(br.captures, tapID)
			br.mu.Unlock()
		}()
	default:
		return nil, fmt.Errorf("link %q not found", linkID)
	}

	time.Sleep(duration)
	tap.mu.Lock()
	defer tap.mu.Unlock()
	res := make([]PacketSummary, len(tap.summaries))
	copy(res, tap.summaries)
	return res, nil
}

// StreamCapture writes a live libpcap stream into pcapOut (calling flushFn after each packet)
// until stopCh is closed. Ideal for piping directly into `wireshark -k -i -` or `tshark -i -`.
func (pp *PatchPanel) StreamCapture(linkID string, pcapOut io.Writer, flushFn func(), stopCh <-chan struct{}) error {
	pw, err := NewPcapWriter(pcapOut)
	if err != nil {
		return err
	}
	if flushFn != nil {
		flushFn()
	}

	tapID := fmt.Sprintf("stream-%d", time.Now().UnixNano())
	tap := &captureTap{
		id:      tapID,
		pcap:    pw,
		flushFn: flushFn,
	}

	pp.mu.RLock()
	w, isWire := pp.wires[linkID]
	br, isBridge := pp.bridges[linkID]
	pp.mu.RUnlock()

	switch {
	case isWire:
		w.mu.Lock()
		w.captures[tapID] = tap
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			delete(w.captures, tapID)
			w.mu.Unlock()
		}()
	case isBridge:
		br.mu.Lock()
		br.captures[tapID] = tap
		br.mu.Unlock()
		defer func() {
			br.mu.Lock()
			delete(br.captures, tapID)
			br.mu.Unlock()
		}()
	default:
		return fmt.Errorf("link %q not found", linkID)
	}

	<-stopCh
	return nil
}

func (pp *PatchPanel) onFrame(srcPortID string, frame []byte) {
	pp.mu.RLock()
	w := pp.portToWire[srcPortID]
	br := pp.portToBridge[srcPortID]
	if w != nil {
		dstPortID := w.portB
		dir := "A->B"
		isAtoB := true
		if srcPortID == w.portB {
			dstPortID = w.portA
			dir = "B->A"
			isAtoB = false
		}
		dstEP := pp.ports[dstPortID]
		pp.mu.RUnlock()

		if dstEP == nil {
			return
		}
		pp.deliverWire(w, dstEP, isAtoB, dir, frame)
		return
	}

	if br != nil {
		// Copy candidate destination endpoints under lock
		var dsts []Endpoint
		br.mu.Lock()
		// Learn source MAC (unicast only)
		var srcMAC, dstMAC [6]byte
		copy(dstMAC[:], frame[0:6])
		copy(srcMAC[:], frame[6:12])
		if srcMAC[0]&1 == 0 {
			br.macTable[srcMAC] = macEntry{portID: srcPortID, seenAt: time.Now()}
		}
		var targetPort string
		if dstMAC[0]&1 == 0 {
			if entry, ok := br.macTable[dstMAC]; ok && time.Since(entry.seenAt) < 5*time.Minute {
				targetPort = entry.portID
			}
		}
		if targetPort != "" && targetPort != srcPortID {
			if ep := pp.ports[targetPort]; ep != nil {
				dsts = append(dsts, ep)
			}
		} else {
			for pid := range br.ports {
				if pid == srcPortID {
					continue
				}
				if ep := pp.ports[pid]; ep != nil {
					dsts = append(dsts, ep)
				}
			}
		}
		imp := br.impairment
		var caps []*captureTap
		for _, c := range br.captures {
			caps = append(caps, c)
		}
		br.mu.Unlock()
		pp.mu.RUnlock()

		if len(caps) > 0 {
			now := time.Now()
			for _, c := range caps {
				c.record(now, srcPortID+"->bridge", frame)
			}
		}
		if shouldDrop(imp) {
			br.stats.droppedPkts.Add(1)
			return
		}
		br.stats.aToBPkts.Add(1)
		br.stats.aToBBytes.Add(uint64(len(frame)))
		if delay := computeDelay(imp); delay > 0 {
			cp := make([]byte, len(frame))
			copy(cp, frame)
			time.AfterFunc(delay, func() {
				for _, ep := range dsts {
					_ = ep.Send(cp)
				}
			})
		} else {
			for _, ep := range dsts {
				_ = ep.Send(frame)
			}
		}
		return
	}

	pp.mu.RUnlock()
}

func (pp *PatchPanel) deliverWire(w *p2pWire, dstEP Endpoint, isAtoB bool, dir string, frame []byte) {
	w.mu.RLock()
	imp := w.impairment
	var caps []*captureTap
	for _, c := range w.captures {
		caps = append(caps, c)
	}
	w.mu.RUnlock()

	if len(caps) > 0 {
		now := time.Now()
		for _, c := range caps {
			c.record(now, dir, frame)
		}
	}

	if shouldDrop(imp) {
		w.stats.droppedPkts.Add(1)
		return
	}

	if isAtoB {
		w.stats.aToBPkts.Add(1)
		w.stats.aToBBytes.Add(uint64(len(frame)))
	} else {
		w.stats.bToAPkts.Add(1)
		w.stats.bToABytes.Add(uint64(len(frame)))
	}

	if delay := computeDelay(imp); delay > 0 {
		cp := make([]byte, len(frame))
		copy(cp, frame)
		time.AfterFunc(delay, func() {
			_ = dstEP.Send(cp)
		})
		return
	}
	_ = dstEP.Send(frame)
}

func shouldDrop(imp ImpairmentConfig) bool {
	if imp.DropAll {
		return true
	}
	if imp.LossPct > 0 {
		if rand.Float64()*100.0 < imp.LossPct {
			return true
		}
	}
	return false
}

func computeDelay(imp ImpairmentConfig) time.Duration {
	if imp.DelayMs <= 0 && imp.JitterMs <= 0 {
		return 0
	}
	ms := imp.DelayMs
	if imp.JitterMs > 0 {
		ms += rand.IntN(2*imp.JitterMs+1) - imp.JitterMs
		if ms < 0 {
			ms = 0
		}
	}
	return time.Duration(ms) * time.Millisecond
}
