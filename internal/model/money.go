package model

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ParseAmount parses a decimal string (e.g. "100.07") into exact piasters.
// It never uses floating-point arithmetic and rejects more than 2 decimals.
func ParseAmount(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
	}
	whole, err := parseDigits(parts[0])
	if err != nil {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
	}
	var frac int64
	if len(parts) == 2 {
		if len(parts[1]) == 0 || len(parts[1]) > 2 {
			return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
		}
		frac, err = parseDigits(parts[1])
		if err != nil {
			return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
		}
		if len(parts[1]) == 1 {
			frac *= 10
		}
	}
	if whole > math.MaxInt64/100 {
		return 0, fmt.Errorf("%w: overflow", ErrInvalidAmount)
	}
	total := whole*100 + frac
	if total <= 0 {
		return 0, fmt.Errorf("%w: must be positive", ErrInvalidAmount)
	}
	return total, nil
}

func parseDigits(s string) (int64, error) {
	if s == "" {
		return 0, ErrInvalidAmount
	}
	var n int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, ErrInvalidAmount
		}
		d := int64(c - '0')
		if n > (math.MaxInt64-d)/10 {
			return 0, ErrInvalidAmount
		}
		n = n*10 + d
	}
	return n, nil
}

// FormatAmount renders piasters as a decimal string with exactly 2 decimals.
func FormatAmount(v int64) string {
	sign := ""
	if v < 0 {
		sign = "-"
		v = -v
	}
	return sign + strconv.FormatInt(v/100, 10) + "." + fmt.Sprintf("%02d", v%100)
}
