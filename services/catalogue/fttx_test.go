package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func newFTTXHandler(t *testing.T) http.Handler {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE fttx_access_events, fttx_access_lines CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewHTTPHandler(pool, fakeIdentity(t).URL)
}

func TestFTTXAccessLifecycle(t *testing.T) {
	h := newFTTXHandler(t)
	const tenant = "00000000-0000-4000-8000-000000000001"
	body := fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve",
		"circuit_id":"OS-12345","street_address":"1 Main Street","ont_serial":"ONT-1"}`, tenant)

	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "", "k0", body); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "reseller", "k0", body); w.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "", body); w.Code != http.StatusBadRequest {
		t.Fatalf("missing idempotency key %d, want 400", w.Code)
	}

	w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-1", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", w.Code, w.Body)
	}
	var created fttxAccessJSON
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.AccessID == "" || created.AccessStatus != "available" || created.FTTXType != "ftth" {
		t.Fatalf("created = %+v", created)
	}

	// Identical replay returns the same line, a changed payload conflicts.
	w = doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("replay %d: %s", w.Code, w.Body)
	}
	var replayed fttxAccessJSON
	_ = json.Unmarshal(w.Body.Bytes(), &replayed)
	if replayed.AccessID != created.AccessID {
		t.Fatalf("replay id %s, want %s", replayed.AccessID, created.AccessID)
	}
	changed := fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve",
		"circuit_id":"OS-12345","street_address":"2 Main Street","ont_serial":"ONT-1"}`, tenant)
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-1", changed); w.Code != http.StatusConflict {
		t.Fatalf("changed payload %d, want 409", w.Code)
	}

	// Type-specific elements and enumerations are enforced.
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-bad-type",
		fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"fttx","fno_code":"x","circuit_id":"c","street_address":"s"}`, tenant)); w.Code != http.StatusBadRequest {
		t.Fatalf("bad type %d, want 400", w.Code)
	}
	if w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "fttx-no-cabinet",
		fmt.Sprintf(`{"tenant_id":%q,"fttx_type":"fttc","fno_code":"x","circuit_id":"c2","street_address":"s"}`, tenant)); w.Code != http.StatusBadRequest {
		t.Fatalf("fttc without cabinet %d, want 400", w.Code)
	}

	if w := doJSONKey(t, h, "GET", "/fttx-accesses?fttx_type=ftth&tenant_id="+tenant, "admin", "", ""); w.Code != http.StatusOK {
		t.Fatalf("list %d: %s", w.Code, w.Body)
	} else {
		var rows []fttxAccessJSON
		_ = json.Unmarshal(w.Body.Bytes(), &rows)
		if len(rows) != 1 || rows[0].AccessID != created.AccessID {
			t.Fatalf("list = %+v", rows)
		}
	}

	// available -> active is illegal; the forward path is provisioning then active.
	if w := doJSONKey(t, h, "PATCH", "/fttx-accesses/"+created.AccessID, "admin", "",
		`{"access_status":"active"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("skip transition %d, want 400", w.Code)
	}
	for _, step := range []struct{ status, reason string }{
		{"provisioning", "fno accepted"}, {"active", "fno activated"},
	} {
		w := doJSONKey(t, h, "PATCH", "/fttx-accesses/"+created.AccessID, "admin", "",
			fmt.Sprintf(`{"access_status":%q,"reason":%q}`, step.status, step.reason))
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", step.status, w.Code, w.Body)
		}
	}

	w = doJSONKey(t, h, "GET", "/fttx-accesses/"+created.AccessID+"/events", "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("events %d: %s", w.Code, w.Body)
	}
	var events []fttxEventJSON
	_ = json.Unmarshal(w.Body.Bytes(), &events)
	if len(events) != 3 { // created + two transitions
		t.Fatalf("events = %d, want 3: %+v", len(events), events)
	}
	if events[2].ToStatus != "active" || events[2].Reason != "fno activated" {
		t.Fatalf("last event = %+v", events[2])
	}

	if w := doJSONKey(t, h, "PATCH", "/fttx-accesses/"+created.AccessID, "admin", "",
		`{"access_status":"available"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("active -> available %d, want 400", w.Code)
	}
	if w := doJSONKey(t, h, "GET", "/fttx-accesses/00000000-0000-4000-8000-0000000000ff", "admin", "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing %d, want 404", w.Code)
	}
}

func TestFTTXRates(t *testing.T) {
	h := newFTTXHandler(t)
	if _, err := pool.Exec(context.Background(), `TRUNCATE fttx_rate_cards`); err != nil {
		t.Fatal(err)
	}
	body := `{"fttx_type":"ftth","speed_profile":"100/100","monthly_rental_minor":50000,
		"data_cap_bytes":0,"fup_throttle_kbps":2048,"installation_minor":15000,
		"activation_minor":5000,"wholesale_rate_minor":"2.5","retail_rate_minor":"5"}`
	if w := doJSON(t, h, "POST", "/fttx-rates", "reseller", body); w.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", w.Code)
	}
	if w := doJSON(t, h, "POST", "/fttx-rates", "admin", body); w.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "GET", "/fttx-rates?fttx_type=ftth&active=true", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("list %d: %s", w.Code, w.Body)
	} else if !strings.Contains(w.Body.String(), `"speed_profile":"100/100"`) {
		t.Fatalf("list body = %s", w.Body)
	}
	if w := doJSON(t, h, "POST", "/fttx-rates", "admin", `{"fttx_type":"fttx"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad type %d, want 400", w.Code)
	}
}

func TestFTTXCMDBTopology(t *testing.T) {
	h := newFTTXHandler(t)
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE ci_relationships, configuration_items CASCADE`); err != nil {
		t.Fatal(err)
	}
	const tenant = "00000000-0000-4000-8000-000000000001"
	w := doJSONKey(t, h, "POST", "/fttx-accesses", "admin", "cmdb-1", fmt.Sprintf(
		`{"tenant_id":%q,"fttx_type":"ftth","fno_code":"openserve","circuit_id":"OS-CMDB-1","street_address":"1 Main Street"}`, tenant))
	if w.Code != http.StatusCreated {
		t.Fatalf("create access %d: %s", w.Code, w.Body)
	}
	var access fttxAccessJSON
	_ = json.Unmarshal(w.Body.Bytes(), &access)

	w = doJSON(t, h, "POST", "/configuration-items", "admin", fmt.Sprintf(
		`{"tenant_id":%q,"name":"FTTN node 1","ci_type":"network"}`, tenant))
	if w.Code != http.StatusCreated {
		t.Fatalf("create parent ci %d: %s", w.Code, w.Body)
	}
	var parent struct {
		CIID string `json:"ci_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &parent)

	w = doJSON(t, h, "POST", "/fttx-accesses/"+access.AccessID+"/configuration-item", "admin",
		fmt.Sprintf(`{"parent_ci_id":%q,"ci_type":"network"}`, parent.CIID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create fttx ci %d: %s", w.Code, w.Body)
	}
	var created fttxCIResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.CIID == "" || created.RelationshipID == "" {
		t.Fatalf("ci response = %+v", created)
	}
	// A replay returns the same CI instead of a duplicate.
	w = doJSON(t, h, "POST", "/fttx-accesses/"+access.AccessID+"/configuration-item", "admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("replay %d: %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "GET", "/fttx-topology?tenant_id="+tenant, "admin", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), created.CIID) || !strings.Contains(w.Body.String(), parent.CIID) {
		t.Fatalf("topology %d: %s", w.Code, w.Body)
	}
	// The parent's impact includes the FTTx access item it hosts.
	if w := doJSON(t, h, "GET", "/configuration-items/"+parent.CIID+"/impact", "admin", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), created.CIID) {
		t.Fatalf("impact %d: %s", w.Code, w.Body)
	}
}
