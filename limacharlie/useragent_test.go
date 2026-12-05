package limacharlie

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestSDKVersionFromBuildInfo(t *testing.T) {
	dep := func(path, version string, replace *debug.Module) *debug.Module {
		return &debug.Module{Path: path, Version: version, Replace: replace}
	}
	for _, tc := range []struct {
		name string
		info *debug.BuildInfo
		ok   bool
		want string
	}{
		{"no build information", nil, false, "unknown"},
		{"a dependency at a pseudo-version", &debug.BuildInfo{
			Main: debug.Module{Path: "example.com/tool", Version: "v1.2.3"},
			Deps: []*debug.Module{
				dep("github.com/google/uuid", "v1.6.0", nil),
				dep(sdkModulePath, "v0.0.0-20261204120000-0123456789ab", nil),
			},
		}, true, "v0.0.0-20261204120000-0123456789ab"},
		{"a dependency replaced by another version", &debug.BuildInfo{
			Main: debug.Module{Path: "example.com/tool"},
			Deps: []*debug.Module{dep(sdkModulePath, "v0.0.0-20260101000000-aaaaaaaaaaaa",
				dep("example.com/fork", "v0.0.0-20261204120000-bbbbbbbbbbbb", nil))},
		}, true, "v0.0.0-20261204120000-bbbbbbbbbbbb"},
		{"a dependency replaced by a local directory", &debug.BuildInfo{
			Main: debug.Module{Path: "example.com/tool"},
			Deps: []*debug.Module{dep(sdkModulePath, "v0.0.0-20260101000000-aaaaaaaaaaaa", dep("../go-limacharlie/limacharlie", "(devel)", nil))},
		}, true, "devel"},
		{"the main module", &debug.BuildInfo{Main: debug.Module{Path: sdkModulePath, Version: "(devel)"}}, true, "devel"},
		{"a module path that only shares a prefix", &debug.BuildInfo{
			Main: debug.Module{Path: "example.com/tool"},
			Deps: []*debug.Module{dep(sdkModulePath+"/v2", "v2.0.0", nil)},
		}, true, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, sdkVersionFromBuildInfo(tc.info, tc.ok))
		})
	}
}

func TestSDKUserAgentFormat(t *testing.T) {
	ua := sdkUserAgent()
	require.Equal(t, formatSDKUserAgent("devel", runtime.Version(), runtime.GOOS, runtime.GOARCH), ua,
		"under go test this module is the main module")
	require.Equal(t, "limacharlie-sdk-go/v0.1.0 (go1.27.1; linux/arm64)", formatSDKUserAgent("v0.1.0", "go1.27.1", "linux", "arm64"))
	require.True(t, strings.Contains(ua, "limacharlie-sdk"), "the substring servers already match on is kept")
}

func TestValidateCallerUserAgent(t *testing.T) {
	for _, ok := range []string{"", "my-tool/1.4.0", "my-tool/1.4.0 (build 7; +https://example.com)", strings.Repeat("a", maxCallerUserAgentLen)} {
		t.Run("accepts "+ok, func(t *testing.T) {
			require.NoError(t, validateCallerUserAgent(ok))
		})
	}
	for name, bad := range map[string]string{
		"line break":            "tool/1\r\nX-Injected: 1",
		"newline":               "tool/1\nfoo",
		"nul":                   "tool/1\x00",
		"delete":                "tool/1\x7f",
		"leading space":         " tool/1",
		"trailing tab":          "tool/1\t",
		"too long":              strings.Repeat("a", maxCallerUserAgentLen+1),
		"only whitespace":       "   ",
		"other control":         "tool\x1b[31m/1",
		"line break at the end": "tool/1\n",
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			err := validateCallerUserAgent(bad)
			require.Error(t, err)
			var invalid InvalidClientOptionsError
			require.ErrorAs(t, err, &invalid)
		})
	}
}

// TestClientSendsUserAgent checks the header end to end: on the JWT exchange
// and on API requests, with and without the caller's own product token, and
// whichever way the client got its options.
func TestClientSendsUserAgent(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		key := "api"
		if r.URL.Path == "/jwt" {
			key = "jwt"
		}
		seen[key] = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/jwt" {
			_, _ = w.Write([]byte(`{"jwt":"test-jwt"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	opts := func(ua string) ClientOptions {
		return ClientOptions{OID: uuid.NewString(), APIKey: uuid.NewString(), URL: srv.URL, JWTURL: srv.URL + "/jwt", UserAgent: ua}
	}
	request := func(t *testing.T, c *Client) {
		t.Helper()
		mu.Lock()
		clear(seen)
		mu.Unlock()
		_, err := c.RefreshJWT(0)
		require.NoError(t, err)
		var out Dict
		require.NoError(t, c.reliableRequest(t.Context(), http.MethodGet, "probe", makeDefaultRequest(&out)))
	}
	check := func(t *testing.T, want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, want, seen["jwt"], "JWT exchange")
		require.Equal(t, want, seen["api"], "API request")
	}

	t.Run("SDK only", func(t *testing.T) {
		c, err := NewClient(opts(""), &LCLoggerEmpty{})
		require.NoError(t, err)
		request(t, c)
		check(t, sdkUserAgent())
	})
	t.Run("caller product in front", func(t *testing.T) {
		c, err := NewClient(opts("my-tool/1.4.0"), &LCLoggerEmpty{})
		require.NoError(t, err)
		request(t, c)
		check(t, "my-tool/1.4.0 "+sdkUserAgent())
	})
	t.Run("kept when a loader supplies the credentials", func(t *testing.T) {
		c, err := NewClientFromLoader(ClientOptions{UserAgent: "my-tool/2"}, &LCLoggerEmpty{}, fixedOptionsLoader{opts("")})
		require.NoError(t, err)
		request(t, c)
		check(t, "my-tool/2 "+sdkUserAgent())
	})
	t.Run("an invalid one is refused at construction", func(t *testing.T) {
		_, err := NewClient(opts("tool\r\nX: y"), &LCLoggerEmpty{})
		var invalid InvalidClientOptionsError
		require.ErrorAs(t, err, &invalid)
	})
	t.Run("a client built as a literal sends the SDK's", func(t *testing.T) {
		require.Equal(t, sdkUserAgent(), (&Client{}).userAgent())
		require.Equal(t, sdkUserAgent(), (*Client)(nil).userAgent())
	})
}

// fixedOptionsLoader is a ClientOptionLoader that replaces the options with a
// fixed set, as the file and environment loaders do.
type fixedOptionsLoader struct{ opts ClientOptions }

func (l fixedOptionsLoader) Load(ClientOptions) (ClientOptions, error) { return l.opts, nil }

// TestPayloadTransfersSendUserAgent checks the payload download and upload,
// which go to a URL the API hands back rather than through the REST client.
func TestPayloadTransfersSendUserAgent(t *testing.T) {
	ms := NewMockServer(uuid.NewString())
	t.Cleanup(ms.Close)
	var mu sync.Mutex
	seen := map[string]string{}
	ms.CustomHandlers["/mock-payload-"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method] = r.Header.Get("User-Agent")
		mu.Unlock()
		_, _ = w.Write([]byte("payload"))
	}
	org, err := ms.NewOrganization()
	require.NoError(t, err)

	_, err = org.Payload("p")
	require.NoError(t, err)
	require.NoError(t, org.CreatePayloadFromBytes("p", []byte("x")))

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, sdkUserAgent(), seen[http.MethodGet], "download")
	require.Equal(t, sdkUserAgent(), seen[http.MethodPut], "upload")
}
