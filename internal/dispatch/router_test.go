package dispatch

import (
	"context"
	"testing"
)

func testHandler(context.Context, *CommandContext) error { return nil }

// Frozen routes own their slice metadata: mutating the caller's literal after
// Register must not change the catalog or lookup result.
func TestFreezeClonesRouteMetadataSlices(t *testing.T) {
	aliases := []string{"a"}
	free := []string{""}
	usage := []string{"{c}tool x"}
	reg := NewRegistry()
	if err := reg.Register(RouteSpec{Name: "tool", Aliases: aliases, FreeMenuArgs: free, Usage: usage, Handler: testHandler}); err != nil {
		t.Fatal(err)
	}
	aliases[0], free[0], usage[0] = "changed", "changed", "changed"
	r := reg.Freeze()
	route, ok := r.Lookup("a")
	if !ok {
		t.Fatal("alias a missing after caller mutation")
	}
	if route.Spec.Aliases[0] != "a" || route.Spec.FreeMenuArgs[0] != "" || route.Spec.Usage[0] != "{c}tool x" {
		t.Fatalf("registered metadata mutated: %+v", route.Spec)
	}
	if _, ok := r.Lookup("changed"); ok {
		t.Fatal("mutated alias became dispatchable")
	}
}

// Hidden routes stay dispatchable by name but never reach the .menu catalog.
func TestBuildCatalogSkipsHiddenRoutes(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(RouteSpec{Name: "visible", Category: "ai", Handler: testHandler}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(RouteSpec{Name: "secret", Category: "ai", Hidden: true, Handler: testHandler}); err != nil {
		t.Fatal(err)
	}
	r := reg.Freeze()

	var names []string
	for _, cat := range r.Categories() {
		for _, cmd := range cat.Commands {
			names = append(names, cmd.Name)
		}
	}
	if len(names) != 1 || names[0] != "visible" {
		t.Fatalf("catalog = %v, want only [visible]", names)
	}
	if route, ok := r.Lookup("secret"); !ok || route.Spec.Name != "secret" {
		t.Fatalf("hidden route lookup = %v, %v; want resolvable", route, ok)
	}
}
