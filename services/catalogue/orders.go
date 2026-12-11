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
	"github.com/jackc/pgx/v5/pgconn"
)

type orderItemInput struct {
	Name                   string   `json:"name"`
	ServiceSpecificationID string   `json:"service_specification_id"`
	ProductOfferingID      string   `json:"product_offering_id"`
	ResourceIDs            []string `json:"resource_ids"`
}

type customerOrderInput struct {
	TenantID        string           `json:"tenant_id"`
	AccountID       string           `json:"account_id"`
	CustomerPartyID string           `json:"customer_party_id"`
	IdempotencyKey  string           `json:"idempotency_key"`
	Items           []orderItemInput `json:"items"`
}

type serviceOrderJSON struct {
	ServiceOrderID  string    `json:"service_order_id"`
	CustomerOrderID string    `json:"customer_order_id"`
	ServiceID       string    `json:"service_id"`
	Position        int       `json:"position"`
	Name            string    `json:"name"`
	State           string    `json:"state"`
	AttemptCount    int       `json:"attempt_count"`
	LastError       *string   `json:"last_error"`
	ResourceIDs     []string  `json:"resource_ids"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type customerOrderJSON struct {
	CustomerOrderID    string             `json:"customer_order_id"`
	TenantID           string             `json:"tenant_id"`
	AccountID          string             `json:"account_id"`
	CustomerPartyID    *string            `json:"customer_party_id"`
	RICAVerificationID *string            `json:"rica_verification_id"`
	RICAExpiresAt      *time.Time         `json:"rica_expires_at"`
	IdempotencyKey     string             `json:"idempotency_key"`
	State              string             `json:"state"`
	AttemptCount       int                `json:"attempt_count"`
	ServiceOrders      []serviceOrderJSON `json:"service_orders"`
	CreatedAt          time.Time          `json:"created_at"`
	UpdatedAt          time.Time          `json:"updated_at"`
}

type orderEventJSON struct {
	OrderEventID    int64     `json:"order_event_id"`
	CustomerOrderID string    `json:"customer_order_id"`
	FromState       *string   `json:"from_state"`
	ToState         string    `json:"to_state"`
	Reason          *string   `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

var customerOrderStates = map[string]bool{
	"acknowledged": true, "in_progress": true, "completed": true, "failed": true, "cancelled": true,
}

func (a *httpAPI) createCustomerOrder(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req customerOrderInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.TenantID = strings.TrimSpace(req.TenantID)
	req.AccountID = strings.TrimSpace(req.AccountID)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if !validInventoryUUID(req.TenantID) || req.AccountID == "" || req.IdempotencyKey == "" || len(req.Items) == 0 {
		writeErr(w, http.StatusBadRequest, "tenant_id, account_id, idempotency_key and at least one item required")
		return
	}
	seenResources := map[string]bool{}
	for i := range req.Items {
		item := &req.Items[i]
		item.Name = strings.TrimSpace(item.Name)
		if item.Name == "" || !validInventoryUUID(item.ServiceSpecificationID) ||
			(item.ProductOfferingID != "" && !validInventoryUUID(item.ProductOfferingID)) {
			writeErr(w, http.StatusBadRequest, "invalid order item at position "+strconv.Itoa(i))
			return
		}
		for _, resourceID := range item.ResourceIDs {
			if !validInventoryUUID(resourceID) || seenResources[resourceID] {
				writeErr(w, http.StatusBadRequest, "resource_ids must be unique UUIDs across the order")
				return
			}
			seenResources[resourceID] = true
		}
	}
	canonical, _ := json.Marshal(req)
	hash := sha256.Sum256(canonical)
	requestHash := hex.EncodeToString(hash[:])
	existingID, existingHash, err := a.orderIdempotencyMatch(r.Context(), req.TenantID, req.IdempotencyKey)
	if err == nil {
		if existingHash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeCustomerOrder(w, r, existingID, http.StatusOK)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "read order replay failed")
		return
	}
	for _, item := range req.Items {
		if !a.requireReference(w, r, serviceSpecKind, item.ServiceSpecificationID, true, "service specification") {
			return
		}
		if item.ProductOfferingID != "" && !a.requireReference(w, r, offeringKind, item.ProductOfferingID, true, "product offering") {
			return
		}
	}
	if !a.validateOrderAccount(w, r, req.TenantID, req.AccountID) {
		return
	}
	// A mobile activation is only accepted with an unexpired, verified RICA
	// record for the customer party. The snapshot is re-checked at
	// provisioning, so an order accepted here cannot activate after expiry.
	allResources := []string{}
	for _, item := range req.Items {
		allResources = append(allResources, item.ResourceIDs...)
	}
	mobile, err := a.requestedMobile(r.Context(), allResources)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read mobile resources failed")
		return
	}
	req.CustomerPartyID = strings.TrimSpace(req.CustomerPartyID)
	var ricaID string
	var ricaExpires *time.Time
	if mobile {
		if !validInventoryUUID(req.CustomerPartyID) {
			writeErr(w, http.StatusBadRequest, "customer_party_id is required for mobile orders")
			return
		}
		id, expires, ok := a.verifiedRICA(w, r, req.TenantID, req.CustomerPartyID)
		if !ok {
			return
		}
		ricaID, ricaExpires = id, &expires
	} else if req.CustomerPartyID != "" && !validInventoryUUID(req.CustomerPartyID) {
		writeErr(w, http.StatusBadRequest, "customer_party_id must be a UUID")
		return
	}

	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create order failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var orderID string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO customer_orders
		     (tenant_id, account_id, idempotency_key, request_hash,
		      customer_party_id, rica_verification_id, rica_expires_at)
		 VALUES ($1::uuid, $2, $3, $4, NULLIF($5, '')::uuid, NULLIF($6, '')::uuid, $7)
		 RETURNING customer_order_id::text`,
		req.TenantID, req.AccountID, req.IdempotencyKey, requestHash,
		req.CustomerPartyID, ricaID, ricaExpires).Scan(&orderID)
	if isOrderUniqueViolation(err) {
		_ = tx.Rollback(context.Background())
		existing, hash, findErr := a.orderIdempotencyMatch(r.Context(), req.TenantID, req.IdempotencyKey)
		if findErr != nil {
			writeErr(w, http.StatusInternalServerError, "read order replay failed")
			return
		}
		if hash != requestHash {
			writeErr(w, http.StatusConflict, "idempotency key already used with a different payload")
			return
		}
		a.writeCustomerOrder(w, r, existing, http.StatusOK)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create order failed")
		return
	}
	for position, item := range req.Items {
		var serviceID, serviceOrderID string
		var offering any
		if item.ProductOfferingID != "" {
			offering = item.ProductOfferingID
		}
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO services (service_specification_id, product_offering_id, tenant_id, account_id, name, state)
			 VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, 'pending') RETURNING service_id::text`,
			item.ServiceSpecificationID, offering, req.TenantID, req.AccountID, item.Name).Scan(&serviceID); err != nil {
			writeErr(w, http.StatusInternalServerError, "create order service failed")
			return
		}
		if err := tx.QueryRow(r.Context(),
			`INSERT INTO service_orders (customer_order_id, service_id, position, name)
			 VALUES ($1::uuid, $2::uuid, $3, $4) RETURNING service_order_id::text`,
			orderID, serviceID, position, item.Name).Scan(&serviceOrderID); err != nil {
			writeErr(w, http.StatusInternalServerError, "create service order failed")
			return
		}
		for _, resourceID := range item.ResourceIDs {
			if _, err := tx.Exec(r.Context(),
				`INSERT INTO service_order_resources (service_order_id, resource_id) VALUES ($1::uuid, $2::uuid)`,
				serviceOrderID, resourceID); err != nil {
				writeErr(w, http.StatusInternalServerError, "create order resource request failed")
				return
			}
		}
	}
	if err := insertOrderEvent(r.Context(), tx, orderID, nil, "acknowledged", nil); err != nil {
		writeErr(w, http.StatusInternalServerError, "record order event failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "create order failed")
		return
	}
	a.writeCustomerOrder(w, r, orderID, http.StatusCreated)
}

func isOrderUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (a *httpAPI) orderIdempotencyMatch(ctx context.Context, tenantID, key string) (string, string, error) {
	var id, hash string
	err := a.pool.QueryRow(ctx,
		`SELECT customer_order_id::text, request_hash FROM customer_orders
		 WHERE tenant_id = $1::uuid AND idempotency_key = $2`, tenantID, key).Scan(&id, &hash)
	return id, hash, err
}

// validateOrderAccount proves both references through identity: an account is
// returned only for its own tenant, and an existing account implies its tenant.
func (a *httpAPI) validateOrderAccount(w http.ResponseWriter, r *http.Request, tenantID, accountID string) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.identityBase+"/accounts?tenant_id="+tenantID, nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	resp, err := a.client.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	var accounts []struct {
		AccountID string `json:"account_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&accounts); err != nil {
		writeErr(w, http.StatusBadGateway, "identity unavailable")
		return false
	}
	for _, account := range accounts {
		if account.AccountID == accountID {
			return true
		}
	}
	writeErr(w, http.StatusBadRequest, "account_id does not belong to tenant_id")
	return false
}

func scanServiceOrder(row pgx.Row, extra ...any) (serviceOrderJSON, error) {
	var order serviceOrderJSON
	dest := []any{&order.ServiceOrderID, &order.CustomerOrderID, &order.ServiceID,
		&order.Position, &order.Name, &order.State, &order.AttemptCount, &order.LastError,
		&order.CreatedAt, &order.UpdatedAt}
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	return order, err
}

const serviceOrderColumns = `service_order_id::text, customer_order_id::text, service_id::text,
	position, name, state, attempt_count, last_error, created_at, updated_at`

func (a *httpAPI) loadServiceOrderResources(ctx context.Context, order *serviceOrderJSON) error {
	rows, err := a.pool.Query(ctx,
		`SELECT resource_id::text FROM service_order_resources WHERE service_order_id = $1::uuid ORDER BY resource_id`,
		order.ServiceOrderID)
	if err != nil {
		return err
	}
	defer rows.Close()
	order.ResourceIDs = []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		order.ResourceIDs = append(order.ResourceIDs, id)
	}
	return rows.Err()
}

func (a *httpAPI) loadServiceOrders(ctx context.Context, customerOrderID string) ([]serviceOrderJSON, error) {
	rows, err := a.pool.Query(ctx,
		`SELECT `+serviceOrderColumns+` FROM service_orders
		 WHERE customer_order_id = $1::uuid ORDER BY position`, customerOrderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []serviceOrderJSON{}
	for rows.Next() {
		order, err := scanServiceOrder(rows)
		if err != nil {
			return nil, err
		}
		if err := a.loadServiceOrderResources(ctx, &order); err != nil {
			return nil, err
		}
		out = append(out, order)
	}
	return out, rows.Err()
}

func (a *httpAPI) customerOrderByID(ctx context.Context, id string) (customerOrderJSON, error) {
	var order customerOrderJSON
	err := a.pool.QueryRow(ctx,
		`SELECT customer_order_id::text, tenant_id::text, account_id, idempotency_key,
		        state, attempt_count, created_at, updated_at, customer_party_id::text,
		        rica_verification_id::text, rica_expires_at
		 FROM customer_orders WHERE customer_order_id = $1::uuid`, id).
		Scan(&order.CustomerOrderID, &order.TenantID, &order.AccountID, &order.IdempotencyKey,
			&order.State, &order.AttemptCount, &order.CreatedAt, &order.UpdatedAt,
			&order.CustomerPartyID, &order.RICAVerificationID, &order.RICAExpiresAt)
	if err != nil {
		return order, err
	}
	order.ServiceOrders, err = a.loadServiceOrders(ctx, id)
	return order, err
}

func (a *httpAPI) writeCustomerOrder(w http.ResponseWriter, r *http.Request, id string, status int) {
	order, err := a.customerOrderByID(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "customer order not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read customer order failed")
		return
	}
	writeJSON(w, status, order)
}

func (a *httpAPI) listCustomerOrders(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	clauses := []string{}
	args := []any{}
	for _, filter := range []struct {
		name, column string
		uuid         bool
	}{
		{"tenant_id", "tenant_id", true}, {"account_id", "account_id", false}, {"state", "state", false},
	} {
		value := r.URL.Query().Get(filter.name)
		if value == "" {
			continue
		}
		if filter.name == "state" && !customerOrderStates[value] || filter.uuid && !validInventoryUUID(value) {
			writeErr(w, http.StatusBadRequest, "invalid "+filter.name)
			return
		}
		args = append(args, value)
		clauses = append(clauses, filter.column+" = $"+strconv.Itoa(len(args)))
	}
	query := `SELECT customer_order_id::text FROM customer_orders`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at, customer_order_id`
	rows, err := a.pool.Query(r.Context(), query, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list customer orders failed")
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, "list customer orders failed")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []customerOrderJSON{}
	for _, id := range ids {
		order, err := a.customerOrderByID(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read customer order failed")
			return
		}
		out = append(out, order)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *httpAPI) getCustomerOrder(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	if !validInventoryUUID(r.PathValue("id")) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	a.writeCustomerOrder(w, r, r.PathValue("id"), http.StatusOK)
}

func (a *httpAPI) getServiceOrder(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	id := r.PathValue("id")
	if !validInventoryUUID(id) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	order, err := scanServiceOrder(a.pool.QueryRow(r.Context(),
		`SELECT `+serviceOrderColumns+` FROM service_orders WHERE service_order_id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "service order not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read service order failed")
		return
	}
	if err := a.loadServiceOrderResources(r.Context(), &order); err != nil {
		writeErr(w, http.StatusInternalServerError, "read service order resources failed")
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func insertOrderEvent(ctx context.Context, tx pgx.Tx, orderID string, from any, to string, reason any) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO order_events (customer_order_id, from_state, to_state, reason)
		 VALUES ($1::uuid, $2, $3, $4)`, orderID, from, to, reason)
	return err
}

func updateCustomerOrderState(ctx context.Context, tx pgx.Tx, orderID, from, to string, reason any) error {
	if _, err := tx.Exec(ctx,
		`UPDATE customer_orders SET state = $2, updated_at = now() WHERE customer_order_id = $1::uuid`, orderID, to); err != nil {
		return err
	}
	return insertOrderEvent(ctx, tx, orderID, from, to, reason)
}

// startCustomerOrderProvisioning moves an order into in_progress and counts
// the attempt on the order, so the worker's retry cap covers every start,
// whether it came from the on-demand route or the worker itself.
func startCustomerOrderProvisioning(ctx context.Context, tx pgx.Tx, orderID, from string) error {
	if _, err := tx.Exec(ctx,
		`UPDATE customer_orders SET state = 'in_progress', attempt_count = attempt_count + 1, updated_at = now()
		 WHERE customer_order_id = $1::uuid`, orderID); err != nil {
		return err
	}
	return insertOrderEvent(ctx, tx, orderID, from, "in_progress", nil)
}

type orderErrorWriter func(http.ResponseWriter, int, string)
type orderResponseWriter func(http.ResponseWriter, *http.Request, string, int)

func (a *httpAPI) provisionCustomerOrder(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	a.provisionOrder(w, r, writeErr, a.writeCustomerOrder)
}

// provisionOrderState provisions one customer order and reports the HTTP
// status a facade would return plus the failure reason. The on-demand route
// and the background worker share it, so both follow one behaviour.
func (a *httpAPI) provisionOrderState(ctx context.Context, orderID string) (int, string) {
	if !validInventoryUUID(orderID) {
		return http.StatusBadRequest, "invalid id"
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return http.StatusInternalServerError, "provision order failed"
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var state string
	if err := tx.QueryRow(ctx,
		`SELECT state FROM customer_orders WHERE customer_order_id = $1::uuid FOR UPDATE`, orderID).Scan(&state); errors.Is(err, pgx.ErrNoRows) {
		return http.StatusNotFound, "customer order not found"
	} else if err != nil {
		return http.StatusInternalServerError, "provision order failed"
	}
	if state == "completed" {
		_ = tx.Rollback(context.Background())
		return http.StatusOK, ""
	}
	if state != "acknowledged" && state != "failed" {
		return http.StatusConflict, "order cannot be provisioned from " + state
	}
	failure := ""
	if err := startCustomerOrderProvisioning(ctx, tx, orderID, state); err != nil {
		failure = "start provisioning failed"
	}
	if failure == "" {
		if _, err := tx.Exec(ctx,
			`UPDATE service_orders SET state = 'provisioning', attempt_count = attempt_count + 1,
			 last_error = NULL, updated_at = now() WHERE customer_order_id = $1::uuid`, orderID); err != nil {
			failure = "start service orders failed"
		}
	}
	rows, err := tx.Query(ctx,
		`SELECT service_order_id::text, service_id::text FROM service_orders
		 WHERE customer_order_id = $1::uuid ORDER BY position`, orderID)
	if err != nil && failure == "" {
		failure = "read service orders failed"
	}
	if failure == "" {
		type serviceOrderRef struct{ serviceOrderID, serviceID string }
		var orders []serviceOrderRef
		for rows.Next() {
			var ref serviceOrderRef
			if err := rows.Scan(&ref.serviceOrderID, &ref.serviceID); err != nil {
				failure = "read service order failed"
				break
			}
			orders = append(orders, ref)
		}
		rows.Close()
		for _, ref := range orders {
			if failure != "" {
				break
			}
			if err := provisionOneService(ctx, tx, ref.serviceOrderID, ref.serviceID, a.mno); err != nil {
				failure = err.Error()
			}
		}
	}
	if failure == "" {
		if err := updateCustomerOrderState(ctx, tx, orderID, "in_progress", "completed", nil); err != nil {
			failure = "complete order failed"
		}
	}
	if failure != "" {
		_ = tx.Rollback(context.Background())
		if err := a.markOrderFailed(ctx, orderID, state, failure); err != nil {
			return http.StatusInternalServerError, "record order failure failed"
		}
		return http.StatusConflict, failure
	}
	if err := tx.Commit(ctx); err != nil {
		return http.StatusInternalServerError, "provision order failed"
	}
	return http.StatusOK, ""
}

func (a *httpAPI) provisionOrder(w http.ResponseWriter, r *http.Request, writeError orderErrorWriter, writeOrder orderResponseWriter) {
	orderID := r.PathValue("id")
	code, message := a.provisionOrderState(r.Context(), orderID)
	if code != http.StatusOK {
		writeError(w, code, message)
		return
	}
	writeOrder(w, r, orderID, http.StatusOK)
}

func provisionOneService(ctx context.Context, tx pgx.Tx, serviceOrderID, serviceID string, mno mnoDispatcher) error {
	var serviceState string
	if err := tx.QueryRow(ctx,
		`SELECT state FROM services WHERE service_id = $1::uuid FOR UPDATE`, serviceID).Scan(&serviceState); err != nil {
		return fmt.Errorf("read service: %w", err)
	}
	if serviceState != "pending" {
		return fmt.Errorf("service %s is %s, not pending", serviceID, serviceState)
	}
	// The RICA gate re-checks the snapshot taken at order acceptance: an
	// order whose verification expired before provisioning cannot activate
	// mobile resources.
	var mobileRequested bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM service_order_resources sor
		   JOIN mobile_resources mr ON mr.resource_id = sor.resource_id
		   WHERE sor.service_order_id = $1::uuid)`, serviceOrderID).Scan(&mobileRequested); err != nil {
		return fmt.Errorf("read mobile resources: %w", err)
	}
	if mobileRequested {
		var ricaID *string
		var ricaExpires *time.Time
		if err := tx.QueryRow(ctx,
			`SELECT co.rica_verification_id::text, co.rica_expires_at
			 FROM service_orders so JOIN customer_orders co ON co.customer_order_id = so.customer_order_id
			 WHERE so.service_order_id = $1::uuid`, serviceOrderID).Scan(&ricaID, &ricaExpires); err != nil {
			return fmt.Errorf("read rica snapshot: %w", err)
		}
		if ricaID == nil || ricaExpires == nil || !ricaExpires.After(time.Now()) {
			return fmt.Errorf("rica_unverified")
		}
	}
	var specActive bool
	if err := tx.QueryRow(ctx,
		`SELECT ss.state = 'active' AND (s.product_offering_id IS NULL OR po.state = 'active')
		 FROM services s JOIN service_specifications ss ON ss.service_specification_id = s.service_specification_id
		 LEFT JOIN product_offerings po ON po.product_offering_id = s.product_offering_id
		 WHERE s.service_id = $1::uuid`, serviceID).Scan(&specActive); err != nil || !specActive {
		return fmt.Errorf("service specification or offering is not active")
	}
	rows, err := tx.Query(ctx,
		`SELECT resource_id::text FROM service_order_resources WHERE service_order_id = $1::uuid ORDER BY resource_id`,
		serviceOrderID)
	if err != nil {
		return fmt.Errorf("read requested resources: %w", err)
	}
	resourceIDs := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("read requested resource: %w", err)
		}
		resourceIDs = append(resourceIDs, id)
	}
	rows.Close()
	for _, resourceID := range resourceIDs {
		var resourceState string
		if err := tx.QueryRow(ctx,
			`SELECT state FROM resources WHERE resource_id = $1::uuid FOR UPDATE`, resourceID).Scan(&resourceState); errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("resource %s not found", resourceID)
		} else if err != nil {
			return fmt.Errorf("read resource: %w", err)
		}
		var linked bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM service_resources WHERE service_id = $1::uuid AND resource_id = $2::uuid)`,
			serviceID, resourceID).Scan(&linked); err != nil {
			return fmt.Errorf("read resource link: %w", err)
		}
		switch {
		case resourceState == "available":
			if _, err := tx.Exec(ctx, `UPDATE resources SET state = 'reserved' WHERE resource_id = $1::uuid`, resourceID); err != nil {
				return fmt.Errorf("reserve resource: %w", err)
			}
			resourceState = "reserved"
		case resourceState == "reserved" && linked:
			// A previous attempt may have reserved this resource for this service.
		case resourceState == "active" && linked:
			continue
		default:
			return fmt.Errorf("resource %s is unavailable (%s)", resourceID, resourceState)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO service_resources (service_id, resource_id, relationship_role)
			 VALUES ($1::uuid, $2::uuid, 'primary') ON CONFLICT DO NOTHING`, serviceID, resourceID); err != nil {
			return fmt.Errorf("link resource: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE resources SET state = 'active' WHERE resource_id = $1::uuid`, resourceID); err != nil {
			return fmt.Errorf("activate resource: %w", err)
		}
	}
	activations, err := activateMobileResources(ctx, tx, serviceOrderID, serviceID)
	if err != nil {
		return err
	}
	// Enqueue the host-MNO activations in the provisioning transaction: a
	// gateway failure rolls the order back (retryable), and the stable key
	// makes the retry a no-op at the carrier.
	for _, act := range activations {
		if err := dispatchMobile(ctx, mno, "activate_subscriber", "activate:"+serviceID+":"+act.ResourceID, act); err != nil {
			return fmt.Errorf("mno activation: %w", err)
		}
	}
	// FTTx services are provisioned through the FNO gateway with the same
	// in-transaction, fail-closed semantics as the MNO activation above.
	var fttxType, fnoCode string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(fttx_type, ''), COALESCE(fno_code, '') FROM services WHERE service_id = $1::uuid`,
		serviceID).Scan(&fttxType, &fnoCode); err != nil {
		return fmt.Errorf("read fttx service: %w", err)
	}
	if fttxType != "" && fnoCode != "" {
		payload, _ := json.Marshal(map[string]string{"service_id": serviceID, "fttx_type": fttxType})
		if err := dispatchFNO(ctx, mno, "provision_service", "provision:"+serviceID,
			fnoCode, serviceID, string(payload)); err != nil {
			return fmt.Errorf("fno provisioning: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE services SET state = 'active' WHERE service_id = $1::uuid`, serviceID); err != nil {
		return fmt.Errorf("activate service: %w", err)
	}
	// One product inventory record realizes each provisioned service. The
	// service id is unique, so a retried provisioning is a no-op.
	if _, err := tx.Exec(ctx,
		`INSERT INTO product_inventory
		     (tenant_id, account_id, name, product_specification_id, product_offering_id,
		      service_id, customer_order_id, state, effective_from)
		 SELECT s.tenant_id, s.account_id, s.name, po.product_specification_id,
		        s.product_offering_id, s.service_id, so.customer_order_id, 'active', now()
		 FROM services s
		 LEFT JOIN product_offerings po ON po.product_offering_id = s.product_offering_id
		 JOIN service_orders so ON so.service_order_id = $2::uuid
		 WHERE s.service_id = $1::uuid
		 ON CONFLICT (service_id) DO NOTHING`, serviceID, serviceOrderID); err != nil {
		return fmt.Errorf("create product inventory: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE service_orders SET state = 'completed', updated_at = now() WHERE service_order_id = $1::uuid`, serviceOrderID); err != nil {
		return fmt.Errorf("complete service order: %w", err)
	}
	return nil
}

func (a *httpAPI) markOrderFailed(ctx context.Context, orderID, fromState, reason string) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := updateCustomerOrderState(ctx, tx, orderID, fromState, "in_progress", nil); err != nil {
		return err
	}
	// The failed attempt's start increment was rolled back with the
	// provisioning transaction, so count it here.
	if _, err := tx.Exec(ctx,
		`UPDATE customer_orders SET attempt_count = attempt_count + 1, updated_at = now()
		 WHERE customer_order_id = $1::uuid`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE service_orders SET state = 'failed', attempt_count = attempt_count + 1,
		 last_error = $2, updated_at = now() WHERE customer_order_id = $1::uuid`, orderID, reason); err != nil {
		return err
	}
	if err := updateCustomerOrderState(ctx, tx, orderID, "in_progress", "failed", reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (a *httpAPI) cancelCustomerOrder(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	a.cancelOrder(w, r, writeErr, a.writeCustomerOrder)
}

func (a *httpAPI) cancelOrder(w http.ResponseWriter, r *http.Request, writeError orderErrorWriter, writeOrder orderResponseWriter) {
	writeErr := writeError
	orderID := r.PathValue("id")
	if !validInventoryUUID(orderID) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "cancel order failed")
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var state string
	if err := tx.QueryRow(r.Context(),
		`SELECT state FROM customer_orders WHERE customer_order_id = $1::uuid FOR UPDATE`, orderID).Scan(&state); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "customer order not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "cancel order failed")
		return
	}
	if state != "acknowledged" && state != "failed" {
		writeErr(w, http.StatusConflict, "order cannot be cancelled from "+state)
		return
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE services SET state = 'terminated', effective_to = now()
		 WHERE service_id IN (SELECT service_id FROM service_orders WHERE customer_order_id = $1::uuid)`, orderID); err != nil {
		writeErr(w, http.StatusInternalServerError, "terminate order services failed")
		return
	}
	if _, err := tx.Exec(r.Context(),
		`UPDATE service_orders SET state = 'cancelled', updated_at = now() WHERE customer_order_id = $1::uuid`, orderID); err != nil {
		writeErr(w, http.StatusInternalServerError, "cancel service orders failed")
		return
	}
	if err := updateCustomerOrderState(r.Context(), tx, orderID, state, "cancelled", nil); err != nil {
		writeErr(w, http.StatusInternalServerError, "cancel order failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "cancel order failed")
		return
	}
	writeOrder(w, r, orderID, http.StatusOK)
}

func (a *httpAPI) listOrderEvents(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	orderID := r.PathValue("id")
	if !validInventoryUUID(orderID) {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var exists bool
	if err := a.pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM customer_orders WHERE customer_order_id = $1::uuid)`, orderID).Scan(&exists); err != nil {
		writeErr(w, http.StatusInternalServerError, "read customer order failed")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "customer order not found")
		return
	}
	rows, err := a.pool.Query(r.Context(),
		`SELECT order_event_id, customer_order_id::text, from_state, to_state, reason, created_at
		 FROM order_events WHERE customer_order_id = $1::uuid ORDER BY order_event_id`, orderID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list order events failed")
		return
	}
	defer rows.Close()
	out := []orderEventJSON{}
	for rows.Next() {
		var event orderEventJSON
		if err := rows.Scan(&event.OrderEventID, &event.CustomerOrderID, &event.FromState,
			&event.ToState, &event.Reason, &event.CreatedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, "list order events failed")
			return
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "list order events failed")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
