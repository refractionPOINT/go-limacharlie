package workflow

import (
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// limitDecimal is a canonical positive decimal: no sign, no leading zero.
var limitDecimal = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// limitMax is the largest value of each integer limit; the others go up to
// math.MaxInt32. Decimal-string limits go up to math.MaxInt64.
var limitMax = map[string]uint64{
	"run_seconds":            2592000,
	"max_logical_operations": 4096,
	"max_parallel_jobs":      16,
	"max_activity_attempts":  4,
}

// checkPresent refuses a present or nonzero limit outside its range. Integer limits run
// from 1 to their maximum; decimal-string limits are canonical ("1", not "0"
// or "01") and at most math.MaxInt64: the rule Hive and the Python SDK apply.
// A zero would otherwise vanish on encoding (omitempty) and read as "no
// limit". SDK addition: not part of the copied engine contract.
func (v Limits) checkPresent() error {
	rv := reflect.ValueOf(rawLimits(v))
	t := rv.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		field := rv.Field(i)
		// A Limits built in code has no presence map: a nonzero field is set.
		if !v.present[name] && field.IsZero() {
			continue
		}
		switch field.Kind() {
		case reflect.Uint64:
			maximum, ok := limitMax[name]
			if !ok {
				maximum = math.MaxInt32
			}
			if n := field.Uint(); n < 1 || n > maximum {
				return Invalid
			}
		case reflect.String:
			s := field.String()
			if !limitDecimal.MatchString(s) {
				return Invalid
			}
			if _, err := strconv.ParseInt(s, 10, 64); err != nil {
				return Invalid
			}
		default:
			return Invalid
		}
	}
	return nil
}
