package dispatch

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// CompiledRoute is a frozen route: the spec plus its canonical name, shared by
// every alias entry in the lookup table.
type CompiledRoute struct {
	Spec RouteSpec
}

// Name returns the canonical command name.
func (r *CompiledRoute) Name() string { return r.Spec.Name }

// Category returns the route's menu category.
func (r *CompiledRoute) Category() string { return r.Spec.Category }

// Registry accumulates RouteSpecs at boot. Register rejects duplicates so
// alias collisions crash loudly instead of silently overwriting like v1's
// object-spread registration. Not safe for concurrent use: registration is a
// boot-phase activity.
type Registry struct {
	routes []*CompiledRoute
	byCmd  map[string]*CompiledRoute // lowercase name or alias -> route
	frozen bool
}

// NewRegistry creates an empty Registry.
func NewRegistry() *Registry {
	return &Registry{byCmd: make(map[string]*CompiledRoute)}
}

// Register adds spec. Empty names and duplicate canonical names or aliases
// return an error — alias collisions are caught at boot, never overwritten.
func (rg *Registry) Register(spec RouteSpec) error {
	if rg.frozen {
		return fmt.Errorf("dispatch: registry frozen, cannot register %q", spec.Name)
	}
	name := strings.ToLower(strings.TrimSpace(spec.Name))
	if name == "" {
		return fmt.Errorf("dispatch: empty command name")
	}
	if spec.Handler == nil {
		return fmt.Errorf("dispatch: command %q has no handler", name)
	}
	if err := rg.claim(name, "", spec.Name); err != nil {
		return err
	}
	route := &CompiledRoute{Spec: cloneRouteSpec(spec)}
	for _, a := range spec.Aliases {
		if err := rg.claim(strings.ToLower(strings.TrimSpace(a)), spec.Name, spec.Name); err != nil {
			return err
		}
	}
	rg.byCmd[name] = route
	for _, a := range spec.Aliases {
		rg.byCmd[strings.ToLower(strings.TrimSpace(a))] = route
	}
	rg.routes = append(rg.routes, route)
	return nil
}

// cloneRouteSpec deep-copies the slice fields so the frozen router never shares
// mutable metadata with a caller's RouteSpec literal.
func cloneRouteSpec(spec RouteSpec) RouteSpec {
	spec.Aliases = append([]string(nil), spec.Aliases...)
	spec.Synonyms = append([]string(nil), spec.Synonyms...)
	spec.FreeMenuArgs = append([]string(nil), spec.FreeMenuArgs...)
	spec.Usage = append([]string(nil), spec.Usage...)
	return spec
}

// claim checks one key; owner names the canonical command an alias belongs to
// (empty for the canonical name itself) for error messages.
func (rg *Registry) claim(key, owner, displayName string) error {
	if existing, dup := rg.byCmd[key]; dup {
		if owner == "" {
			return fmt.Errorf("dispatch: duplicate command %q (already registered as %q)", displayName, existing.Spec.Name)
		}
		return fmt.Errorf("dispatch: alias %q of %q collides with command %q", key, displayName, existing.Spec.Name)
	}
	return nil
}

// AddAliases gives a registered command more names that behave exactly like its
// canonical one, whatever the handler does with Command. Runs before Freeze;
// an unknown command or a taken name is an error.
func (rg *Registry) AddAliases(name string, aliases ...string) error {
	if rg.frozen {
		return fmt.Errorf("dispatch: registry frozen, cannot add aliases to %q", name)
	}
	route, ok := rg.byCmd[name]
	if !ok || !strings.EqualFold(route.Spec.Name, name) {
		return fmt.Errorf("dispatch: command %q is not registered", name)
	}
	for _, a := range aliases {
		if err := rg.claim(a, name, name); err != nil {
			return err
		}
		rg.byCmd[a] = route
		route.Spec.Aliases = append(route.Spec.Aliases, a)
		route.Spec.Synonyms = append(route.Spec.Synonyms, a)
	}
	return nil
}

// MarkBadword opts canonical routes into the global badword guard (v1
// `badword: true`). It must run before Freeze. An unknown name is an error, so
// a stale opt-in list can never silently ship: every name must resolve. Aliases
// share their canonical route's spec, so flagging the canonical name covers
// them.
func (rg *Registry) MarkBadword(names ...string) error {
	if rg.frozen {
		return fmt.Errorf("dispatch: registry frozen, cannot mark badword route")
	}
	for _, name := range names {
		route, ok := rg.byCmd[strings.ToLower(strings.TrimSpace(name))]
		if !ok {
			return fmt.Errorf("dispatch: badword route %q is not registered", name)
		}
		route.Spec.BadwordGuard = true
	}
	return nil
}

// Router is the immutable O(1) lookup table produced by Freeze. It is safe
// for concurrent use by any number of goroutines.
type Router struct {
	routes  []CompiledRoute
	byCmd   map[string]*CompiledRoute
	catalog []CatalogEntry // sorted by category, then name
}

// Canonical turns a synonym into its command name and leaves any other word.
func (r *Router) Canonical(cmd string) string {
	if r == nil {
		return cmd
	}
	if route, ok := r.Lookup(cmd); ok && slices.Contains(route.Spec.Synonyms, cmd) {
		return route.Spec.Name
	}
	return cmd
}

// Freeze compiles the registry into a Router. After Freeze the registry
// rejects further registrations. The Router shares no mutable state with the
// registry.
func (rg *Registry) Freeze() *Router {
	rg.frozen = true
	r := &Router{byCmd: make(map[string]*CompiledRoute, len(rg.byCmd))}
	r.routes = make([]CompiledRoute, len(rg.routes))
	idxOf := make(map[string]int, len(rg.routes))
	for i, old := range rg.routes {
		r.routes[i] = CompiledRoute{Spec: cloneRouteSpec(old.Spec)}
		idxOf[strings.ToLower(old.Spec.Name)] = i
	}
	for key, old := range rg.byCmd {
		r.byCmd[key] = &r.routes[idxOf[strings.ToLower(old.Spec.Name)]]
	}
	r.catalog = buildCatalog(r.routes)
	return r
}

// buildCatalog produces the sorted category catalog for .menu.
func buildCatalog(routes []CompiledRoute) []CatalogEntry {
	seen := make(map[string]map[string]*RouteSpec)
	for i := range routes {
		spec := &routes[i].Spec
		if spec.Hidden {
			continue
		}
		cat := spec.Category
		if cat == "" {
			cat = "lainnya"
		}
		if seen[cat] == nil {
			seen[cat] = make(map[string]*RouteSpec)
		}
		seen[cat][spec.Name] = spec
	}
	out := make([]CatalogEntry, 0, len(seen))
	for cat, cmds := range seen {
		names := make([]string, 0, len(cmds))
		for n := range cmds {
			names = append(names, n)
		}
		sort.Strings(names)
		entry := CatalogEntry{Category: cat}
		for _, n := range names {
			entry.Commands = append(entry.Commands, CommandInfo{
				Name: cmds[n].Name, Aliases: cmds[n].Aliases,
				Description: cmds[n].Description, OwnerOnly: cmds[n].OwnerOnly,
			})
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Category < out[j].Category })
	return out
}

// CommandInfo is one command's catalog line.
type CommandInfo struct {
	Name        string
	Aliases     []string
	Description string
	OwnerOnly   bool
}

// CatalogEntry groups one category's commands for .menu.
type CatalogEntry struct {
	Category string
	Commands []CommandInfo
}

// Lookup resolves cmdOrAlias case-insensitively in O(1) with zero
// allocations on the lookup path. The input is lowercased without allocating
// when it is already lowercase — the common case, since ingest normalizes
// Envelope.Command to lowercase.
func (r *Router) Lookup(cmdOrAlias string) (*CompiledRoute, bool) {
	if r == nil {
		return nil, false
	}
	// Fast path: an already-lowercase key (Envelope.Command parity) maps
	// straight onto the table without strings.ToLower's allocation.
	route, ok := r.byCmd[cmdOrAlias]
	if ok {
		return route, true
	}
	route, ok = r.byCmd[strings.ToLower(cmdOrAlias)]
	return route, ok
}

// Categories returns the sorted category catalog (read-only; may be empty).
func (r *Router) Categories() []CatalogEntry { return r.catalog }

// Routes returns every registered route in registration order.
func (r *Router) Routes() []CompiledRoute { return r.routes }
