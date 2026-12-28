package limacharlie

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// The records that the service accepts and refuses. It is the service's own file.
func TestWorkflowCloudConnections(t *testing.T) {
	raw, err := os.ReadFile("workflow/testdata/cloud_connections.json")
	require.NoError(t, err)
	var cases struct{ Accepted, Refused []map[string]any }
	require.NoError(t, json.Unmarshal(raw, &cases))
	read := func(record map[string]any) (c WorkflowSharedConnection, err error) {
		if record["secret"] == nil {
			record["secret"] = "hive://secret/key"
		}
		data, err := json.Marshal(record)
		require.NoError(t, err)
		err = workflowStrictDecode(data, &c)
		return c, err
	}
	for _, record := range cases.Accepted {
		c, err := read(record)
		require.NoError(t, err, record)
		require.NoError(t, ValidateWorkflowSharedConnection(c), record)
	}
	forms := 0
	for _, record := range cases.Refused {
		if record["why"] != "form" {
			continue // the service has the tables of the hosts
		}
		forms++
		delete(record, "why")
		c, err := read(record)
		if err == nil {
			err = ValidateWorkflowSharedConnection(c)
		}
		require.Error(t, err, record)
		for field, value := range record {
			if text, ok := value.(string); ok && field != "kind" && len(strings.TrimSpace(text)) > 2 {
				require.NotContains(t, err.Error(), text, field)
			}
		}
	}
	require.Greater(t, forms, 10)
	// A policy cannot declare such a connection inline.
	inline := WorkflowConnection{Host: "ec2.eu-west-1.amazonaws.com", Secret: "hive://secret/key", Kind: WorkflowConnectionAWS}
	require.ErrorContains(t, inline.validate("connections.a", nil), "kind must be")
}

// A record with reads comes back as it was written, whatever JSON its fixed members hold.
func TestWorkflowDeclaredReads(t *testing.T) {
	stored := `{"host":"api.example.test","kind":"bearer","secret":"hive://secret/key","reads":[
		{"name":"devices","path":"/v1/{tenant}/devices/search","query":{"api-version":{"value":"2026-06-01"},"cursor":{"free":true}},
		 "headers":{"X-Region":{"value":"eu"}},"fixed":{"scope":[1,null,{"deep":true}]},"free":["filter"]},
		{"name":"text","path":"/search","body":"form","fixed":{"empty":""}}]}`
	var c WorkflowSharedConnection
	require.NoError(t, workflowStrictDecode([]byte(stored), &c))
	require.NoError(t, ValidateWorkflowSharedConnection(c))
	require.Equal(t, "2026-06-01", *c.Reads[0].Query["api-version"].Value)

	var written url.Values
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return workflowResponse(200, Dict{"data": json.RawMessage(stored), "sys_mtd": readSysMtd("etag-1", ""), "usr_mtd": Dict{"enabled": true}})
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		written, err = url.ParseQuery(string(body))
		require.NoError(t, err)
		return workflowResponse(200, Dict{"guid": testOID, "name": "conn", "hive": Dict{"name": WorkflowConnectionHive, "partition": testOID}})
	})
	record, err := org.WorkflowGetSharedConnection("conn")
	require.NoError(t, err)
	require.NoError(t, org.WorkflowPutSharedConnection("conn", record.Data, record.ETag, nil))
	require.JSONEq(t, stored, written.Get("data"))

	for name, change := range map[string]func(*WorkflowSharedConnection){
		"twice":           func(c *WorkflowSharedConnection) { c.Reads[1].Name = "devices" },
		"no path":         func(c *WorkflowSharedConnection) { c.Reads[1].Path = "" },
		"a full address":  func(c *WorkflowSharedConnection) { c.Reads[1].Path = "https://api.example.test/x" },
		"neither of both": func(c *WorkflowSharedConnection) { c.Reads[1].Query = map[string]wf.ReadParameter{"a": {}} },
		"another body":    func(c *WorkflowSharedConnection) { c.Reads[1].Body = "xml" },
		"too many":        func(c *WorkflowSharedConnection) { c.Reads = make([]wf.DeclaredRead, 65) },
	} {
		var c WorkflowSharedConnection
		require.NoError(t, workflowStrictDecode([]byte(stored), &c))
		change(&c)
		require.ErrorContains(t, ValidateWorkflowSharedConnection(c), "connection.reads", name)
	}
}

func TestWorkflowMissingRecord(t *testing.T) {
	for _, record := range []*wf.MissingRecord{{Kind: "workflow_policy", Name: "demo"}, nil} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			answer := map[string]any{"error_code": "not_found", "reason_code": "NOT_FOUND", "retryable": false}
			if record != nil {
				answer["record"] = record
			}
			return workflowResponse(404, answer)
		})
		_, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "demo"})
		var refused *WorkflowError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, "not_found", refused.Code)
		require.Equal(t, record, refused.Record)
	}
}
