package capability

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// nameRule is the only shape of capability name that is registered, stored or
// logged. [F1224-13]
var nameRule = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

type entry struct {
	reg  Registration
	spec Spec
}

// Registry holds the capabilities that exist. It is read-only after
// NewRegistry.
type Registry struct {
	entries map[string]entry
}

// NewRegistry validates and indexes the registrations. [F1224-22]
func NewRegistry(regs ...Registration) (*Registry, error) {
	r := &Registry{entries: make(map[string]entry, len(regs))}
	for _, reg := range regs {
		if reg.Capability == nil || reg.Normalize == nil {
			return nil, errors.New("capability registry: capability and normalize are required")
		}
		spec := reg.Capability.Spec()
		if !nameRule.MatchString(spec.Name) {
			return nil, fmt.Errorf("capability registry: invalid name %q", spec.Name)
		}
		if _, dup := r.entries[spec.Name]; dup {
			return nil, fmt.Errorf("capability registry: duplicate name %q", spec.Name)
		}
		if _, ok := ParseEffectClass(spec.EffectClass.String()); !ok {
			return nil, fmt.Errorf("capability registry: %s: unknown effect class", spec.Name)
		}
		if spec.Timeout <= 0 {
			return nil, fmt.Errorf("capability registry: %s: timeout must be positive", spec.Name)
		}
		r.entries[spec.Name] = entry{reg: reg, spec: spec}
	}
	return r, nil
}

// Declarations lists the capabilities sorted by name. [F1224-24]
func (r *Registry) Declarations() []Declaration {
	out := make([]Declaration, 0, len(r.entries))
	for name, e := range r.entries {
		out = append(out, Declaration{
			Name: name, Description: e.reg.Description, InputSchema: bytes.Clone(e.reg.InputSchema),
		})
	}
	slices.SortFunc(out, func(a, b Declaration) int { return strings.Compare(a.Name, b.Name) })
	return out
}
