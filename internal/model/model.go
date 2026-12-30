// Package model defines the domain types shared by the Wasl MVP-1 backend.
// Money is always represented as int64 minor units (piasters); decimal strings
// are used only at the API boundary.
package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

const (
	CurrencyEGP = "EGP"

	IntentStatusPending   = "pending"
	IntentStatusConfirmed = "confirmed"
	IntentStatusCancelled = "cancelled"

	TaggingModeAmountTag = "amount_tag"
	TaggingModeReference = "reference_only"

	ParseStatusParsed           = "parsed"
	ParseStatusUnparsed         = "unparsed"
	ParseStatusIgnoredDirection = "ignored_direction"

	DirectionCredit = "credit"
	DirectionDebit  = "debit"

	EventStatusAccepted = "accepted"
	EventStatusReview   = "review"
	EventStatusIgnored  = "ignored"

	ReviewStatusOpen      = "open"
	ReviewStatusConfirmed = "confirmed"
	ReviewStatusDismissed = "dismissed"

	MatchSignalTaggedAmount  = "tagged_amount"
	MatchSignalReference     = "reference_exact"
	MatchSignalScoring       = "scoring"
	MatchSignalManualConfirm = "manual_confirm"

	MatchTierDeterministic = "deterministic"
	MatchTierHigh          = "high"
	MatchTierManual        = "manual"

	DeliveryStatusPending   = "pending"
	DeliveryStatusInFlight  = "in_flight"
	DeliveryStatusDelivered = "delivered"
	DeliveryStatusDead      = "dead"

	// ReasonSpoofSuspect is raised for notifications from non-allowlisted packages.
	ReasonSpoofSuspect = "spoof_suspect"
)

var ErrInvalidAmount = errors.New("invalid amount")

// Intent is a payment request created by a merchant/integration.
type Intent struct {
	ID             string     `json:"id"`
	ExternalRef    string     `json:"external_ref"`
	IdempotencyKey string     `json:"idempotency_key,omitempty"`
	Provider       string     `json:"provider"`
	Currency       string     `json:"currency"`
	Amount         int64      `json:"amount"`      // piasters
	BaseAmount     int64      `json:"base_amount"` // whole pounds in piasters (tag = amount - base)
	Tag            string     `json:"tag,omitempty"`
	TaggingMode    string     `json:"tagging_mode"`
	ReferenceCode  string     `json:"reference_code"`
	PayerHint      string     `json:"payer_hint,omitempty"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	ConfirmedAt    *time.Time `json:"confirmed_at,omitempty"`
	CancelledAt    *time.Time `json:"cancelled_at,omitempty"`
	TagReleasedAt  *time.Time `json:"tag_released_at,omitempty"`
	MatchID        string     `json:"match_id,omitempty"`
	LateMatch      bool       `json:"late_match"`
}

// ParseResult holds the structured information extracted from a notification.
type ParseResult struct {
	Direction          string `json:"direction"`
	Amount             int64  `json:"amount,omitempty"` // piasters
	Currency           string `json:"currency,omitempty"`
	SenderHint         string `json:"sender_hint,omitempty"`
	ReferenceCandidate string `json:"reference_candidate,omitempty"`
}

// Event is an ingested, signed device notification.
type Event struct {
	ID                 string       `json:"id"`
	EventHash          string       `json:"event_hash"`
	DeviceID           string       `json:"device_id"`
	Provider           string       `json:"provider,omitempty"`
	SourcePackage      string       `json:"source_package"`
	OccurredAt         time.Time    `json:"occurred_at"`
	ReceivedAt         time.Time    `json:"received_at"`
	NotificationText   string       `json:"notification_text"`
	Timestamp          int64        `json:"timestamp"`
	Nonce              string       `json:"nonce"`
	ClockOffsetSeconds int64        `json:"clock_offset_seconds"`
	Signature          string       `json:"signature"`
	Direction          string       `json:"direction,omitempty"`
	ParseStatus        string       `json:"parse_status"`
	Parsed             *ParseResult `json:"parsed,omitempty"`
	Status             string       `json:"status"`
	MatchID            string       `json:"match_id,omitempty"`
	ReviewItemID       string       `json:"review_item_id,omitempty"`
	RejectReason       string       `json:"reject_reason,omitempty"`
}

// SignedEnvelope is the canonical set of fields covered by the device
// Ed25519 signature. Field order is alphabetical for deterministic JSON.
type SignedEnvelope struct {
	ClockOffsetSeconds int64  `json:"clock_offset_seconds"`
	DeviceID           string `json:"device_id"`
	EventID            string `json:"event_id"`
	Nonce              string `json:"nonce"`
	NotificationText   string `json:"notification_text"`
	OccurredAt         string `json:"occurred_at"`
	SourcePackage      string `json:"source_package"`
	Timestamp          int64  `json:"timestamp"`
}

// CanonicalEventJSON returns compact, deterministic JSON for the signed fields.
func CanonicalEventJSON(env SignedEnvelope) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(env); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Device is a registered Android agent identity. PublicKey is base64
// Ed25519 (32 bytes). The private key never leaves the phone.
type Device struct {
	ID         string     `json:"id"`
	PublicKey  string     `json:"public_key"`
	Label      string     `json:"label,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
}

// RegistrationEnvelope is the canonical set of fields covered by the
// proof-of-possession signature on device registration (alphabetical).
type RegistrationEnvelope struct {
	DeviceID  string `json:"device_id"`
	Label     string `json:"label"`
	PublicKey string `json:"public_key"`
	Timestamp int64  `json:"timestamp"`
}

// CanonicalRegistrationJSON returns compact deterministic JSON for registration.
func CanonicalRegistrationJSON(env RegistrationEnvelope) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(env); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ScoredCandidate records a candidate's scoring breakdown for manual review.
type ScoredCandidate struct {
	IntentID string `json:"intent_id"`
	Score    int    `json:"score"`
	Late     bool   `json:"late,omitempty"`
}

// Match records a deterministic or scored confirmation of an intent.
type Match struct {
	ID          string    `json:"id"`
	IntentID    string    `json:"intent_id"`
	EventID     string    `json:"event_id"`
	EventHash   string    `json:"event_hash"`
	Provider    string    `json:"provider"`
	Amount      int64     `json:"amount"`
	Signal      string    `json:"signal"`
	Tier        string    `json:"tier"`
	Score       int       `json:"score"`
	LateMatch   bool      `json:"late_match"`
	SenderBound bool      `json:"sender_bound"`
	CreatedAt   time.Time `json:"created_at"`
}

// ReviewItem is created whenever a notification cannot be safely auto-matched.
type ReviewItem struct {
	ID             string            `json:"id"`
	EventID        string            `json:"event_id,omitempty"`
	EventHash      string            `json:"event_hash,omitempty"`
	IntentID       string            `json:"intent_id,omitempty"`
	MatchID        string            `json:"match_id,omitempty"`
	Provider       string            `json:"provider,omitempty"`
	Amount         int64             `json:"amount,omitempty"`
	SenderHint     string            `json:"sender_hint,omitempty"`
	Reason         string            `json:"reason"`
	Status         string            `json:"status"`
	Score          int               `json:"score,omitempty"`
	Candidates     []ScoredCandidate `json:"candidates,omitempty"`
	ResolutionNote string            `json:"resolution_note,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	ResolvedAt     *time.Time        `json:"resolved_at,omitempty"`
}

// SenderBinding links a normalized sender to an intent for a provider.
type SenderBinding struct {
	Provider  string    `json:"provider"`
	Sender    string    `json:"sender"`
	IntentID  string    `json:"intent_id"`
	Source    string    `json:"source"` // deterministic_match | manual_confirm
	CreatedAt time.Time `json:"created_at"`
}

// DeliveryAttempt records one webhook delivery attempt (no secrets stored).
type DeliveryAttempt struct {
	At         time.Time `json:"at"`
	StatusCode int       `json:"status_code,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// WebhookDelivery is a persisted outbound webhook with retry state.
type WebhookDelivery struct {
	ID             string            `json:"id"`
	Event          string            `json:"event"`
	EventRef       string            `json:"event_ref,omitempty"`
	Payload        json.RawMessage   `json:"payload"`
	Status         string            `json:"status"`
	Attempts       int               `json:"attempts"`
	NextAttemptAt  time.Time         `json:"next_attempt_at"`
	LastStatusCode int               `json:"last_status_code,omitempty"`
	LastError      string            `json:"last_error,omitempty"`
	AttemptLog     []DeliveryAttempt `json:"attempt_log"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
}
