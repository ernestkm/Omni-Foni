package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "omnifoni/billing/gen/billingpb"
)

// The HTTP facade exists for the operator console: invoices, the period
// ledger and the wholesale settlements are admin-only, with the bearer
// validated against identity GET /me. The gRPC API stays the machine surface.

type identityMe struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

type httpAPI struct {
	server       *billingServer
	fttx         fttxBillableSource
	identityBase string
	client       *http.Client
}

// HTTPOption configures optional facade dependencies. Without them the
// matching routes answer 503 instead of pretending to work.
type HTTPOption func(*httpAPI)

func WithFTTXBillables(src fttxBillableSource) HTTPOption {
	return func(a *httpAPI) { a.fttx = src }
}

func NewHTTPHandler(pool *pgxpool.Pool, identityBase string, opts ...HTTPOption) http.Handler {
	a := &httpAPI{
		server:       &billingServer{pool: pool},
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
	}
	for _, opt := range opts {
		opt(a)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /invoices", a.getInvoicesByAccounts)
	mux.HandleFunc("GET /invoices/{account_id}", a.getInvoice)
	mux.HandleFunc("GET /period-ledger", a.getPeriodLedger)
	mux.HandleFunc("GET /accounts", a.listAccountsForPeriod)
	mux.HandleFunc("POST /wholesale-settlements", a.generateWholesaleSettlement)
	mux.HandleFunc("GET /wholesale-settlements/{id}", a.getWholesaleSettlement)
	mux.HandleFunc("GET /wholesale-totals", a.listWholesaleTotals)
	mux.HandleFunc("POST /mno-invoices", a.putMNOWholesaleInvoice)
	mux.HandleFunc("GET /mno-invoices", a.listMNOWholesaleInvoices)
	mux.HandleFunc("POST /fno-invoices", a.putFNOInvoice)
	mux.HandleFunc("GET /fno-invoices", a.listFNOInvoices)
	mux.HandleFunc("GET /fno-reconciliation", a.fnoReconciliation)
	mux.HandleFunc("POST /fttx-rentals/run", a.runFTTXRentals)
	return mux
}

func (a *httpAPI) authorize(w http.ResponseWriter, r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) || strings.TrimSpace(strings.TrimPrefix(h, prefix)) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.identityBase+"/me", nil)
	if err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return false
	}
	req.Header.Set("Authorization", h)
	resp, err := a.client.Do(req)
	if err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return false
	}
	var me identityMe
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		http.Error(w, "identity unavailable", http.StatusBadGateway)
		return false
	}
	if me.Role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

func writeJSONPB(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writePB(w http.ResponseWriter, code int, msg proto.Message) {
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		http.Error(w, "encode failed", http.StatusInternalServerError)
		return
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		http.Error(w, "encode failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(protoNumbers(msg.ProtoReflect(), v))
}

// protoNumbers rewrites the 64-bit integer fields protojson renders as JSON
// strings back into JSON numbers, so the facade matches the OpenAPI contract
// (and the console's generated types) instead of the proto JSON mapping.
func protoNumbers(m protoreflect.Message, v any) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	fields := m.Descriptor().Fields()
	for key, val := range obj {
		fd := fields.ByName(protoreflect.Name(key))
		if fd == nil {
			continue
		}
		switch {
		case fd.IsList():
			if fd.Kind() != protoreflect.MessageKind {
				continue
			}
			items := m.Get(fd).List()
			list, _ := val.([]any)
			for i := 0; i < len(list) && i < items.Len(); i++ {
				list[i] = protoNumbers(items.Get(i).Message(), list[i])
			}
		case fd.Kind() == protoreflect.MessageKind:
			obj[key] = protoNumbers(m.Get(fd).Message(), val)
		case is64BitKind(fd.Kind()):
			if s, ok := val.(string); ok {
				obj[key] = json.Number(s)
			}
		}
	}
	return obj
}

func is64BitKind(k protoreflect.Kind) bool {
	switch k {
	case protoreflect.Int64Kind, protoreflect.Uint64Kind, protoreflect.Sint64Kind,
		protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind:
		return true
	}
	return false
}

// writeGRPCErr maps the service's gRPC status onto the facade's HTTP status.
func writeGRPCErr(w http.ResponseWriter, err error) {
	st, ok := status.FromError(err)
	if !ok {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	switch st.Code() {
	case codes.InvalidArgument:
		http.Error(w, st.Message(), http.StatusBadRequest)
	case codes.Unauthenticated:
		http.Error(w, st.Message(), http.StatusUnauthorized)
	case codes.PermissionDenied:
		http.Error(w, st.Message(), http.StatusForbidden)
	case codes.NotFound:
		http.Error(w, st.Message(), http.StatusNotFound)
	case codes.AlreadyExists, codes.Aborted, codes.FailedPrecondition:
		http.Error(w, st.Message(), http.StatusConflict)
	default:
		http.Error(w, st.Message(), http.StatusInternalServerError)
	}
}

func (a *httpAPI) getInvoice(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.GetInvoice(r.Context(), &pb.GetInvoiceRequest{
		AccountId: r.PathValue("account_id"), Period: r.URL.Query().Get("period")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) getInvoicesByAccounts(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	q := r.URL.Query()
	var accounts []string
	for _, id := range strings.Split(q.Get("account_ids"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			accounts = append(accounts, id)
		}
	}
	resp, err := a.server.GetInvoicesByAccounts(r.Context(), &pb.GetInvoicesByAccountsRequest{
		AccountIds: accounts, Period: q.Get("period")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) getPeriodLedger(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.GetPeriodLedger(r.Context(), &pb.GetPeriodLedgerRequest{
		Period: r.URL.Query().Get("period")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) listAccountsForPeriod(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.ListAccountsForPeriod(r.Context(), &pb.ListAccountsForPeriodRequest{
		Period: r.URL.Query().Get("period")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) generateWholesaleSettlement(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		MvnaTenantID  string   `json:"mvna_tenant_id"`
		MvnoTenantID  string   `json:"mvno_tenant_id"`
		MnoCode       string   `json:"mno_code"`
		Period        string   `json:"period"`
		AccountIDs    []string `json:"account_ids"`
		WholesaleRate string   `json:"wholesale_rate"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	resp, err := a.server.GenerateWholesaleSettlement(r.Context(), &pb.GenerateWholesaleSettlementRequest{
		MvnaTenantId: req.MvnaTenantID, MvnoTenantId: req.MvnoTenantID, MnoCode: req.MnoCode,
		Period: req.Period, AccountIds: req.AccountIDs, WholesaleRate: req.WholesaleRate})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusCreated, resp)
}

func (a *httpAPI) getWholesaleSettlement(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.GetWholesaleSettlement(r.Context(), &pb.GetWholesaleSettlementRequest{
		SettlementId: r.PathValue("id")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) listWholesaleTotals(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.ListWholesaleTotals(r.Context(), &pb.ListWholesaleTotalsRequest{
		Period: r.URL.Query().Get("period")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) putMNOWholesaleInvoice(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		MnoCode     string `json:"mno_code"`
		Period      string `json:"period"`
		AmountMinor int64  `json:"amount_minor"`
		Source      string `json:"source"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	resp, err := a.server.PutMNOWholesaleInvoice(r.Context(), &pb.PutMNOWholesaleInvoiceRequest{
		MnoCode: req.MnoCode, Period: req.Period, AmountMinor: req.AmountMinor, Source: req.Source})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) listMNOWholesaleInvoices(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.ListMNOWholesaleInvoices(r.Context(), &pb.ListMNOWholesaleInvoicesRequest{
		Period: r.URL.Query().Get("period")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}
