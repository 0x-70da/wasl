package webhook

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0x-70da/wasl/internal/model"
	"github.com/0x-70da/wasl/internal/store"
	"github.com/0x-70da/wasl/internal/testutil"
)

const testSecret = "test-webhook-secret-not-a-real-secret"

func newDispatcher(t *testing.T, cfg Config, clock *testutil.Clock) *Dispatcher {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clock = clock
	cfg.Sleeper = testutil.NoopSleeper{}
	d, err := New(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSignAndVerify(t *testing.T) {
	body := []byte(`{"status":"ok"}`)
	ts := "1767268800"
	sig := Sign(testSecret, ts, body)
	if !VerifySignature(testSecret, ts, body, sig) {
		t.Fatal("valid signature rejected")
	}
	cases := []struct {
		name   string
		secret string
		ts     string
		body   []byte
		sig    string
	}{
		{"tampered body", testSecret, ts, []byte(`{"status":"bad"}`), sig},
		{"wrong timestamp", testSecret, "1767268801", body, sig},
		{"wrong secret", "other", ts, body, sig},
		{"empty header", testSecret, ts, body, ""},
		{"invalid header", testSecret, ts, body, "v1=deadbeef"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if VerifySignature(tc.secret, tc.ts, tc.body, tc.sig) {
				t.Fatal("signature unexpectedly verified")
			}
		})
	}
}

func TestValidateWebhookURL(t *testing.T) {
	resolver := func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "public.example.com":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		case "private.example.com":
			return []net.IP{net.ParseIP("10.1.2.3")}, nil
		case "mixed.example.com":
			return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("192.168.1.1")}, nil
		case "noip.example.com":
			return nil, nil
		default:
			return nil, errors.New("nxdomain")
		}
	}
	cases := []struct {
		name         string
		url          string
		allowPrivate bool
		wantErr      bool
	}{
		{"public https", "https://public.example.com/hook", false, false},
		{"public http", "http://public.example.com/hook", false, false},
		{"ipv4 loopback", "http://127.0.0.1:8080/hook", false, true},
		{"ipv6 loopback", "http://[::1]:8080/hook", false, true},
		{"private rfc1918", "http://10.0.0.5/hook", false, true},
		{"link local metadata", "http://169.254.169.254/latest", false, true},
		{"cgnat", "http://100.64.0.1/hook", false, true},
		{"unspecified", "http://0.0.0.0/hook", false, true},
		{"dns private", "http://private.example.com/hook", false, true},
		{"dns mixed", "http://mixed.example.com/hook", false, true},
		{"dns empty", "http://noip.example.com/hook", false, true},
		{"dns nxdomain", "http://missing.example.com/hook", false, true},
		{"ftp scheme", "ftp://public.example.com/hook", false, true},
		{"file scheme", "file:///etc/passwd", false, true},
		{"missing host", "http:///hook", false, true},
		{"allow private loopback", "http://127.0.0.1:8080/hook", true, false},
		{"allow private dns", "http://private.example.com/hook", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateWebhookURL(tc.url, tc.allowPrivate, resolver)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateWebhookURL(%q, allowPrivate=%v) = %v, wantErr=%v", tc.url, tc.allowPrivate, err, tc.wantErr)
			}
		})
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{URL: "http://127.0.0.1/hook", Secret: testSecret}, st); err == nil {
		t.Fatal("private URL should be rejected by default")
	}
	if _, err := New(Config{URL: "https://public.example.com/hook"}, st); err == nil {
		t.Fatal("missing secret should be rejected")
	}
	if _, err := New(Config{URL: "http://127.0.0.1/hook", Secret: testSecret, AllowPrivate: true}, st); err != nil {
		t.Fatalf("allowPrivate config rejected: %v", err)
	}
}

func TestRetryThenSuccess(t *testing.T) {
	var calls atomic.Int32
	var sigOK atomic.Bool
	sigOK.Store(true)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		ts := r.Header.Get(HeaderTimestamp)
		if !VerifySignature(testSecret, ts, body, r.Header.Get(HeaderSignature)) {
			sigOK.Store(false)
		}
		if r.Header.Get(HeaderEvent) != "payment.confirmed" || r.Header.Get(HeaderDelivery) == "" {
			sigOK.Store(false)
		}
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := testutil.NewClock(t0)
	d := newDispatcher(t, Config{
		URL:          server.URL,
		Secret:       testSecret,
		AllowPrivate: true,
		Schedule:     []time.Duration{0, time.Minute, 5 * time.Minute},
	}, clock)

	del, err := d.Enqueue("payment.confirmed", "intent_1", map[string]any{"intent_id": "intent_1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, step := range []struct {
		advance time.Duration
		status  string
		att     int
	}{
		{0, model.DeliveryStatusPending, 1},
		{time.Minute, model.DeliveryStatusPending, 2},
		{5 * time.Minute, model.DeliveryStatusDelivered, 3},
	} {
		clock.Advance(step.advance)
		if err := d.DeliverDue(ctx); err != nil {
			t.Fatal(err)
		}
		var got *model.WebhookDelivery
		_ = d.st.View(func(st *store.State) error { got = st.Deliveries[del.ID]; return nil })
		if got.Status != step.status || got.Attempts != step.att {
			t.Fatalf("after advance %v: status=%s attempts=%d, want %s/%d", step.advance, got.Status, got.Attempts, step.status, step.att)
		}
	}
	if calls.Load() != 3 || !sigOK.Load() {
		t.Fatalf("calls=%d signatures_valid=%v", calls.Load(), sigOK.Load())
	}
}

func TestDeadAfterExhaustion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := testutil.NewClock(t0)
	d := newDispatcher(t, Config{
		URL:          server.URL,
		Secret:       testSecret,
		AllowPrivate: true,
		Schedule:     []time.Duration{0, time.Minute, 5 * time.Minute},
	}, clock)
	del, err := d.Enqueue("payment.confirmed", "intent_1", map[string]any{"x": 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, advance := range []time.Duration{0, time.Minute, 5 * time.Minute} {
		clock.Advance(advance)
		if err := d.DeliverDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(24 * time.Hour)
	if err := d.DeliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	var got *model.WebhookDelivery
	_ = d.st.View(func(st *store.State) error { got = st.Deliveries[del.ID]; return nil })
	if got.Status != model.DeliveryStatusDead || got.Attempts != 3 || len(got.AttemptLog) != 3 {
		t.Fatalf("expected dead after 3 attempts, got %+v", got)
	}
}

// Regression (MVP-3): Run must survive Wake() interrupting its idle sleep.
// Previously the wake-cancel context error terminated Run, so the first
// enqueued delivery was never sent.
func TestRunDeliversAfterWake(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := New(Config{
		URL: srv.URL, Secret: testSecret, AllowPrivate: true,
		IdlePoll: 30 * time.Second, // long idle: only Wake can deliver promptly
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	time.Sleep(100 * time.Millisecond) // let Run reach idle sleep
	if _, err := d.Enqueue("payment.confirmed", "match_1", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if hits.Load() != 1 {
		t.Fatalf("webhook hits = %d, want 1 (dispatcher died on wake?)", hits.Load())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}
