package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"unsafe"
)

// netsim-nic-agent runs inside an isolated `--network none` verification container.
// It creates TAP interfaces (eth0, eth1, ...) inside the container's own network namespace
// and bridges raw L2 Ethernet frames over Unix DGRAM sockets to the host's Go PatchPanel.
// No host root privileges are required!

type ifReq struct {
	Name  [16]byte
	Flags uint16
	pad   [22]byte
}

const (
	iffTap    = 0x0002
	iffNoPi   = 0x1000
	tunSetIff = 0x400454ca
)

func openTap(name string) (int, error) {
	// Use raw syscall.Open + TUNSETIFF BEFORE touching Go's runtime netpoller.
	// Opening /dev/net/tun via os.OpenFile after net.Listen* has initialized epoll
	// registers an unattached tun fd (which returns EPOLLERR before TUNSETIFF),
	// causing tap.Read() on eth1+ to fail silently!
	fd, err := syscall.Open("/dev/net/tun", syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	var req ifReq
	copy(req.Name[:], name)
	req.Flags = iffTap | iffNoPi
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(tunSetIff), uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		_ = syscall.Close(fd)
		return -1, fmt.Errorf("TUNSETIFF %s: %w", name, errno)
	}
	return fd, nil
}

func runBridge(ifName, mac, localSock, panelSock string) error {
	tapFD, err := openTap(ifName)
	if err != nil {
		return err
	}
	if mac != "" {
		_ = exec.Command("ip", "link", "set", "dev", ifName, "address", mac).Run()
	}
	_ = exec.Command("ip", "link", "set", "dev", ifName, "up").Run()

	_ = os.Remove(localSock)
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: localSock, Net: "unixgram"})
	if err != nil {
		_ = syscall.Close(tapFD)
		return err
	}
	_ = os.Chmod(localSock, 0666)
	peer := &net.UnixAddr{Name: panelSock, Net: "unixgram"}

	// TAP -> Host PatchPanel (blocking syscall.Read on raw fd, immune to Go epoll quirks)
	go func() {
		buf := make([]byte, 16384)
		for {
			n, err := syscall.Read(tapFD, buf)
			if err != nil {
				if err == syscall.EINTR {
					continue
				}
				log.Printf("[%s] tap read error: %v", ifName, err)
				return
			}
			if n >= 14 {
				_, _ = conn.WriteToUnix(buf[:n], peer)
			}
		}
	}()

	// Host PatchPanel -> TAP
	go func() {
		buf := make([]byte, 16384)
		for {
			n, _, err := conn.ReadFromUnix(buf)
			if err != nil {
				log.Printf("[%s] sock read error: %v", ifName, err)
				return
			}
			if n >= 14 {
				_, _ = syscall.Write(tapFD, buf[:n])
			}
		}
	}()
	return nil
}

func main() {
	// Format: -nics "eth0:52:54:00:01:00:00:/run/netsim/c0.sock:/run/netsim/p0.sock,..."
	nicsFlag := flag.String("nics", "", "comma-separated ifName|mac|localSock|panelSock")
	flag.Parse()

	_ = exec.Command("ip", "link", "set", "lo", "up").Run()

	for _, spec := range strings.Split(*nicsFlag, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		parts := strings.Split(spec, "|")
		if len(parts) != 4 {
			log.Fatalf("invalid nic spec %q", spec)
		}
		if err := runBridge(parts[0], parts[1], parts[2], parts[3]); err != nil {
			log.Fatalf("bridge %s failed: %v", parts[0], err)
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
}
