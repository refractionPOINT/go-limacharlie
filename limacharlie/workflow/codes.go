package workflow

import (
	"encoding/json"
	"reflect"
	"strings"
)

// Reading the answers of a service that may be newer than this package. SDK
// addition: not part of the copied engine contract.

// laterPrefix names the definitions with which an answer is read. They are those
// of the contract, except that a list of values also takes a value that this
// version does not know: a later service may send it, and the rest of the answer
// is still good. The definitions in unprojected have no such twin: a person
// approves them or a digest covers them, so they stay as they are.
const laterPrefix = "later:"

// laterValue is a value of a later list. Every value of the contract's lists
// matches it (TestLaterValues).
const laterValue = `^[A-Za-z][A-Za-z0-9_]{0,63}$`

// laterDefinitions returns the twins. contract.go adds them to definitions.
func laterDefinitions() map[string]*shape {
	var s struct {
		Defs map[string]any `json:"$defs"`
	}
	mustJSON(schema, &s)
	open := map[string]any{}
	for name, d := range s.Defs {
		if !unprojected[name] {
			open[laterPrefix+name] = withLaterValues(d)
		}
	}
	raw, err := json.Marshal(open)
	if err != nil {
		panic(err)
	}
	var out map[string]*shape
	mustJSON(raw, &out)
	return out
}

// withLaterValues returns the schema s with every list of values open.
func withLaterValues(s any) any {
	switch s := s.(type) {
	case map[string]any:
		if _, ok := s["enum"].([]any); ok {
			return map[string]any{"type": "string", "pattern": laterValue}
		}
		out := make(map[string]any, len(s))
		for k, v := range s {
			if ref, ok := v.(string); ok && k == "$ref" {
				out[k] = "#/$defs/" + answerName(strings.TrimPrefix(ref, "#/$defs/"))
				continue
			}
			out[k] = withLaterValues(v)
		}
		return out
	case []any:
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = withLaterValues(v)
		}
		return out
	}
	return s
}

func answerName(name string) string {
	if unprojected[name] {
		return name
	}
	return laterPrefix + name
}

// ProjectAnswer is Project for an answer of a service that may be newer than
// this package: a value that a list of the contract does not have stays in it as
// text, so expect such values. Never use it for what a caller sends.
func ProjectAnswer(name string, b []byte) (json.RawMessage, []string, error) {
	return Project(answerName(name), b)
}

// DecodeAnswer is ProjectAnswer that also decodes the answer into a fresh value.
func DecodeAnswer[T any](b []byte) (T, []string, error) {
	var out, zero T
	raw, dropped, err := ProjectAnswer(reflect.TypeFor[T]().Name(), b)
	if err != nil {
		return zero, nil, err
	}
	if json.Unmarshal(raw, &out) != nil {
		return zero, nil, Invalid
	}
	return out, dropped, nil
}
