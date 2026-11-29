package main

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
)

// Scores are exact decimals from 0 to 5 with up to maxScoreDecimals digits
// after the point, so 3.1415 is kept and added up exactly as typed.
// Arithmetic uses math/big.Rat, so no floating-point rounding ever happens.

const (
	maxScore         = 5
	maxScoreDecimals = 10
	maxScoreInput    = 32 // characters, before any parsing
)

var (
	ErrScoreBlank     = errors.New("enter a score from 0 to 5")
	ErrScoreFormat    = errors.New("enter a number, like 4 or 3.75")
	ErrScoreRange     = errors.New("enter a number from 0 to 5")
	ErrScorePrecision = errors.New("use at most 10 digits after the decimal point")
)

// Score is a valid score in canonical form: no leading or trailing zeros
// beyond what's needed ("04.50" is "4.5", ".5" is "0.5", "5." is "5").
// The zero value is not a valid score; use ParseScore.
type Score struct {
	s string
}

// ParseScore accepts what a person might type into a number box: digits
// with an optional decimal point or comma (some phone keyboards only offer
// a comma), and surrounding spaces. Signs, exponents and thousands
// separators are rejected.
func ParseScore(in string) (Score, error) {
	if len(in) > maxScoreInput {
		return Score{}, ErrScoreFormat
	}
	in = strings.TrimSpace(in)
	if in == "" {
		return Score{}, ErrScoreBlank
	}
	in = strings.Replace(in, ",", ".", 1)
	intPart, frac, _ := strings.Cut(in, ".")
	if !allDigits(intPart) || !allDigits(frac) || (intPart == "" && frac == "") {
		return Score{}, ErrScoreFormat
	}
	intPart = strings.TrimLeft(intPart, "0")
	frac = strings.TrimRight(frac, "0")
	if len(frac) > maxScoreDecimals {
		return Score{}, ErrScorePrecision
	}
	if intPart == "" {
		intPart = "0"
	}
	if len(intPart) > 1 || intPart[0] > '0'+maxScore || (intPart[0] == '0'+maxScore && frac != "") {
		return Score{}, ErrScoreRange
	}
	if frac == "" {
		return Score{intPart}, nil
	}
	return Score{intPart + "." + frac}, nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (s Score) String() string { return s.s }

// IsZero reports whether s is the zero value (no score), not a score of 0.
func (s Score) IsZero() bool { return s.s == "" }

// Rat returns the exact value of s.
func (s Score) Rat() *big.Rat {
	r, ok := new(big.Rat).SetString(s.s)
	if !ok {
		return new(big.Rat)
	}
	return r
}

func (s Score) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.s)
}

// UnmarshalJSON accepts only valid scores, so saved state can't smuggle in
// an out-of-range value.
func (s *Score) UnmarshalJSON(data []byte) error {
	var str string
	if err := json.Unmarshal(data, &str); err != nil {
		return err
	}
	parsed, err := ParseScore(str)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// FormatDecimal prints r exactly, with no trailing zeros. r must be a
// terminating decimal with at most maxScoreDecimals digits after the
// point, which holds for any sum of scores.
func FormatDecimal(r *big.Rat) string {
	out := r.FloatString(maxScoreDecimals)
	if strings.Contains(out, ".") {
		out = strings.TrimRight(out, "0")
		out = strings.TrimSuffix(out, ".")
	}
	return out
}
