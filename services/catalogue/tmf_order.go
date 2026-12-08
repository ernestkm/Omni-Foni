package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	tmfProductOrderBase = "/tmf-api/productOrderingManagement/v4/productOrder"
	tmfServiceOrderBase = "/tmf-api/serviceOrderingManagement/v4/serviceOrder"
)

var tmfProductOrderStateToState = map[string]string{
	"acknowledged": "acknowledged",
	"inProgress":   "in_progress",
	"completed":    "completed",
	"failed":       "failed",
	"cancelled":    "cancelled",
}

var tmfServiceOrderStateToState = map[string]string{
	"acknowledged": "pending",
	"inProgress":   "provisioning",
	"completed":    "completed",
	"failed":       "failed",
	"cancelled":    "cancelled",
}

func tmfProductOrderState(state string) string {
	if state == "in_progress" {
		return "inProgress"
	}
	return state
}

func tmfServiceOrderState(state string) string {
	switch state {
	case "pending":
		return "acknowledged"
	case "provisioning":
		return "inProgress"
	}
	return state
}

type tmfProductOrderItemCreate struct {
	Name                 string               `json:"name"`
	Action               string               `json:"action"`
	ServiceSpecification *tmfReferenceCreate  `json:"serviceSpecification"`
	ProductOffering      *tmfReferenceCreate  `json:"productOffering"`
	SupportingResource   []tmfReferenceCreate `json:"supportingResource"`
}

type tmfProductOrderCreate struct {
	State            string                      `json:"state"`
	RelatedParty     []tmfRelatedPartyCreate     `json:"relatedParty"`
	ProductOrderItem []tmfProductOrderItemCreate `json:"productOrderItem"`
}

type tmfOrderItem struct {
	ID                   string            `json:"id"`
	Name                 string            `json:"name"`
	State                string            `json:"state"`
	Action               string            `json:"action"`
	Service              tmfInventoryRef   `json:"service"`
	ServiceSpecification tmfInventoryRef   `json:"serviceSpecification"`
	ProductOffering      *tmfInventoryRef  `json:"productOffering,omitempty"`
	SupportingResource   []tmfInventoryRef `json:"supportingResource"`
	Type                 string            `json:"@type"`
}

type tmfProductOrder struct {
	ID               string            `json:"id"`
	Href             string            `json:"href"`
	State            string            `json:"state"`
	OrderDate        time.Time         `json:"orderDate"`
	CompletionDate   *time.Time        `json:"completionDate,omitempty"`
	LastUpdate       time.Time         `json:"lastUpdate"`
	RelatedParty     []tmfRelatedParty `json:"relatedParty"`
	ProductOrderItem []tmfOrderItem    `json:"productOrderItem"`
	Type             string            `json:"@type"`
}

type tmfServiceOrder struct {
	ID               string            `json:"id"`
	Href             string            `json:"href"`
	State            string            `json:"state"`
	OrderDate        time.Time         `json:"orderDate"`
	CompletionDate   *time.Time        `json:"completionDate,omitempty"`
	LastUpdate       time.Time         `json:"lastUpdate"`
	RelatedParty     []tmfRelatedParty `json:"relatedParty"`
	ProductOrder     tmfInventoryRef   `json:"productOrder"`
	ServiceOrderItem []tmfOrderItem    `json:"serviceOrderItem"`
	Type             string            `json:"@type"`
}

type tmfOrderItemRecord struct {
	order        serviceOrderJSON
	specID       string
	specName     string
	offeringID   *string
	offeringName *string
	resources    []tmfInventoryRef
}

func (record tmfOrderItemRecord) response(itemType string) tmfOrderItem {
	resources := record.resources
	if resources == nil {
		resources = []tmfInventoryRef{}
	}
	item := tmfOrderItem{
		ID: record.order.ServiceOrderID, Name: record.order.Name,
		State: tmfServiceOrderState(record.order.State), Action: "add",
		Service: tmfInventoryRef{
			ID: record.order.ServiceID, Href: tmfServiceBase + "/" + record.order.ServiceID,
			Name: record.order.Name, Type: "ServiceRef",
		},
		ServiceSpecification: tmfInventoryRef{
			ID: record.specID, Name: record.specName, Type: "ServiceSpecificationRef",
		},
		SupportingResource: resources,
		Type:               itemType,
	}
	if record.offeringID != nil {
		name := ""
		if record.offeringName != nil {
			name = *record.offeringName
		}
		item.ProductOffering = &tmfInventoryRef{
			ID: *record.offeringID, Href: tmfProductOfferingBase + "/" + *record.offeringID,
			Name: name, Type: "ProductOfferingRef",
		}
	}
	return item
}

func tmfOrderRelatedParties(tenantID, accountID string) []tmfRelatedParty {
	parties := []tmfRelatedParty{{ID: tenantID, Role: "tenant", Type: "RelatedParty"}}
	if accountID != "" {
		parties = append(parties, tmfRelatedParty{ID: accountID, Role: "customer", Type: "RelatedParty"})
	}
	return parties
}

func tmfOrderCompletionDate(state string, updated time.Time) *time.Time {
	if state != "completed" {
		return nil
	}
	completed := updated
	return &completed
}

// tmfOrderItemRecords resolves service, specification, offering and requested
// resource references in batches after the service-order rows have been closed.
func (a *httpAPI) tmfOrderItemRecords(ctx context.Context, orders []serviceOrderJSON) ([]tmfOrderItemRecord, error) {
	records := make([]tmfOrderItemRecord, 0, len(orders))
	serviceIDs := make([]string, 0, len(orders))
	resourceIDSet := map[string]bool{}
	for _, order := range orders {
		records = append(records, tmfOrderItemRecord{order: order})
		serviceIDs = append(serviceIDs, order.ServiceID)
		for _, id := range order.ResourceIDs {
			resourceIDSet[id] = true
		}
	}
	if len(orders) == 0 {
		return records, nil
	}

	type serviceDetails struct {
		specID, specName string
		offeringID       *string
		offeringName     *string
	}
	details := map[string]serviceDetails{}
	rows, err := a.pool.Query(ctx,
		`SELECT s.service_id::text, ss.service_specification_id::text, ss.name,
		        po.product_offering_id::text, po.name
		 FROM services s
		 JOIN service_specifications ss ON ss.service_specification_id = s.service_specification_id
		 LEFT JOIN product_offerings po ON po.product_offering_id = s.product_offering_id
		 WHERE s.service_id::text = ANY($1::text[])`, serviceIDs)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var serviceID string
		var detail serviceDetails
		if err := rows.Scan(&serviceID, &detail.specID, &detail.specName,
			&detail.offeringID, &detail.offeringName); err != nil {
			rows.Close()
			return nil, err
		}
		details[serviceID] = detail
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	resourceIDs := make([]string, 0, len(resourceIDSet))
	for id := range resourceIDSet {
		resourceIDs = append(resourceIDs, id)
	}
	resourceNames := map[string]string{}
	if len(resourceIDs) > 0 {
		rows, err := a.pool.Query(ctx,
			`SELECT resource_id::text, name FROM resources WHERE resource_id::text = ANY($1::text[])`, resourceIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			resourceNames[id] = name
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	for i := range records {
		record := &records[i]
		detail, ok := details[record.order.ServiceID]
		if !ok {
			return nil, fmt.Errorf("service %s not found", record.order.ServiceID)
		}
		record.specID = detail.specID
		record.specName = detail.specName
		record.offeringID = detail.offeringID
		record.offeringName = detail.offeringName
		record.resources = make([]tmfInventoryRef, 0, len(record.order.ResourceIDs))
		for _, id := range record.order.ResourceIDs {
			record.resources = append(record.resources, tmfInventoryRef{
				ID: id, Href: tmfResourceBase + "/" + id,
				Name: resourceNames[id], Type: "ResourceRef",
			})
		}
	}
	return records, nil
}

func (a *httpAPI) tmfProductOrderByID(ctx context.Context, id string) (tmfProductOrder, error) {
	legacy, err := a.customerOrderByID(ctx, id)
	if err != nil {
		return tmfProductOrder{}, err
	}
	records, err := a.tmfOrderItemRecords(ctx, legacy.ServiceOrders)
	if err != nil {
		return tmfProductOrder{}, err
	}
	items := make([]tmfOrderItem, 0, len(records))
	for _, record := range records {
		items = append(items, record.response("ProductOrderItem"))
	}
	return tmfProductOrder{
		ID: legacy.CustomerOrderID, Href: tmfProductOrderBase + "/" + legacy.CustomerOrderID,
		State: tmfProductOrderState(legacy.State), OrderDate: legacy.CreatedAt,
		CompletionDate:   tmfOrderCompletionDate(legacy.State, legacy.UpdatedAt),
		LastUpdate:       legacy.UpdatedAt,
		RelatedParty:     tmfOrderRelatedParties(legacy.TenantID, legacy.AccountID),
		ProductOrderItem: items, Type: "ProductOrder",
	}, nil
}

func (a *httpAPI) writeTMFProductOrder(w http.ResponseWriter, r *http.Request, id string, status int) {
	order, err := a.tmfProductOrderByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "product order not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read product order failed")
		return
	}
	writeJSON(w, status, order)
}

func (a *httpAPI) tmfServiceOrderResponse(ctx context.Context, order serviceOrderJSON) (tmfServiceOrder, error) {
	var tenantID, accountID string
	if err := a.pool.QueryRow(ctx,
		`SELECT tenant_id::text, account_id FROM customer_orders WHERE customer_order_id = $1::uuid`,
		order.CustomerOrderID).Scan(&tenantID, &accountID); err != nil {
		return tmfServiceOrder{}, err
	}
	records, err := a.tmfOrderItemRecords(ctx, []serviceOrderJSON{order})
	if err != nil {
		return tmfServiceOrder{}, err
	}
	items := make([]tmfOrderItem, 0, len(records))
	for _, record := range records {
		items = append(items, record.response("ServiceOrderItem"))
	}
	return tmfServiceOrder{
		ID: order.ServiceOrderID, Href: tmfServiceOrderBase + "/" + order.ServiceOrderID,
		State: tmfServiceOrderState(order.State), OrderDate: order.CreatedAt,
		CompletionDate: tmfOrderCompletionDate(order.State, order.UpdatedAt),
		LastUpdate:     order.UpdatedAt, RelatedParty: tmfOrderRelatedParties(tenantID, accountID),
		ProductOrder: tmfInventoryRef{
			ID: order.CustomerOrderID, Href: tmfProductOrderBase + "/" + order.CustomerOrderID,
			Type: "ProductOrderRef",
		},
		ServiceOrderItem: items, Type: "ServiceOrder",
	}, nil
}

func (a *httpAPI) writeTMFServiceOrder(w http.ResponseWriter, r *http.Request, order serviceOrderJSON, status int) {
	response, err := a.tmfServiceOrderResponse(r.Context(), order)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "service order not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read service order failed")
		return
	}
	writeJSON(w, status, response)
}

func (a *httpAPI) requireTMFOrderReference(w http.ResponseWriter, r *http.Request, kind inventoryKind, id, label string) bool {
	state, err := a.tmfReferenceState(r.Context(), kind, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusBadRequest, label+" not found")
		return false
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read "+label+" failed")
		return false
	}
	if state != "active" {
		writeTMFError(w, http.StatusConflict, label+" is not active")
		return false
	}
	return true
}

// validateTMFOrderAccount is the TMF-envelope counterpart of
// validateOrderAccount. Customer is optional on TMF622 creates.
func (a *httpAPI) validateTMFOrderAccount(w http.ResponseWriter, r *http.Request, tenantID, accountID string) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.identityBase+"/accounts?tenant_id="+tenantID, nil)
	if err != nil {
		writeTMFError(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	resp, err := a.client.Do(req)
	if err != nil {
		writeTMFError(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeTMFError(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	var accounts []struct {
		AccountID string `json:"account_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&accounts); err != nil {
		writeTMFError(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	for _, account := range accounts {
		if account.AccountID == accountID {
			return true
		}
	}
	writeTMFError(w, http.StatusBadRequest, "customer id does not belong to the tenant")
	return false
}

func (a *httpAPI) CreateTMFProductOrder(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	key, ok := tmfCatalogueIdempotencyKey(w, r)
	if !ok {
		return
	}
	var req tmfProductOrderCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.State != "" && req.State != "acknowledged" {
		writeTMFError(w, http.StatusBadRequest, "state must be acknowledged on create")
		return
	}
	if len(req.ProductOrderItem) == 0 {
		writeTMFError(w, http.StatusBadRequest, "at least one productOrderItem is required")
		return
	}

	legacy := customerOrderInput{IdempotencyKey: key}
	seenTenant, seenCustomer := false, false
	for _, party := range req.RelatedParty {
		switch party.Role {
		case "tenant":
			if seenTenant {
				writeTMFError(w, http.StatusBadRequest, "relatedParty has more than one tenant role")
				return
			}
			legacy.TenantID = strings.TrimSpace(party.ID)
			if !validInventoryUUID(legacy.TenantID) {
				writeTMFError(w, http.StatusBadRequest, "relatedParty tenant id must be a UUID")
				return
			}
			seenTenant = true
		case "customer":
			if seenCustomer {
				writeTMFError(w, http.StatusBadRequest, "relatedParty has more than one customer role")
				return
			}
			legacy.AccountID = strings.TrimSpace(party.ID)
			if legacy.AccountID == "" {
				writeTMFError(w, http.StatusBadRequest, "relatedParty customer id must not be empty")
				return
			}
			seenCustomer = true
		default:
			writeTMFError(w, http.StatusBadRequest, "relatedParty role must be tenant or customer")
			return
		}
	}
	if !seenTenant {
		writeTMFError(w, http.StatusBadRequest, "relatedParty must include a tenant role")
		return
	}

	seenResources := map[string]bool{}
	for i, item := range req.ProductOrderItem {
		name := strings.TrimSpace(item.Name)
		if name == "" || item.Action != "" && item.Action != "add" {
			writeTMFError(w, http.StatusBadRequest, "invalid productOrderItem at position "+strconv.Itoa(i))
			return
		}
		specificationID := ""
		if item.ServiceSpecification != nil {
			specificationID = strings.TrimSpace(item.ServiceSpecification.ID)
		}
		if !validInventoryUUID(specificationID) {
			writeTMFError(w, http.StatusBadRequest, "serviceSpecification.id must be a UUID")
			return
		}
		offeringID := ""
		if item.ProductOffering != nil {
			offeringID = strings.TrimSpace(item.ProductOffering.ID)
			if !validInventoryUUID(offeringID) {
				writeTMFError(w, http.StatusBadRequest, "productOffering.id must be a UUID")
				return
			}
		}
		var resourceIDs []string
		for _, resource := range item.SupportingResource {
			resourceID := strings.TrimSpace(resource.ID)
			if !validInventoryUUID(resourceID) || seenResources[resourceID] {
				writeTMFError(w, http.StatusBadRequest, "supportingResource ids must be unique UUIDs across the order")
				return
			}
			seenResources[resourceID] = true
			resourceIDs = append(resourceIDs, resourceID)
		}
		legacy.Items = append(legacy.Items, orderItemInput{
			Name: name, ServiceSpecificationID: specificationID,
			ProductOfferingID: offeringID, ResourceIDs: resourceIDs,
		})
	}

	// Use the legacy canonical request so both surfaces share one idempotency
	// fingerprint and the existing (tenant_id, idempotency_key) constraint.
	canonical, _ := json.Marshal(legacy)
	hash := sha256.Sum256(canonical)
	requestHash := hex.EncodeToString(hash[:])
	existingID, existingHash, err := a.orderIdempotencyMatch(r.Context(), legacy.TenantID, key)
	if err == nil {
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFProductOrder(w, r, existingID, http.StatusOK)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusInternalServerError, "read order replay failed")
		return
	}
	for _, item := range legacy.Items {
		if !a.requireTMFOrderReference(w, r, serviceSpecKind, item.ServiceSpecificationID, "serviceSpecification") {
			return
		}
		if item.ProductOfferingID != "" &&
			!a.requireTMFOrderReference(w, r, offeringKind, item.ProductOfferingID, "productOffering") {
			return
		}
	}
	if legacy.AccountID != "" && !a.validateTMFOrderAccount(w, r, legacy.TenantID, legacy.AccountID) {
		return
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create product order failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var orderID string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO customer_orders (tenant_id, account_id, idempotency_key, request_hash)
		 VALUES ($1::uuid, $2, $3, $4) RETURNING customer_order_id::text`,
		legacy.TenantID, legacy.AccountID, key, requestHash).Scan(&orderID)
	if isOrderUniqueViolation(err) {
		_ = tx.Rollback(context.Background())
		existingID, existingHash, findErr := a.orderIdempotencyMatch(r.Context(), legacy.TenantID, key)
		if findErr != nil {
			writeTMFError(w, http.StatusInternalServerError, "read order replay failed")
			return
		}
		if existingHash != requestHash {
			writeTMFError(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeTMFProductOrder(w, r, existingID, http.StatusOK)
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create product order failed")
		return
	}
	for position, item := range legacy.Items {
		var serviceID, serviceOrderID string
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO services (service_specification_id, product_offering_id, tenant_id, account_id, name, state)
			 VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, 'pending') RETURNING service_id::text`,
			item.ServiceSpecificationID, nullableUUID(item.ProductOfferingID), legacy.TenantID,
			nullableText(legacy.AccountID), item.Name).Scan(&serviceID); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "create order service failed")
			return
		}
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO service_orders (customer_order_id, service_id, position, name)
			 VALUES ($1::uuid, $2::uuid, $3, $4) RETURNING service_order_id::text`,
			orderID, serviceID, position, item.Name).Scan(&serviceOrderID); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "create service order failed")
			return
		}
		for _, resourceID := range item.ResourceIDs {
			if _, err := tx.Exec(r.Context(),
				`INSERT INTO service_order_resources (service_order_id, resource_id) VALUES ($1::uuid, $2::uuid)`,
				serviceOrderID, resourceID); err != nil {
				writeTMFError(w, http.StatusInternalServerError, "create order resource request failed")
				return
			}
		}
	}
	if err := insertOrderEvent(r.Context(), tx, orderID, nil, "acknowledged", nil); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "record order event failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "create product order failed")
		return
	}
	a.writeTMFProductOrder(w, r, orderID, http.StatusCreated)
}

func (a *httpAPI) ListTMFProductOrders(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if state := r.URL.Query().Get("state"); state != "" {
		mapped, ok := tmfProductOrderStateToState[state]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid state")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "state = $"+strconv.Itoa(len(args)))
	}
	if tenantID := strings.TrimSpace(r.URL.Query().Get("tenantId")); tenantID != "" {
		if !validInventoryUUID(tenantID) {
			writeTMFError(w, http.StatusBadRequest, "tenantId must be a UUID")
			return
		}
		args = append(args, tenantID)
		clauses = append(clauses, "tenant_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if accountID := strings.TrimSpace(r.URL.Query().Get("accountId")); accountID != "" {
		args = append(args, accountID)
		clauses = append(clauses, "account_id = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT customer_order_id::text, count(*) OVER() FROM customer_orders`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, customer_order_id OFFSET $` + strconv.Itoa(len(args)+1) +
		` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list product orders failed")
		return
	}
	ids := []string{}
	total := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &total); err != nil {
			rows.Close()
			writeTMFError(w, http.StatusInternalServerError, "list product orders failed")
			return
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeTMFError(w, http.StatusInternalServerError, "list product orders failed")
		return
	}
	rows.Close()

	orders := make([]tmfProductOrder, 0, len(ids))
	for _, id := range ids {
		order, err := a.tmfProductOrderByID(r.Context(), id)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read product order failed")
			return
		}
		orders = append(orders, order)
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, orders)
}

func (a *httpAPI) GetTMFProductOrder(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeTMFProductOrder(w, r, id, http.StatusOK)
}

func (a *httpAPI) ListTMFServiceOrders(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	offset, limit, ok := tmfCataloguePagination(w, r)
	if !ok {
		return
	}
	clauses := []string{}
	args := []any{}
	if state := r.URL.Query().Get("state"); state != "" {
		mapped, ok := tmfServiceOrderStateToState[state]
		if !ok {
			writeTMFError(w, http.StatusBadRequest, "invalid state")
			return
		}
		args = append(args, mapped)
		clauses = append(clauses, "state = $"+strconv.Itoa(len(args)))
	}
	for _, filter := range []struct{ parameter, column string }{
		{"productOrderId", "customer_order_id"}, {"serviceId", "service_id"},
	} {
		value := strings.TrimSpace(r.URL.Query().Get(filter.parameter))
		if value == "" {
			continue
		}
		if !validInventoryUUID(value) {
			writeTMFError(w, http.StatusBadRequest, filter.parameter+" must be a UUID")
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args))+"::uuid")
	}
	query := `SELECT ` + serviceOrderColumns + `, count(*) OVER() FROM service_orders`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, service_order_id OFFSET $` + strconv.Itoa(len(args)+1) +
		` LIMIT $` + strconv.Itoa(len(args)+2)
	args = append(args, offset, limit)
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "list service orders failed")
		return
	}
	legacyOrders := []serviceOrderJSON{}
	total := 0
	for rows.Next() {
		totalValue := 0
		order, err := scanServiceOrder(rows, &totalValue)
		if err != nil {
			rows.Close()
			writeTMFError(w, http.StatusInternalServerError, "list service orders failed")
			return
		}
		total = totalValue
		legacyOrders = append(legacyOrders, order)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeTMFError(w, http.StatusInternalServerError, "list service orders failed")
		return
	}
	rows.Close()

	orders := make([]tmfServiceOrder, 0, len(legacyOrders))
	for _, legacy := range legacyOrders {
		if err := a.loadServiceOrderResources(r.Context(), &legacy); err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read service order resources failed")
			return
		}
		order, err := a.tmfServiceOrderResponse(r.Context(), legacy)
		if err != nil {
			writeTMFError(w, http.StatusInternalServerError, "read service order failed")
			return
		}
		orders = append(orders, order)
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, orders)
}

func (a *httpAPI) GetTMFServiceOrder(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeTMFError(w, http.StatusBadRequest, "invalid id")
		return
	}
	order, err := scanServiceOrder(a.pool.QueryRow(r.Context(),
		`SELECT `+serviceOrderColumns+` FROM service_orders WHERE service_order_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeTMFError(w, http.StatusNotFound, "service order not found")
		return
	}
	if err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read service order failed")
		return
	}
	if err := a.loadServiceOrderResources(r.Context(), &order); err != nil {
		writeTMFError(w, http.StatusInternalServerError, "read service order resources failed")
		return
	}
	a.writeTMFServiceOrder(w, r, order, http.StatusOK)
}

func (a *httpAPI) ProvisionTMFProductOrder(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	a.provisionOrder(w, r, writeTMFError, a.writeTMFProductOrder)
}

func (a *httpAPI) PatchTMFProductOrder(w http.ResponseWriter, r *http.Request) {
	if !a.tmfAuthorize(w, r) {
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeTMFError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(body) != 1 {
		writeTMFError(w, http.StatusBadRequest, "only state=cancelled is supported")
		return
	}
	raw, ok := body["state"]
	if !ok {
		writeTMFError(w, http.StatusBadRequest, "only state=cancelled is supported")
		return
	}
	var state string
	if err := json.Unmarshal(raw, &state); err != nil || state != "cancelled" {
		writeTMFError(w, http.StatusBadRequest, "only state=cancelled is supported")
		return
	}
	a.cancelOrder(w, r, writeTMFError, a.writeTMFProductOrder)
}
