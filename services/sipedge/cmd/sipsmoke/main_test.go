package main

import (
	"net"
	"strconv"
	"strings"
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

func TestSDPMessageHelpers(t *testing.T) {
	msg := "SIP/2.0 200 OK\r\nContent-Type: application/sdp\r\n\r\n" +
		"v=0\r\nc=IN IP4 192.0.2.7\r\nm=audio 40000 RTP/AVP 0\r\n"
	body := messageBody(msg)
	if !strings.HasPrefix(body, "v=0") {
		t.Fatalf("messageBody = %q", body)
	}
	if !sdpHasAddr(body, "192.0.2.7") {
		t.Fatal("sdpHasAddr missed the connection address")
	}
	if sdpHasAddr(body, "192.0.2.8") {
		t.Fatal("sdpHasAddr matched the wrong address")
	}
	if !sdpHasAnyAddr(body, []string{"192.0.2.8", " 192.0.2.7"}) {
		t.Fatal("sdpHasAnyAddr missed the second relay")
	}
	if sdpHasAnyAddr(body, []string{"192.0.2.8", "192.0.2.9"}) {
		t.Fatal("sdpHasAnyAddr matched an absent relay")
	}
	if got := messageBody("SIP/2.0 200 OK\r\nContent-Length: 0\r\n\r\n"); got != "" {
		t.Fatalf("empty body = %q", got)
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
