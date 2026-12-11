package main

import (
	"net/http"
	"strings"
	"testing"
)

// TestInviteRegisteredAccount: an authenticated subscriber's account wins over
// the trunk source-IP map (the edge is the only caller of this shim).
func TestInviteRegisteredAccount(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-r", TargetURI: "sip:gw:5060", MaxSeconds: 60}}
	hs, _ := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-reg|10.9.9.9|1001|27821110000|27821110000|1|2|acc-reg"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	if f.started.AccountID != "acc-reg" {
		t.Fatalf("account = %q, want acc-reg", f.started.AccountID)
	}
}

// TestInviteEmptyRegisteredAccountFallsBack: the eighth field is optional, so
// trunk traffic keeps the source-IP mapping.
func TestInviteEmptyRegisteredAccountFallsBack(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-t", TargetURI: "sip:gw:5060", MaxSeconds: 60}}
	hs, _ := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-trunk|172.28.0.1|27820000000|27821110000|27821110000|1|2|"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	if f.started.AccountID != "acc-a" {
		t.Fatalf("account = %q, want acc-a", f.started.AccountID)
	}
}
