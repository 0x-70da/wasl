package model

import (
	"strings"
	"testing"
)

func TestParseAmount(t *testing.T) {
	cases := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"100.07", 10007, false},
		{"100.7", 10070, false},
		{"100", 10000, false},
		{"0.01", 1, false},
		{" 1234.56 ", 123456, false},
		{"0", 0, true},
		{"-5.00", 0, true},
		{"+5.00", 0, true},
		{"100.007", 0, true},
		{"1.2.3", 0, true},
		{"abc", 0, true},
		{"", 0, true},
		{"1000000000000000000000.00", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseAmount(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseAmount(%q) err = %v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if err == nil && got != tc.want {
			t.Errorf("ParseAmount(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestFormatAmount(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{10007, "100.07"},
		{1, "0.01"},
		{10000, "100.00"},
		{-105, "-1.05"},
	}
	for _, tc := range cases {
		if got := FormatAmount(tc.in); got != tc.want {
			t.Errorf("FormatAmount(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCanonicalEventJSON(t *testing.T) {
	env := SignedEnvelope{
		ClockOffsetSeconds: 5,
		DeviceID:           "dev-1",
		EventID:            "evt-1",
		Nonce:              "nonce-1",
		NotificationText:   "Received <100.07> EGP",
		OccurredAt:         "2026-01-01T12:00:00Z",
		SourcePackage:      "com.egyptianbanks.instapay",
		Timestamp:          1767268800,
	}
	a, err := CanonicalEventJSON(env)
	if err != nil {
		t.Fatal(err)
	}
	b, err := CanonicalEventJSON(env)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) || strings.HasSuffix(string(a), "\n") {
		t.Fatalf("canonical JSON not compact/deterministic: %q", a)
	}
	if !strings.Contains(string(a), `"clock_offset_seconds":5`) {
		t.Errorf("expected canonical field order: %q", a)
	}
}

func TestProviderCapabilities(t *testing.T) {
	ip, ok := LookupProvider("instapay")
	if !ok || !ip.SupportsFractionalAmounts || !ip.ParserAvailable {
		t.Fatalf("instapay capabilities wrong: %+v", ip)
	}
	vc, ok := LookupProvider("vodafone_cash")
	if !ok || vc.SupportsFractionalAmounts || vc.ParserAvailable {
		t.Fatalf("vodafone_cash capabilities wrong: %+v", vc)
	}
	if _, ok := LookupProvider("unknown"); ok {
		t.Fatal("unknown provider should not resolve")
	}
	if len(Providers()) != 2 {
		t.Fatalf("want 2 registered providers, got %d", len(Providers()))
	}
}
