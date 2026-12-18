package workflow

import "strings"

// ValidSample checks a partial live-read result against its catalog output.
// A projected object may omit properties but must contain a nonempty subset
// of the declared fields with their original types, including nested objects.
func ValidSample(sample Sample) bool {
	op, ok := DefaultCatalog().Operations[sample.Operation]
	if !ok || op.Kind != "read" {
		return false
	}
	var check func(*shape, any) bool
	check = func(s *shape, v any) bool {
		if s == nil {
			return false
		}
		if s.Ref != "" {
			return check(definitions[strings.TrimPrefix(s.Ref, "#/$defs/")], v)
		}
		if s.Type != "object" {
			return s.check(v, "") == nil
		}
		m, ok := v.(Object)
		if !ok || len(m) == 0 {
			return false
		}
		for k, x := range m {
			if !check(s.Properties[k], x) {
				return false
			}
		}
		return true
	}
	return check(definitions[op.Outputs], sample.Fields)
}
