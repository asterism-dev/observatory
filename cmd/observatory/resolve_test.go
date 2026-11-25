package main

import (
	"testing"
)

func TestPick(t *testing.T) {
	items := []ref{{"a1", "alpha"}, {"b2", "beta"}, {"b3", "beta"}}
	if r, err := pick("vm", "a1", items); err != nil || r.Name != "alpha" {
		t.Fatalf("by id: %v %v", r, err)
	}
	if r, err := pick("vm", "alpha", items); err != nil || r.ID != "a1" {
		t.Fatalf("by name: %v %v", r, err)
	}
	err := func() error { _, err := pick("vm", "nope", items); return err }()
	if exitCode(err) != 5 || err.Error() != `vm "nope" not found` {
		t.Fatalf("missing: %v", err)
	}
	err = func() error { _, err := pick("vm", "beta", items); return err }()
	if exitCode(err) != 2 || err.Error() != `vm "beta" is ambiguous: b2, b3; use the ID` {
		t.Fatalf("ambiguous: %v", err)
	}
}
