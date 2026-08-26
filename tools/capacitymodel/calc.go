package main

import (
	"fmt"
	"strings"
)

// Term is one named operand in a derivation.
type Term struct {
	Label string
	Value float64
	Unit  string
}

// T constructs a Term.
func T(label string, value float64, unit string) Term {
	return Term{Label: label, Value: value, Unit: unit}
}

// Result is a derived figure that carries its own derivation. The symbolic
// formula, the substituted formula, and the value are all produced from one set
// of Terms, so a figure cannot silently disagree with the arithmetic printed
// beside it — which is the entire point of generating these documents.
type Result struct {
	Name        string  `json:"name"`
	Value       float64 `json:"value"`
	Unit        string  `json:"unit"`
	Symbolic    string  `json:"symbolic"`
	Substituted string  `json:"substituted"`
}

// Product derives a figure as the product of its terms.
func Product(name, unit string, terms ...Term) Result {
	value := 1.0
	symbols := make([]string, 0, len(terms))
	values := make([]string, 0, len(terms))
	for _, t := range terms {
		value *= t.Value
		symbols = append(symbols, t.Label)
		values = append(values, withUnit(t))
	}
	return Result{
		Name:        name,
		Value:       value,
		Unit:        unit,
		Symbolic:    strings.Join(symbols, " × "),
		Substituted: strings.Join(values, " × "),
	}
}

// Quotient derives a figure as num divided by den.
func Quotient(name, unit string, num, den Term) Result {
	return Result{
		Name:        name,
		Value:       num.Value / den.Value,
		Unit:        unit,
		Symbolic:    num.Label + " / " + den.Label,
		Substituted: withUnit(num) + " / " + withUnit(den),
	}
}

// Sum derives a figure as the sum of its terms.
func Sum(name, unit string, terms ...Term) Result {
	var value float64
	symbols := make([]string, 0, len(terms))
	values := make([]string, 0, len(terms))
	for _, t := range terms {
		value += t.Value
		symbols = append(symbols, t.Label)
		values = append(values, withUnit(t))
	}
	return Result{
		Name:        name,
		Value:       value,
		Unit:        unit,
		Symbolic:    strings.Join(symbols, " + "),
		Substituted: strings.Join(values, " + "),
	}
}

// Term converts a Result into a Term so derivations can be chained without
// restating a value — the chained figure references the earlier one by name.
func (r Result) Term() Term {
	return Term{Label: r.Name, Value: r.Value, Unit: r.Unit}
}

// Render writes the derivation in the three-line form: what it is, how it is
// computed, and what the values were when computed.
func (r Result) Render(b *strings.Builder) {
	fmt.Fprintf(b, "%s\n", r.Name)
	fmt.Fprintf(b, "  = %s\n", r.Symbolic)
	fmt.Fprintf(b, "  = %s\n", r.Substituted)
	fmt.Fprintf(b, "  = %s\n\n", withUnit(r.Term()))
}

func withUnit(t Term) string {
	s := num(t.Value)
	if t.Unit != "" {
		s += " " + t.Unit
	}
	return s
}

// num formats a float for human reading: thousands separators above 1000,
// enough decimals to stay meaningful below it.
func num(v float64) string {
	var s string
	switch av := abs(v); {
	case av == 0:
		return "0"
	case av >= 1000:
		s = fmt.Sprintf("%.0f", v)
	case av >= 10:
		s = fmt.Sprintf("%.1f", v)
	case av >= 1:
		s = fmt.Sprintf("%.2f", v)
	case av >= 0.001:
		s = fmt.Sprintf("%.4f", v)
	default:
		return fmt.Sprintf("%.2e", v)
	}
	// Only strip trailing zeros from a fractional part; doing it unconditionally
	// would turn 1000 into 1.
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimSuffix(s, ".")
	}
	return group(s)
}

// group inserts thousands separators into the integer part of s.
func group(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")

	intPart, frac, hasFrac := strings.Cut(s, ".")
	if len(intPart) > 3 {
		var b strings.Builder
		lead := len(intPart) % 3
		if lead > 0 {
			b.WriteString(intPart[:lead])
		}
		for i := lead; i < len(intPart); i += 3 {
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(intPart[i : i+3])
		}
		intPart = b.String()
	}
	if hasFrac {
		intPart += "." + frac
	}
	if neg {
		return "-" + intPart
	}
	return intPart
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
