package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSMTPMessage(t *testing.T) {
	b := string(smtpMessage("from@example.test", "reply@example.test", "to@example.test", "hello", "body line\nsecond"))
	for _, want := range []string{
		"From: from@example.test\r\n",
		"Reply-To: reply@example.test\r\n",
		"To: to@example.test\r\n",
		"Subject: hello\r\n",
		"MIME-Version: 1.0\r\n",
		"Content-Type: text/plain; charset=UTF-8\r\n",
		"\r\nbody line\nsecond\r\n",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("message missing %q: %q", want, b)
		}
	}
}

// startFakeSMTP serves a minimal plaintext SMTP session that advertises AUTH
// PLAIN and records whether credentials were accepted.
func startFakeSMTP(t *testing.T) (addr string, authed func() bool) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := false
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				_, _ = fmt.Fprint(conn, "220 fake ESMTP\r\n")
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					cmd, rest, _ := strings.Cut(line, " ")
					switch strings.ToUpper(cmd) {
					case "EHLO", "HELO":
						_, _ = fmt.Fprint(conn, "250-fake\r\n250-AUTH PLAIN\r\n250 OK\r\n")
					case "AUTH":
						fields := strings.Fields(rest)
						raw, _ := base64.StdEncoding.DecodeString(fields[len(fields)-1])
						parts := strings.Split(string(raw), "\x00")
						if len(parts) == 3 && parts[1] == "user" && parts[2] == "pass" {
							mu.Lock()
							seen = true
							mu.Unlock()
							_, _ = fmt.Fprint(conn, "235 authenticated\r\n")
						} else {
							_, _ = fmt.Fprint(conn, "535 bad credentials\r\n")
						}
					case "MAIL", "RCPT":
						_, _ = fmt.Fprint(conn, "250 ok\r\n")
					case "DATA":
						_, _ = fmt.Fprint(conn, "354 end with .\r\n")
						for {
							l, err := br.ReadString('\n')
							if err != nil {
								return
							}
							if l == ".\r\n" {
								break
							}
						}
						_, _ = fmt.Fprint(conn, "250 queued\r\n")
					case "QUIT":
						_, _ = fmt.Fprint(conn, "221 bye\r\n")
						return
					default:
						_, _ = fmt.Fprint(conn, "250 ok\r\n")
					}
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String(), func() bool {
		mu.Lock()
		defer mu.Unlock()
		return seen
	}
}

func TestSMTPSenderAuthenticates(t *testing.T) {
	addr, authed := startFakeSMTP(t)
	s := NewSMTPSender(addr, "from@example.test", 2*time.Second, "user", "pass")
	if err := s.Send(context.Background(), Notification{Recipient: "to@example.test", Subject: "s", Body: "b"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if !authed() {
		t.Fatal("credentials were not sent")
	}
}

func TestSMTPSenderWithoutCredentials(t *testing.T) {
	addr, authed := startFakeSMTP(t)
	s := NewSMTPSender(addr, "from@example.test", 2*time.Second, "", "")
	if err := s.Send(context.Background(), Notification{Recipient: "to@example.test", Subject: "s", Body: "b"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if authed() {
		t.Fatal("AUTH sent without credentials")
	}
}
