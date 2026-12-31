package gauth

import "testing"

func TestEmailAllowed(t *testing.T) {
	if !emailAllowed("  GabrielSanV97@gmail.com ") {
		t.Fatal("owner (any case, trimmed) must be allowed")
	}
	if emailAllowed("someone.else@gmail.com") || emailAllowed("") {
		t.Fatal("others must be blocked")
	}
}
