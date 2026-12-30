package parser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/0x-70da/wasl/internal/model"
)

type fixture struct {
	Name      string `json:"name"`
	Synthetic bool   `json:"synthetic"`
	Text      string `json:"text"`
	Want      struct {
		Status             string `json:"status"`
		Direction          string `json:"direction"`
		Amount             string `json:"amount"`
		Currency           string `json:"currency"`
		SenderHint         string `json:"sender_hint"`
		ReferenceCandidate string `json:"reference_candidate"`
	} `json:"want"`
}

func TestFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no parser fixtures found")
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var fx fixture
			if err := json.Unmarshal(b, &fx); err != nil {
				t.Fatal(err)
			}
			if !fx.Synthetic {
				t.Fatalf("fixture %s must be marked synthetic: true", file)
			}
			got := Parse(fx.Text)
			if got.Status != fx.Want.Status {
				t.Fatalf("status = %q, want %q", got.Status, fx.Want.Status)
			}
			if got.Parsed.Direction != fx.Want.Direction {
				t.Errorf("direction = %q, want %q", got.Parsed.Direction, fx.Want.Direction)
			}
			if got.Parsed.Currency != fx.Want.Currency {
				t.Errorf("currency = %q, want %q", got.Parsed.Currency, fx.Want.Currency)
			}
			if got.Parsed.SenderHint != fx.Want.SenderHint {
				t.Errorf("sender_hint = %q, want %q", got.Parsed.SenderHint, fx.Want.SenderHint)
			}
			if got.Parsed.ReferenceCandidate != fx.Want.ReferenceCandidate {
				t.Errorf("reference_candidate = %q, want %q", got.Parsed.ReferenceCandidate, fx.Want.ReferenceCandidate)
			}
			if fx.Want.Amount != "" {
				wantAmount, err := model.ParseAmount(fx.Want.Amount)
				if err != nil {
					t.Fatal(err)
				}
				if got.Parsed.Amount != wantAmount {
					t.Errorf("amount = %d, want %d", got.Parsed.Amount, wantAmount)
				}
			}
		})
	}
}

func TestNormalizeSender(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Ahmed  Ali", "ahmed ali"},
		{"+20 1012345678", "1012345678"},
		{"00201012345678", "1012345678"},
		{"01012345678", "1012345678"},
		{"محمود-حسن", "محمود حسن"},
	}
	for _, tc := range cases {
		if got := NormalizeSender(tc.in); got != tc.want {
			t.Errorf("NormalizeSender(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAmountTokenRejectsInvalid(t *testing.T) {
	cases := []string{"", "12.345", "1,2345", "1.2.3", "1,234.56.7", "abc"}
	for _, in := range cases {
		if _, ok := parseAmountToken(in); ok {
			t.Errorf("parseAmountToken(%q) unexpectedly succeeded", in)
		}
	}
}
