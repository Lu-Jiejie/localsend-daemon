package main

import "testing"

// The app reports AndroidDeviceInfo.brand via CaseStyle.pascal, so "redmi"
// becomes "Redmi". The daemon must produce the same string.
func TestPascalCase(t *testing.T) {
	cases := map[string]string{
		"redmi":   "Redmi",
		"Redmi":   "Redmi",
		"google":  "Google",
		"samsung": "Samsung",
		"POCO":    "POCO",
		"":        "",
	}
	for in, want := range cases {
		if got := pascalCase(in); got != want {
			t.Errorf("pascalCase(%q) = %q, want %q", in, got, want)
		}
	}
}

// Outside Android there is no getprop, so the fallbacks must still yield a
// non-empty model rather than an empty deviceModel field on the wire.
func TestHostModelFallback(t *testing.T) {
	if got := hostModel(); got == "" {
		t.Fatal("hostModel() returned an empty string")
	}
}
