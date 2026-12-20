package workflow

import (
	"reflect"
	"strings"
)

// checkPresent refuses a limit that is present with a zero value. Every
// limit is at least 1 (a count) or a positive decimal string, and a zero
// would otherwise vanish on encoding (omitempty) and read as "no limit".
// SDK addition: not part of the copied engine contract.
func (v Limits) checkPresent() error {
	rv := reflect.ValueOf(rawLimits(v))
	t := rv.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if v.present[name] && rv.Field(i).IsZero() {
			return Invalid
		}
	}
	return nil
}
