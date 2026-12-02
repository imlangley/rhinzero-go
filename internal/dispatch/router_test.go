package dispatch

import (
	"context"
	"testing"
)

func testHandler(context.Context, *CommandContext) error { return nil }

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
