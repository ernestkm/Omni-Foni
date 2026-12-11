package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"omnifoni/observability"
)

type entry struct {
	switchingID   string
	hEntry        string
	hID           string
	answered      bool
	answerUnknown bool
	stop          *stopOutcome
	stopFailed    bool
	stopRetrying  bool
}

// store maps a Kamailio Call-ID to the live switching call it started.
type store struct {
	mu sync.Mutex
	m  map[string]entry
}

func newStore() *store { return &store{m: map[string]entry{}} }

func (s *store) get(id string) (entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	return e, ok
}

func (s *store) put(id string, e entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = e
}

func (s *store) take(id string) (entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	delete(s.m, id)
	return e, ok
}

func (s *store) markStopFailed(id, switchingID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.m[id]; ok && e.switchingID == switchingID {
		e.stopFailed = true
		e.stopRetrying = false
		s.m[id] = e
	}
}

func (s *store) markAnswered(id, switchingID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.m[id]; ok && e.switchingID == switchingID {
		e.answered = true
		e.answerUnknown = false
		s.m[id] = e
	}
}

func (s *store) markAnswerUnknown(id, switchingID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.m[id]; ok && e.switchingID == switchingID {
		e.answerUnknown = true
		s.m[id] = e
	}
}

// beginStop records the first requested stop outcome and reports whether this
// caller should attempt it. Later callbacks and reaper retries reuse it.
func (s *store) beginStop(id, switchingID string, out stopOutcome) (stopOutcome, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok || e.switchingID != switchingID {
		return out, false
	}
	if e.stop != nil {
		return *e.stop, false
	}
	first := out
	e.stop = &first
	s.m[id] = e
	return first, true
}

func (s *store) claimPendingStop(id, switchingID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok || !e.stopFailed || e.stopRetrying || e.switchingID != switchingID {
		return false
	}
	e.stopRetrying = true
	s.m[id] = e
	return true
}

func (s *store) releasePendingStop(id, switchingID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok || !e.stopFailed || !e.stopRetrying || e.switchingID != switchingID {
		return
	}
	e.stopRetrying = false
	s.m[id] = e
}

func (s *store) takePendingStop(id, switchingID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok || !e.stopFailed || e.switchingID != switchingID {
		return false
	}
	delete(s.m, id)
	return true
}

func (s *store) all() map[string]entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]entry, len(s.m))
	for k, v := range s.m {
		out[k] = v
	}
	return out
}

type callLock struct {
	token chan struct{}
	refs  int
}

type callLocks struct {
	mu    sync.Mutex
	locks map[string]*callLock
}

func newCallLocks() *callLocks { return &callLocks{locks: map[string]*callLock{}} }

func (l *callLocks) hold(id string) func() {
	l.mu.Lock()
	c, ok := l.locks[id]
	if !ok {
		c = &callLock{token: make(chan struct{}, 1)}
		l.locks[id] = c
	}
	c.refs++
	l.mu.Unlock()

	c.token <- struct{}{}
	return func() {
		<-c.token
		l.mu.Lock()
		c.refs--
		if c.refs == 0 && l.locks[id] == c {
			delete(l.locks, id)
		}
		l.mu.Unlock()
	}
}

const (
	decisionTTL  = 64 * time.Second
	maxDecisions = 4096
)

type decision struct {
	status int
	body   string
}

type cachedDecision struct {
	decision  decision
	createdAt time.Time
	expiresAt time.Time
}

type decisionCache struct {
	mu    sync.Mutex
	items map[string]cachedDecision
}

func newDecisionCache() *decisionCache {
	return &decisionCache{items: map[string]cachedDecision{}}
}

func (c *decisionCache) get(id string) (decision, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.items[id]
	if !ok || time.Now().After(item.expiresAt) {
		delete(c.items, id)
		return decision{}, false
	}
	return item.decision, true
}

func (c *decisionCache) put(id string, d decision) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if _, exists := c.items[id]; !exists && len(c.items) >= maxDecisions {
		c.evictLocked(now)
	}
	c.items[id] = cachedDecision{decision: d, createdAt: now, expiresAt: now.Add(decisionTTL)}
}

func (c *decisionCache) delete(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.items, id)
}

func (c *decisionCache) evictLocked(now time.Time) {
	for id, item := range c.items {
		if now.After(item.expiresAt) {
			delete(c.items, id)
		}
	}
	for len(c.items) >= maxDecisions {
		var oldestID string
		var oldestAt time.Time
		found := false
		for id, item := range c.items {
			if !found || item.createdAt.Before(oldestAt) {
				oldestID, oldestAt, found = id, item.createdAt, true
			}
		}
		if !found {
			return
		}
		delete(c.items, oldestID)
	}
}

type sipedgeServer struct {
	accounts   map[string]string
	facade     facade
	store      *store
	decisions  *decisionCache
	cacheOnce  sync.Once
	cancels    *decisionCache
	cancelOnce sync.Once
	locks      *callLocks
	locksOnce  sync.Once
}

func (s *sipedgeServer) cache() *decisionCache {
	s.cacheOnce.Do(func() {
		if s.decisions == nil {
			s.decisions = newDecisionCache()
		}
	})
	return s.decisions
}

func (s *sipedgeServer) cancelCache() *decisionCache {
	s.cancelOnce.Do(func() {
		if s.cancels == nil {
			s.cancels = newDecisionCache()
		}
	})
	return s.cancels
}

func (s *sipedgeServer) keyedLocks() *callLocks {
	s.locksOnce.Do(func() {
		if s.locks == nil {
			s.locks = newCallLocks()
		}
	})
	return s.locks
}

func (s *sipedgeServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /invite", s)
	mux.Handle("POST /bye", s)
	mux.Handle("POST /answer", s)
	mux.Handle("POST /failure", s)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	return observability.Middleware(mux)
}

func writeDecision(w http.ResponseWriter, d decision) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(d.status)
	_, _ = io.WriteString(w, d.body)
}

func (s *sipedgeServer) reply(ci string, w http.ResponseWriter, d decision) {
	s.cache().put(ci, d)
	writeDecision(w, d)
}

func (s *sipedgeServer) deny(ci string, w http.ResponseWriter, span trace.Span, reason string) {
	token := safeReason(reason)
	d := decision{status: sipCode(reason), body: token}
	span.SetAttributes(attribute.String("decision", token))
	s.reply(ci, w, d)
}

func (s *sipedgeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/invite":
		s.invite(w, r)
	case "/bye":
		s.bye(w, r)
	case "/answer":
		s.answer(w, r)
	case "/failure":
		s.failure(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *sipedgeServer) invite(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	parts := strings.Split(strings.TrimSpace(string(body)), "|")
	if len(parts) != 7 && len(parts) != 8 {
		http.Error(w, "bad invite body", http.StatusBadRequest)
		return
	}
	ci, srcIP, from, _, ruri, hEntry, hID := parts[0], parts[1], parts[2], parts[3], parts[4], parts[5], parts[6]
	// The eighth field is the account of an authenticated, registered
	// subscriber; it wins over the trunk source-IP mapping.
	registeredAccount := ""
	if len(parts) == 8 {
		registeredAccount = parts[7]
	}
	ctx, span := otel.Tracer("omnifoni/sipedge").Start(r.Context(), "sipedge.invite",
		trace.WithAttributes(attribute.String("source_ip", srcIP), attribute.String("call_id", ci)))
	defer span.End()

	unlock := s.keyedLocks().hold(ci)
	defer unlock()

	if _, ok := s.cancelCache().get(ci); ok {
		s.deny(ci, w, span, "canceled")
		return
	}
	if d, ok := s.cache().get(ci); ok {
		span.SetAttributes(attribute.Bool("decision.replay", true))
		writeDecision(w, d)
		return
	}
	account, ok := s.accounts[srcIP]
	if registeredAccount != "" {
		account, ok = registeredAccount, true
	}
	if !ok {
		s.deny(ci, w, span, "ip_blocked")
		return
	}
	start, err := s.facade.start(ctx, startReq{
		AccountID: account, Destination: userPart(ruri),
		CLI: userPart(from), SourceIP: srcIP,
	})
	if err != nil {
		s.deny(ci, w, span, "ocs_unavailable")
		return
	}
	if !start.Allowed {
		s.deny(ci, w, span, start.Reason)
		return
	}
	if start.TargetURI == "" {
		s.deny(ci, w, span, "no_target_uri")
		return
	}
	if start.MaxSeconds <= 0 {
		s.deny(ci, w, span, "internal_error")
		return
	}
	d := decision{status: http.StatusOK, body: fmt.Sprintf("%d|%s", start.MaxSeconds, start.TargetURI)}
	span.SetAttributes(attribute.String("decision", "allowed"),
		attribute.String("switching_call_id", start.CallID))
	s.store.put(ci, entry{switchingID: start.CallID, hEntry: hEntry, hID: hID})
	s.reply(ci, w, d)
}

func (s *sipedgeServer) bye(w http.ResponseWriter, r *http.Request) {
	ctx, span := otel.Tracer("omnifoni/sipedge").Start(r.Context(), "sipedge.bye")
	defer span.End()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	verb, id := parseStopBody(string(body))
	if id == "" {
		http.Error(w, "bad stop body", http.StatusBadRequest)
		return
	}
	unlock := s.keyedLocks().hold(id)
	defer unlock()
	s.cancelCache().put(id, decision{status: http.StatusForbidden, body: "canceled"})
	s.cache().delete(id)
	e, ok := s.store.get(id)
	if !ok {
		w.WriteHeader(http.StatusOK)
		return
	}
	span.SetAttributes(attribute.String("call_id", e.switchingID))
	out := stopOutcome{Reason: "normal", AnswerState: "unknown"}
	if verb == "CANCEL" {
		out = stopOutcome{Reason: "cancelled", AnswerState: stopState(e, "unanswered")}
	} else if e.answered {
		out.AnswerState = "answered"
	}
	s.stopTracked(ctx, id, e, out, span)
	w.WriteHeader(http.StatusOK)
}

// answer reports a confirmed SIP 200 OK. It is telemetry only: failures are
// recorded so a later BYE stays unknown, and never change the SIP result.
func (s *sipedgeServer) answer(w http.ResponseWriter, r *http.Request) {
	ctx, span := otel.Tracer("omnifoni/sipedge").Start(r.Context(), "sipedge.answer")
	defer span.End()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	ci := strings.TrimSpace(string(body))
	if ci == "" {
		http.Error(w, "bad answer body", http.StatusBadRequest)
		return
	}
	// Capture the callback receive time before any lock wait so post-dial
	// delay measures signalling, not contention.
	receivedAt := time.Now().UnixMilli()
	unlock := s.keyedLocks().hold(ci)
	defer unlock()
	e, ok := s.store.get(ci)
	if !ok {
		w.WriteHeader(http.StatusOK)
		return
	}
	span.SetAttributes(attribute.String("call_id", e.switchingID))
	if e.answered || e.stop != nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	answered, err := s.facade.answer(ctx, e.switchingID, receivedAt)
	if err != nil {
		span.SetAttributes(attribute.String("answer_error", err.Error()))
		s.store.markAnswerUnknown(ci, e.switchingID)
		w.WriteHeader(http.StatusOK)
		return
	}
	if answered {
		s.store.markAnswered(ci, e.switchingID)
	}
	w.WriteHeader(http.StatusOK)
}

// failure reports a final non-2xx INVITE response. It stops the call with the
// mapped reason and an explicit unanswered state, then leaves delivery to the
// reaper if switching is down.
func (s *sipedgeServer) failure(w http.ResponseWriter, r *http.Request) {
	ctx, span := otel.Tracer("omnifoni/sipedge").Start(r.Context(), "sipedge.failure")
	defer span.End()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	ci, status, ok := parseFailure(string(body))
	if !ok {
		http.Error(w, "bad failure body", http.StatusBadRequest)
		return
	}
	if status < 300 {
		// Only final failures are terminal; a stray 1xx/2xx changes nothing.
		w.WriteHeader(http.StatusOK)
		return
	}
	unlock := s.keyedLocks().hold(ci)
	defer unlock()
	s.cache().delete(ci)
	e, ok := s.store.get(ci)
	if !ok {
		w.WriteHeader(http.StatusOK)
		return
	}
	span.SetAttributes(attribute.String("call_id", e.switchingID),
		attribute.Int("sip_status", status))
	// A final failure is an explicit pre-answer outcome. If an answer was
	// already confirmed, switching ignores the unanswered hint.
	s.stopTracked(ctx, ci, e, stopOutcome{Reason: failureReason(status), AnswerState: stopState(e, "unanswered")}, span)
	w.WriteHeader(http.StatusOK)
}

// stopState keeps an answer-callback outage as unknown: an unproven answer
// must never be reported as unanswered. A confirmed answer keeps the normal
// mapping (switching ignores an unanswered hint after it).
func stopState(e entry, normal string) string {
	if e.answerUnknown && !e.answered {
		return "unknown"
	}
	return normal
}

// stopTracked performs the first-wins stop for a tracked call, preserving its
// outcome for reaper retries when switching is unreachable.
func (s *sipedgeServer) stopTracked(ctx context.Context, id string, e entry, out stopOutcome, span trace.Span) {
	out, attempt := s.store.beginStop(id, e.switchingID, out)
	if !attempt {
		return
	}
	if _, err := s.facade.stop(ctx, e.switchingID, out); err != nil {
		span.SetAttributes(attribute.String("stop_error", err.Error()))
		s.store.markStopFailed(id, e.switchingID)
		return
	}
	s.store.take(id)
}

// parseStopBody accepts "BYE <id>", "CANCEL <id>", or a bare Call-ID (BYE).
// A bare verb has no id and is rejected by the caller.
func parseStopBody(body string) (verb, id string) {
	body = strings.TrimSpace(body)
	for _, v := range []string{"CANCEL", "BYE"} {
		if rest, ok := strings.CutPrefix(body, v); ok && (rest == "" || rest[0] == ' ') {
			return v, strings.TrimSpace(rest)
		}
	}
	return "BYE", body
}

// parseFailure accepts "<Call-ID>|<status>" (canonical) or "<Call-ID> <status>".
func parseFailure(body string) (string, int, bool) {
	fields := strings.Split(strings.TrimSpace(body), "|")
	if len(fields) != 2 {
		fields = strings.Fields(strings.TrimSpace(body))
	}
	if len(fields) != 2 {
		return "", 0, false
	}
	ci := strings.TrimSpace(fields[0])
	status, err := strconv.Atoi(strings.TrimSpace(fields[1]))
	if ci == "" || err != nil || status < 100 || status > 699 {
		return "", 0, false
	}
	return ci, status, true
}

// failureReason maps a final SIP status to the switching terminal reason.
func failureReason(status int) string {
	switch status {
	case 486:
		return "busy"
	case 408, 480:
		return "no_answer"
	default:
		return "failed"
	}
}
