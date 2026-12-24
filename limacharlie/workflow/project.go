package workflow

import (
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Project validates a reply as Validate does, but drops the object fields that
// the named $defs entry does not know instead of refusing the whole reply. It
// lets a reader keep working with an engine whose contract has more optional
// fields than its own.
//
// It returns the reply without those fields, and their sorted, distinct paths:
// "*" stands for a map key or an array index, and a path never holds a value.
// A reply that Validate accepts comes back byte for byte.
//
// Only an unknown field of a closed object is dropped. Required fields, types,
// bounds, duplicate keys and cross-field rules hold as in Validate, and open
// maps keep every key. A Policy, Capabilities and a BindingDetail are never
// projected: a reviewer grants them, so an unknown field there refuses the
// reply instead of leaving a grant out of view. Nor is a Manifest: its digest
// covers every field.
//
// An unknown value of a fixed list stays in the reply as it is, when it has the
// form of one (laterValue). So whoever reads the result must be ready for a
// value that it does not know. It refuses the reply inside the four models
// above, in closedLists, and inside a oneOf.
//
// Project is for replies only. A request with an unknown field must fail, or
// the caller would believe that the field took effect.
func Project(name string, b []byte) (json.RawMessage, []string, error) {
	v, dropped, err := project(name, b)
	if err != nil {
		return nil, nil, err
	}
	if len(dropped) == 0 {
		return b, nil, nil
	}
	return appendJCS(nil, v), dropped, nil
}

// DecodeReply is Decode for a reply: it projects b, as Project does, before
// decoding it into a fresh value.
func DecodeReply[T any](b []byte) (T, []string, error) {
	var out, zero T
	v, dropped, err := project(reflect.TypeFor[T]().Name(), b)
	if err != nil {
		return zero, nil, err
	}
	if json.Unmarshal(appendJCS(nil, v), &out) != nil {
		return zero, nil, Invalid
	}
	return out, dropped, nil
}

func project(name string, b []byte) (any, []string, error) {
	v, err := Parse(b)
	if err != nil {
		return nil, nil, err
	}
	refused := validateAs(name, v, true)
	if refused == nil {
		return v, nil, nil
	}
	dropped := map[string]bool{}
	v, ok := (&shape{Ref: "#/$defs/" + name}).prune(v, "", dropped)
	if !ok || len(dropped) == 0 {
		return nil, nil, refused
	}
	// Pruning only removes. Every other rule is checked here, on what is left.
	if err := validateAs(name, v, true); err != nil {
		return nil, nil, err
	}
	return v, slices.Sorted(maps.Keys(dropped)), nil
}

// laterValue is the form that every value of a list has, so also one that this
// version does not know.
var laterValue = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// closedLists are the fields whose unknown value refuses the reply, because
// something is decided by it: whether the caller may see the reason of a
// refusal, what a reviewer grants or has decided, and whether a release is
// live. A new value in one of them needs every reader first.
var closedLists = []string{
	"Error.error_code", "Error.reason_code",
	"AdapterOperation.kind", "HttpEndpoint.method", "HttpEndpoint.code_chooses",
	"ReviewTarget.review", "ReleaseSummary.review", "ReleaseHistoryEntry.review", "ReviewDecision.decision",
	"Release.state", "ActivationStatus.state", "FleetActivation.state", "PolicyCheck.state",
}

// unprojected are the definitions whose unknown fields refuse the reply: what
// a reviewer grants with a release, and a manifest, whose digest covers it.
var unprojected = map[string]bool{"Policy": true, "Capabilities": true, "BindingDetail": true, "Manifest": true}

// droppedName is a field name that is safe to log. No model has another kind.
var droppedName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// prune returns v without the unknown fields of its closed objects, and adds
// their paths to dropped. It never changes v. It reports false when v cannot
// match d whatever is removed; true does not mean that the result matches.
func (d *shape) prune(v any, p string, dropped map[string]bool) (any, bool) {
	if d == nil {
		return v, true
	}
	if d.Ref != "" {
		name := strings.TrimPrefix(d.Ref, "#/$defs/")
		if unprojected[name] {
			return v, definitions[name].check(v, p) == nil
		}
		return definitions[name].prune(v, p, dropped)
	}
	if d.OneOf != nil {
		return d.pruneOneOf(v, p, dropped)
	}
	switch t := v.(type) {
	case Object:
		if d.Type != "object" || len(d.Additional) == 0 && d.Properties == nil {
			return v, true
		}
		// Decide on the cheap keys first: they tell alternatives apart
		// without a walk through their contents.
		for _, k := range d.Required {
			x, ok := t[k]
			if !ok {
				return nil, false
			}
			if want := d.Properties[k]; want != nil && want.Const != nil && want.Const != x {
				return nil, false
			}
		}
		out := make(Object, len(t))
		for k, x := range t {
			sub, path := d.Properties[k], p+"/"+k
			if sub == nil {
				if len(d.Additional) == 0 {
					out[k] = x
					continue
				}
				if d.extra == nil {
					if !droppedName.MatchString(k) {
						k = "?"
					}
					dropped[p+"/"+k] = true
					continue
				}
				sub, path = d.extra, p+"/*"
			}
			y, ok := sub.prune(x, path, dropped)
			if !ok {
				return nil, false
			}
			out[k] = y
		}
		return out, true
	case []any:
		if d.Items == nil {
			return v, true
		}
		out := make([]any, len(t))
		for i, x := range t {
			y, ok := d.Items.prune(x, p+"/*", dropped)
			if !ok {
				return nil, false
			}
			out[i] = y
		}
		return out, true
	}
	return v, true
}

// pruneOneOf keeps a value that one alternative accepts as it is. Otherwise
// exactly one alternative must accept what is left after pruning for it: with
// two, nothing says which one the sender meant.
func (d *shape) pruneOneOf(v any, p string, dropped map[string]bool) (any, bool) {
	if d.check(v, p) == nil {
		return v, true
	}
	var out any
	var paths map[string]bool
	found := 0
	for _, a := range d.OneOf {
		if a.check(v, p) == nil {
			// Several alternatives accept it already: ambiguous as sent.
			return nil, false
		}
		mine := map[string]bool{}
		y, ok := a.prune(v, p, mine)
		if !ok || a.check(y, p) != nil {
			continue
		}
		out, paths = y, mine
		found++
	}
	if found != 1 {
		return nil, false
	}
	maps.Copy(dropped, paths)
	return out, true
}
