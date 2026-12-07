package limacharlie

// Tests of the requests that do not go through the REST client: the replay
// service, the Spout websocket, webhook sends and artifact chunk uploads. Each
// builds its own HTTP request, so each must set the User-Agent itself, and the
// webhook and upload paths report the server's answer in their errors.

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// callerUA is the product token the tests' clients put in front of the SDK's.
const callerUA = "my-tool/1.4.0"

// newCallerUAOrg returns an organization whose client was built with
// callerUA and whose service URLs are the given ones.
func newCallerUAOrg(t *testing.T, urls SiteURLs) *Organization {
	t.Helper()
	c, err := NewClient(ClientOptions{OID: uuid.NewString(), APIKey: uuid.NewString(), JWT: "test-jwt", UserAgent: callerUA}, &LCLoggerEmpty{})
	require.NoError(t, err)
	return &Organization{client: c, cachedURLs: &SiteConnectivityInfo{URLs: urls}}
}

// uaRecorder is an HTTP handler that records the User-Agent of every request
// and answers with a fixed status and body.
type uaRecorder struct {
	mu     sync.Mutex
	seen   []string
	status int
	body   string
}

func (u *uaRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.seen = append(u.seen, r.Header.Get("User-Agent"))
	u.mu.Unlock()
	w.WriteHeader(u.status)
	_, _ = w.Write([]byte(u.body))
}

func (u *uaRecorder) userAgents() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.seen...)
}

func TestReplayDRRuleSendsUserAgent(t *testing.T) {
	rec := &uaRecorder{status: http.StatusOK, body: `{}`}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	org := newCallerUAOrg(t, SiteURLs{Replay: srv.URL})

	_, err := org.ReplayDRRule(ReplayDRRuleRequest{Rule: Dict{"detect": Dict{"op": "exists", "path": "/"}, "respond": List{}}, Events: []Dict{{}}})
	require.NoError(t, err)
	require.Equal(t, []string{callerUA + " " + sdkUserAgent()}, rec.userAgents())
}

func TestSpoutDialSendsUserAgent(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("User-Agent"))
		mu.Unlock()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		// Take the stream request the client writes after connecting.
		_, _, _ = conn.ReadMessage()
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	dial := func(t *testing.T, s *Spout) {
		t.Helper()
		s.streamURL = wsURL
		conn, err := s.connectWebSocket(LiveStreamRequest{})
		require.NoError(t, err)
		_ = conn.Close()
	}

	t.Run("the organization client's User-Agent", func(t *testing.T) {
		dial(t, &Spout{org: newCallerUAOrg(t, SiteURLs{})})
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, callerUA+" "+sdkUserAgent(), seen[len(seen)-1])
	})
	t.Run("the SDK's when the Spout has no organization", func(t *testing.T) {
		dial(t, &Spout{})
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, sdkUserAgent(), seen[len(seen)-1])
	})
}

// newTestWebhookSender returns a sender pointed at a TLS server answering with
// rec, since webhook URLs are always https.
func newTestWebhookSender(t *testing.T, rec *uaRecorder) *WebhookSender {
	t.Helper()
	srv := httptest.NewTLSServer(rec)
	t.Cleanup(srv.Close)
	org := newCallerUAOrg(t, SiteURLs{Hooks: strings.TrimPrefix(srv.URL, "https://")})
	sender, err := org.NewWebhookSender("hook", "secret")
	require.NoError(t, err)
	sender.client = srv.Client()
	return sender
}

func TestWebhookSend(t *testing.T) {
	t.Run("sends the webhook token and the client's User-Agent", func(t *testing.T) {
		rec := &uaRecorder{status: http.StatusOK}
		require.NoError(t, newTestWebhookSender(t, rec).Send(Dict{"k": "v"}))
		require.Equal(t, []string{"lc-sdk-webhook " + callerUA + " " + sdkUserAgent()}, rec.userAgents())
	})
	t.Run("a refusal reports the start of the server's answer", func(t *testing.T) {
		rec := &uaRecorder{status: http.StatusForbidden, body: "bad secret"}
		err := newTestWebhookSender(t, rec).Send(Dict{"k": "v"})
		require.EqualError(t, err, "http status code 403: bad secret", "no padding after a short body")
	})
	t.Run("a long answer is cut at 128 bytes", func(t *testing.T) {
		rec := &uaRecorder{status: http.StatusInternalServerError, body: strings.Repeat("x", 1000)}
		err := newTestWebhookSender(t, rec).Send(Dict{"k": "v"})
		require.EqualError(t, err, "http status code 500: "+strings.Repeat("x", 128))
	})
}

// uploadPart is one artifact chunk as the ingestion endpoint received it.
type uploadPart struct {
	part, userAgent, auth string
	body                  []byte
}

// newArtifactUploadServer returns an organization whose artifact ingestion
// endpoint records every chunk and answers each with status and body.
func newArtifactUploadServer(t *testing.T, status int, body string) (*Organization, func() []uploadPart) {
	t.Helper()
	var (
		mu    sync.Mutex
		parts []uploadPart
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		parts = append(parts, uploadPart{part: r.Header.Get("lc-part"), userAgent: r.Header.Get("User-Agent"), auth: r.Header.Get("Authorization"), body: b})
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	org := newCallerUAOrg(t, SiteURLs{Artifacts: srv.URL})
	return org, func() []uploadPart {
		mu.Lock()
		defer mu.Unlock()
		return append([]uploadPart(nil), parts...)
	}
}

// setUploadPartSize sets the artifact chunk size for one test.
func setUploadPartSize(t *testing.T, n int64) {
	t.Helper()
	prev := maxUploadFilePartSize
	maxUploadFilePartSize = n
	t.Cleanup(func() { maxUploadFilePartSize = prev })
}

func TestArtifactUploadChunks(t *testing.T) {
	t.Run("every chunk carries the User-Agent and its part, and the last is done", func(t *testing.T) {
		setUploadPartSize(t, 4)
		org, parts := newArtifactUploadServer(t, http.StatusOK, "")
		data := []byte("0123456789ab")
		require.NoError(t, org.CreateArtifactFromBytes("name", data, "txt", uuid.NewString(), 1, "ingest-key"))

		got := parts()
		require.Len(t, got, 3)
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(org.GetOID()+":ingest-key"))
		names := []string{}
		var joined []byte
		sort.Slice(got, func(i, j int) bool { return got[i].part < got[j].part })
		for _, p := range got {
			require.Equal(t, callerUA+" "+sdkUserAgent(), p.userAgent)
			require.Equal(t, wantAuth, p.auth)
			names = append(names, p.part)
			joined = append(joined, p.body...)
		}
		require.Equal(t, []string{"0", "1", "done"}, names)
		require.Equal(t, data, joined, "the chunks in part order are the artifact")
	})
	t.Run("a refused chunk reports the server's answer without padding", func(t *testing.T) {
		org, _ := newArtifactUploadServer(t, http.StatusForbidden, "ingestion key revoked")
		err := org.CreateArtifactFromBytes("name", []byte("abc"), "txt", uuid.NewString(), 1, "ingest-key")
		require.EqualError(t, err, "failed to POST artifact, http status: 403 (ingestion key revoked)")
	})
	t.Run("a long answer is cut at 1 KiB", func(t *testing.T) {
		org, _ := newArtifactUploadServer(t, http.StatusInternalServerError, strings.Repeat("y", 4096))
		err := org.CreateArtifactFromBytes("name", []byte("abc"), "txt", uuid.NewString(), 1, "ingest-key")
		require.EqualError(t, err, "failed to POST artifact, http status: 500 ("+strings.Repeat("y", 1024)+")")
	})
}
