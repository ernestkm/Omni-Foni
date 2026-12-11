package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "omnifoni/mnogateway/gen/mnogatewaypb"
)

// The HTTP facade exists for the operator console: adapter health and the
// durable operation inbox are admin-only, with the bearer validated against
// identity GET /me. The gRPC API stays the machine surface, including the
// carrier callback and usage-feed ingress.

type identityMe struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID string `json:"tenant_id"`
}

type httpAPI struct {
	server       *gatewayServer
	fno          *fnoRegistry
	breakers     *breakerSet
	identityBase string
	client       *http.Client
}

func NewHTTPHandler(pool *pgxpool.Pool, registry *adapterRegistry, fno *fnoRegistry, breakers *breakerSet, identityBase string) http.Handler {
	a := &httpAPI{
		server:       &gatewayServer{pool: pool, registry: registry, fno: fno, breakers: breakers},
		fno:          fno,
		breakers:     breakers,
		identityBase: strings.TrimRight(identityBase, "/"),
		client:       &http.Client{Timeout: 5 * time.Second},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /operations", a.listOperations)
	mux.HandleFunc("POST /operations", a.submitOperation)
	mux.HandleFunc("GET /operations/{id}", a.getOperation)
	mux.HandleFunc("GET /adapters", a.listAdapters)
	mux.HandleFunc("POST /fno-operations", a.submitFNOOperation)
	mux.HandleFunc("GET /fno-operations", a.listFNOOperations)
	mux.HandleFunc("GET /fno-operations/{id}", a.getFNOOperation)
	mux.HandleFunc("GET /fno-adapters", a.listFNOAdapters)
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

func (a *httpAPI) listOperations(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	q := r.URL.Query()
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			http.Error(w, "limit must be a non-negative integer", http.StatusBadRequest)
			return
		}
		limit = n
	}
	resp, err := a.server.ListOperations(r.Context(), &pb.ListOperationsRequest{
		MnoCode: q.Get("mno_code"), State: q.Get("state"), Limit: int32(limit), Cursor: q.Get("cursor")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}

func (a *httpAPI) getOperation(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	op, err := a.server.GetOperation(r.Context(), &pb.GetOperationRequest{RequestId: r.PathValue("id")})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, op)
}

func (a *httpAPI) submitOperation(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	var req struct {
		MnoCode        string `json:"mno_code"`
		Operation      string `json:"operation"`
		IdempotencyKey string `json:"idempotency_key"`
		SubjectID      string `json:"subject_id"`
		PayloadJSON    string `json:"payload_json"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	resp, err := a.server.SubmitOperation(r.Context(), &pb.SubmitOperationRequest{
		MnoCode: req.MnoCode, Operation: req.Operation, IdempotencyKey: req.IdempotencyKey,
		SubjectId: req.SubjectID, PayloadJson: req.PayloadJSON})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusCreated, resp)
}

func (a *httpAPI) listAdapters(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}
	resp, err := a.server.ListAdapters(r.Context(), &pb.ListAdaptersRequest{})
	if err != nil {
		writeGRPCErr(w, err)
		return
	}
	writePB(w, http.StatusOK, resp)
}
