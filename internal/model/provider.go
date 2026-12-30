package model

import "sort"

// Provider describes a payment provider's MVP-1 capabilities.
type Provider struct {
	ID                        string   `json:"id"`
	Name                      string   `json:"name"`
	SupportsFractionalAmounts bool     `json:"supports_fractional_amounts"`
	ParserAvailable           bool     `json:"parser_available"`
	AllowedSourcePackages     []string `json:"allowed_source_packages,omitempty"`
}

// providers is the MVP-1 registry. Vodafone Cash is registered for its
// capability flag (whole pounds only) but has no notification parser shipped.
var providers = map[string]Provider{
	"instapay": {
		ID:                        "instapay",
		Name:                      "InstaPay",
		SupportsFractionalAmounts: true,
		ParserAvailable:           true,
		AllowedSourcePackages:     []string{"com.egyptianbanks.instapay"},
	},
	"vodafone_cash": {
		ID:                        "vodafone_cash",
		Name:                      "Vodafone Cash",
		SupportsFractionalAmounts: false,
		ParserAvailable:           false,
	},
}

// LookupProvider returns a registered provider by ID.
func LookupProvider(id string) (Provider, bool) {
	p, ok := providers[id]
	return p, ok
}

// Providers returns all registered providers in stable order.
func Providers() []Provider {
	ids := make([]string, 0, len(providers))
	for id := range providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Provider, 0, len(ids))
	for _, id := range ids {
		p := providers[id]
		p.AllowedSourcePackages = append([]string(nil), p.AllowedSourcePackages...)
		out = append(out, p)
	}
	return out
}
