package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0x-70da/wasl/internal/matching"
	"github.com/0x-70da/wasl/internal/model"
	"github.com/0x-70da/wasl/internal/store"
	"github.com/0x-70da/wasl/internal/testutil"
	"github.com/0x-70da/wasl/internal/webhook"
)

const testAPIKey = "test-api-key-not-a-secret"

type harness struct {
	t      *testing.T
	clock  *testutil.Clock
	pub    ed25519.PublicKey
	priv   ed25519.PrivateKey
	st     *store.JSONFileStore
	mux    *Server
	engine *matching.Engine
	disp   *webhook.Dispatcher
}

func newHarness(t *testing.T, tweak func(*matching.Config, *Config)) *harness {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clock := testutil.NewClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	mcfg := matching.DefaultConfig(clock)
	acfg := Config{
		APIKey:       testAPIKey,
		DevicePubKey: pub,
		Clock:        clock,
		MaxAmount:    100_000_00, // 100,000 EGP in piasters
	}
	if tweak != nil {
		tweak(&mcfg, &acfg)
	}
	engine, err := matching.New(mcfg)
	if err != nil {
		t.Fatal(err)
	}
	acfg.Matcher = engine
	disp, err := webhook.New(webhook.Config{}, st)
	if err != nil {
		t.Fatal(err)
	}
	acfg.Dispatcher = disp
	srv, err := NewServer(acfg, st)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, clock: clock, pub: pub, priv: priv, st: st, mux: srv, engine: engine, disp: disp}
}

func (h *harness) request(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	var rdr io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			rdr = strings.NewReader(v)
		default:
			b, err := json.Marshal(body)
			if err != nil {
				h.t.Fatal(err)
			}
			rdr = bytes.NewReader(b)
		}
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func (h *harness) authHeaders(extra map[string]string) map[string]string {
	out := map[string]string{"Authorization": "Bearer " + testAPIKey}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

type eventPayload struct {
	EventID            string `json:"event_id"`
	DeviceID           string `json:"device_id"`
	SourcePackage      string `json:"source_package"`
	OccurredAt         string `json:"occurred_at"`
	NotificationText   string `json:"notification_text"`
	Timestamp          int64  `json:"timestamp"`
	Nonce              string `json:"nonce"`
	ClockOffsetSeconds int64  `json:"clock_offset_seconds"`
	Signature          string `json:"signature"`
}

func (h *harness) makeEvent(text string, opts ...func(*eventPayload)) eventPayload {
	h.t.Helper()
	var b [8]byte
	_, _ = rand.Read(b[:])
	id := "evt_" + hex.EncodeToString(b[:])
	p := eventPayload{
		EventID:          id,
		DeviceID:         "device-mvp-1",
		SourcePackage:    "com.egyptianbanks.instapay",
		OccurredAt:       h.clock.Now().UTC().Format(time.RFC3339),
		NotificationText: text,
		Timestamp:        h.clock.Now().Unix(),
		Nonce:            "nonce-" + hex.EncodeToString(b[:]),
	}
	for _, opt := range opts {
		opt(&p)
	}
	occurred, err := time.Parse(time.RFC3339, p.OccurredAt)
	if err != nil {
		h.t.Fatal(err)
	}
	env := model.SignedEnvelope{
		ClockOffsetSeconds: p.ClockOffsetSeconds,
		DeviceID:           p.DeviceID,
		EventID:            p.EventID,
		Nonce:              p.Nonce,
		NotificationText:   p.NotificationText,
		OccurredAt:         occurred.Format(time.RFC3339Nano),
		SourcePackage:      p.SourcePackage,
		Timestamp:          p.Timestamp,
	}
	canonical, err := model.CanonicalEventJSON(env)
	if err != nil {
		h.t.Fatal(err)
	}
	p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(h.priv, canonical))
	return p
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode response (%s): %v", rec.Body.String(), err)
	}
	return v
}

type intentResponse struct {
	Intent model.Intent `json:"intent"`
}

type apiEventResponse struct {
	Event      model.Event       `json:"event"`
	Match      *model.Match      `json:"match"`
	ReviewItem *model.ReviewItem `json:"review_item"`
	Duplicate  bool              `json:"duplicate"`
}

type errorResponse struct {
	Error struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

func TestAuthAndHealth(t *testing.T) {
	h := newHarness(t, nil)
	rec := h.request(http.MethodGet, "/v1/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d", rec.Code)
	}
	rec = h.request(http.MethodPost, "/v1/intents", map[string]any{}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", rec.Code)
	}
	errResp := decode[errorResponse](t, rec)
	if errResp.Error.Code != "unauthorized" || errResp.Error.RequestID == "" {
		t.Fatalf("error JSON wrong: %+v", errResp)
	}
	rec = h.request(http.MethodGet, "/v1/review-items", nil, map[string]string{"Authorization": "Bearer wrong"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key = %d", rec.Code)
	}
}

func TestCreateIntentValidation(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
		idem string
		code string
	}{
		{"missing idempotency key", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "100.00"}, "", "missing_idempotency_key"},
		{"zero amount", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "0"}, "k1", "invalid_amount"},
		{"too many decimals", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "100.001"}, "k1", "invalid_amount"},
		{"above limit", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "100000.01"}, "k1", "invalid_amount"},
		{"unknown provider", map[string]any{"external_ref": "ref-1", "provider": "other", "amount": "100.00"}, "k1", "unknown_provider"},
		{"wrong currency", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "100.00", "currency": "USD"}, "k1", "unsupported_currency"},
		{"bad external ref", map[string]any{"external_ref": "a", "provider": "instapay", "amount": "100.00"}, "k1", "invalid_external_ref"},
		{"expired", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "100.00", "expires_at": "2025-01-01T00:00:00Z"}, "k1", "invalid_expires_at"},
		{"expiry too far", map[string]any{"external_ref": "ref-1", "provider": "instapay", "amount": "100.00", "expires_at": "2028-01-01T00:00:00Z"}, "k1", "invalid_expires_at"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			headers := h.authHeaders(map[string]string{"Idempotency-Key": tc.idem})
			rec := h.request(http.MethodPost, "/v1/intents", tc.body, headers)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			got := decode[errorResponse](t, rec)
			if got.Error.Code != tc.code {
				t.Fatalf("code = %q, want %q", got.Error.Code, tc.code)
			}
		})
	}
}

func TestIdempotentIntentCreation(t *testing.T) {
	h := newHarness(t, nil)
	body := map[string]any{"external_ref": "order-100", "provider": "instapay", "amount": "100.07", "payer_hint": "Ahmed Ali"}
	headers := h.authHeaders(map[string]string{"Idempotency-Key": "key-100"})
	rec := h.request(http.MethodPost, "/v1/intents", body, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	first := decode[intentResponse](t, rec).Intent
	if first.Tag == "" || first.TaggingMode != model.TaggingModeAmountTag || first.ReferenceCode == "" ||
		first.Amount != 10007 || first.BaseAmount != 10000 {
		t.Fatalf("bad intent allocation: %+v", first)
	}
	rec = h.request(http.MethodPost, "/v1/intents", body, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("idempotent replay = %d %s", rec.Code, rec.Body.String())
	}
	if second := decode[intentResponse](t, rec).Intent; second.ID != first.ID {
		t.Fatalf("replay created a new intent: %s vs %s", second.ID, first.ID)
	}

	rec = h.request(http.MethodPost, "/v1/intents", body, h.authHeaders(map[string]string{"Idempotency-Key": "different"}))
	if rec.Code != http.StatusConflict || decode[errorResponse](t, rec).Error.Code != "idempotency_conflict" {
		t.Fatalf("expected idempotency_conflict, got %d %s", rec.Code, rec.Body.String())
	}
	otherBody := map[string]any{"external_ref": "order-101", "provider": "instapay", "amount": "50.00"}
	rec = h.request(http.MethodPost, "/v1/intents", otherBody, headers)
	if rec.Code != http.StatusConflict {
		t.Fatalf("reused idem key = %d %s", rec.Code, rec.Body.String())
	}

	// Whole-pound provider gets reference_only mode and no tag.
	vcBody := map[string]any{"external_ref": "order-102", "provider": "vodafone_cash", "amount": "75.00"}
	rec = h.request(http.MethodPost, "/v1/intents", vcBody, h.authHeaders(map[string]string{"Idempotency-Key": "key-vc"}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("vodafone intent = %d %s", rec.Code, rec.Body.String())
	}
	vc := decode[intentResponse](t, rec).Intent
	if vc.Tag != "" || vc.TaggingMode != model.TaggingModeReference || vc.ReferenceCode == "" {
		t.Fatalf("vodafone_cash should be reference_only: %+v", vc)
	}
}

func TestCancelReleasesTagAfterCooldown(t *testing.T) {
	h := newHarness(t, func(m *matching.Config, a *Config) {
		m.TagMin, m.TagMax = 1, 1
		m.TagCooldown = time.Hour
	})
	headers := h.authHeaders(map[string]string{"Idempotency-Key": "key-1"})
	body := map[string]any{"external_ref": "order-1", "provider": "instapay", "amount": "100.00"}
	rec := h.request(http.MethodPost, "/v1/intents", body, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	first := decode[intentResponse](t, rec).Intent
	if first.Tag != "01" {
		t.Fatalf("tag = %q, want 01", first.Tag)
	}
	rec = h.request(http.MethodPost, "/v1/intents/"+first.ID+"/cancel", nil, h.authHeaders(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}
	cancelled := decode[intentResponse](t, rec).Intent
	if cancelled.Status != model.IntentStatusCancelled || cancelled.TagReleasedAt == nil {
		t.Fatalf("cancel did not start tag cooldown: %+v", cancelled)
	}
	rec = h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-2", "provider": "instapay", "amount": "100.00"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-2"}))
	if rec.Code != http.StatusConflict || decode[errorResponse](t, rec).Error.Code != "tag_exhausted" {
		t.Fatalf("expected tag_exhausted during cooldown, got %d %s", rec.Code, rec.Body.String())
	}
	h.clock.Advance(61 * time.Minute)
	rec = h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-2", "provider": "instapay", "amount": "100.00"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-2"}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create after cooldown = %d %s", rec.Code, rec.Body.String())
	}
	if second := decode[intentResponse](t, rec).Intent; second.Tag != "01" {
		t.Fatalf("expected tag 01 after cooldown, got %q", second.Tag)
	}
}

func TestEventIngestionSecurity(t *testing.T) {
	cases := []struct {
		name       string
		event      func(h *harness) eventPayload
		wantStatus int
		wantCode   string
		wantReason string
		wantDup    bool
	}{
		{
			name: "bad_signature",
			event: func(h *harness) eventPayload {
				p := h.makeEvent("You received 100.07 EGP from Ahmed Ali")
				p.Signature = base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
				return p
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "invalid_signature",
		},
		{
			name: "stale_timestamp",
			event: func(h *harness) eventPayload {
				return h.makeEvent("You received 100.07 EGP from Ahmed Ali", func(p *eventPayload) {
					p.Timestamp -= 600
				})
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "timestamp_out_of_window",
		},
		{
			name: "clock_offset_out_of_range",
			event: func(h *harness) eventPayload {
				return h.makeEvent("You received 100.07 EGP from Ahmed Ali", func(p *eventPayload) {
					p.ClockOffsetSeconds = 3600
					p.Timestamp += 3600
				})
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "clock_offset_out_of_range",
		},
		{
			name: "clock_offset_accepted",
			event: func(h *harness) eventPayload {
				return h.makeEvent("You received 100.07 EGP from Ahmed Ali", func(p *eventPayload) {
					p.ClockOffsetSeconds = 60
					p.Timestamp += 60
				})
			},
			wantStatus: http.StatusOK,
		},
		{
			name: "wrong_source_package_spoof_suspect",
			event: func(h *harness) eventPayload {
				return h.makeEvent("You received 100.07 EGP from Ahmed Ali", func(p *eventPayload) {
					p.SourcePackage = "com.evil.fakenotif"
				})
			},
			wantStatus: http.StatusAccepted,
			wantReason: model.ReasonSpoofSuspect,
		},
		{
			name:       "malformed_notification_unparsed",
			event:      func(h *harness) eventPayload { return h.makeEvent("InstaPay [unavailable]") },
			wantStatus: http.StatusAccepted,
			wantReason: "unparsed_notification",
		},
		{
			name:       "debit_ignored",
			event:      func(h *harness) eventPayload { return h.makeEvent("You sent 100.07 EGP to Sara") },
			wantStatus: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			rec := h.request(http.MethodPost, "/v1/intents",
				map[string]any{"external_ref": "order-1", "provider": "instapay", "amount": "100.07"},
				h.authHeaders(map[string]string{"Idempotency-Key": "key-1"}))
			if rec.Code != http.StatusCreated {
				t.Fatalf("create intent = %d", rec.Code)
			}
			ev := tc.event(h)
			rec = h.request(http.MethodPost, "/v1/events", ev, h.authHeaders(nil))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d want %d body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				if got := decode[errorResponse](t, rec).Error.Code; got != tc.wantCode {
					t.Fatalf("error code = %q, want %q", got, tc.wantCode)
				}
				return
			}
			got := decode[apiEventResponse](t, rec)
			if tc.wantReason != "" {
				if got.ReviewItem == nil || got.ReviewItem.Reason != tc.wantReason {
					t.Fatalf("review = %+v, want reason %q", got.ReviewItem, tc.wantReason)
				}
				if got.Match != nil {
					t.Fatalf("spoof/unparsed events must not match: %+v", got.Match)
				}
			}
			if tc.name == "debit_ignored" && (got.Event.Status != model.EventStatusIgnored || got.Event.Direction != model.DirectionDebit) {
				t.Fatalf("debit event not ignored: %+v", got.Event)
			}
		})
	}
}

func TestNonceReplayAndHashDedupe(t *testing.T) {
	h := newHarness(t, nil)
	rec := h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-1", "provider": "instapay", "amount": "100.07"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-1"}))
	intent := decode[intentResponse](t, rec).Intent

	text := "You received 100.07 EGP from Ahmed Ali"
	ev := h.makeEvent(text)
	rec = h.request(http.MethodPost, "/v1/events", ev, h.authHeaders(nil))
	first := decode[apiEventResponse](t, rec)
	if rec.Code != http.StatusOK || first.Match == nil {
		t.Fatalf("first event = %d %s", rec.Code, rec.Body.String())
	}

	// Same nonce and text -> nonce replay rejected.
	ev2 := h.makeEvent(text, func(p *eventPayload) { p.Nonce = ev.Nonce })
	rec = h.request(http.MethodPost, "/v1/events", ev2, h.authHeaders(nil))
	if rec.Code != http.StatusConflict || decode[errorResponse](t, rec).Error.Code != "nonce_replayed" {
		t.Fatalf("replayed nonce = %d %s", rec.Code, rec.Body.String())
	}

	// Different nonce, same notification content -> deduped by event hash.
	ev3 := h.makeEvent(text)
	rec = h.request(http.MethodPost, "/v1/events", ev3, h.authHeaders(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate hash = %d %s", rec.Code, rec.Body.String())
	}
	got := decode[apiEventResponse](t, rec)
	if !got.Duplicate || got.Event.EventHash != first.Event.EventHash {
		t.Fatalf("expected deduped event with hash %q: %+v", first.Event.EventHash, got)
	}
	var matches int
	_ = h.st.View(func(st *store.State) error {
		matches = len(st.Matches)
		return nil
	})
	if matches != 1 {
		t.Fatalf("matches = %d, want 1", matches)
	}
	_ = intent
}

func TestEndToEndConfirmAndSignedWebhook(t *testing.T) {
	var gotSig, gotEvent, gotDelivery, gotTimestamp string
	var gotBody []byte
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get(webhook.HeaderSignature)
		gotEvent = r.Header.Get(webhook.HeaderEvent)
		gotDelivery = r.Header.Get(webhook.HeaderDelivery)
		gotTimestamp = r.Header.Get(webhook.HeaderTimestamp)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	h := newHarness(t, nil)
	disp, err := webhook.New(webhook.Config{
		URL:          receiver.URL,
		Secret:       "integration-secret",
		AllowPrivate: true,
	}, h.st)
	if err != nil {
		t.Fatal(err)
	}
	h.disp = disp
	// Rebuild server with the enabled dispatcher.
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	h.pub, h.priv = pub, priv
	engine, _ := matching.New(matching.DefaultConfig(h.clock))
	srv, err := NewServer(Config{
		APIKey:       testAPIKey,
		DevicePubKey: pub,
		Clock:        h.clock,
		Matcher:      engine,
		Dispatcher:   disp,
	}, h.st)
	if err != nil {
		t.Fatal(err)
	}
	h.mux = srv

	rec := h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-hook", "provider": "instapay", "amount": "100.07"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-hook"}))
	intent := decode[intentResponse](t, rec).Intent

	ev := h.makeEvent("You received 100.07 EGP from Ahmed Ali. Ref: " + intent.ReferenceCode)
	rec = h.request(http.MethodPost, "/v1/events", ev, h.authHeaders(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("event = %d %s", rec.Code, rec.Body.String())
	}
	got := decode[apiEventResponse](t, rec)
	if got.Match == nil || got.Match.Tier != model.MatchTierDeterministic {
		t.Fatalf("expected deterministic match: %+v", got)
	}
	rec = h.request(http.MethodGet, "/v1/intents/"+intent.ID, nil, h.authHeaders(nil))
	if rec.Code != http.StatusOK || decode[intentResponse](t, rec).Intent.Status != model.IntentStatusConfirmed {
		t.Fatalf("intent not confirmed: %d %s", rec.Code, rec.Body.String())
	}
	if err := disp.DeliverDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotEvent != "payment.confirmed" || gotDelivery == "" || gotTimestamp == "" {
		t.Fatalf("missing webhook headers: event=%q delivery=%q ts=%q", gotEvent, gotDelivery, gotTimestamp)
	}
	if !webhook.VerifySignature("integration-secret", gotTimestamp, gotBody, gotSig) {
		t.Fatalf("webhook signature verification failed: %q", gotSig)
	}
}

func TestReviewConfirmAndDismiss(t *testing.T) {
	h := newHarness(t, nil)
	for _, ref := range []string{"order-a", "order-b"} {
		rec := h.request(http.MethodPost, "/v1/intents",
			map[string]any{"external_ref": ref, "provider": "instapay", "amount": "100.00", "payer_hint": "Ahmed Ali"},
			h.authHeaders(map[string]string{"Idempotency-Key": "key-" + ref}))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s: %d", ref, rec.Code)
		}
	}
	// Force identical whole-pound amounts to simulate concurrent payments with
	// the same amount that cannot be distinguished by a tag or reference.
	_ = h.st.Update(func(st *store.State) error {
		for _, it := range st.Intents {
			it.Tag = ""
			it.Amount = 10000
			it.BaseAmount = 10000
		}
		return nil
	})
	ev := h.makeEvent("You received 100.00 EGP from Ahmed Ali")
	rec := h.request(http.MethodPost, "/v1/events", ev, h.authHeaders(nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("ambiguous event = %d %s", rec.Code, rec.Body.String())
	}
	ri := decode[apiEventResponse](t, rec).ReviewItem
	if ri == nil || ri.Status != model.ReviewStatusOpen || len(ri.Candidates) != 2 {
		t.Fatalf("expected ambiguous review with 2 candidates, got %+v", ri)
	}

	rec = h.request(http.MethodGet, "/v1/review-items?status=open", nil, h.authHeaders(nil))
	if rec.Code != http.StatusOK || len(decode[struct {
		Items []model.ReviewItem `json:"review_items"`
	}](t, rec).Items) != 1 {
		t.Fatalf("list review items = %d %s", rec.Code, rec.Body.String())
	}

	// Confirm with bind_sender=true binds the sender to the chosen intent.
	chosen := ri.Candidates[0].IntentID
	rec = h.request(http.MethodPost, "/v1/review-items/"+ri.ID+"/confirm",
		map[string]any{"intent_id": chosen, "bind_sender": true}, h.authHeaders(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm = %d %s", rec.Code, rec.Body.String())
	}
	var confirmed struct {
		ReviewItem model.ReviewItem `json:"review_item"`
		Intent     model.Intent     `json:"intent"`
		Match      *model.Match     `json:"match"`
	}
	confirmed = decode[struct {
		ReviewItem model.ReviewItem `json:"review_item"`
		Intent     model.Intent     `json:"intent"`
		Match      *model.Match     `json:"match"`
	}](t, rec)
	if confirmed.ReviewItem.Status != model.ReviewStatusConfirmed || confirmed.Intent.Status != model.IntentStatusConfirmed ||
		confirmed.Match == nil || !confirmed.Match.SenderBound {
		t.Fatalf("manual confirm result wrong: %+v", confirmed)
	}
	rec = h.request(http.MethodPost, "/v1/review-items/"+ri.ID+"/dismiss",
		map[string]any{"reason": "too late"}, h.authHeaders(nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("resolving twice = %d", rec.Code)
	}

	// Create a second review via a spoofed source package and dismiss it.
	spoof := h.makeEvent("You received 100.00 EGP from Ahmed Ali", func(p *eventPayload) {
		p.SourcePackage = "com.spoof.app"
	})
	rec = h.request(http.MethodPost, "/v1/events", spoof, h.authHeaders(nil))
	spoofReview := decode[apiEventResponse](t, rec).ReviewItem
	if spoofReview == nil || spoofReview.Reason != model.ReasonSpoofSuspect {
		t.Fatalf("spoof review = %+v", spoofReview)
	}
	rec = h.request(http.MethodPost, "/v1/review-items/"+spoofReview.ID+"/dismiss",
		map[string]any{"reason": "verified false alarm"}, h.authHeaders(nil))
	if rec.Code != http.StatusOK || decode[struct {
		ReviewItem model.ReviewItem `json:"review_item"`
	}](t, rec).ReviewItem.Status != model.ReviewStatusDismissed {
		t.Fatalf("dismiss = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeviceRegistration(t *testing.T) {
	// No env fallback key: registration is the only trust root.
	h := newHarness(t, func(_ *matching.Config, acfg *Config) { acfg.DevicePubKey = nil })
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	register := func(deviceID, keyB64 string, signKey ed25519.PrivateKey, ts int64) *httptest.ResponseRecorder {
		canonical, err := model.CanonicalRegistrationJSON(model.RegistrationEnvelope{
			DeviceID: deviceID, Label: "pixel", PublicKey: keyB64, Timestamp: ts,
		})
		if err != nil {
			t.Fatal(err)
		}
		return h.request("POST", "/v1/devices/register", map[string]any{
			"device_id": deviceID, "public_key": keyB64, "label": "pixel",
			"timestamp": ts,
			"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(signKey, canonical)),
		}, h.authHeaders(nil))
	}
	now := h.clock.Now().Unix()

	// Bad proof of possession (signed by a different key) is rejected.
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	if rec := register("phone-1", pubB64, otherPriv, now); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad PoP: got %d %s", rec.Code, rec.Body.String())
	}
	// Stale timestamp rejected.
	if rec := register("phone-1", pubB64, priv, now-3600); rec.Code != http.StatusBadRequest {
		t.Fatalf("stale ts: got %d %s", rec.Code, rec.Body.String())
	}
	// Happy path + idempotent replay.
	if rec := register("phone-1", pubB64, priv, now); rec.Code != http.StatusCreated {
		t.Fatalf("register: got %d %s", rec.Code, rec.Body.String())
	}
	if rec := register("phone-1", pubB64, priv, now); rec.Code != http.StatusOK {
		t.Fatalf("register replay: got %d %s", rec.Code, rec.Body.String())
	}
	// Same device_id with a different key conflicts.
	pub2, priv2, _ := ed25519.GenerateKey(rand.Reader)
	if rec := register("phone-1", base64.StdEncoding.EncodeToString(pub2), priv2, now); rec.Code != http.StatusConflict {
		t.Fatalf("key conflict: got %d %s", rec.Code, rec.Body.String())
	}
	// Events signed by the registered key are accepted without env key.
	h.priv = priv
	ev := h.makeEvent("You received EGP 100.37 from Ahmed", func(p *eventPayload) { p.DeviceID = "phone-1" })
	if rec := h.request("POST", "/v1/events", ev, h.authHeaders(nil)); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("registered event: got %d %s", rec.Code, rec.Body.String())
	}
	// Unregistered device with no env fallback is rejected.
	ev2 := h.makeEvent("You received EGP 100.37 from Ahmed", func(p *eventPayload) { p.DeviceID = "stranger" })
	if rec := h.request("POST", "/v1/events", ev2, h.authHeaders(nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unregistered event: got %d %s", rec.Code, rec.Body.String())
	}
}

// Regression (MVP-3): a whole-pound create must return the payer-visible
// tagged amount (base+tag), and a pre-tagged fraction must become the tag.
func TestWholeAmountGetsTagApplied(t *testing.T) {
	h := newHarness(t, nil)
	rec := h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-whole", "provider": "instapay", "amount": "500.00"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-whole"}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	it := decode[intentResponse](t, rec).Intent
	if it.Tag == "" || it.BaseAmount != 50000 || it.Amount%100 == 0 ||
		it.Amount-it.BaseAmount < 1 || it.Amount-it.BaseAmount > 99 {
		t.Fatalf("tag not applied to amount: %+v", it)
	}
	if got := it.Amount - it.BaseAmount; formatTagForTest(got) != it.Tag {
		t.Fatalf("amount fraction %d != tag %q", got, it.Tag)
	}
	// Pre-tagged fraction is respected as the tag.
	rec = h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-pretagged", "provider": "instapay", "amount": "700.07"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-pretagged"}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create pretagged = %d %s", rec.Code, rec.Body.String())
	}
	it2 := decode[intentResponse](t, rec).Intent
	if it2.Tag != "07" || it2.Amount != 70007 {
		t.Fatalf("pre-tagged fraction not respected: %+v", it2)
	}
	// Same fraction again for same base -> tag conflict.
	rec = h.request(http.MethodPost, "/v1/intents",
		map[string]any{"external_ref": "order-pretagged-2", "provider": "instapay", "amount": "700.07"},
		h.authHeaders(map[string]string{"Idempotency-Key": "key-pretagged-2"}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate fraction = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

func formatTagForTest(v int64) string {
	if v < 10 {
		return "0" + string(rune('0'+v))
	}
	return string(rune('0'+v/10)) + string(rune('0'+v%10))
}
