package mailconv

// Тесты SplitPersonName: косметика N-1.4 #271 — завершающая скобочная
// декорация « (ExampleCorp)»/« (ExampleOrg e.V.)» не должна утекать в
// given/family (пилот N-1.3 #270: firstName «Alice Smith (ExampleOrg»,
// lastName «e.V.)»). cgo-free, синтетика.

import "testing"

func TestSplitPersonNameStripsTrailingOrgDecoration(t *testing.T) {
	cases := []struct {
		name, email           string
		wantGiven, wantFamily string
	}{
		{"Alice Smith (ExampleOrg e.V.)", "alice.smith@example.org", "Alice", "Smith"},
		{"U. Example (ExampleCorp)", "carol.example@vendor.example", "U.", "Example"},
		{"Bob Builder (ACME GmbH)", "bob@example.com", "Bob", "Builder"},
		{"Bob Middle Name (ExampleCorp)", "bob@example.com", "Bob Middle", "Name"},
		{"Paul Example (ExampleCorp)", "paul@example.com", "Paul", "Example"},
	}
	for _, c := range cases {
		g, f := SplitPersonName(c.name, c.email)
		if g != c.wantGiven || f != c.wantFamily {
			t.Errorf("SplitPersonName(%q) = %q/%q, want %q/%q", c.name, g, f, c.wantGiven, c.wantFamily)
		}
	}
}

func TestSplitPersonNameWithoutDecorationUntouched(t *testing.T) {
	cases := []struct {
		name, email           string
		wantGiven, wantFamily string
	}{
		{"Bob Builder", "bob@example.com", "Bob", "Builder"},
		{"ExampleCorp Wartung", "wartung@vendor.example", "ExampleCorp", "Wartung"},
		{"Alice Smith", "alice.smith@vendor.example", "Alice", "Smith"},
		{"Alice Smith (ExampleOrg", "alice@example.com", "Alice Smith", "(ExampleOrg"}, // несбалансированная скобка — не декорация
	}
	for _, c := range cases {
		g, f := SplitPersonName(c.name, c.email)
		if g != c.wantGiven || f != c.wantFamily {
			t.Errorf("SplitPersonName(%q) = %q/%q, want %q/%q", c.name, g, f, c.wantGiven, c.wantFamily)
		}
	}
}

func TestSplitPersonNameAllParensFallsBackToLocalPart(t *testing.T) {
	// имя целиком в скобках — декорация без имени; fallback на локальную часть
	g, f := SplitPersonName("(ExampleCorp)", "info@vendor.example")
	if g != "Info" || f != "" {
		t.Errorf("SplitPersonName((ExampleCorp)) = %q/%q, want Info/\"\"", g, f)
	}
}

func TestSplitPersonNameNestedDecoration(t *testing.T) {
	g, f := SplitPersonName("Alice Smith (ExampleOrg (e.V.))", "a@example.com")
	if g != "Alice" || f != "Smith" {
		t.Errorf("nested decoration = %q/%q, want Alice/Smith", g, f)
	}
}
