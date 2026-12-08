package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tmfSpecPath     = tmfProductSpecificationBase
	tmfOfferingPath = tmfProductOfferingBase
)

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// doTMF issues a TMF request. key is only sent when non-empty so tests can also
// prove the missing-header rejection.
func doTMF(t *testing.T, h http.Handler, method, path, token, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decodeTMF(t *testing.T, w *httptest.ResponseRecorder, target any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), target); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
}

func assertTMFFailing(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status = %d, want %d: %s", w.Code, want, w.Body.String())
	}
	var body tmfError
	decodeTMF(t, w, &body)
	if body.Code == "" || body.Message == "" || body.Reason == "" || body.Type != "Error" {
		t.Fatalf("error body = %+v, want TMF Error shape", body)
	}
}

func createTMFSpec(t *testing.T, h http.Handler, key, body string) tmfProductSpecification {
	t.Helper()
	w := doTMF(t, h, "POST", tmfSpecPath, "admin", key, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create specification = %d: %s", w.Code, w.Body.String())
	}
	var out tmfProductSpecification
	decodeTMF(t, w, &out)
	return out
}

func createTMFOffering(t *testing.T, h http.Handler, key, body string) tmfProductOffering {
	t.Helper()
	w := doTMF(t, h, "POST", tmfOfferingPath, "admin", key, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create offering = %d: %s", w.Code, w.Body.String())
	}
	var out tmfProductOffering
	decodeTMF(t, w, &out)
	return out
}

func TestTMFProductCatalogAuth(t *testing.T) {
	h := newInventoryHandler(t)

	assertTMFFailing(t, doTMF(t, h, "GET", tmfSpecPath, "", "", ""), http.StatusUnauthorized)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfOfferingPath, "reseller", "", ""), http.StatusForbidden)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfSpecPath, "admin", "", `{"name":"x"}`),
		http.StatusBadRequest)
}

// TestTMFProductSpecificationIdempotency: a fresh key writes once (201), an
// identical replay returns the same resource (200), and a changed payload on a
// used key is a 409. The row count proves the replay never duplicated.
func TestTMFProductSpecificationIdempotency(t *testing.T) {
	h := newInventoryHandler(t)
	body := `{"name":"Fibre 100","description":"100 Mbps","validFor":{"startDateTime":"2026-01-01T00:00:00Z"}}`

	first := createTMFSpec(t, h, "spec-key-1", body)
	if first.LifecycleStatus != tmfLifecycleDraft || first.Type != "ProductSpecification" {
		t.Fatalf("created = %+v", first)
	}
	if first.Href != tmfSpecPath+"/"+first.ID {
		t.Fatalf("href = %q", first.Href)
	}
	if first.ValidFor.StartDateTime == nil || !first.ValidFor.StartDateTime.Equal(mustTime(t, "2026-01-01T00:00:00Z")) {
		t.Fatalf("validFor = %+v", first.ValidFor)
	}
	if first.ValidFor.EndDateTime != nil {
		t.Fatalf("validFor end = %v, want nil", first.ValidFor.EndDateTime)
	}

	w := doTMF(t, h, "POST", tmfSpecPath, "admin", "spec-key-1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("replay = %d: %s", w.Code, w.Body.String())
	}
	var replay tmfProductSpecification
	decodeTMF(t, w, &replay)
	if replay.ID != first.ID {
		t.Fatalf("replay id = %q, want %q", replay.ID, first.ID)
	}

	assertTMFFailing(t, doTMF(t, h, "POST", tmfSpecPath, "admin", "spec-key-1",
		`{"name":"Fibre 500"}`), http.StatusConflict)

	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM product_specifications`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}
}

// TestTMFProductSpecificationConcurrentReplay: simultaneous identical creates
// settle on one row; the unique index decides, and every caller gets 200/201
// for the same id.
func TestTMFProductSpecificationConcurrentReplay(t *testing.T) {
	h := newInventoryHandler(t)
	body := `{"name":"Concurrent"}`

	const workers = 4
	ids := make([]string, workers)
	codes := make([]int, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := doTMF(t, h, "POST", tmfSpecPath, "admin", "spec-race", body)
			codes[i] = w.Code
			if w.Code == http.StatusCreated || w.Code == http.StatusOK {
				var out tmfProductSpecification
				_ = json.Unmarshal(w.Body.Bytes(), &out)
				ids[i] = out.ID
			}
		}(i)
	}
	wg.Wait()

	created := 0
	for i, code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("worker %d = %d, want 200 or 201", i, code)
		}
		if ids[i] != ids[0] {
			t.Fatalf("worker %d id = %q, want %q", i, ids[i], ids[0])
		}
	}
	if created != 1 {
		t.Fatalf("created = %d, want exactly 1", created)
	}
	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM product_specifications`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}
}

func TestTMFProductSpecificationLifecycle(t *testing.T) {
	h := newInventoryHandler(t)
	created := createTMFSpec(t, h, "spec-life", `{"name":"Lifecycle"}`)
	path := tmfSpecPath + "/" + created.ID

	w := doTMF(t, h, "PATCH", path, "admin", "", `{"name":"Lifecycle renamed","description":"d","lifecycleStatus":"Active"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("activate = %d: %s", w.Code, w.Body.String())
	}
	var active tmfProductSpecification
	decodeTMF(t, w, &active)
	if active.Name != "Lifecycle renamed" || active.Description != "d" || active.LifecycleStatus != tmfLifecycleActive {
		t.Fatalf("activated = %+v", active)
	}

	// Active is not allowed back to In design; the SID machine allows active→retired only.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"lifecycleStatus":"In design"}`),
		http.StatusConflict)
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"lifecycleStatus":"Obsolete"}`),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"unknown":true}`),
		http.StatusBadRequest)

	w = doTMF(t, h, "PATCH", path, "admin", "", `{"lifecycleStatus":"Retired"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("retire = %d: %s", w.Code, w.Body.String())
	}
	var retired tmfProductSpecification
	decodeTMF(t, w, &retired)
	if retired.LifecycleStatus != tmfLifecycleRetired || retired.ValidFor.EndDateTime == nil {
		t.Fatalf("retired = %+v", retired)
	}

	// Terminal state is immutable.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"name":"nope"}`),
		http.StatusConflict)
}

func TestTMFProductSpecificationWindowSemantics(t *testing.T) {
	h := newInventoryHandler(t)
	created := createTMFSpec(t, h, "spec-window",
		`{"name":"Window","validFor":{"startDateTime":"2026-02-01T00:00:00Z","endDateTime":"2026-03-01T00:00:00Z"}}`)
	if created.ValidFor.EndDateTime == nil {
		t.Fatalf("created validFor = %+v", created.ValidFor)
	}
	path := tmfSpecPath + "/" + created.ID

	// Replacing validFor without endDateTime clears the end.
	w := doTMF(t, h, "PATCH", path, "admin", "",
		`{"validFor":{"startDateTime":"2026-02-01T00:00:00Z"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear end = %d: %s", w.Code, w.Body.String())
	}
	var cleared tmfProductSpecification
	decodeTMF(t, w, &cleared)
	if cleared.ValidFor.EndDateTime != nil {
		t.Fatalf("end = %v, want nil", cleared.ValidFor.EndDateTime)
	}

	// An omitted start keeps the stored start; an invalid window is a 400.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "",
		`{"validFor":{"endDateTime":"2026-01-01T00:00:00Z"}}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfSpecPath, "admin", "spec-bad-window",
		`{"name":"Bad","validFor":{"startDateTime":"2026-05-01T00:00:00Z","endDateTime":"2026-04-01T00:00:00Z"}}`),
		http.StatusBadRequest)
}

func TestTMFProductOfferingReferences(t *testing.T) {
	h := newInventoryHandler(t)
	spec := createTMFSpec(t, h, "spec-offering", `{"name":"Spec"}`)

	assertTMFFailing(t, doTMF(t, h, "POST", tmfOfferingPath, "admin", "offering-no-spec",
		`{"name":"No spec"}`), http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfOfferingPath, "admin", "offering-missing-spec",
		`{"name":"Missing","productSpecification":{"id":"00000000-0000-4000-8000-0000000000ff"}}`),
		http.StatusBadRequest)

	offering := createTMFOffering(t, h, "offering-draft-spec",
		`{"name":"Offering","productSpecification":{"id":"`+spec.ID+`"}}`)
	if offering.ProductSpecification.ID != spec.ID ||
		offering.ProductSpecification.Href != tmfSpecPath+"/"+spec.ID ||
		offering.ProductSpecification.Name != "Spec" ||
		offering.ProductSpecification.Type != "ProductSpecificationRef" {
		t.Fatalf("offering reference = %+v", offering.ProductSpecification)
	}
	if offering.IsSellable {
		t.Fatalf("draft offering isSellable = true")
	}

	// Activation requires the specification to be active first.
	assertTMFFailing(t, doTMF(t, h, "PATCH", tmfOfferingPath+"/"+offering.ID, "admin", "",
		`{"lifecycleStatus":"Active"}`), http.StatusConflict)

	if w := doTMF(t, h, "PATCH", tmfSpecPath+"/"+spec.ID, "admin", "",
		`{"lifecycleStatus":"Active"}`); w.Code != http.StatusOK {
		t.Fatalf("activate spec = %d: %s", w.Code, w.Body.String())
	}
	w := doTMF(t, h, "PATCH", tmfOfferingPath+"/"+offering.ID, "admin", "",
		`{"lifecycleStatus":"Active"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("activate offering = %d: %s", w.Code, w.Body.String())
	}
	var active tmfProductOffering
	decodeTMF(t, w, &active)
	if !active.IsSellable || active.LifecycleStatus != tmfLifecycleActive {
		t.Fatalf("active offering = %+v", active)
	}

	// Retiring the specification prevents new offerings against it.
	if w := doTMF(t, h, "PATCH", tmfSpecPath+"/"+spec.ID, "admin", "",
		`{"lifecycleStatus":"Retired"}`); w.Code != http.StatusOK {
		t.Fatalf("retire spec = %d: %s", w.Code, w.Body.String())
	}
	assertTMFFailing(t, doTMF(t, h, "POST", tmfOfferingPath, "admin", "offering-retired-spec",
		`{"name":"After retire","productSpecification":{"id":"`+spec.ID+`"}}`),
		http.StatusConflict)

	// Offerings are terminal once retired.
	if w := doTMF(t, h, "PATCH", tmfOfferingPath+"/"+offering.ID, "admin", "",
		`{"lifecycleStatus":"Retired"}`); w.Code != http.StatusOK {
		t.Fatalf("retire offering = %d: %s", w.Code, w.Body.String())
	}
	assertTMFFailing(t, doTMF(t, h, "PATCH", tmfOfferingPath+"/"+offering.ID, "admin", "",
		`{"name":"nope"}`), http.StatusConflict)
}

func TestTMFProductCatalogListing(t *testing.T) {
	h := newInventoryHandler(t)
	createTMFSpec(t, h, "list-1", `{"name":"Alpha"}`)
	second := createTMFSpec(t, h, "list-2", `{"name":"Beta"}`)
	createTMFSpec(t, h, "list-3", `{"name":"Gamma"}`)
	if w := doTMF(t, h, "PATCH", tmfSpecPath+"/"+second.ID, "admin", "",
		`{"lifecycleStatus":"Active"}`); w.Code != http.StatusOK {
		t.Fatalf("activate = %d: %s", w.Code, w.Body.String())
	}

	w := doTMF(t, h, "GET", tmfSpecPath+"?limit=2&offset=1", "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Total-Count"); got != "3" {
		t.Fatalf("X-Total-Count = %q, want 3", got)
	}
	var page []tmfProductSpecification
	decodeTMF(t, w, &page)
	if len(page) != 2 || page[0].Name != "Beta" || page[1].Name != "Gamma" {
		t.Fatalf("page = %+v", page)
	}

	w = doTMF(t, h, "GET", tmfSpecPath+"?lifecycleStatus=Active", "admin", "", "")
	var active []tmfProductSpecification
	decodeTMF(t, w, &active)
	if len(active) != 1 || active[0].ID != second.ID {
		t.Fatalf("filtered = %+v", active)
	}

	w = doTMF(t, h, "GET", tmfSpecPath+"?name=Gamma", "admin", "", "")
	var named []tmfProductSpecification
	decodeTMF(t, w, &named)
	if len(named) != 1 || named[0].Name != "Gamma" {
		t.Fatalf("name filter = %+v", named)
	}

	assertTMFFailing(t, doTMF(t, h, "GET", tmfSpecPath+"?limit=0", "admin", "", ""),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfSpecPath+"?lifecycleStatus=Nope", "admin", "", ""),
		http.StatusBadRequest)

	// Offering list filters on the parent specification and paginates.
	offering := createTMFOffering(t, h, "list-offering",
		`{"name":"Offering","productSpecification":{"id":"`+second.ID+`"}}`)
	w = doTMF(t, h, "GET", tmfOfferingPath+"?productSpecificationId="+second.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("offering list = %d: %s", w.Code, w.Body.String())
	}
	var offerings []tmfProductOffering
	decodeTMF(t, w, &offerings)
	if len(offerings) != 1 || offerings[0].ID != offering.ID {
		t.Fatalf("offerings = %+v", offerings)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", tmfOfferingPath+"?productSpecificationId=bad", "admin", "", ""),
		http.StatusBadRequest)
}

func TestTMFProductCatalogLookup(t *testing.T) {
	h := newInventoryHandler(t)
	spec := createTMFSpec(t, h, "lookup-spec", `{"name":"Lookup"}`)

	w := doTMF(t, h, "GET", tmfSpecPath+"/"+spec.ID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", w.Code, w.Body.String())
	}
	var got tmfProductSpecification
	decodeTMF(t, w, &got)
	if got.ID != spec.ID {
		t.Fatalf("get id = %q", got.ID)
	}

	assertTMFFailing(t, doTMF(t, h, "GET", tmfSpecPath+"/not-a-uuid", "admin", "", ""),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfSpecPath+"/00000000-0000-4000-8000-0000000000ff", "admin", "", ""),
		http.StatusNotFound)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfOfferingPath+"/"+spec.ID, "admin", "", ""),
		http.StatusNotFound)
}

// TestLegacyInventoryRoutesUntouched: the pre-TMF SID surface keeps snake_case
// payloads, an optional Idempotency-Key, and its plain {"error"} envelope.
func TestLegacyInventoryRoutesUntouched(t *testing.T) {
	h := newInventoryHandler(t)

	w := doJSON(t, h, "POST", "/product-specifications", "admin", `{"name":"Legacy","description":"d"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("legacy create = %d: %s", w.Code, w.Body.String())
	}
	var legacy inventoryRecord
	if err := json.Unmarshal(w.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	if recordString(legacy, "name") != "Legacy" || recordString(legacy, "state") != "draft" {
		t.Fatalf("legacy record = %+v", legacy)
	}
	if _, ok := legacy["lifecycleStatus"]; ok {
		t.Fatalf("legacy record leaked TMF field: %+v", legacy)
	}

	w = doJSON(t, h, "POST", "/product-specifications", "admin", `{}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("legacy invalid = %d: %s", w.Code, w.Body.String())
	}
	var legacyErr map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &legacyErr); err != nil {
		t.Fatal(err)
	}
	if legacyErr["error"] != "name required" {
		t.Fatalf("legacy error = %+v", legacyErr)
	}
}
