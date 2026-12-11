package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"omnifoni/changeaudit"
)

// The HTTP facade exists for the operator console, which cannot speak gRPC.
// Rates are global (not tenant scoped), so every route here is admin-only and
// the bearer token is validated against identity GET /me.

type identityMe struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

type httpAPI struct {
	pool         *pgxpool.Pool
	identityBase string
	client       *http.Client
	mno          mnoDispatcher
}

// HTTPOption configures optional facade dependencies. Existing callers keep
// working without any option (the MNO dispatch is then unavailable and mobile
// provisioning fails closed).
type HTTPOption func(*httpAPI)

func WithMNOGateway(d mnoDispatcher) HTTPOption {
	return func(a *httpAPI) { a.mno = d }
}

func NewHTTPHandler(pool *pgxpool.Pool, identityBase string, opts ...HTTPOption) http.Handler {
	a := &httpAPI{
		pool:         pool,
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
	}
	for _, opt := range opts {
		opt(a)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /rates", a.listRates)
	mux.HandleFunc("POST /rates", a.putRate)
	mux.HandleFunc("DELETE /rates/{prefix}", a.deleteRate)
	mux.HandleFunc("GET /changes", a.listChanges)
	mux.HandleFunc("POST /product-specifications", a.createProductSpecification)
	mux.HandleFunc("GET /product-specifications", a.listProductSpecifications)
	mux.HandleFunc("GET /product-specifications/{id}", a.getProductSpecification)
	mux.HandleFunc("PATCH /product-specifications/{id}", a.patchProductSpecification)
	mux.HandleFunc("POST /product-offerings", a.createProductOffering)
	mux.HandleFunc("GET /product-offerings", a.listProductOfferings)
	mux.HandleFunc("GET /product-offerings/{id}", a.getProductOffering)
	mux.HandleFunc("PATCH /product-offerings/{id}", a.patchProductOffering)
	mux.HandleFunc("POST /service-specifications", a.createServiceSpecification)
	mux.HandleFunc("GET /service-specifications", a.listServiceSpecifications)
	mux.HandleFunc("GET /service-specifications/{id}", a.getServiceSpecification)
	mux.HandleFunc("PATCH /service-specifications/{id}", a.patchServiceSpecification)
	mux.HandleFunc("POST /resource-specifications", a.createResourceSpecification)
	mux.HandleFunc("GET /resource-specifications", a.listResourceSpecifications)
	mux.HandleFunc("GET /resource-specifications/{id}", a.getResourceSpecification)
	mux.HandleFunc("PATCH /resource-specifications/{id}", a.patchResourceSpecification)
	mux.HandleFunc("POST /services", a.createService)
	mux.HandleFunc("GET /services", a.listServices)
	mux.HandleFunc("GET /services/{id}", a.getService)
	mux.HandleFunc("PATCH /services/{id}", a.patchService)
	mux.HandleFunc("POST /resources", a.createResource)
	mux.HandleFunc("GET /resources", a.listResources)
	mux.HandleFunc("GET /resources/{id}", a.getResource)
	mux.HandleFunc("PATCH /resources/{id}", a.patchResource)
	mux.HandleFunc("GET /services/{service_id}/resources", a.listServiceResources)
	mux.HandleFunc("POST /services/{service_id}/resources", a.putServiceResource)
	mux.HandleFunc("DELETE /services/{service_id}/resources/{resource_id}", a.deleteServiceResource)
	mux.HandleFunc("POST /customer-orders", a.createCustomerOrder)
	mux.HandleFunc("GET /customer-orders", a.listCustomerOrders)
	mux.HandleFunc("GET /customer-orders/{id}", a.getCustomerOrder)
	mux.HandleFunc("POST /customer-orders/{id}/provision", a.provisionCustomerOrder)
	mux.HandleFunc("POST /customer-orders/{id}/cancel", a.cancelCustomerOrder)
	mux.HandleFunc("GET /customer-orders/{id}/events", a.listOrderEvents)
	mux.HandleFunc("GET /service-orders/{id}", a.getServiceOrder)
	// Mobile SIM/eSIM/MSISDN inventory and RICA activation gate.
	mux.HandleFunc("POST /mobile-resources", a.createMobileResource)
	mux.HandleFunc("GET /mobile-resources", a.listMobileResources)
	mux.HandleFunc("GET /mobile-resources/{id}", a.getMobileResource)
	mux.HandleFunc("PATCH /mobile-resources/{id}", a.patchMobileResource)
	mux.HandleFunc("GET /mobile-resources/{id}/events", a.listMobileResourceEvents)
	// FTTx access inventory (FTTH/FTTP/FTTB/FTTC/FTTN/FTTA).
	mux.HandleFunc("POST /fttx-accesses", a.createFTTXAccess)
	mux.HandleFunc("GET /fttx-accesses", a.listFTTXAccesses)
	mux.HandleFunc("GET /fttx-accesses/{id}", a.getFTTXAccess)
	mux.HandleFunc("PATCH /fttx-accesses/{id}", a.patchFTTXAccess)
	mux.HandleFunc("GET /fttx-accesses/{id}/events", a.listFTTXAccessEvents)
	mux.HandleFunc("GET /fttx-accesses/{id}/assurance", a.getFTTXAssurance)
	mux.HandleFunc("GET /fttx-rates", a.listFTTXRates)
	mux.HandleFunc("POST /fttx-rates", a.createFTTXRate)
	mux.HandleFunc("POST /fttx-accesses/{id}/configuration-item", a.createFTTXConfigurationItem)
	mux.HandleFunc("GET /fttx-topology", a.listFTTXTopology)
	mux.HandleFunc("POST /alarms", a.createAlarm)
	mux.HandleFunc("GET /alarms", a.listAlarms)
	mux.HandleFunc("GET /alarms/{id}", a.getAlarm)
	mux.HandleFunc("POST /alarms/{id}/clear", a.clearAlarm)
	mux.HandleFunc("GET /alarm-groups", a.listAlarmGroups)
	mux.HandleFunc("GET /alarm-groups/{id}", a.getAlarmGroup)
	mux.HandleFunc("POST /sla-policies", a.createSLAPolicy)
	mux.HandleFunc("GET /sla-policies", a.listSLAPolicies)
	mux.HandleFunc("GET /sla-policies/{id}", a.getSLAPolicy)
	mux.HandleFunc("POST /trouble-tickets", a.createTroubleTicket)
	mux.HandleFunc("GET /trouble-tickets", a.listTroubleTickets)
	mux.HandleFunc("GET /trouble-tickets/{id}", a.getTroubleTicket)
	mux.HandleFunc("PATCH /trouble-tickets/{id}", a.patchTroubleTicket)
	mux.HandleFunc("GET /trouble-tickets/{id}/events", a.listTroubleTicketEvents)
	// ITIL configuration management (Phase 4 slice three).
	mux.HandleFunc("POST /configuration-items", a.createConfigurationItem)
	mux.HandleFunc("GET /configuration-items", a.listConfigurationItems)
	mux.HandleFunc("GET /configuration-items/{id}", a.getConfigurationItem)
	mux.HandleFunc("PATCH /configuration-items/{id}", a.patchConfigurationItem)
	mux.HandleFunc("GET /configuration-items/{id}/impact", a.configurationItemImpact)
	mux.HandleFunc("POST /ci-relationships", a.createCIRelationship)
	mux.HandleFunc("GET /ci-relationships", a.listCIRelationships)
	mux.HandleFunc("DELETE /ci-relationships/{id}", a.deleteCIRelationship)
	// ITIL incident and problem management (Phase 4 slice three).
	mux.HandleFunc("POST /incidents", a.createIncident)
	mux.HandleFunc("GET /incidents", a.listIncidents)
	mux.HandleFunc("GET /incidents/{id}", a.getIncident)
	mux.HandleFunc("PATCH /incidents/{id}", a.patchIncident)
	mux.HandleFunc("GET /incidents/{id}/events", a.listIncidentEvents)
	mux.HandleFunc("POST /problems", a.createProblem)
	mux.HandleFunc("GET /problems", a.listProblems)
	mux.HandleFunc("GET /problems/{id}", a.getProblem)
	mux.HandleFunc("PATCH /problems/{id}", a.patchProblem)
	mux.HandleFunc("GET /problems/{id}/events", a.listProblemEvents)
	// TMF-aligned product catalog (Phase 3 slice two).
	mux.HandleFunc("POST /tmf-api/productCatalogManagement/v4/productSpecification", a.CreateTMFProductSpecification)
	mux.HandleFunc("GET /tmf-api/productCatalogManagement/v4/productSpecification", a.ListTMFProductSpecifications)
	mux.HandleFunc("GET /tmf-api/productCatalogManagement/v4/productSpecification/{id}", a.GetTMFProductSpecification)
	mux.HandleFunc("PATCH /tmf-api/productCatalogManagement/v4/productSpecification/{id}", a.PatchTMFProductSpecification)
	mux.HandleFunc("POST /tmf-api/productCatalogManagement/v4/productOffering", a.CreateTMFProductOffering)
	mux.HandleFunc("GET /tmf-api/productCatalogManagement/v4/productOffering", a.ListTMFProductOfferings)
	mux.HandleFunc("GET /tmf-api/productCatalogManagement/v4/productOffering/{id}", a.GetTMFProductOffering)
	mux.HandleFunc("PATCH /tmf-api/productCatalogManagement/v4/productOffering/{id}", a.PatchTMFProductOffering)
	// TMF-aligned service and resource inventory (Phase 3 slice three).
	mux.HandleFunc("POST /tmf-api/serviceInventoryManagement/v4/service", a.CreateTMFService)
	mux.HandleFunc("GET /tmf-api/serviceInventoryManagement/v4/service", a.ListTMFServices)
	mux.HandleFunc("GET /tmf-api/serviceInventoryManagement/v4/service/{id}", a.GetTMFService)
	mux.HandleFunc("PATCH /tmf-api/serviceInventoryManagement/v4/service/{id}", a.PatchTMFService)
	mux.HandleFunc("POST /tmf-api/resourceInventoryManagement/v4/resource", a.CreateTMFResource)
	mux.HandleFunc("GET /tmf-api/resourceInventoryManagement/v4/resource", a.ListTMFResources)
	mux.HandleFunc("GET /tmf-api/resourceInventoryManagement/v4/resource/{id}", a.GetTMFResource)
	mux.HandleFunc("PATCH /tmf-api/resourceInventoryManagement/v4/resource/{id}", a.PatchTMFResource)
	mux.HandleFunc("POST /tmf-api/productInventoryManagement/v4/product", a.CreateTMFProduct)
	mux.HandleFunc("GET /tmf-api/productInventoryManagement/v4/product", a.ListTMFProducts)
	mux.HandleFunc("GET /tmf-api/productInventoryManagement/v4/product/{id}", a.GetTMFProduct)
	mux.HandleFunc("PATCH /tmf-api/productInventoryManagement/v4/product/{id}", a.PatchTMFProduct)
	// TMF-aligned product and service ordering (Phase 3 slice four).
	mux.HandleFunc("POST /tmf-api/productOrderingManagement/v4/productOrder", a.CreateTMFProductOrder)
	mux.HandleFunc("GET /tmf-api/productOrderingManagement/v4/productOrder", a.ListTMFProductOrders)
	mux.HandleFunc("GET /tmf-api/productOrderingManagement/v4/productOrder/{id}", a.GetTMFProductOrder)
	mux.HandleFunc("PATCH /tmf-api/productOrderingManagement/v4/productOrder/{id}", a.PatchTMFProductOrder)
	mux.HandleFunc("POST /tmf-api/productOrderingManagement/v4/productOrder/{id}/provision", a.ProvisionTMFProductOrder)
	mux.HandleFunc("GET /tmf-api/serviceOrderingManagement/v4/serviceOrder", a.ListTMFServiceOrders)
	mux.HandleFunc("GET /tmf-api/serviceOrderingManagement/v4/serviceOrder/{id}", a.GetTMFServiceOrder)
	// TMF-aligned trouble tickets and stored events (Phase 3 slice five).
	mux.HandleFunc("POST /tmf-api/troubleTicket/v5/troubleTicket", a.CreateTMFTroubleTicket)
	mux.HandleFunc("GET /tmf-api/troubleTicket/v5/troubleTicket", a.ListTMFTroubleTickets)
	mux.HandleFunc("GET /tmf-api/troubleTicket/v5/troubleTicket/{id}", a.GetTMFTroubleTicket)
	mux.HandleFunc("PATCH /tmf-api/troubleTicket/v5/troubleTicket/{id}", a.PatchTMFTroubleTicket)
	mux.HandleFunc("GET /tmf-api/event/v4/event", a.ListTMFEvents)
	mux.HandleFunc("GET /tmf-api/event/v4/event/{id}", a.GetTMFEvent)
	mux.HandleFunc("GET /tmf-api/alarmManagement/v4/alarm", a.ListTMFAlarms)
	mux.HandleFunc("GET /tmf-api/alarmManagement/v4/alarm/{id}", a.GetTMFAlarm)
	mux.HandleFunc("POST /tmf-api/event/v4/hub", a.CreateTMFEventSubscription)
	mux.HandleFunc("GET /tmf-api/event/v4/hub", a.ListTMFEventSubscriptions)
	mux.HandleFunc("GET /tmf-api/event/v4/hub/{id}", a.GetTMFEventSubscription)
	mux.HandleFunc("DELETE /tmf-api/event/v4/hub/{id}", a.DeleteTMFEventSubscription)
	return mux
}

// verifyAdmin resolves the bearer token to an admin identity. A non-zero status
// and its message are returned on failure so legacy and TMF routes can each
// choose their own error shape.
func (a *httpAPI) verifyAdmin(r *http.Request) (identityMe, int, string) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		return identityMe{}, http.StatusUnauthorized, "unauthorized"
	}
	token := strings.TrimSpace(strings.TrimPrefix(h, prefix))
	if token == "" {
		return identityMe{}, http.StatusUnauthorized, "unauthorized"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.identityBase+"/me", nil)
	if err != nil {
		return identityMe{}, http.StatusBadGateway, "identity unavailable"
	}
	req.Header.Set("Authorization", prefix+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return identityMe{}, http.StatusBadGateway, "identity unavailable"
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return identityMe{}, http.StatusUnauthorized, "unauthorized"
	}
	if resp.StatusCode != http.StatusOK {
		return identityMe{}, http.StatusBadGateway, "identity unavailable"
	}
	var me identityMe
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		return identityMe{}, http.StatusBadGateway, "identity unavailable"
	}
	if me.Role != "admin" {
		return identityMe{}, http.StatusForbidden, "admin role required"
	}
	return me, 0, ""
}

// authorize resolves the bearer token to an admin identity. It writes the
// response and returns false when the caller may not proceed.
func (a *httpAPI) authorize(w http.ResponseWriter, r *http.Request) bool {
	if _, status, message := a.verifyAdmin(r); status != 0 {
		writeErr(w, status, message)
		return false
	}
	return true
}

type rateJSON struct {
	Prefix     string `json:"prefix"`
	RatePerSec string `json:"rate_per_sec"`
}

func (a *httpAPI) listRates(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	prefix := strings.TrimSpace(r.URL.Query().Get("prefix"))
	limit := queryLimit(r.URL.Query().Get("limit"), 200, 1000)
	rows, err := a.pool.Query(r.Context(),
		`SELECT prefix, rate_per_sec::text FROM rates
		 WHERE ($1 = '' OR prefix LIKE $1 || '%')
		 ORDER BY prefix LIMIT $2`, prefix, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list rates failed")
		return
	}
	defer rows.Close()
	out := make([]rateJSON, 0, limit)
	for rows.Next() {
		var v rateJSON
		if err := rows.Scan(&v.Prefix, &v.RatePerSec); err != nil {
			writeErr(w, http.StatusInternalServerError, "list rates failed")
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list rates failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rates": out, "count": len(out)})
}

func (a *httpAPI) putRate(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	var body rateJSON
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Prefix = strings.TrimSpace(body.Prefix)
	body.RatePerSec = strings.TrimSpace(body.RatePerSec)
	if !validPrefix(body.Prefix) {
		writeErr(w, http.StatusBadRequest, "prefix must be 1-20 digits or +digits")
		return
	}
	rate, err := strconv.ParseFloat(body.RatePerSec, 64)
	if err != nil || rate <= 0 {
		writeErr(w, http.StatusBadRequest, "rate_per_sec must be a positive number")
		return
	}
	event := userChangeEvent(me, "rate", body.Prefix, changeRequestID(r))
	if err := mutateRate(r.Context(), a.pool, event, &body); err != nil {
		writeErr(w, http.StatusInternalServerError, "save rate failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"prefix": body.Prefix, "rate_per_sec": body.RatePerSec})
}

func (a *httpAPI) deleteRate(w http.ResponseWriter, r *http.Request) {
	me, ok := a.authorizeActor(w, r)
	if !ok {
		return
	}
	prefix := strings.TrimSpace(r.PathValue("prefix"))
	if prefix == "" {
		writeErr(w, http.StatusBadRequest, "prefix required")
		return
	}
	event := userChangeEvent(me, "rate", prefix, changeRequestID(r))
	if err := mutateRate(r.Context(), a.pool, event, nil); errors.Is(err, changeaudit.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "rate not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete rate failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validPrefix keeps the catalogue to dial-plan-shaped keys: digits with an
// optional leading +, 1-20 characters.
func validPrefix(p string) bool {
	if p == "" || len(p) > 20 {
		return false
	}
	for i, c := range p {
		if c == '+' && i == 0 {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func queryLimit(raw string, def, max int) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
