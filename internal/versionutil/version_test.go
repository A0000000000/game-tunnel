package versionutil

import "testing"

func TestCompare(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{a: "0.1.0", b: "0.4.0", want: -1},
		{a: "0.4.0", b: "0.4.0", want: 0},
		{a: "0.10.0", b: "0.4.0", want: 1},
		{a: "1.0.0", b: "0.99.99", want: 1},
	}
	for _, test := range tests {
		got, err := Compare(test.a, test.b)
		if err != nil {
			t.Fatalf("Compare(%q, %q): %v", test.a, test.b, err)
		}
		if got != test.want {
			t.Fatalf("Compare(%q, %q) = %d, want %d", test.a, test.b, got, test.want)
		}
	}
	for _, invalid := range []string{"", "0.4", "0.4.0-beta", "v0.4.0", "0.4.x"} {
		if _, err := Compare(invalid, "0.4.0"); err == nil {
			t.Fatalf("Compare accepted invalid version %q", invalid)
		}
	}
}
