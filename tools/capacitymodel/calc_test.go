package main

import (
	"strings"
	"testing"
)

func TestNum(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{1, "1"},
		{1000, "1,000"},
		{86400, "86,400"},
		{100000, "100,000"},
		{13300, "13,300"},
		{3240000, "3,240,000"},
		{1.33, "1.33"},
		{0.512, "0.512"},
		{0.05, "0.05"},
		{2.5, "2.5"},
		{-1500, "-1,500"},
	}
	for _, tt := range tests {
		if got := num(tt.in); got != tt.want {
			t.Errorf("num(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestDerivationIsSelfConsistent is the property that makes these documents
// trustworthy: the value printed on the result line must be what you get by
// evaluating the substituted formula printed above it.
func TestDerivationIsSelfConsistent(t *testing.T) {
	r := Product("Inbound message rate", "msg/s",
		T("devices", 100000, ""),
		T("1/position_interval", 0.1, "1/s"),
		T("non_position_overhead", 1.33, ""))

	if r.Value != 13300 {
		t.Errorf("Value = %v, want 13300", r.Value)
	}
	if r.Symbolic != "devices × 1/position_interval × non_position_overhead" {
		t.Errorf("Symbolic = %q", r.Symbolic)
	}
	if !strings.Contains(r.Substituted, "100,000") {
		t.Errorf("Substituted = %q, want it to carry the substituted device count", r.Substituted)
	}

	var b strings.Builder
	r.Render(&b)
	out := b.String()
	for _, want := range []string{"Inbound message rate", "devices ×", "100,000 ×", "13,300 msg/s"} {
		if !strings.Contains(out, want) {
			t.Errorf("Render() missing %q:\n%s", want, out)
		}
	}
}

func TestQuotient(t *testing.T) {
	r := Quotient("Gateway shards", "shards",
		T("devices", 100000, ""), T("conns_per_shard", 12500, ""))
	if r.Value != 8 {
		t.Errorf("Value = %v, want 8", r.Value)
	}
	if r.Substituted != "100,000 / 12,500" {
		t.Errorf("Substituted = %q", r.Substituted)
	}
}
