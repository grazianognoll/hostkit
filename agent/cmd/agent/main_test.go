package main

import (
	"strings"
	"testing"
)

func TestValidateSharedToken(t *testing.T) {
	for _, tc := range []struct {
		token, override string
		valid           bool
	}{
		{"", "", false},
		{"short", "true", false},
		{"short", "1", true},
		{"", "1", true},
		{strings.Repeat("a", 31), "", false},
		{strings.Repeat("a", 32), "", true},
		{strings.Repeat("é", 16), "", false},
		{strings.Repeat("a", 32) + " ", "", false},
	} {
		if err := validateSharedToken(tc.token, tc.override); (err == nil) != tc.valid {
			t.Errorf("token of length %d and override %q: %v", len(tc.token), tc.override, err)
		}
	}
}
