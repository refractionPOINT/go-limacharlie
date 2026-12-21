package workflow

import "fmt"

// validLibrary is the rule of a WorkflowLibrary that its schema cannot say: the
// content is a JSON object, and that of a suite names the suite.
func validLibrary(l Object) error {
	content := []byte(l["content"].(string))
	v, err := Parse(content)
	if err != nil {
		return fmt.Errorf("%w at /content", Invalid)
	}
	if _, ok := v.(Object); !ok {
		return fmt.Errorf("%w at /content", Invalid)
	}
	if l["kind"] == "tests" && validateModel("SuiteReference", v) != nil {
		return fmt.Errorf("%w at /content", Invalid)
	}
	return nil
}
