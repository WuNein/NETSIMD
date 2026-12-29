package main

import (
	"log"
	"net"
	"os"
	"strconv"
	"time"
)

func channel(local, remote int) *net.UDPConn {
	addr := func(port int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port} }
	c, err := net.DialUDP("udp4", addr(local), addr(remote))
	if err != nil {
		log.Fatal(err)
	}
	return c
}
func relay(in, out *net.UDPConn, p *redirectPeer, fromCore bool) {
	b := make([]byte, 65536)
	for {
		n, err := in.Read(b)
		if err != nil {
			time.Sleep(time.Millisecond)
			continue
		}
		f := p.forward(b[:n], fromCore, time.Now())
		if f != nil {
			out.Write(f)
		}
	}
}
func main() {
	n, err := strconv.Atoi(os.Args[1])
	if err != nil || n < 1 || n > 24 {
		log.Fatal("invalid port count")
	}
	for i := 1; i <= n; i++ {
		wire := channel(31000+i, 32000+i)
		core := channel(34000+i, 33000+i)
		p := new(redirectPeer)
		go relay(wire, core, p, false)
		go relay(core, wire, p, true)
	}
	select {}
}
