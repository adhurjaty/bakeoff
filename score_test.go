package main

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
)

func TestParseScoreValid(t *testing.T) {
	cases := map[string]string{
		"0":                      "0",
		"5":                      "5",
		"4.5":                    "4.5",
		"3.1415":                 "3.1415",
		"  2.25 ":                "2.25",
		"04.50":                  "4.5",
		".5":                     "0.5",
		"5.":                     "5",
		"5.0000":                 "5",
		"0.0":                    "0",
		"00":                     "0",
		"4,75":                   "4.75", // comma decimal from some phone keyboards
		"0.0000000001":           "0.0000000001",
		"1.2345678901":           "1.2345678901",
		"2.10000000000000000000": "2.1", // trailing zeros don't count toward the limit
	}
	for in, want := range cases {
		s, err := ParseScore(in)
		if err != nil {
			t.Errorf("ParseScore(%q): unexpected error %v", in, err)
			continue
		}
		if s.String() != want {
			t.Errorf("ParseScore(%q) = %q, want %q", in, s, want)
		}
	}
}

func TestParseScoreInvalid(t *testing.T) {
	cases := map[string]error{
		"":                                   ErrScoreBlank,
		"   ":                                ErrScoreBlank,
		"6":                                  ErrScoreRange,
		"5.0000000001":                       ErrScoreRange,
		"5.1":                                ErrScoreRange,
		"10":                                 ErrScoreRange,
		"05.5":                               ErrScoreRange,
		"-0":                                 ErrScoreFormat,
		"-1":                                 ErrScoreFormat,
		"+3":                                 ErrScoreFormat,
		"1e2":                                ErrScoreFormat,
		"1e0":                                ErrScoreFormat,
		"NaN":                                ErrScoreFormat,
		"Infinity":                           ErrScoreFormat,
		"0x3":                                ErrScoreFormat,
		".":                                  ErrScoreFormat,
		",":                                  ErrScoreFormat,
		"4.5.6":                              ErrScoreFormat,
		"4,5,6":                              ErrScoreFormat,
		"4.5,6":                              ErrScoreFormat,
		"1 000":                              ErrScoreFormat,
		"3 .5":                               ErrScoreFormat,
		"four":                               ErrScoreFormat,
		"٣":                                  ErrScoreFormat, // Arabic-Indic digit
		"1/2":                                ErrScoreFormat,
		"0.00000000001":                      ErrScorePrecision,
		"3.14159265358":                      ErrScorePrecision,
		strings.Repeat("1", 500):             ErrScoreFormat,
		"0." + strings.Repeat("0", 40) + "1": ErrScoreFormat, // too long to consider
	}
	for in, want := range cases {
		_, err := ParseScore(in)
		if !errors.Is(err, want) {
			t.Errorf("ParseScore(%.20q) error = %v, want %v", in, err, want)
		}
	}
}

func TestScoreSumIsExact(t *testing.T) {
	// 0.1 + 0.2 is the classic floating-point failure.
	sum := new(big.Rat)
	for _, in := range []string{"0.1", "0.2", "3.1415", "4.5", "2.7182818284"} {
		s, err := ParseScore(in)
		if err != nil {
			t.Fatal(err)
		}
		sum.Add(sum, s.Rat())
	}
	if got := FormatDecimal(sum); got != "10.6597818284" {
		t.Errorf("sum = %s, want 10.6597818284", got)
	}
}

func TestFormatDecimal(t *testing.T) {
	cases := map[string]string{
		"0":            "0",
		"5":            "5",
		"110":          "110",
		"97.1415":      "97.1415",
		"2.50":         "2.5",
		"0.0000000001": "0.0000000001",
	}
	for in, want := range cases {
		r, _ := new(big.Rat).SetString(in)
		if got := FormatDecimal(r); got != want {
			t.Errorf("FormatDecimal(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestScoreJSON(t *testing.T) {
	s, _ := ParseScore("04.50")
	data, err := json.Marshal(s)
	if err != nil || string(data) != `"4.5"` {
		t.Fatalf("Marshal = %s, %v", data, err)
	}
	var back Score
	if err := json.Unmarshal(data, &back); err != nil || back != s {
		t.Fatalf("Unmarshal = %v, %v", back, err)
	}
	for _, bad := range []string{`"6"`, `""`, `4.5`, `null`, `"1e2"`} {
		var got Score
		if err := json.Unmarshal([]byte(bad), &got); err == nil && !got.IsZero() {
			t.Errorf("Unmarshal(%s) accepted %q", bad, got)
		}
	}
}
