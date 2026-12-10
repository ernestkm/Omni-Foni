package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

const tmfProductPath = tmfProductBase

func productBody(name, tenantID string) string {
	return fmt.Sprintf(`{"name":%q,"relatedParty":[{"id":%q,"role":"tenant"}]}`, name, tenantID)
}

func TestTMFProductAuthAndValidation(t *testing.T) {
	h := newInventoryHandler(t)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfProductPath, "", "", ""), http.StatusUnauthorized)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfProductPath, "reseller", "", ""), http.StatusForbidden)
	// Missing idempotency key, then a missing tenant party.
	assertTMFFailing(t, doTMF(t, h, "POST", tmfProductPath, "admin", "", productBody("x", testTenantA)),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "POST", tmfProductPath, "admin", "bad-key-1", `{"name":"x"}`),
		http.StatusBadRequest)
	// A non-created status is rejected on create.
	assertTMFFailing(t, doTMF(t, h, "POST", tmfProductPath, "admin", "bad-key-2",
		`{"name":"x","status":"active","relatedParty":[{"id":"`+testTenantA+`","role":"tenant"}]}`),
		http.StatusBadRequest)
}

func TestTMFProductLifecycle(t *testing.T) {
	h := newInventoryHandler(t)
	body := productBody("Fibre 100", testTenantA)

	w := doTMF(t, h, "POST", tmfProductPath, "admin", "prod-key-1", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", w.Code, w.Body.String())
	}
	var created tmfProduct
	decodeTMF(t, w, &created)
	if created.Status != "created" || created.Type != "Product" || created.Href != tmfProductPath+"/"+created.ID {
		t.Fatalf("created = %+v", created)
	}
	if len(created.RelatedParty) != 1 || created.RelatedParty[0].ID != testTenantA {
		t.Fatalf("relatedParty = %+v", created.RelatedParty)
	}

	// Identical replay returns 200 with the same id; a changed payload 409.
	w = doTMF(t, h, "POST", tmfProductPath, "admin", "prod-key-1", body)
	if w.Code != http.StatusOK {
		t.Fatalf("replay = %d: %s", w.Code, w.Body.String())
	}
	var replayed tmfProduct
	decodeTMF(t, w, &replayed)
	if replayed.ID != created.ID {
		t.Fatalf("replay id = %s, want %s", replayed.ID, created.ID)
	}
	assertTMFFailing(t, doTMF(t, h, "POST", tmfProductPath, "admin", "prod-key-1",
		productBody("Fibre 200", testTenantA)), http.StatusConflict)

	path := tmfProductPath + "/" + created.ID
	for _, want := range []string{"active", "suspended", "active", "terminated"} {
		w = doTMF(t, h, "PATCH", path, "admin", "", fmt.Sprintf(`{"status":%q}`, want))
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s = %d: %s", want, w.Code, w.Body.String())
		}
		var patched tmfProduct
		decodeTMF(t, w, &patched)
		if patched.Status != want {
			t.Fatalf("status = %s, want %s", patched.Status, want)
		}
		if want == "terminated" && patched.EndDate == nil {
			t.Fatal("terminated product has no endDate")
		}
	}
	// Terminated is terminal.
	assertTMFFailing(t, doTMF(t, h, "PATCH", path, "admin", "", `{"status":"active"}`), http.StatusConflict)

	w = doTMF(t, h, "GET", tmfProductPath+"?status=terminated&tenantId="+testTenantA, "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "1" {
		t.Fatalf("list = %d, count %q: %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
	var listed []tmfProduct
	decodeTMF(t, w, &listed)
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("listed = %+v", listed)
	}
	w = doTMF(t, h, "GET", path, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", w.Code, w.Body.String())
	}
}

// TestTMFProductProvisioningCreatesInventory: a completed product order leaves
// exactly one active product realizing the provisioned service, and a replay
// adds nothing.
func TestTMFProductProvisioningCreatesInventory(t *testing.T) {
	h := newOrderHandler(t)
	offeringID, serviceSpecID, _ := activeOfferingServiceAndResourceSpecs(t, h)
	created := createTMFProductOrderForTest(t, h, "order-product", tmfProductOrderBody(
		t, testTenantA, "acc-a", serviceSpecID, offeringID), http.StatusCreated)
	provisionTMFProductOrder(t, h, created.ID, http.StatusOK)
	serviceID := created.ProductOrderItem[0].Service.ID

	var count int
	var state, tenantID, offering string
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*), min(state), min(tenant_id::text), min(product_offering_id::text)
		 FROM product_inventory WHERE service_id = $1::uuid`, serviceID).
		Scan(&count, &state, &tenantID, &offering); err != nil {
		t.Fatal(err)
	}
	if count != 1 || state != "active" || tenantID != testTenantA || offering != offeringID {
		t.Fatalf("product inventory = %d rows, state %s, tenant %s, offering %s",
			count, state, tenantID, offering)
	}
	provisionTMFProductOrder(t, h, created.ID, http.StatusOK)
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM product_inventory WHERE service_id = $1::uuid`, serviceID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("replay duplicated product inventory: %d rows", count)
	}
}
