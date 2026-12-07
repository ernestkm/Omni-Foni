package main

import (
	"net"
	"strconv"
	"testing"
)

func listenUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func probePort(t *testing.T, conn *net.UDPConn) string {
	t.Helper()
	a, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("local addr is not UDP: %T", conn.LocalAddr())
	}
	return strconv.Itoa(a.Port)
}

func TestLocalAddrUsesContactHostOverride(t *testing.T) {
	conn := listenUDP(t)
	t.Setenv("SIP_SMOKE_CONTACT_HOST", "192.0.2.10")

	got, err := localAddr(conn, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5060})
	if err != nil {
		t.Fatalf("localAddr: %v", err)
	}
	want := net.JoinHostPort("192.0.2.10", probePort(t, conn))
	if got != want {
		t.Fatalf("contact = %q, want %q", got, want)
	}
}

func TestLocalAddrLoopbackTargetNeedsContactHost(t *testing.T) {
	conn := listenUDP(t)
	t.Setenv("SIP_SMOKE_CONTACT_HOST", "")

	if _, err := localAddr(conn, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5060}); err == nil {
		t.Fatal("want an error for a loopback target without a contact host")
	}
}

func TestLocalAddrDerivesRoutableSource(t *testing.T) {
	ip := firstRoutableIPv4(t)
	conn := listenUDP(t)
	t.Setenv("SIP_SMOKE_CONTACT_HOST", "")

	got, err := localAddr(conn, &net.UDPAddr{IP: ip, Port: 5060})
	if err != nil {
		t.Fatalf("localAddr: %v", err)
	}
	want := net.JoinHostPort(ip.String(), probePort(t, conn))
	if got != want {
		t.Fatalf("contact = %q, want %q", got, want)
	}
}

func firstRoutableIPv4(t *testing.T) net.IP {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("interface addrs: %v", err)
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := n.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		return ip
	}
	t.Skip("no non-loopback IPv4 interface to derive a source address from")
	return nil
}
