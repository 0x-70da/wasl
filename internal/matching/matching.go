// Package matching implements Wasl MVP-1 payment match selection, tag
// allocation and manual-review flagging.
package matching

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/0x-70da/wasl/internal/model"
	"github.com/0x-70da/wasl/internal/parser"
	"github.com/0x-70da/wasl/internal/store"
)

var ErrTagExhausted = errors.New("matching: no free amount tag")

// Clock provides the current time for expiry, cooldown and grace checks.
type Clock interface{ Now() time.Time }

// Config holds matching thresholds and timings.
type Config struct {
	Clock           Clock
	TagCooldown     time.Duration
	TagMin          int
	TagMax          int
	LateGrace       time.Duration
	ClockTolerance  time.Duration
	BaseAmount      int
	KnownSender     int
	HintResemblance int
	InWindow        int
	SingleCandidate int
	AmountDiffers   int
	BoundToOther    int
	HighThreshold   int
	MarginThreshold int
}

func DefaultConfig(clock Clock) Config {
	return Config{
		Clock:           clock,
		TagCooldown:     24 * time.Hour,
		TagMin:          1,
		TagMax:          99,
		LateGrace:       24 * time.Hour,
		ClockTolerance:  5 * time.Minute,
		BaseAmount:      40,
		KnownSender:     35,
		HintResemblance: 15,
		InWindow:        10,
		SingleCandidate: 10,
		AmountDiffers:   -30,
		BoundToOther:    -50,
		HighThreshold:   80,
		MarginThreshold: 20,
	}
}

// WebhookEvent is a webhook to enqueue alongside a state transition.
type WebhookEvent struct {
	Name    string
	Payload any
}

// Outcome describes the state change produced by ProcessEvent.
type Outcome struct {
	Match         *model.Match
	Review        *model.ReviewItem
	WebhookEvents []WebhookEvent
}

// Engine evaluates notifications against stored intents.
type Engine struct{ cfg Config }

func New(cfg Config) (*Engine, error) {
	if cfg.Clock == nil {
		return nil, errors.New("matching: clock required")
	}
	if cfg.TagMin < 1 || cfg.TagMax < cfg.TagMin || cfg.TagMax > 99 {
		return nil, errors.New("matching: invalid tag range (must be within 1..99)")
	}
	if cfg.TagCooldown < 0 || cfg.LateGrace < 0 {
		return nil, errors.New("matching: negative duration")
	}
	return &Engine{cfg: cfg}, nil
}

// NewReferenceCode creates a random human-readable reference code.
func NewReferenceCode() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("wasl: crypto/rand unavailable: " + err.Error())
	}
	return "WSL-" + strings.ToUpper(hex.EncodeToString(b[:]))
}

// AllocateTag assigns a free tag in [TagMin, TagMax] for
// (provider, baseAmount). Tagged amounts are only allocated when the provider
// supports fractional amounts; otherwise tagging mode is reference_only.
// If the requested amount already carries a fractional part, that fraction
// IS the tag: it is used as-is when free, and allocation fails with
// ErrTagExhausted when another intent holds it. For a whole-pound amount a
// random free tag is assigned and the caller must set the intent amount to
// baseAmount+tag so the payer-visible amount matches the tag.
func (e *Engine) AllocateTag(st *store.State, provider string, amount int64, now time.Time) (tag, referenceCode, mode string, err error) {
	p, ok := model.LookupProvider(provider)
	if !ok {
		return "", "", "", fmt.Errorf("matching: unknown provider %q", provider)
	}
	referenceCode = NewReferenceCode()
	if !p.SupportsFractionalAmounts {
		return "", referenceCode, model.TaggingModeReference, nil
	}
	baseAmount := amount - amount%100
	occupied := map[string]bool{}
	for _, it := range st.Intents {
		if it.Provider != provider || it.BaseAmount != baseAmount || it.Tag == "" {
			continue
		}
		switch it.Status {
		case model.IntentStatusPending, model.IntentStatusConfirmed:
			occupied[it.Tag] = true
		default:
			released := it.TagReleasedAt
			if released == nil {
				released = it.CancelledAt
			}
			if released == nil || now.Before(released.Add(e.cfg.TagCooldown)) {
				occupied[it.Tag] = true
			}
		}
	}
	if frac := amount % 100; frac != 0 {
		t := formatTag(int(frac))
		if int(frac) < e.cfg.TagMin || int(frac) > e.cfg.TagMax || occupied[t] {
			return "", "", "", ErrTagExhausted
		}
		return t, referenceCode, model.TaggingModeAmountTag, nil
	}
	var free []string
	for n := e.cfg.TagMin; n <= e.cfg.TagMax; n++ {
		t := formatTag(n)
		if !occupied[t] {
			free = append(free, t)
		}
	}
	if len(free) == 0 {
		return "", "", "", ErrTagExhausted
	}
	idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(free))))
	if err != nil {
		return "", "", "", err
	}
	return free[idx.Int64()], referenceCode, model.TaggingModeAmountTag, nil
}

func formatTag(n int) string {
	if n < 10 {
		return "0" + fmt.Sprintf("%d", n)
	}
	return fmt.Sprintf("%d", n)
}

// CreateReview inserts a manual-review item and links it to the event.
func CreateReview(st *store.State, ev *model.Event, intentID, reason string, score int, candidates []model.ScoredCandidate, now time.Time) *model.ReviewItem {
	amount := int64(0)
	sender := ""
	if ev.Parsed != nil {
		amount = ev.Parsed.Amount
		sender = ev.Parsed.SenderHint
	}
	ri := &model.ReviewItem{
		ID:         model.NewID("rev"),
		EventID:    ev.ID,
		EventHash:  ev.EventHash,
		IntentID:   intentID,
		Provider:   ev.Provider,
		Amount:     amount,
		SenderHint: sender,
		Reason:     reason,
		Status:     model.ReviewStatusOpen,
		Score:      score,
		Candidates: candidates,
		CreatedAt:  now,
	}
	st.ReviewItems[ri.ID] = ri
	ev.Status = model.EventStatusReview
	ev.ReviewItemID = ri.ID
	return ri
}

// ProcessEvent evaluates an already-verified, deduplicated credit notification.
// It mutates state in place; callers must invoke it inside store.Update.
func (e *Engine) ProcessEvent(st *store.State, ev *model.Event) (Outcome, error) {
	var out Outcome
	now := e.cfg.Clock.Now()

	if ev.ParseStatus == model.ParseStatusIgnoredDirection {
		ev.Status = model.EventStatusIgnored
		return out, nil
	}
	if ev.ParseStatus != model.ParseStatusParsed || ev.Parsed == nil {
		ri := CreateReview(st, ev, "", "unparsed_notification", 0, nil, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}
	p := ev.Parsed
	if p.Currency != "" && p.Currency != model.CurrencyEGP {
		ri := CreateReview(st, ev, "", "unsupported_currency", 0, nil, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}
	prov, ok := model.LookupProvider(ev.Provider)
	if !ok || !prov.ParserAvailable {
		ri := CreateReview(st, ev, "", "unsupported_provider", 0, nil, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}

	// Deterministic signals: tagged amount (fractional providers) and exact reference.
	tagIntent := e.findTaggedIntent(st, ev, prov)
	refIntent := e.findReferenceIntent(st, ev)

	target := tagIntent
	signal := model.MatchSignalTaggedAmount
	if refIntent != nil && (target == nil || refIntent.ID == target.ID) {
		if target == nil {
			target = refIntent
			signal = model.MatchSignalReference
		}
	}
	if tagIntent != nil && refIntent != nil && tagIntent.ID != refIntent.ID {
		ri := CreateReview(st, ev, "", "conflicting_signals", 0, nil, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}

	if target != nil {
		return e.handleDeterministic(st, ev, target, signal, now)
	}
	return e.handleScoring(st, ev, now)
}

func (e *Engine) findTaggedIntent(st *store.State, ev *model.Event, prov model.Provider) *model.Intent {
	if !prov.SupportsFractionalAmounts || ev.Parsed.Amount%100 == 0 {
		return nil
	}
	var hits []*model.Intent
	for _, it := range st.Intents {
		if it.Provider == ev.Provider && it.Tag != "" && it.Amount == ev.Parsed.Amount {
			hits = append(hits, it)
		}
	}
	if len(hits) != 1 {
		return nil
	}
	return hits[0]
}

func (e *Engine) findReferenceIntent(st *store.State, ev *model.Event) *model.Intent {
	ref := parser.NormalizeReference(ev.Parsed.ReferenceCandidate)
	if ref == "" {
		return nil
	}
	var hits []*model.Intent
	for _, it := range st.Intents {
		if it.Provider == ev.Provider && parser.NormalizeReference(it.ReferenceCode) == ref {
			hits = append(hits, it)
		}
	}
	if len(hits) != 1 {
		return nil
	}
	return hits[0]
}

func (e *Engine) handleDeterministic(st *store.State, ev *model.Event, target *model.Intent, signal string, now time.Time) (Outcome, error) {
	var out Outcome
	review := func(reason string) (Outcome, error) {
		ri := CreateReview(st, ev, target.ID, reason, 100, nil, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}

	if target.Status != model.IntentStatusPending {
		switch target.Status {
		case model.IntentStatusConfirmed:
			return review("possible_duplicate_payment")
		case model.IntentStatusCancelled:
			return review("cancelled_intent_payment")
		default:
			return review("expired_intent_payment")
		}
	}
	if ev.OccurredAt.Before(target.CreatedAt.Add(-e.cfg.ClockTolerance)) {
		return review("event_before_intent")
	}
	late := now.After(target.ExpiresAt)
	if late && (ev.OccurredAt.After(target.ExpiresAt.Add(e.cfg.LateGrace)) || now.After(target.ExpiresAt.Add(e.cfg.LateGrace))) {
		return review("expired_intent_payment")
	}
	if signal == model.MatchSignalReference && ev.Parsed.Amount != target.Amount {
		return review("confirmed_amount_mismatch")
	}
	// Guard against a reused tag after cooldown when a late payment for a
	// cancelled/confirmed intent with the exact same amount arrives.
	if signal == model.MatchSignalTaggedAmount && e.hasAmbiguousTagHistory(st, ev, target.ID, now) {
		return review("tag_collision_suspect")
	}

	match := &model.Match{
		ID:        model.NewID("match"),
		IntentID:  target.ID,
		EventID:   ev.ID,
		EventHash: ev.EventHash,
		Provider:  ev.Provider,
		Amount:    ev.Parsed.Amount,
		Signal:    signal,
		Tier:      model.MatchTierDeterministic,
		Score:     100,
		LateMatch: late,
		CreatedAt: now,
	}
	if ev.Parsed.SenderHint != "" {
		BindSender(st, ev.Provider, ev.Parsed.SenderHint, target.ID, "deterministic_match", now)
		match.SenderBound = true
	}
	st.Matches[match.ID] = match
	target.Status = model.IntentStatusConfirmed
	target.ConfirmedAt = &now
	target.MatchID = match.ID
	target.LateMatch = late
	ev.Status = model.EventStatusAccepted
	ev.MatchID = match.ID
	out.Match = match
	out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{
		Name:    "payment.confirmed",
		Payload: map[string]any{"intent": target, "match": match, "event_id": ev.ID, "late_match": late},
	})
	if late {
		ri := CreateReview(st, ev, target.ID, "late_match", match.Score, nil, now)
		ri.MatchID = match.ID
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
	}
	return out, nil
}

func (e *Engine) hasAmbiguousTagHistory(st *store.State, ev *model.Event, targetID string, now time.Time) bool {
	for _, it := range st.Intents {
		if it.ID == targetID || it.Provider != ev.Provider || it.Amount != ev.Parsed.Amount {
			continue
		}
		if it.Status == model.IntentStatusPending {
			continue
		}
		if !ev.OccurredAt.Before(it.CreatedAt.Add(-e.cfg.ClockTolerance)) &&
			!ev.OccurredAt.After(it.ExpiresAt.Add(e.cfg.LateGrace)) {
			return true
		}
	}
	return false
}

func (e *Engine) handleScoring(st *store.State, ev *model.Event, now time.Time) (Outcome, error) {
	var out Outcome
	sender := parser.NormalizeSender(ev.Parsed.SenderHint)
	binding := lookupBinding(st, ev.Provider, sender)

	// A second payment from a bound sender with the same amount as an already
	// confirmed intent must never confirm a different pending intent.
	for _, it := range st.Intents {
		if it.Provider != ev.Provider || it.Status != model.IntentStatusConfirmed {
			continue
		}
		if it.Amount == ev.Parsed.Amount && (binding != nil && binding.IntentID == it.ID) {
			ri := CreateReview(st, ev, it.ID, "possible_duplicate_payment", 0, nil, now)
			out.Review = ri
			out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
			return out, nil
		}
	}

	var candidates []*model.Intent
	for _, it := range st.Intents {
		if it.Provider != ev.Provider || it.Status != model.IntentStatusPending {
			continue
		}
		if ev.OccurredAt.Before(it.CreatedAt.Add(-e.cfg.ClockTolerance)) {
			continue
		}
		if ev.OccurredAt.After(it.ExpiresAt.Add(e.cfg.LateGrace)) || now.After(it.ExpiresAt.Add(e.cfg.LateGrace)) {
			continue
		}
		candidates = append(candidates, it)
	}
	if len(candidates) == 0 {
		ri := CreateReview(st, ev, "", "no_candidate", 0, nil, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}

	scored := make([]model.ScoredCandidate, 0, len(candidates))
	byID := make(map[string]*model.Intent, len(candidates))
	for _, it := range candidates {
		byID[it.ID] = it
		score := 0
		if ev.Parsed.Amount == it.Amount {
			score += e.cfg.BaseAmount
		} else {
			score += e.cfg.AmountDiffers
		}
		if binding != nil && binding.IntentID == it.ID {
			score += e.cfg.KnownSender
		}
		if sender != "" && e.senderResembles(st, sender, it, ev.Provider) {
			score += e.cfg.HintResemblance
		}
		if !ev.OccurredAt.Before(it.CreatedAt) && !ev.OccurredAt.After(it.ExpiresAt) {
			score += e.cfg.InWindow
		}
		if len(candidates) == 1 {
			score += e.cfg.SingleCandidate
		}
		if binding != nil && binding.IntentID != it.ID {
			score += e.cfg.BoundToOther
		}
		scored = append(scored, model.ScoredCandidate{
			IntentID: it.ID,
			Score:    score,
			Late:     now.After(it.ExpiresAt),
		})
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		a, b := byID[scored[i].IntentID], byID[scored[j].IntentID]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})

	top := scored[0]
	runnerUp := 0
	if len(scored) > 1 {
		runnerUp = scored[1].Score
	}
	if top.Score < e.cfg.HighThreshold || top.Score-runnerUp < e.cfg.MarginThreshold {
		reason := "low_confidence"
		if top.Score >= e.cfg.HighThreshold {
			reason = "ambiguous_match"
		}
		ri := CreateReview(st, ev, top.IntentID, reason, top.Score, scored, now)
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
		return out, nil
	}

	target := byID[top.IntentID]
	late := now.After(target.ExpiresAt)
	match := &model.Match{
		ID:        model.NewID("match"),
		IntentID:  target.ID,
		EventID:   ev.ID,
		EventHash: ev.EventHash,
		Provider:  ev.Provider,
		Amount:    ev.Parsed.Amount,
		Signal:    model.MatchSignalScoring,
		Tier:      model.MatchTierHigh,
		Score:     top.Score,
		LateMatch: late,
		CreatedAt: now,
	}
	// Sender binding is intentionally NOT created for scoring-based confirms;
	// only deterministic matches or manual confirms may bind a sender.
	st.Matches[match.ID] = match
	target.Status = model.IntentStatusConfirmed
	target.ConfirmedAt = &now
	target.MatchID = match.ID
	target.LateMatch = late
	ev.Status = model.EventStatusAccepted
	ev.MatchID = match.ID
	out.Match = match
	out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{
		Name:    "payment.confirmed",
		Payload: map[string]any{"intent": target, "match": match, "event_id": ev.ID, "late_match": late},
	})
	if late {
		ri := CreateReview(st, ev, target.ID, "late_match", match.Score, nil, now)
		ri.MatchID = match.ID
		out.Review = ri
		out.WebhookEvents = append(out.WebhookEvents, WebhookEvent{Name: "review.created", Payload: ri})
	}
	return out, nil
}

func (e *Engine) senderResembles(st *store.State, sender string, intent *model.Intent, provider string) bool {
	hints := []string{}
	if intent.PayerHint != "" {
		hints = append(hints, intent.PayerHint)
	}
	for _, b := range st.SenderBindings {
		if b.Provider == provider && b.IntentID == intent.ID {
			hints = append(hints, b.Sender)
		}
	}
	for _, hint := range hints {
		if similar(sender, parser.NormalizeSender(hint)) {
			return true
		}
	}
	return false
}

func similar(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b || strings.Contains(a, b) || strings.Contains(b, a) {
		return true
	}
	tokens := strings.Fields(a)
	for _, tok := range tokens {
		if len([]rune(tok)) >= 3 && strings.Contains(b, tok) {
			return true
		}
	}
	return false
}

func bindingKey(provider, sender string) string {
	return provider + "\x00" + sender
}

func lookupBinding(st *store.State, provider, sender string) *model.SenderBinding {
	if sender == "" {
		return nil
	}
	return st.SenderBindings[bindingKey(provider, sender)]
}

// BindSender records a sender-to-intent binding. Only deterministic matches
// and manual confirmations may call this.
func BindSender(st *store.State, provider, rawSender, intentID, source string, now time.Time) *model.SenderBinding {
	sender := parser.NormalizeSender(rawSender)
	if sender == "" {
		return nil
	}
	b := &model.SenderBinding{
		Provider:  provider,
		Sender:    sender,
		IntentID:  intentID,
		Source:    source,
		CreatedAt: now,
	}
	st.SenderBindings[bindingKey(provider, sender)] = b
	return b
}
