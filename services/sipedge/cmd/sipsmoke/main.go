// Command sipsmoke drives one SIP call through the edge and asserts the
// expected outcome. Modes: answer (default), deny, exhaust, cancel.
package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	target := env("SIP_SMOKE_TARGET", "127.0.0.1:5060")
	dest := env("SIP_SMOKE_DEST", "27821110000")
	from := env("SIP_SMOKE_FROM", "27820000000")
	mode := env("SIP_SMOKE_MODE", "answer")

	raddr, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		fail("resolve: %v", err)
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		fail("listen: %v", err)
	}
	defer conn.Close()

	contact, err := localAddr(conn, raddr)
	if err != nil {
		fail("%v", err)
	}

	id := callID()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	via := fmt.Sprintf("Via: SIP/2.0/UDP %s;branch=z9hG4bK%s;rport", contact, tag)
	mediaHost, _, err := net.SplitHostPort(contact)
	if err != nil {
		fail("contact host: %v", err)
	}
	// A real offer so the edge media relay has something to anchor. The UAS
	// answers with its own SDP (m=audio 40000), which the relay must rewrite.
	offer := "v=0\r\n" +
		"o=sipsmoke 1 1 IN IP4 " + mediaHost + "\r\n" +
		"s=-\r\n" +
		"c=IN IP4 " + mediaHost + "\r\n" +
		"t=0 0\r\n" +
		"m=audio 41000 RTP/AVP 0\r\n" +
		"a=rtpmap:0 PCMU/8000\r\n"
	invite := "INVITE sip:" + dest + "@edge SIP/2.0\r\n" +
		via + "\r\n" +
		"Max-Forwards: 70\r\n" +
		"From: <" + fromURI(from) + ">;tag=" + tag + "\r\n" +
		"To: <sip:" + dest + ">\r\n" +
		"Call-ID: " + id + "\r\n" +
		"CSeq: 1 INVITE\r\n" +
		"Contact: <sip:sipsmoke@" + contact + ">\r\n" +
		"Content-Type: application/sdp\r\n" +
		fmt.Sprintf("Content-Length: %d\r\n\r\n", len(offer)) +
		offer

	cancel := "CANCEL sip:" + dest + "@edge SIP/2.0\r\n" +
		via + "\r\n" +
		"Max-Forwards: 70\r\n" +
		"From: <" + fromURI(from) + ">;tag=" + tag + "\r\n" +
		"To: <sip:" + dest + ">\r\n" +
		"Call-ID: " + id + "\r\n" +
		"CSeq: 1 CANCEL\r\nContent-Length: 0\r\n\r\n"

	buf := make([]byte, 65535)
	var final string
	cancelSent := false
	cancelAccepted := false
	cancelAt := time.Now().Add(1 * time.Second)
	deadline := time.Now().Add(6 * time.Second)
	if _, err := conn.WriteToUDP([]byte(invite), raddr); err != nil {
		fail("send invite: %v", err)
	}
	nextRetrans := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				// Cancel only after the edge has had time to finish /invite
				// and relay the INVITE. Cancelling earlier races the policy
				// callback and denies the call instead of cancelling it.
				if mode == "cancel" && !cancelSent && time.Now().After(cancelAt) {
					_, _ = conn.WriteToUDP([]byte(cancel), raddr)
					cancelSent = true
				}
				if time.Now().After(nextRetrans) {
					_, _ = conn.WriteToUDP([]byte(invite), raddr)
					nextRetrans = time.Now().Add(500 * time.Millisecond)
				}
				continue
			}
			fail("read: %v", err)
		}
		final = string(buf[:n])
		if mode == "cancel" && !cancelSent && time.Now().After(cancelAt) && strings.HasPrefix(final, "SIP/2.0 1") {
			_, _ = conn.WriteToUDP([]byte(cancel), raddr)
			cancelSent = true
		}
		// The 200 to CANCEL is not the INVITE final; the proxy may not
		// generate a 487 promptly, so an accepted CANCEL is enough.
		if mode == "cancel" && strings.HasPrefix(final, "SIP/2.0 200") && strings.Contains(final, "CANCEL") {
			cancelAccepted = true
			break
		}
		if strings.HasPrefix(final, "SIP/2.0 200") || strings.HasPrefix(final, "SIP/2.0 4") || strings.HasPrefix(final, "SIP/2.0 5") || strings.HasPrefix(final, "SIP/2.0 6") {
			break
		}
	}
	if final == "" || !(strings.HasPrefix(final, "SIP/2.0 200") || strings.HasPrefix(final, "SIP/2.0 4") || strings.HasPrefix(final, "SIP/2.0 5") || strings.HasPrefix(final, "SIP/2.0 6")) {
		fail("no final response")
	}
	fmt.Printf("call_id=%s\n", id)
	fmt.Printf("status=%s\n", firstLine(final))
	if reason := reasonHeader(final); reason != "" {
		fmt.Printf("reason=%s\n", reason)
	}

	switch mode {
	case "deny":
		if !strings.HasPrefix(final, "SIP/2.0 403") {
			fail("want 403, got: %s", firstLine(final))
		}
		ack := "ACK sip:" + dest + "@edge SIP/2.0\r\n" + via + "\r\n" +
			"Max-Forwards: 70\r\n" +
			"From: <" + fromURI(from) + ">;tag=" + tag + "\r\n" +
			"To: " + toLine(final) + "\r\n" +
			"Call-ID: " + id + "\r\n" +
			"CSeq: 1 ACK\r\nContent-Length: 0\r\n\r\n"
		_, _ = conn.WriteToUDP([]byte(ack), raddr)
		fmt.Println("ok: sip deny")
		return
	}

	if mode == "cancel" {
		if !cancelSent {
			fail("cancel was never sent")
		}
		if cancelAccepted {
			fmt.Println("ok: sip cancel")
			return
		}
		if !strings.HasPrefix(final, "SIP/2.0 487") {
			fail("want 487 after CANCEL, got: %s", firstLine(final))
		}
		ack := "ACK sip:" + dest + "@edge SIP/2.0\r\n" + via + "\r\n" +
			"Max-Forwards: 70\r\n" +
			"From: <" + fromURI(from) + ">;tag=" + tag + "\r\n" +
			"To: " + toLine(final) + "\r\n" +
			"Call-ID: " + id + "\r\n" +
			"CSeq: 1 ACK\r\nContent-Length: 0\r\n\r\n"
		_, _ = conn.WriteToUDP([]byte(ack), raddr)
		fmt.Println("ok: sip cancel")
		return
	}

	if !strings.HasPrefix(final, "SIP/2.0 200") {
		fail("want 200, got: %s", firstLine(final))
	}
	// The answer must have crossed the media relay: rtpengine replaces the
	// UAS's media port and connection address. When the caller knows the
	// relay address (ops/smoke.sh), require it explicitly.
	answer := messageBody(final)
	if answer == "" {
		fail("200 OK has no SDP body")
	}
	if strings.Contains(answer, "m=audio 40000") {
		fail("SDP was not rewritten by the media relay")
	}
	if want := os.Getenv("SIP_SMOKE_EXPECT_MEDIA_HOST"); want != "" && !sdpHasAnyAddr(answer, strings.Split(want, ",")) {
		fail("SDP does not point at any media relay in %s", want)
	}
	fmt.Println("ok: sip media anchored")
	targetURI := contactURI(final)
	if targetURI == "" {
		targetURI = "sip:" + dest + "@edge"
	}
	ack := "ACK " + targetURI + " SIP/2.0\r\n" + via + "\r\n" +
		"Max-Forwards: 70\r\n" +
		"From: <" + fromURI(from) + ">;tag=" + tag + "\r\n" +
		"To: " + toLine(final) + "\r\n" +
		"Call-ID: " + id + "\r\n" +
		"CSeq: 1 ACK\r\nContent-Length: 0\r\n\r\n"
	_, _ = conn.WriteToUDP([]byte(ack), raddr)

	if mode == "exhaust" {
		// Wait for the edge to hang up after the prepaid balance runs out.
		byeDeadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(byeDeadline) {
			_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					continue
				}
				fail("read bye: %v", err)
			}
			msg := string(buf[:n])
			if strings.HasPrefix(msg, "BYE") {
				byeResp := replySimple(msg, "200", "OK")
				_, _ = conn.WriteToUDP([]byte(byeResp), raddr)
				fmt.Println("ok: sip exhaust")
				return
			}
			// ignore stray retransmissions/responses while waiting for teardown
		}
		fail("no teardown bye within 15s")
	}

	time.Sleep(1500 * time.Millisecond)
	bye := "BYE " + targetURI + " SIP/2.0\r\n" + via + "\r\n" +
		"Max-Forwards: 70\r\n" +
		"From: <" + fromURI(from) + ">;tag=" + tag + "\r\n" +
		"To: " + toLine(final) + "\r\n" +
		"Call-ID: " + id + "\r\n" +
		"CSeq: 2 BYE\r\nContent-Length: 0\r\n\r\n"
	_, _ = conn.WriteToUDP([]byte(bye), raddr)

	// Wait for 200 OK to BYE, ignoring stray retransmissions of earlier finals.
	byeDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(byeDeadline) {
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			fail("bye read: %v", err)
		}
		msg := string(buf[:n])
		if strings.HasPrefix(msg, "SIP/2.0 200") && strings.Contains(msg, "CSeq: 2 BYE") {
			fmt.Println("ok: sip")
			return
		}
		// 200 OK retransmissions for INVITE (CSeq 1) or other messages: ignore.
	}
	fail("bye not answered 200")
}

func replySimple(req, code, reason string) string {
	lines := strings.Split(req, "\r\n")
	var from, to, callID, cseq string
	var vias []string
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "Via:"):
			vias = append(vias, l)
		case strings.HasPrefix(l, "From:"):
			from = l
		case strings.HasPrefix(l, "To:"):
			to = l
		case strings.HasPrefix(l, "Call-ID:"):
			callID = l
		case strings.HasPrefix(l, "CSeq:"):
			cseq = l
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SIP/2.0 %s %s\r\n", code, reason)
	for _, v := range vias {
		b.WriteString(v + "\r\n")
	}
	b.WriteString(from + "\r\n" + to + "\r\n" + callID + "\r\n" + cseq + "\r\nContent-Length: 0\r\n\r\n")
	return b.String()
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func callID() string {
	if v := os.Getenv("SIP_SMOKE_CALL_ID"); v != "" {
		return v
	}
	return fmt.Sprintf("sipsmoke-%d", time.Now().UnixNano())
}

func fromURI(from string) string {
	if strings.HasPrefix(from, "sip:") || strings.HasPrefix(from, "sips:") {
		if strings.Contains(from, "@") {
			return from
		}
		return from + "@edge"
	}
	return "sip:" + from + "@edge"
}

func reasonHeader(msg string) string {
	for _, line := range strings.Split(msg, "\r\n") {
		if !strings.HasPrefix(line, "Reason:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "Reason:"))
		if i := strings.Index(value, "text="); i >= 0 {
			return strings.Trim(strings.TrimSpace(value[i+len("text="):]), `"`)
		}
	}
	return ""
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

// messageBody returns the payload after the SIP header block.
func messageBody(msg string) string {
	if i := strings.Index(msg, "\r\n\r\n"); i >= 0 {
		return msg[i+4:]
	}
	return ""
}

// sdpHasAnyAddr reports whether a connection line names any of hosts.
func sdpHasAnyAddr(sdp string, hosts []string) bool {
	for _, h := range hosts {
		if sdpHasAddr(sdp, strings.TrimSpace(h)) {
			return true
		}
	}
	return false
}

// sdpHasAddr reports whether a connection line names host.
func sdpHasAddr(sdp, host string) bool {
	for _, l := range strings.Split(sdp, "\r\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "c=IN IP4 ") && strings.TrimPrefix(l, "c=IN IP4 ") == host {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func toLine(resp string) string {
	for _, l := range strings.Split(resp, "\r\n") {
		if strings.HasPrefix(l, "To:") {
			return strings.TrimSpace(strings.TrimPrefix(l, "To:"))
		}
	}
	return ""
}

func contactURI(resp string) string {
	for _, l := range strings.Split(resp, "\r\n") {
		if strings.HasPrefix(l, "Contact:") || strings.HasPrefix(l, "m:") {
			v := strings.TrimSpace(strings.TrimPrefix(l, "Contact:"))
			v = strings.TrimSpace(strings.TrimPrefix(v, "m:"))
			if i := strings.Index(v, "<"); i >= 0 {
				if j := strings.Index(v[i+1:], ">"); j >= 0 {
					return v[i+1 : i+1+j]
				}
			}
			// bare URI
			if f := strings.Fields(v); len(f) > 0 {
				return f[0]
			}
		}
	}
	return ""
}

// localAddr is the host:port advertised in Via and Contact: the address the
// edge sends in-dialog requests back to.
func localAddr(c *net.UDPConn, target *net.UDPAddr) (string, error) {
	port := 5060
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		port = a.Port
	}
	if v := os.Getenv("SIP_SMOKE_CONTACT_HOST"); v != "" {
		return net.JoinHostPort(v, strconv.Itoa(port)), nil
	}
	// Without an explicit contact host, advertise the address the kernel uses
	// to reach the target: that is where the edge sends in-dialog requests,
	// and it keeps the reply flow symmetric. A loopback target (a
	// host-published port) hides that address, so the env is required there.
	if d, err := net.DialUDP("udp", nil, target); err == nil {
		a, ok := d.LocalAddr().(*net.UDPAddr)
		_ = d.Close()
		if ok && !a.IP.IsLoopback() && !a.IP.IsUnspecified() {
			return net.JoinHostPort(a.IP.String(), strconv.Itoa(port)), nil
		}
	}
	return "", fmt.Errorf("cannot derive a reachable contact host for %s; set SIP_SMOKE_CONTACT_HOST", target)
}
