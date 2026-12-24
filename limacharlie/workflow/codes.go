package workflow

import (
	"encoding/json"
	"reflect"
	"strings"
)

// Reading the answers of a service that may be newer than this package. SDK
// addition: not part of the copied engine contract.

// answerPrefix names the definitions with which an answer is read. They are those
// of the contract, except that none of their lists is in closedLists. Those are
// closed at the gateway, which decides by them. A client behind it only shows
// such a value. The definitions in unprojected have no such twin: a person
// approves them or a digest covers them, so they stay as they are.
const answerPrefix = "answer:"

// answerDefinitions returns the twins. contract.go adds them to definitions.
func answerDefinitions() map[string]*shape {
	var s struct {
		Defs map[string]any `json:"$defs"`
	}
	mustJSON(schema, &s)
	twins := map[string]any{}
	for name, d := range s.Defs {
		if !unprojected[name] {
			twins[answerPrefix+name] = withAnswerRefs(d)
		}
	}
	raw, err := json.Marshal(twins)
	if err != nil {
		panic(err)
	}
	var out map[string]*shape
	mustJSON(raw, &out)
	return out
}

// withAnswerRefs returns the schema s with references to the twins.
func withAnswerRefs(s any) any {
	switch s := s.(type) {
	case map[string]any:
		out := make(map[string]any, len(s))
		for k, v := range s {
			if ref, ok := v.(string); ok && k == "$ref" {
				out[k] = "#/$defs/" + answerName(strings.TrimPrefix(ref, "#/$defs/"))
				continue
			}
			out[k] = withAnswerRefs(v)
		}
		return out
	case []any:
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = withAnswerRefs(v)
		}
		return out
	}
	return s
}

func answerName(name string) string {
	if unprojected[name] {
		return name
	}
	return answerPrefix + name
}

// ProjectAnswer is Project for an answer that a client gets from the gateway: a
// value that a list of the contract does not have stays in it as text, also in
// closedLists. Expect such values, and decide nothing by one. Never use it for
// what a caller sends.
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
