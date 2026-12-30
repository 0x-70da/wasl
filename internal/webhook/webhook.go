// Package webhook implements HMAC-signed outbound webhook delivery with
// persisted retry state and an SSRF guard.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/0x-70da/wasl/internal/model"
	"github.com/0x-70da/wasl/internal/store"
)

const (
	HeaderSignature = "X-Wasl-Signature"
	HeaderEvent     = "X-Wasl-Event"
	HeaderDelivery  = "X-Wasl-Delivery"
	HeaderTimestamp = "X-Wasl-Timestamp"
)

var DefaultSchedule = []time.Duration{
	0, time.Minute, 5 * time.Minute, 30 * time.Minute,
	2 * time.Hour, 6 * time.Hour, 24 * time.Hour,
}

// Clock and Sleeper make delivery timing deterministic in tests.
type Clock interface{ Now() time.Time }
type Sleeper interface {
	Sleep(context.Context, time.Duration) error
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

type systemSleeper struct{}

func (systemSleeper) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type Config struct {
	URL          string // empty disables webhook delivery
	Secret       string
	Schedule     []time.Duration
	AllowPrivate bool
	Client       *http.Client
	Clock        Clock
	Sleeper      Sleeper
	Resolve      func(context.Context, string) ([]net.IP, error)
	IdlePoll     time.Duration
}

// Dispatcher manages outbound deliveries backed by the store.
type Dispatcher struct {
	cfg  Config
	st   store.Store
	wake chan struct{}
}

// New validates configuration (including the SSRF guard) and constructs a
// Dispatcher. An empty URL disables outbound delivery.
func New(cfg Config, st store.Store) (*Dispatcher, error) {
	if st == nil {
		return nil, errors.New("webhook: store required")
	}
	if len(cfg.Schedule) == 0 {
		cfg.Schedule = append([]time.Duration(nil), DefaultSchedule...)
	}
	for _, d := range cfg.Schedule {
		if d < 0 {
			return nil, errors.New("webhook: negative retry delay")
		}
	}
	if cfg.Clock == nil {
		cfg.Clock = systemClock{}
	}
	if cfg.Sleeper == nil {
		cfg.Sleeper = systemSleeper{}
	}
	if cfg.IdlePoll <= 0 {
		cfg.IdlePoll = time.Second
	}
	if cfg.Resolve == nil {
		cfg.Resolve = defaultResolve
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 5 * time.Second}
	}
	if cfg.URL != "" {
		if cfg.Secret == "" {
			return nil, errors.New("webhook: secret required when URL is set")
		}
		if err := ValidateWebhookURL(cfg.URL, cfg.AllowPrivate, cfg.Resolve); err != nil {
			return nil, err
		}
	}
	return &Dispatcher{cfg: cfg, st: st, wake: make(chan struct{}, 1)}, nil
}

func defaultResolve(ctx context.Context, host string) ([]net.IP, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	return ips, nil
}

// Sign returns the X-Wasl-Signature value for a timestamp and body.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature checks the HMAC-SHA256 signature header.
func VerifySignature(secret, timestamp string, body []byte, header string) bool {
	if timestamp == "" || header == "" {
		return false
	}
	want := Sign(secret, timestamp, body)
	return hmac.Equal([]byte(want), []byte(header))
}

var (
	cgnat     = net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
	benchmark = net.IPNet{IP: net.IPv4(198, 18, 0, 0), Mask: net.CIDRMask(15, 32)}
)

// ValidateWebhookURL rejects non-http(s) URLs and private/non-global IPs
// unless allowPrivate is true.
func ValidateWebhookURL(raw string, allowPrivate bool, resolve func(context.Context, string) ([]net.IP, error)) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("webhook: invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("webhook: disallowed scheme %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("webhook: missing host")
	}
	check := func(ip net.IP) error {
		if ip == nil {
			return errors.New("webhook: invalid IP")
		}
		if ip4 := ip.To4(); ip4 != nil {
			ip = ip4
		}
		if ip.IsMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("webhook: unusable IP %s rejected", ip)
		}
		if !allowPrivate && (!ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsPrivate() || cgnat.Contains(ip) || benchmark.Contains(ip)) {
			return fmt.Errorf("webhook: non-public IP %s rejected", ip)
		}
		return nil
	}
	if literal := net.ParseIP(host); literal != nil {
		return check(literal)
	}
	if resolve == nil {
		resolve = defaultResolve
	}
	ips, err := resolve(context.Background(), host)
	if err != nil {
		return fmt.Errorf("webhook: resolve %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("webhook: no addresses for %q", host)
	}
	for _, ip := range ips {
		if err := check(ip); err != nil {
			return err
		}
	}
	return nil
}

// Prepare enqueues a delivery in the given state transaction. Returns nil
// when webhook delivery is disabled.
func (d *Dispatcher) Prepare(st *store.State, event, eventRef string, payload any) (*model.WebhookDelivery, error) {
	if d.cfg.URL == "" {
		return nil, nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("webhook: marshal payload: %w", err)
	}
	now := d.cfg.Clock.Now()
	del := &model.WebhookDelivery{
		ID:            model.NewID("del"),
		Event:         event,
		EventRef:      eventRef,
		Payload:       body,
		Status:        model.DeliveryStatusPending,
		Attempts:      0,
		NextAttemptAt: now.Add(d.cfg.Schedule[0]),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	st.Deliveries[del.ID] = del
	return del, nil
}

// Enqueue is a standalone convenience wrapper around Prepare.
func (d *Dispatcher) Enqueue(event, eventRef string, payload any) (*model.WebhookDelivery, error) {
	var out *model.WebhookDelivery
	err := d.st.Update(func(st *store.State) error {
		var err error
		out, err = d.Prepare(st, event, eventRef, payload)
		return err
	})
	if err == nil {
		d.Wake()
	}
	return out, err
}

// Wake interrupts an idle Run loop so newly enqueued deliveries are sent promptly.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// RecoverInFlight resets deliveries interrupted by a process crash.
func (d *Dispatcher) RecoverInFlight() error {
	now := d.cfg.Clock.Now()
	return d.st.Update(func(st *store.State) error {
		for _, del := range st.Deliveries {
			if del.Status == model.DeliveryStatusInFlight {
				del.Status = model.DeliveryStatusPending
				del.NextAttemptAt = now
				del.UpdatedAt = now
			}
		}
		return nil
	})
}

// DeliverDue sends all deliveries whose next attempt is due, updating the
// persisted delivery log and retry schedule.
func (d *Dispatcher) DeliverDue(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		del, err := d.claimDue()
		if err != nil {
			return err
		}
		if del == nil {
			return nil
		}
		if err := d.attempt(ctx, del); err != nil {
			return err
		}
	}
}

func (d *Dispatcher) claimDue() (*model.WebhookDelivery, error) {
	now := d.cfg.Clock.Now()
	var claimed *model.WebhookDelivery
	err := d.st.Update(func(st *store.State) error {
		var best *model.WebhookDelivery
		for _, del := range st.Deliveries {
			if del.Status != model.DeliveryStatusPending || del.NextAttemptAt.After(now) {
				continue
			}
			if best == nil || del.NextAttemptAt.Before(best.NextAttemptAt) ||
				(del.NextAttemptAt.Equal(best.NextAttemptAt) && del.ID < best.ID) {
				best = del
			}
		}
		if best == nil {
			return nil
		}
		best.Status = model.DeliveryStatusInFlight
		best.UpdatedAt = now
		clone := *best
		clone.Payload = append(json.RawMessage(nil), best.Payload...)
		clone.AttemptLog = append([]model.DeliveryAttempt(nil), best.AttemptLog...)
		claimed = &clone
		return nil
	})
	return claimed, err
}

func (d *Dispatcher) attempt(ctx context.Context, del *model.WebhookDelivery) error {
	attemptAt := d.cfg.Clock.Now()
	timestamp := strconv.FormatInt(attemptAt.Unix(), 10)
	sig := Sign(d.cfg.Secret, timestamp, del.Payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.URL, bytes.NewReader(del.Payload))
	if err != nil {
		return d.record(del, attemptAt, 0, err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderSignature, sig)
	req.Header.Set(HeaderEvent, del.Event)
	req.Header.Set(HeaderDelivery, del.ID)
	req.Header.Set(HeaderTimestamp, timestamp)

	resp, err := d.cfg.Client.Do(req)
	if err != nil {
		return d.record(del, attemptAt, 0, err.Error())
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return d.record(del, attemptAt, resp.StatusCode, fmt.Sprintf("http status %d", resp.StatusCode))
	}
	return d.record(del, attemptAt, resp.StatusCode, "")
}

func (d *Dispatcher) record(del *model.WebhookDelivery, at time.Time, statusCode int, errText string) error {
	now := d.cfg.Clock.Now()
	if len(errText) > 256 {
		errText = errText[:256]
	}
	return d.st.Update(func(st *store.State) error {
		cur, ok := st.Deliveries[del.ID]
		if !ok {
			return nil
		}
		cur.AttemptLog = append(cur.AttemptLog, model.DeliveryAttempt{
			At:         at,
			StatusCode: statusCode,
			Error:      errText,
		})
		cur.Attempts = len(cur.AttemptLog)
		cur.LastStatusCode = statusCode
		cur.LastError = errText
		cur.UpdatedAt = now
		attemptIdx := cur.Attempts - 1
		if errText == "" {
			cur.Status = model.DeliveryStatusDelivered
		} else if attemptIdx+1 < len(d.cfg.Schedule) {
			cur.Status = model.DeliveryStatusPending
			cur.NextAttemptAt = now.Add(d.cfg.Schedule[attemptIdx+1])
		} else {
			cur.Status = model.DeliveryStatusDead
		}
		return nil
	})
}

// Run processes due deliveries until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context) error {
	if err := d.RecoverInFlight(); err != nil {
		return err
	}
	for {
		if err := d.DeliverDue(ctx); err != nil && !errors.Is(err, context.Canceled) {
			// Store errors are logged by the caller; retry after the idle poll.
			_ = err
		}
		wait := d.nextWait()
		wctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-d.wake:
				cancel()
			case <-wctx.Done():
			}
		}()
		err := d.cfg.Sleeper.Sleep(wctx, wait)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		// context.Canceled here means Wake() interrupted the idle sleep:
		// loop around and deliver immediately. (Regression: returning on
		// wake-cancel killed the dispatcher after the first enqueue.)
	}
}

func (d *Dispatcher) nextWait() time.Duration {
	now := d.cfg.Clock.Now()
	wait := d.cfg.IdlePoll
	_ = d.st.View(func(st *store.State) error {
		for _, del := range st.Deliveries {
			if del.Status != model.DeliveryStatusPending {
				continue
			}
			rem := del.NextAttemptAt.Sub(now)
			if rem < 0 {
				rem = 0
			}
			if rem < wait {
				wait = rem
			}
		}
		return nil
	})
	return wait
}
