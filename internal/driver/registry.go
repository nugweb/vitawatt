package driver

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// Factory opens a driver for a device configuration. It may connect, so it
// takes a context.
type Factory func(ctx context.Context, cfg Config) (Driver, error)

type entry struct {
	factory Factory
	origin  Origin
}

// Registry maps driver names to factories.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]entry
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{entries: map[string]entry{}} }

// Register adds a driver. Registering a name twice is a programming error.
func (r *Registry) Register(name string, origin Origin, f Factory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.entries[name]; dup {
		panic(fmt.Sprintf("driver %q registered twice", name))
	}
	r.entries[name] = entry{factory: f, origin: origin}
}

// Open creates the driver named by cfg.Driver.
func (r *Registry) Open(ctx context.Context, cfg Config) (Driver, Origin, error) {
	r.mu.RLock()
	e, ok := r.entries[cfg.Driver]
	r.mu.RUnlock()
	if !ok {
		return nil, "", fmt.Errorf("unknown driver %q", cfg.Driver)
	}
	d, err := e.factory(ctx, cfg)
	if err != nil {
		return nil, "", err
	}
	return d, e.origin, nil
}

// Names lists the registered driver names, sorted.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.entries))
	for n := range r.entries {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Origin returns whether a registered driver reads real devices or simulates.
func (r *Registry) Origin(name string) (Origin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[name]
	return e.origin, ok
}
