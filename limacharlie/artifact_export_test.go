package limacharlie

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// newArtifactExportOrg returns an organization whose artifact export points
// at a download server answering with the given handler.
func newArtifactExportOrg(t *testing.T, download http.HandlerFunc) *Organization {
	t.Helper()
	dl := httptest.NewServer(download)
	t.Cleanup(dl.Close)
	ms := NewMockServer(uuid.NewString())
	t.Cleanup(ms.Close)
	ms.CustomHandlers["/v1/insight/"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(artifactExportResp{Export: dl.URL + "/export"})
	}
	org, err := ms.NewOrganization()
	require.NoError(t, err)
	return org
}

func TestExportArtifactDownload(t *testing.T) {
	t.Run("an error status reports the server's explanation", func(t *testing.T) {
		org := newArtifactExportOrg(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("signed url expired"))
		})
		_, err := org.ExportArtifact("a-1", time.Now().Add(time.Minute))
		require.Error(t, err)
		require.Contains(t, err.Error(), "(403): signed url expired")
	})
	t.Run("a deadline already past is a timeout error, not a panic", func(t *testing.T) {
		org := newArtifactExportOrg(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("no download is attempted after the deadline")
		})
		_, err := org.ExportArtifact("a-1", time.Now().Add(-time.Second))
		require.Error(t, err)
		require.Contains(t, err.Error(), "before the deadline")
	})
	t.Run("the deadline passing while not yet exported is a timeout error", func(t *testing.T) {
		org := newArtifactExportOrg(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		start := time.Now()
		_, err := org.ExportArtifact("a-1", start.Add(100*time.Millisecond))
		require.Error(t, err)
		require.Contains(t, err.Error(), "before the deadline")
		require.Less(t, time.Since(start), artifactExportPollInterval, "the wait between attempts stops at the deadline")
	})
	t.Run("a ready export returns its open body with the SDK User-Agent sent", func(t *testing.T) {
		var ua string
		org := newArtifactExportOrg(t, func(w http.ResponseWriter, r *http.Request) {
			ua = r.Header.Get("User-Agent")
			_, _ = w.Write([]byte("artifact bytes"))
		})
		body, err := org.ExportArtifact("a-1", time.Now().Add(time.Minute))
		require.NoError(t, err)
		defer func() { _ = body.Close() }()
		data, err := io.ReadAll(body)
		require.NoError(t, err)
		require.Equal(t, "artifact bytes", string(data))
		require.Equal(t, sdkUserAgent(), ua)
	})
}
