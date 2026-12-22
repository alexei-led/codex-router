package config

import (
	"strings"
	"testing"
)

func TestConditionalPriceValidation(t *testing.T) {
	tests := []struct {
		name    string
		price   Price
		wantErr string
	}{
		{"valid conditional price", Price{Input: 8, CachedInput: 0.4, Output: 40, LongContextThreshold: 272_000, LongInput: 16, LongCachedInput: 0.8, LongOutput: 60}, ""},
		{"negative threshold", Price{LongContextThreshold: -1}, "longContextThreshold"},
		{"incomplete long rates", Price{Input: 8, CachedInput: 0.4, Output: 40, LongContextThreshold: 272_000, LongInput: 16}, "long-context pricing requires"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			cfg.Prices = map[string]Price{"example": tt.price}
			err := cfg.validatePrices()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validatePrices() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validatePrices() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}
