//go:build integration

package egress

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

// AcceptPort accepts connections on a port of addr. It sends an SSH banner,
// waits up to a second for the client to send or close, then closes. It
// returns the port.
func AcceptPort(t testing.TB, addr string) uint16 {
	ln, err := net.Listen("tcp", addr+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("SSH-2.0-stillsuit-test\r\n"))
			c.SetReadDeadline(time.Now().Add(time.Second))
			c.Read(make([]byte, 64))
			c.Close()
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// FakeResolver answers an A query for any name with addr and every other
// query with no answer. It returns its port on the host loopback.
func FakeResolver(t testing.TB, addr string) uint16 {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	ip := netip.MustParseAddr(addr).As4()
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := buf[:n]
			i := 12
			for i < n && q[i] != 0 {
				i += int(q[i]) + 1
			}
			if i+5 > n {
				continue
			}
			// The id, then flags: a response with recursion.
			r := append([]byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, q[12:i+5]...)
			if q[i+1] == 0 && q[i+2] == 1 {
				r[7] = 1
				// A pointer to the name in the question, type A, class IN, TTL 60.
				r = append(r, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, ip[0], ip[1], ip[2], ip[3])
			}
			pc.WriteTo(r, from)
		}
	}()
	return uint16(pc.LocalAddr().(*net.UDPAddr).Port)
}
