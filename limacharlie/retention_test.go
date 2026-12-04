package limacharlie

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetRetention(t *testing.T) {
	tests := []struct {
		name     string
		options  []GetRetentionOptions
		query    string
		estimate string
		want     *RetentionUsageEstimate
	}{
		{name: "default"},
		{name: "disabled", options: []GetRetentionOptions{{}}},
		{
			name:    "requested but unavailable",
			options: []GetRetentionOptions{{IncludeEstimate: true}},
			query:   "include_estimate=true",
		},
		{
			name:     "present with zero usage",
			options:  []GetRetentionOptions{{IncludeEstimate: true}},
			query:    "include_estimate=true",
			estimate: `,"usage_estimate":{"as_of":"2026-12-03T12:00:00Z","live_bytes":0,"monthly":[]}`,
			want: &RetentionUsageEstimate{
				AsOf:    "2026-12-03T12:00:00Z",
				Monthly: []RetentionMonthlyEstimate{},
			},
		},
		{
			name:    "usage with a missing month and a partial month",
			options: []GetRetentionOptions{{IncludeEstimate: true}},
			query:   "include_estimate=true",
			estimate: `,"usage_estimate":{
				"as_of":"2026-12-03T12:00:00Z","live_bytes":9007199254740993,
				"monthly":[
					{"month":"2026-10","upload_bytes_estimate":9007199254740995,"partial":false},
					{"month":"2026-12","upload_bytes_estimate":42,"partial":true}
				]
			}`,
			want: &RetentionUsageEstimate{
				AsOf:      "2026-12-03T12:00:00Z",
				LiveBytes: 9007199254740993,
				Monthly: []RetentionMonthlyEstimate{
					{Month: "2026-10", UploadBytesEstimate: 9007199254740995},
					{Month: "2026-12", UploadBytesEstimate: 42, Partial: true},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms, org := setupMock(t)
			path := fmt.Sprintf("/v1/orgs/%s/retention", testOID)
			ms.CustomHandlers[path] = func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, path, r.URL.Path)
				assert.Equal(t, tt.query, r.URL.RawQuery)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{
					"requested_months":18,"applied_months":24,
					"pending_months":18,"pending_until":1796342400,
					"extended_bytes":9007199254740997,"extended_as_of":"2026-12-02T00:00:00Z"%s
				}`, tt.estimate)
			}

			got, err := org.GetRetention(tt.options...)
			require.NoError(t, err)
			require.Equal(t, &Retention{
				RequestedMonths: 18,
				AppliedMonths:   24,
				PendingMonths:   18,
				PendingUntil:    1796342400,
				ExtendedBytes:   9007199254740997,
				ExtendedAsOf:    "2026-12-02T00:00:00Z",
				UsageEstimate:   tt.want,
			}, got)
		})
	}
}

func TestGetRetentionPermissionError(t *testing.T) {
	ms, org := setupMock(t)
	ms.CustomHandlers[fmt.Sprintf("/v1/orgs/%s/retention", testOID)] = func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "missing org.conf.get", http.StatusForbidden)
	}

	got, err := org.GetRetention()
	require.ErrorContains(t, err, "missing org.conf.get")
	require.Nil(t, got)
}
