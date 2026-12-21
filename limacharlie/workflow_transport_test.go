package limacharlie

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

type workflowRoundTrip func(*http.Request) (*http.Response, error)

func (fn workflowRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func workflowResponse(status int, data any) (*http.Response, error) {
	var b []byte
	if raw, ok := data.(string); ok {
		b = []byte(raw)
	} else {
		var e error
		b, e = json.Marshal(data)
		if e != nil {
			return nil, e
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b))}, nil
}

func workflowTestOrg(id string, rt workflowRoundTrip) *Organization {
	return &Organization{client: &Client{baseURL: "https://workflow.invalid", options: ClientOptions{OID: id, JWT: id}, httpClient: &http.Client{Transport: rt}}}
}

func workflowTestOID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

var oldArtifact = wf.Hash([]byte("old"))
var newArtifact = wf.Hash([]byte("new"))
