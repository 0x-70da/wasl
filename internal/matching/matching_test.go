package matching

import (
	"errors"
	"testing"
	"time"

	"github.com/0x-70da/wasl/internal/model"
	"github.com/0x-70da/wasl/internal/parser"
	"github.com/0x-70da/wasl/internal/store"
	"github.com/0x-70da/wasl/internal/testutil"
)

var baseTime = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func newEngine(t *testing.T, clock *testutil.Clock, tweak func(*Config)) *Engine {
	t.Helper()
	cfg := DefaultConfig(clock)
	if tweak != nil {
		tweak(&cfg)
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func addIntent(st *store.State, id, provider, amountStr string, created, expires time.Time, tag, ref, hint string) *model.Intent {
	amount, err := model.ParseAmount(amountStr)
	if err != nil {
		panic(err)
	}
	it := &model.Intent{
		ID:            id,
		Provider:      provider,
		Currency:      model.CurrencyEGP,
		Amount:        amount,
		BaseAmount:    amount - amount%100,
		Tag:           tag,
		TaggingMode:   model.TaggingModeAmountTag,
		ReferenceCode: ref,
		PayerHint:     hint,
		Status:        model.IntentStatusPending,
		CreatedAt:     created,
		ExpiresAt:     expires,
	}
	if tag == "" {
		it.TaggingMode = model.TaggingModeReference
	}
	st.Intents[id] = it
	return it
}

func creditEvent(id string, occurred time.Time, amountStr, sender, ref string) *model.Event {
	amount, err := model.ParseAmount(amountStr)
	if err != nil {
		panic(err)
	}
	return &model.Event{
		ID:            id,
		EventHash:     "hash-" + id,
		Provider:      "instapay",
		SourcePackage: "com.egyptianbanks.instapay",
		OccurredAt:    occurred,
		ReceivedAt:    occurred,
		ParseStatus:   model.ParseStatusParsed,
		Parsed: &model.ParseResult{
			Direction:          model.DirectionCredit,
			Amount:             amount,
			Currency:           model.CurrencyEGP,
			SenderHint:         sender,
			ReferenceCandidate: ref,
		},
	}
}

func TestAllocateTag(t *testing.T) {
	clock := testutil.NewClock(baseTime)
	e := newEngine(t, clock, nil)

	st := store.NewState()
	tag, ref, mode, err := e.AllocateTag(st, "instapay", 10000, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if tag == "" || len(tag) != 2 || mode != model.TaggingModeAmountTag || ref == "" {
		t.Fatalf("unexpected allocation: tag=%q ref=%q mode=%q", tag, ref, mode)
	}
	it := addIntent(st, "intent_a", "instapay", "100."+tag, baseTime, baseTime.Add(time.Hour), tag, ref, "")
	_ = it

	// Whole-pound-only provider gets reference_only and no fraction tag.
	tag2, ref2, mode2, err := e.AllocateTag(st, "vodafone_cash", 10000, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if tag2 != "" || mode2 != model.TaggingModeReference || ref2 == "" {
		t.Fatalf("vodafone_cash allocation = (%q,%q,%q), want no tag", tag2, ref2, mode2)
	}

	// Tag exhaustion with a tiny range.
	tiny := newEngine(t, clock, func(c *Config) { c.TagMin, c.TagMax = 1, 2 })
	st2 := store.NewState()
	for i := 0; i < 2; i++ {
		tag, ref, _, err := tiny.AllocateTag(st2, "instapay", 50000, clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		addIntent(st2, "it"+string(rune('a'+i)), "instapay", "500."+tag, baseTime, baseTime.Add(time.Hour), tag, ref, "")
	}
	if _, _, _, err := tiny.AllocateTag(st2, "instapay", 50000, clock.Now()); !errors.Is(err, ErrTagExhausted) {
		t.Fatalf("want ErrTagExhausted, got %v", err)
	}
	// A different base amount still has free tags.
	if tag, _, _, err := tiny.AllocateTag(st2, "instapay", 60000, clock.Now()); err != nil || tag == "" {
		t.Fatalf("different base amount should have free tags: tag=%q err=%v", tag, err)
	}
}

func TestTagCooldownAfterCancel(t *testing.T) {
	clock := testutil.NewClock(baseTime)
	e := newEngine(t, clock, func(c *Config) { c.TagMin, c.TagMax = 1, 1; c.TagCooldown = 24 * time.Hour })
	st := store.NewState()
	tag, ref, _, err := e.AllocateTag(st, "instapay", 10000, clock.Now())
	if err != nil || tag != "01" {
		t.Fatalf("tag=%q err=%v", tag, err)
	}
	it := addIntent(st, "intent_a", "instapay", "100.01", baseTime, baseTime.Add(time.Hour), tag, ref, "")
	now := baseTime.Add(30 * time.Minute)
	clock.Set(now)
	it.Status = model.IntentStatusCancelled
	cancelled := now
	it.CancelledAt = &cancelled
	it.TagReleasedAt = &cancelled

	if _, _, _, err := e.AllocateTag(st, "instapay", 10000, clock.Now()); !errors.Is(err, ErrTagExhausted) {
		t.Fatalf("tag should remain reserved during cooldown, got %v", err)
	}
	clock.Advance(24 * time.Hour)
	tag2, _, _, err := e.AllocateTag(st, "instapay", 10000, clock.Now())
	if err != nil || tag2 != "01" {
		t.Fatalf("tag should be released after cooldown: tag=%q err=%v", tag2, err)
	}
}

func TestDeterministicAndEdgeCases(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock)
		event      func() *model.Event
		wantSignal string
		wantReason string
		wantLate   bool
		wantBound  bool
	}{
		{
			name: "tagged_amount_exact",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.07", baseTime, baseTime.Add(time.Hour), "07", "WSL-AAAA", "")
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(time.Minute), "100.07", "Ahmed Ali", "") },
			wantSignal: model.MatchSignalTaggedAmount,
			wantBound:  true,
		},
		{
			name: "reference_exact",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "200.00", baseTime, baseTime.Add(time.Hour), "", "WSL-BBBB", "")
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(time.Minute), "200.00", "Mona", "WSL-BBBB") },
			wantSignal: model.MatchSignalReference,
			wantBound:  true,
		},
		{
			name: "overpayment_with_reference",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "200.00", baseTime, baseTime.Add(time.Hour), "", "WSL-BBBB", "")
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(time.Minute), "250.00", "Mona", "WSL-BBBB") },
			wantReason: "confirmed_amount_mismatch",
		},
		{
			name: "underpayment_with_reference",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "200.00", baseTime, baseTime.Add(time.Hour), "", "WSL-BBBB", "")
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(time.Minute), "150.00", "Mona", "WSL-BBBB") },
			wantReason: "confirmed_amount_mismatch",
		},
		{
			name: "double_payment_of_confirmed_intent",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.07", baseTime, baseTime.Add(time.Hour), "07", "WSL-AAAA", "")
				out, err := e.ProcessEvent(st, creditEvent("e0", baseTime.Add(time.Minute), "100.07", "Ahmed", ""))
				if err != nil || out.Match == nil {
					t.Fatalf("first payment failed: %+v err=%v", out, err)
				}
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(2*time.Minute), "100.07", "Ahmed", "") },
			wantReason: "possible_duplicate_payment",
		},
		{
			name: "cancelled_intent_payment",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				it := addIntent(st, "a", "instapay", "100.07", baseTime, baseTime.Add(time.Hour), "07", "WSL-AAAA", "")
				it.Status = model.IntentStatusCancelled
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(time.Minute), "100.07", "Ahmed", "") },
			wantReason: "cancelled_intent_payment",
		},
		{
			name: "expired_intent_within_24h_grace",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.07", baseTime, baseTime.Add(30*time.Minute), "07", "WSL-AAAA", "")
				clock.Set(baseTime.Add(90 * time.Minute))
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(40*time.Minute), "100.07", "Ahmed", "") },
			wantSignal: model.MatchSignalTaggedAmount,
			wantLate:   true,
			wantBound:  true,
		},
		{
			name: "expired_intent_beyond_grace",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.07", baseTime, baseTime.Add(30*time.Minute), "07", "WSL-AAAA", "")
				clock.Set(baseTime.Add(26 * time.Hour))
			},
			event:      func() *model.Event { return creditEvent("e1", baseTime.Add(26*time.Hour), "100.07", "Ahmed", "") },
			wantReason: "expired_intent_payment",
		},
		{
			name: "conflicting_signals",
			setup: func(t *testing.T, e *Engine, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.07", baseTime, baseTime.Add(time.Hour), "07", "WSL-AAAA", "")
				addIntent(st, "b", "instapay", "300.00", baseTime, baseTime.Add(time.Hour), "", "WSL-BBBB", "")
			},
			event: func() *model.Event {
				return creditEvent("e1", baseTime.Add(time.Minute), "100.07", "Ahmed", "WSL-BBBB")
			},
			wantReason: "conflicting_signals",
		},
		{
			name: "unparsed_notification",
			event: func() *model.Event {
				ev := creditEvent("e1", baseTime, "100.00", "", "")
				ev.ParseStatus = model.ParseStatusUnparsed
				ev.Parsed = nil
				return ev
			},
			wantReason: "unparsed_notification",
		},
		{
			name: "debit_ignored",
			event: func() *model.Event {
				ev := creditEvent("e1", baseTime, "100.00", "", "")
				ev.ParseStatus = model.ParseStatusIgnoredDirection
				ev.Parsed = &model.ParseResult{Direction: model.DirectionDebit}
				return ev
			},
		},
		{
			name: "unsupported_currency",
			event: func() *model.Event {
				ev := creditEvent("e1", baseTime, "100.00", "John", "")
				ev.Parsed.Currency = "USD"
				return ev
			},
			wantReason: "unsupported_currency",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := testutil.NewClock(baseTime)
			e := newEngine(t, clock, nil)
			st := store.NewState()
			if tc.setup != nil {
				tc.setup(t, e, st, clock)
			}
			out, err := e.ProcessEvent(st, tc.event())
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantSignal != "" {
				if out.Match == nil || out.Match.Signal != tc.wantSignal {
					t.Fatalf("match = %+v, want signal %q (review=%+v)", out.Match, tc.wantSignal, out.Review)
				}
				intent := st.Intents[out.Match.IntentID]
				if intent.Status != model.IntentStatusConfirmed || intent.MatchID != out.Match.ID {
					t.Fatalf("intent not confirmed: %+v", intent)
				}
				if out.Match.LateMatch != tc.wantLate || intent.LateMatch != tc.wantLate {
					t.Errorf("late_match = %v / %v, want %v", out.Match.LateMatch, intent.LateMatch, tc.wantLate)
				}
				if tc.wantLate && (out.Review == nil || out.Review.Reason != "late_match") {
					t.Errorf("expected late_match review flag, got %+v", out.Review)
				}
				wantBound := tc.wantBound
				if got := len(st.SenderBindings); (got > 0) != wantBound {
					t.Errorf("sender bindings count = %d, wantBound=%v", got, wantBound)
				}
			} else {
				if out.Match != nil {
					t.Fatalf("unexpected match: %+v", out.Match)
				}
				if tc.wantReason != "" {
					if out.Review == nil || out.Review.Reason != tc.wantReason {
						t.Fatalf("review = %+v, want reason %q", out.Review, tc.wantReason)
					}
				} else if out.Review != nil {
					t.Fatalf("unexpected review: %+v", out.Review)
				}
			}
		})
	}
}

func TestScoring(t *testing.T) {
	cases := []struct {
		name        string
		setup       func(t *testing.T, st *store.State, clock *testutil.Clock)
		event       *model.Event
		wantTier    string
		wantReason  string
		wantScore   int
		wantBinding int
	}{
		{
			name: "high_confidence_known_sender_ignoring_reference",
			setup: func(t *testing.T, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.00", baseTime, baseTime.Add(time.Hour), "", "WSL-AAAA", "Ahmed Ali")
				BindSender(st, "instapay", "Ahmed Ali", "a", "manual_confirm", baseTime)
			},
			event:       creditEvent("e1", baseTime.Add(time.Minute), "100.00", "Ahmed Ali", ""),
			wantTier:    model.MatchTierHigh,
			wantScore:   110, // 40 amount + 35 known sender + 15 hint + 10 in-window + 10 single
			wantBinding: 1,
		},
		{
			name: "ambiguous_same_amount_concurrent",
			setup: func(t *testing.T, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.00", baseTime, baseTime.Add(time.Hour), "", "WSL-AAAA", "")
				addIntent(st, "b", "instapay", "100.00", baseTime.Add(time.Second), baseTime.Add(time.Hour), "", "WSL-BBBB", "")
			},
			event:      creditEvent("e1", baseTime.Add(time.Minute), "100.00", "Stranger", ""),
			wantReason: "low_confidence",
			wantScore:  50,
		},
		{
			name: "sender_bound_to_different_payer_penalty",
			setup: func(t *testing.T, st *store.State, clock *testutil.Clock) {
				other := addIntent(st, "a", "instapay", "100.00", baseTime, baseTime.Add(time.Hour), "", "WSL-AAAA", "")
				other.Status = model.IntentStatusCancelled
				BindSender(st, "instapay", "Ahmed Ali", "a", "deterministic_match", baseTime)
				addIntent(st, "b", "instapay", "100.00", baseTime, baseTime.Add(time.Hour), "", "WSL-BBBB", "")
			},
			event:      creditEvent("e1", baseTime.Add(time.Minute), "100.00", "Ahmed Ali", ""),
			wantReason: "low_confidence",
			wantScore:  10, // 40 + 10 in-window + 10 single - 50 bound elsewhere
		},
		{
			name: "overpayment_without_deterministic_signal",
			setup: func(t *testing.T, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.00", baseTime, baseTime.Add(time.Hour), "", "WSL-AAAA", "")
			},
			event:      creditEvent("e1", baseTime.Add(time.Minute), "150.00", "Stranger", ""),
			wantReason: "low_confidence",
			wantScore:  -10, // -30 + 10 in-window + 10 single
		},
		{
			name: "underpayment_without_deterministic_signal",
			setup: func(t *testing.T, st *store.State, clock *testutil.Clock) {
				addIntent(st, "a", "instapay", "100.00", baseTime, baseTime.Add(time.Hour), "", "WSL-AAAA", "")
			},
			event:      creditEvent("e1", baseTime.Add(time.Minute), "80.00", "Stranger", ""),
			wantReason: "low_confidence",
			wantScore:  -10,
		},
		{
			name:       "no_candidate",
			event:      creditEvent("e1", baseTime.Add(time.Minute), "100.00", "Stranger", ""),
			wantReason: "no_candidate",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := testutil.NewClock(baseTime)
			e := newEngine(t, clock, nil)
			st := store.NewState()
			if tc.setup != nil {
				tc.setup(t, st, clock)
			}
			out, err := e.ProcessEvent(st, tc.event)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantTier != "" {
				if out.Match == nil || out.Match.Tier != tc.wantTier || out.Match.Score != tc.wantScore {
					t.Fatalf("match = %+v, want tier=%s score=%d", out.Match, tc.wantTier, tc.wantScore)
				}
				if out.Match.SenderBound {
					t.Errorf("scoring confirm must not create a sender binding")
				}
				if len(st.SenderBindings) != tc.wantBinding {
					t.Errorf("bindings = %d, want %d", len(st.SenderBindings), tc.wantBinding)
				}
				if st.SenderBindings[bindingKey("instapay", parser.NormalizeSender("Ahmed Ali"))].Source != "manual_confirm" {
					t.Errorf("existing sender binding source was overwritten")
				}
				return
			}
			if out.Match != nil {
				t.Fatalf("unexpected match: %+v", out.Match)
			}
			if out.Review == nil || out.Review.Reason != tc.wantReason || out.Review.Score != tc.wantScore {
				t.Fatalf("review = %+v, want reason=%q score=%d", out.Review, tc.wantReason, tc.wantScore)
			}
		})
	}
}
