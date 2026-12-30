// Package api exposes the Wasl MVP-1 HTTP API.
package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/0x-70da/wasl/internal/matching"
	"github.com/0x-70da/wasl/internal/model"
	"github.com/0x-70da/wasl/internal/parser"
	"github.com/0x-70da/wasl/internal/store"
	"github.com/0x-70da/wasl/internal/webhook"
)

// Clock provides the current time for API validation and replay windows.
type Clock interface{ Now() time.Time }

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

// Config configures the HTTP server.
type Config struct {
	APIKey                string
	DevicePubKey          ed25519.PublicKey
	AllowedSourcePackages []string
	Clock                 Clock
	MaxAmount             int64 // piasters
	MinExpiry             time.Duration
	MaxExpiry             time.Duration
	DefaultExpiry         time.Duration
	NonceTTL              time.Duration
	TimestampWindow       time.Duration
	MaxClockOffset        time.Duration
	Matcher               *matching.Engine
	Dispatcher            *webhook.Dispatcher
	Logger                *slog.Logger
}

// Server holds API dependencies and the HTTP router.
type Server struct {
	cfg    Config
	st     store.Store
	mux    *http.ServeMux
	logger *slog.Logger
}

// NewServer validates config and wires http handlers.
func NewServer(cfg Config, st store.Store) (*Server, error) {
	if st == nil {
		return nil, errors.New("api: store required")
	}
	if cfg.APIKey == "" {
		return nil, errors.New("api: API key required")
	}
	if len(cfg.DevicePubKey) != 0 && len(cfg.DevicePubKey) != ed25519.PublicKeySize {
		return nil, errors.New("api: device public key must be 32-byte Ed25519 when set")
	}
	if cfg.Clock == nil {
		cfg.Clock = systemClock{}
	}
	if cfg.Matcher == nil {
		return nil, errors.New("api: matching engine required")
	}
	if cfg.MaxAmount <= 0 {
		cfg.MaxAmount = 10_000_000 // 100,000 EGP
	}
	if cfg.MinExpiry <= 0 {
		cfg.MinExpiry = time.Minute
	}
	if cfg.MaxExpiry <= 0 {
		cfg.MaxExpiry = 24 * time.Hour
	}
	if cfg.DefaultExpiry <= 0 {
		cfg.DefaultExpiry = 30 * time.Minute
	}
	if cfg.NonceTTL <= 0 {
		cfg.NonceTTL = time.Hour
	}
	if cfg.TimestampWindow <= 0 {
		cfg.TimestampWindow = 5 * time.Minute
	}
	if cfg.MaxClockOffset <= 0 {
		cfg.MaxClockOffset = 15 * time.Minute
	}
	if len(cfg.AllowedSourcePackages) == 0 {
		cfg.AllowedSourcePackages = []string{"com.egyptianbanks.instapay"}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Dispatcher == nil {
		disp, err := webhook.New(webhook.Config{}, st)
		if err != nil {
			return nil, err
		}
		cfg.Dispatcher = disp
	}

	s := &Server{cfg: cfg, st: st, mux: http.NewServeMux(), logger: cfg.Logger}
	s.mux.HandleFunc("GET /v1/health", s.handleHealth)
	s.mux.Handle("POST /v1/intents", s.auth(http.HandlerFunc(s.handleCreateIntent)))
	s.mux.Handle("GET /v1/intents/{id}", s.auth(http.HandlerFunc(s.handleGetIntent)))
	s.mux.Handle("POST /v1/intents/{id}/cancel", s.auth(http.HandlerFunc(s.handleCancelIntent)))
	s.mux.Handle("POST /v1/events", s.auth(http.HandlerFunc(s.handleEvent)))
	s.mux.Handle("POST /v1/devices/register", s.auth(http.HandlerFunc(s.handleRegisterDevice)))
	s.mux.Handle("GET /v1/review-items", s.auth(http.HandlerFunc(s.handleListReviewItems)))
	s.mux.Handle("POST /v1/review-items/{id}/confirm", s.auth(http.HandlerFunc(s.handleConfirmReview)))
	s.mux.Handle("POST /v1/review-items/{id}/dismiss", s.auth(http.HandlerFunc(s.handleDismissReview)))
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Request-ID", requestID(r))
	s.mux.ServeHTTP(w, r)
}

type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

func fail(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":       code,
			"message":    message,
			"request_id": requestID(r),
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func requestID(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-Request-ID")); id != "" && len(id) <= 64 {
		return id
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.APIKey)) != 1 {
			fail(w, r, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer API key")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func decodeBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"service": "wasl",
		"time":    s.cfg.Clock.Now().UTC().Format(time.RFC3339Nano),
	})
}

type createIntentRequest struct {
	ExternalRef string `json:"external_ref"`
	Provider    string `json:"provider"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	ExpiresAt   string `json:"expires_at"`
	PayerHint   string `json:"payer_hint,omitempty"`
}

func (s *Server) handleCreateIntent(w http.ResponseWriter, r *http.Request) {
	var req createIntentRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_json", "malformed request body")
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey == "" || len(idemKey) > 128 {
		fail(w, r, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header is required")
		return
	}
	if len(req.ExternalRef) < 3 || len(req.ExternalRef) > 128 || !safeRef(req.ExternalRef) {
		fail(w, r, http.StatusBadRequest, "invalid_external_ref", "external_ref must be 3-128 safe characters")
		return
	}
	if _, ok := model.LookupProvider(req.Provider); !ok {
		fail(w, r, http.StatusBadRequest, "unknown_provider", "unknown payment provider")
		return
	}
	amount, err := model.ParseAmount(req.Amount)
	if err != nil || amount <= 0 || amount > s.cfg.MaxAmount {
		fail(w, r, http.StatusBadRequest, "invalid_amount", "amount must be a positive decimal string within the allowed limit")
		return
	}
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = model.CurrencyEGP
	}
	if currency != model.CurrencyEGP {
		fail(w, r, http.StatusBadRequest, "unsupported_currency", "only EGP is supported in MVP-1")
		return
	}
	now := s.cfg.Clock.Now().UTC()
	expiresAt := now.Add(s.cfg.DefaultExpiry)
	if strings.TrimSpace(req.ExpiresAt) != "" {
		expiresAt, err = time.Parse(time.RFC3339, strings.TrimSpace(req.ExpiresAt))
		if err != nil {
			fail(w, r, http.StatusBadRequest, "invalid_expires_at", "expires_at must be RFC3339")
			return
		}
		expiresAt = expiresAt.UTC()
	}
	if expiresAt.Before(now.Add(s.cfg.MinExpiry)) || expiresAt.After(now.Add(s.cfg.MaxExpiry)) {
		fail(w, r, http.StatusBadRequest, "invalid_expires_at", "expires_at outside allowed bounds")
		return
	}

	var created *model.Intent
	var replay bool
	var appErr *apiError
	err = s.st.Update(func(st *store.State) error {
		for _, it := range st.Intents {
			if it.ExternalRef == req.ExternalRef {
				if it.IdempotencyKey != idemKey {
					appErr = &apiError{http.StatusConflict, "idempotency_conflict", "external_ref already used with a different Idempotency-Key"}
					return appErr
				}
				created, replay = it, true
				return nil
			}
			if it.IdempotencyKey == idemKey {
				appErr = &apiError{http.StatusConflict, "idempotency_conflict", "Idempotency-Key already used for a different external_ref"}
				return appErr
			}
		}
		tag, ref, mode, err := s.cfg.Matcher.AllocateTag(st, req.Provider, amount, now)
		if errors.Is(err, matching.ErrTagExhausted) {
			appErr = &apiError{http.StatusConflict, "tag_exhausted", "no free amount tag for this base amount"}
			return appErr
		}
		if err != nil {
			return err
		}
		// The payer-visible amount must carry the tag: a whole-pound request
		// becomes base+tag (e.g. "500.00" -> 50037 piasters, tag "37").
		// A request that already has a fraction keeps it (fraction == tag).
		effectiveAmount := amount
		if mode == model.TaggingModeAmountTag && amount%100 == 0 {
			tagValue, terr := strconv.Atoi(tag)
			if terr != nil {
				return terr
			}
			effectiveAmount = amount + int64(tagValue)
		}
		created = &model.Intent{
			ID:             model.NewID("intent"),
			ExternalRef:    req.ExternalRef,
			IdempotencyKey: idemKey,
			Provider:       req.Provider,
			Currency:       currency,
			Amount:         effectiveAmount,
			BaseAmount:     amount - amount%100,
			Tag:            tag,
			TaggingMode:    mode,
			ReferenceCode:  ref,
			PayerHint:      strings.TrimSpace(req.PayerHint),
			Status:         model.IntentStatusPending,
			CreatedAt:      now,
			ExpiresAt:      expiresAt,
		}
		st.Intents[created.ID] = created
		return nil
	})
	if appErr != nil {
		fail(w, r, appErr.status, appErr.code, appErr.message)
		return
	}
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not create intent")
		return
	}
	status := http.StatusCreated
	if replay {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"intent": created})
}

func safeRef(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == ':' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func (s *Server) handleGetIntent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var intent *model.Intent
	if err := s.st.View(func(st *store.State) error {
		intent = st.Intents[id]
		return nil
	}); err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not load intent")
		return
	}
	if intent == nil {
		fail(w, r, http.StatusNotFound, "not_found", "intent not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"intent": intent})
}

func (s *Server) handleCancelIntent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	now := s.cfg.Clock.Now().UTC()
	var intent *model.Intent
	var appErr *apiError
	err := s.st.Update(func(st *store.State) error {
		intent = st.Intents[id]
		if intent == nil {
			appErr = &apiError{http.StatusNotFound, "not_found", "intent not found"}
			return appErr
		}
		if intent.Status == model.IntentStatusConfirmed {
			appErr = &apiError{http.StatusConflict, "intent_already_confirmed", "confirmed intents cannot be cancelled"}
			return appErr
		}
		if intent.Status == model.IntentStatusPending {
			intent.Status = model.IntentStatusCancelled
			intent.CancelledAt = &now
			intent.TagReleasedAt = &now // tag stays reserved for TagCooldown
		}
		return nil
	})
	if appErr != nil {
		fail(w, r, appErr.status, appErr.code, appErr.message)
		return
	}
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not cancel intent")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"intent": intent})
}

type eventRequest struct {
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

type eventResponse struct {
	Event      *model.Event      `json:"event"`
	Match      *model.Match      `json:"match,omitempty"`
	ReviewItem *model.ReviewItem `json:"review_item,omitempty"`
	Duplicate  bool              `json:"duplicate"`
}

func (s *Server) handleEvent(w http.ResponseWriter, r *http.Request) {
	var req eventRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_json", "malformed request body")
		return
	}
	if req.EventID == "" || len(req.EventID) > 128 || req.DeviceID == "" || len(req.DeviceID) > 128 ||
		req.SourcePackage == "" || len(req.SourcePackage) > 128 || req.Nonce == "" || len(req.Nonce) > 128 ||
		req.NotificationText == "" || len(req.NotificationText) > 4096 || req.Timestamp <= 0 {
		fail(w, r, http.StatusBadRequest, "invalid_event", "required event fields missing or out of bounds")
		return
	}
	occurredAt, err := time.Parse(time.RFC3339, req.OccurredAt)
	if err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_occurred_at", "occurred_at must be RFC3339")
		return
	}
	occurredAt = occurredAt.UTC()

	env := model.SignedEnvelope{
		ClockOffsetSeconds: req.ClockOffsetSeconds,
		DeviceID:           req.DeviceID,
		EventID:            req.EventID,
		Nonce:              req.Nonce,
		NotificationText:   req.NotificationText,
		OccurredAt:         occurredAt.Format(time.RFC3339Nano),
		SourcePackage:      req.SourcePackage,
		Timestamp:          req.Timestamp,
	}
	canonical, err := model.CanonicalEventJSON(env)
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not canonicalize event")
		return
	}
	pubKey := s.cfg.DevicePubKey
	_ = s.st.View(func(st *store.State) error {
		if dev, ok := st.Devices[req.DeviceID]; ok {
			if k, kerr := ParseDevicePublicKey(dev.PublicKey); kerr == nil {
				pubKey = k
			} else {
				pubKey = nil
			}
		}
		return nil
	})
	sig, err := base64.StdEncoding.DecodeString(req.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || len(pubKey) != ed25519.PublicKeySize || !ed25519.Verify(pubKey, canonical, sig) {
		fail(w, r, http.StatusUnauthorized, "invalid_signature", "device signature verification failed")
		return
	}

	now := s.cfg.Clock.Now().UTC()
	if abs64(req.ClockOffsetSeconds) > int64(s.cfg.MaxClockOffset/time.Second) {
		fail(w, r, http.StatusBadRequest, "clock_offset_out_of_range", "reported clock offset exceeds allowed bound")
		return
	}
	effective := req.Timestamp - req.ClockOffsetSeconds
	if abs64(effective-now.Unix()) > int64(s.cfg.TimestampWindow/time.Second) {
		fail(w, r, http.StatusBadRequest, "timestamp_out_of_window", "event timestamp outside ±5 minute window")
		return
	}

	hashInput := strings.Join([]string{req.DeviceID, req.SourcePackage, occurredAt.Format(time.RFC3339Nano), req.NotificationText}, "\x00")
	eventHash := hex.EncodeToString(func() []byte { sum := sha256.Sum256([]byte(hashInput)); return sum[:] }())

	var resp eventResponse
	var appErr *apiError
	enqueue := func(st *store.State, events []matching.WebhookEvent) error {
		for _, wh := range events {
			ref := ""
			if match, ok := wh.Payload.(*model.Match); ok {
				ref = match.ID
			}
			if _, err := s.cfg.Dispatcher.Prepare(st, wh.Name, ref, wh.Payload); err != nil {
				return err
			}
		}
		return nil
	}
	err = s.st.Update(func(st *store.State) error {
		st.PurgeExpiredNonces(now)
		if exp, ok := st.Nonces[req.Nonce]; ok && exp >= now.Unix() {
			appErr = &apiError{http.StatusConflict, "nonce_replayed", "event nonce already used"}
			return appErr
		}
		if existing, ok := st.Events[eventHash]; ok {
			resp = eventResponse{Event: existing, Duplicate: true}
			return nil
		}
		st.Nonces[req.Nonce] = now.Add(s.cfg.NonceTTL).Unix()
		if dev, ok := st.Devices[req.DeviceID]; ok {
			seen := now
			dev.LastSeenAt = &seen
		}

		ev := &model.Event{
			ID:                 model.NewID("evt"),
			EventHash:          eventHash,
			DeviceID:           req.DeviceID,
			SourcePackage:      req.SourcePackage,
			OccurredAt:         occurredAt,
			ReceivedAt:         now,
			NotificationText:   req.NotificationText,
			Timestamp:          req.Timestamp,
			Nonce:              req.Nonce,
			ClockOffsetSeconds: req.ClockOffsetSeconds,
			Signature:          req.Signature,
		}
		parsed := parser.Parse(req.NotificationText)
		ev.ParseStatus = parsed.Status
		ev.Direction = parsed.Parsed.Direction
		if parsed.Status == model.ParseStatusParsed {
			p := parsed.Parsed
			ev.Parsed = &p
		}

		st.Events[eventHash] = ev
		if !slices.Contains(s.cfg.AllowedSourcePackages, req.SourcePackage) {
			ri := matching.CreateReview(st, ev, "", model.ReasonSpoofSuspect, 0, nil, now)
			resp = eventResponse{Event: ev, ReviewItem: ri}
			return enqueue(st, []matching.WebhookEvent{{Name: "review.created", Payload: ri}})
		}
		ev.Provider = "instapay"
		outcome, err := s.cfg.Matcher.ProcessEvent(st, ev)
		if err != nil {
			return err
		}
		resp = eventResponse{Event: ev, Match: outcome.Match, ReviewItem: outcome.Review}
		return enqueue(st, outcome.WebhookEvents)
	})
	if appErr != nil {
		fail(w, r, appErr.status, appErr.code, appErr.message)
		return
	}
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not ingest event")
		return
	}
	s.cfg.Dispatcher.Wake()
	status := http.StatusOK
	if resp.Event.Status == model.EventStatusReview && !resp.Duplicate {
		status = http.StatusAccepted
	}
	writeJSON(w, status, resp)
}

const maxDevices = 16

type registerDeviceRequest struct {
	DeviceID  string `json:"device_id"`
	PublicKey string `json:"public_key"`
	Label     string `json:"label"`
	Timestamp int64  `json:"timestamp"`
	Signature string `json:"signature"`
}

// handleRegisterDevice pairs an Android agent: the device proves possession
// of its Ed25519 private key by signing the registration envelope. Same
// device_id+key is idempotent; a different key for an existing device_id is
// a conflict (key rotation requires operator removal from state).
func (s *Server) handleRegisterDevice(w http.ResponseWriter, r *http.Request) {
	var req registerDeviceRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_json", "malformed request body")
		return
	}
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	req.Label = strings.TrimSpace(req.Label)
	if req.DeviceID == "" || len(req.DeviceID) > 128 || !safeRef(req.DeviceID) ||
		len(req.Label) > 128 || req.Timestamp <= 0 {
		fail(w, r, http.StatusBadRequest, "invalid_device", "device_id/label/timestamp missing or out of bounds")
		return
	}
	pubKey, err := ParseDevicePublicKey(req.PublicKey)
	if err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_public_key", "public_key must be base64 32-byte Ed25519")
		return
	}
	now := s.cfg.Clock.Now().UTC()
	if abs64(req.Timestamp-now.Unix()) > int64(s.cfg.TimestampWindow/time.Second) {
		fail(w, r, http.StatusBadRequest, "timestamp_out_of_window", "registration timestamp outside \u00b15 minute window")
		return
	}
	canonical, err := model.CanonicalRegistrationJSON(model.RegistrationEnvelope{
		DeviceID: req.DeviceID, Label: req.Label, PublicKey: req.PublicKey, Timestamp: req.Timestamp,
	})
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not canonicalize registration")
		return
	}
	sig, err := base64.StdEncoding.DecodeString(req.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pubKey, canonical, sig) {
		fail(w, r, http.StatusUnauthorized, "invalid_signature", "proof-of-possession signature verification failed")
		return
	}
	var device *model.Device
	var replay bool
	var appErr *apiError
	err = s.st.Update(func(st *store.State) error {
		if existing, ok := st.Devices[req.DeviceID]; ok {
			if existing.PublicKey != req.PublicKey {
				appErr = &apiError{http.StatusConflict, "device_key_conflict", "device_id already registered with a different key"}
				return appErr
			}
			device, replay = existing, true
			return nil
		}
		if len(st.Devices) >= maxDevices {
			appErr = &apiError{http.StatusConflict, "device_limit", "maximum registered devices reached"}
			return appErr
		}
		device = &model.Device{ID: req.DeviceID, PublicKey: req.PublicKey, Label: req.Label, CreatedAt: now}
		st.Devices[req.DeviceID] = device
		return nil
	})
	if appErr != nil {
		fail(w, r, appErr.status, appErr.code, appErr.message)
		return
	}
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not register device")
		return
	}
	status := http.StatusCreated
	if replay {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"device": device})
}

func (s *Server) handleListReviewItems(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if statusFilter != "" && statusFilter != model.ReviewStatusOpen &&
		statusFilter != model.ReviewStatusConfirmed && statusFilter != model.ReviewStatusDismissed {
		fail(w, r, http.StatusBadRequest, "invalid_status", "unknown review status")
		return
	}
	var items []*model.ReviewItem
	if err := s.st.View(func(st *store.State) error {
		for _, ri := range st.ReviewItems {
			if statusFilter != "" && ri.Status != statusFilter {
				continue
			}
			items = append(items, ri)
		}
		return nil
	}); err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not list review items")
		return
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].ID < items[j].ID
	})
	if items == nil {
		items = []*model.ReviewItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"review_items": items})
}

type confirmReviewRequest struct {
	IntentID   string `json:"intent_id"`
	BindSender bool   `json:"bind_sender"`
}

func (s *Server) handleConfirmReview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req confirmReviewRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_json", "malformed request body")
		return
	}
	now := s.cfg.Clock.Now().UTC()
	var ri *model.ReviewItem
	var intent *model.Intent
	var match *model.Match
	var appErr *apiError
	err := s.st.Update(func(st *store.State) error {
		ri = st.ReviewItems[id]
		if ri == nil {
			appErr = &apiError{http.StatusNotFound, "not_found", "review item not found"}
			return appErr
		}
		if ri.Status != model.ReviewStatusOpen {
			appErr = &apiError{http.StatusConflict, "review_already_resolved", "review item is already resolved"}
			return appErr
		}
		intentID := req.IntentID
		if intentID == "" {
			intentID = ri.IntentID
		}
		if intentID == "" {
			appErr = &apiError{http.StatusBadRequest, "missing_intent_id", "intent_id is required"}
			return appErr
		}
		intent = st.Intents[intentID]
		if intent == nil {
			appErr = &apiError{http.StatusNotFound, "not_found", "intent not found"}
			return appErr
		}
		alreadyConfirmed := intent.Status == model.IntentStatusConfirmed
		if !alreadyConfirmed && intent.Status != model.IntentStatusPending {
			appErr = &apiError{http.StatusConflict, "intent_not_pending", "intent is not pending"}
			return appErr
		}
		if !alreadyConfirmed {
			intent.Status = model.IntentStatusConfirmed
			intent.ConfirmedAt = &now
			match = &model.Match{
				ID:        model.NewID("match"),
				IntentID:  intent.ID,
				EventID:   ri.EventID,
				EventHash: ri.EventHash,
				Provider:  intent.Provider,
				Amount:    intent.Amount,
				Signal:    model.MatchSignalManualConfirm,
				Tier:      model.MatchTierManual,
				CreatedAt: now,
			}
			if req.BindSender && ri.SenderHint != "" {
				if binding := matching.BindSender(st, intent.Provider, ri.SenderHint, intent.ID, "manual_confirm", now); binding != nil {
					match.SenderBound = true
				}
			}
			st.Matches[match.ID] = match
			intent.MatchID = match.ID
			ri.MatchID = match.ID
		}
		ri.IntentID = intent.ID
		ri.Status = model.ReviewStatusConfirmed
		ri.ResolvedAt = &now
		if alreadyConfirmed {
			ri.ResolutionNote = "confirmed for reporting; intent was already confirmed (no second confirmation)"
		} else {
			ri.ResolutionNote = "manually confirmed"
		}
		return nil
	})
	if appErr != nil {
		fail(w, r, appErr.status, appErr.code, appErr.message)
		return
	}
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not confirm review item")
		return
	}
	if match != nil {
		if err := s.st.Update(func(st *store.State) error {
			// Same payload shape as automatic matches (matching.Engine):
			// {intent, match, event_id, late_match}.
			_, err := s.cfg.Dispatcher.Prepare(st, "payment.confirmed", match.ID, map[string]any{
				"intent": intent, "match": match, "event_id": match.EventID, "late_match": intent.LateMatch,
			})
			return err
		}); err != nil {
			s.logger.Warn("webhook_enqueue_failed", "review_id", id, "error", err)
		} else {
			s.cfg.Dispatcher.Wake()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"review_item": ri, "intent": intent, "match": match})
}

type dismissReviewRequest struct {
	Reason string `json:"reason"`
}

func (s *Server) handleDismissReview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req dismissReviewRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_json", "malformed request body")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" || len(reason) > 256 {
		fail(w, r, http.StatusBadRequest, "invalid_reason", "reason is required (max 256 chars)")
		return
	}
	now := s.cfg.Clock.Now().UTC()
	var ri *model.ReviewItem
	var appErr *apiError
	err := s.st.Update(func(st *store.State) error {
		ri = st.ReviewItems[id]
		if ri == nil {
			appErr = &apiError{http.StatusNotFound, "not_found", "review item not found"}
			return appErr
		}
		if ri.Status != model.ReviewStatusOpen {
			appErr = &apiError{http.StatusConflict, "review_already_resolved", "review item is already resolved"}
			return appErr
		}
		ri.Status = model.ReviewStatusDismissed
		ri.ResolvedAt = &now
		ri.ResolutionNote = reason
		return nil
	})
	if appErr != nil {
		fail(w, r, appErr.status, appErr.code, appErr.message)
		return
	}
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", "could not dismiss review item")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"review_item": ri})
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// ParseDevicePublicKey decodes a base64-encoded Ed25519 public key.
func ParseDevicePublicKey(b64 string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("api: invalid base64 device pubkey: %w", err)
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("api: device pubkey must be %d bytes", ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(b), nil
}

// TimingSafeEqual compares two strings without leaking length/contents.
func TimingSafeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
