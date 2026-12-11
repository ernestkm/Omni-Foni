package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
	pb "omnifoni/charging/gen/chargingpb"
)

// The HTTP facade exists for the operator console: allowance buckets and
// out-of-bundle caps are admin-only, with the bearer validated against
// identity GET /me. The gRPC API stays the machine surface.

type identityMe struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

type httpAPI struct {
	server       *Server
	identityBase string
	client       *http.Client
}

func NewHTTPHandler(pool *pgxpool.Pool, cat cataloguepb.CatalogueClient, identityBase string) http.Handler {
	a := &httpAPI{
		server:       NewServer(pool, cat),
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /allowances", a.listAllowances)
	mux.HandleFunc("POST /allowances", a.grantAllowance)
	mux.HandleFunc("POST /oob-cap", a.setOOBSpendCap)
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

func (a *httpAPI) listAllowances(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	q := r.URL.Query()
	resp, err := a.server.ListAllowances(r.Context(), &pb.ListAllowancesRequest{
		AccountId: q.Get("account_id"), Msisdn: q.Get("msisdn"), BucketType: q.Get("bucket_type")})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) grantAllowance(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		AccountID        string `json:"account_id"`
		Msisdn           string `json:"msisdn"`
		BucketType       string `json:"bucket_type"`
		Priority         int32  `json:"priority"`
		GrantedUnits     int64  `json:"granted_units"`
		ExpiresAtMs      int64  `json:"expires_at_ms"`
		RolloverPolicy   string `json:"rollover_policy"`
		RolloverCapUnits int64  `json:"rollover_cap_units"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	resp, err := a.server.GrantAllowance(r.Context(), &pb.GrantAllowanceRequest{
		AccountId: req.AccountID, Msisdn: req.Msisdn, BucketType: req.BucketType,
		Priority: req.Priority, GrantedUnits: req.GrantedUnits, ExpiresAtMs: req.ExpiresAtMs,
		RolloverPolicy: req.RolloverPolicy, RolloverCapUnits: req.RolloverCapUnits})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writePB(w, http.StatusCreated, resp)
}

func (a *httpAPI) setOOBSpendCap(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		AccountID string `json:"account_id"`
		Msisdn    string `json:"msisdn"`
		CapMinor  int64  `json:"cap_minor"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	resp, err := a.server.SetOOBSpendCap(r.Context(), &pb.SetOOBSpendCapRequest{
		AccountId: req.AccountID, Msisdn: req.Msisdn, CapMinor: req.CapMinor})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writePB(w, http.StatusOK, resp)
}
