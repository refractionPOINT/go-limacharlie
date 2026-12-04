package limacharlie

// User-Agent the SDK sends on every request it makes.
//
// The header identifies the SDK, the exact version of it a program was built
// with, the Go runtime and the platform:
//
//	limacharlie-sdk-go/v0.0.0-20261204120000-0123456789ab (go1.27.1; linux/amd64)
//
// A program can name itself in front of that with ClientOptions.UserAgent,
// which is how a service built on the SDK tells its own traffic apart from
// every other program using the same SDK version:
//
//	my-tool/1.4.0 limacharlie-sdk-go/v0.0.0-20261204120000-0123456789ab (go1.27.1; linux/amd64)
//
// The version comes from the build information the Go toolchain embeds in the
// binary (runtime/debug.ReadBuildInfo), so it is the version of this module the
// program was actually built against, not a constant someone has to remember
// to bump. This repository publishes no tags, so it is normally a
// pseudo-version naming the commit. It reads "devel" when the module is the
// one being built (its own tests, a replace directive to a local checkout) and
// "unknown" when the binary carries no build information.
//
// The product name keeps "limacharlie-sdk" as a prefix, the whole User-Agent
// this SDK sent before, so anything that matches on that substring keeps
// matching.

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"

	"golang.org/x/net/http/httpguts"
)

const (
	// sdkProductName is the product token this SDK sends.
	sdkProductName = "limacharlie-sdk-go"
	// sdkModulePath is this module's path, looked up in the build information.
	sdkModulePath = "github.com/refractionPOINT/go-limacharlie/limacharlie"
	// maxCallerUserAgentLen bounds ClientOptions.UserAgent. A User-Agent is a
	// label, and servers truncate or refuse long headers.
	maxCallerUserAgentLen = 256
)

// sdkUserAgent is the SDK's own User-Agent, computed once per process.
var sdkUserAgent = sync.OnceValue(func() string {
	info, ok := debug.ReadBuildInfo()
	return formatSDKUserAgent(sdkVersionFromBuildInfo(info, ok), runtime.Version(), runtime.GOOS, runtime.GOARCH)
})

// formatSDKUserAgent builds the SDK's User-Agent from its parts.
func formatSDKUserAgent(version, goVersion, goos, goarch string) string {
	return fmt.Sprintf("%s/%s (%s; %s/%s)", sdkProductName, version, goVersion, goos, goarch)
}

// sdkVersionFromBuildInfo returns the version of this module recorded in a
// binary's build information.
//
// A dependency replaced by another module version reports the replacement,
// since that is the code that was compiled in. A replacement by a local
// directory, and this module being the main module, both carry the
// toolchain's "(devel)", which is reported as "devel".
func sdkVersionFromBuildInfo(info *debug.BuildInfo, ok bool) string {
	if !ok || info == nil {
		return "unknown"
	}
	version := ""
	if info.Main.Path == sdkModulePath {
		version = info.Main.Version
	} else {
		for _, dep := range info.Deps {
			if dep.Path != sdkModulePath {
				continue
			}
			version = dep.Version
			if dep.Replace != nil {
				version = dep.Replace.Version
			}
			break
		}
	}
	switch version {
	case "":
		return "unknown"
	case "(devel)":
		return "devel"
	}
	return version
}

// validateCallerUserAgent checks ClientOptions.UserAgent before it is used.
//
// The value goes into a header verbatim, so it must be a valid header field
// value: net/http refuses to send a request carrying one that is not (a line
// break, a control character), which would fail every request the client
// makes rather than the construction that set it.
func validateCallerUserAgent(ua string) error {
	if ua == "" {
		return nil
	}
	if len(ua) > maxCallerUserAgentLen {
		return NewInvalidClientOptionsError(fmt.Sprintf("invalid UserAgent: longer than %d bytes", maxCallerUserAgentLen))
	}
	if strings.TrimSpace(ua) != ua {
		return NewInvalidClientOptionsError("invalid UserAgent: leading or trailing whitespace")
	}
	if !httpguts.ValidHeaderFieldValue(ua) {
		return NewInvalidClientOptionsError("invalid UserAgent: not a valid HTTP header value")
	}
	return nil
}

// buildClientUserAgent returns the User-Agent a client sends: the caller's
// product tokens, when given, followed by the SDK's own.
func buildClientUserAgent(callerUA string) string {
	if callerUA == "" {
		return sdkUserAgent()
	}
	return callerUA + " " + sdkUserAgent()
}

// userAgent returns the User-Agent this client sends. A Client built without
// NewClient or NewClientFromLoader (a struct literal, as some tests use) sends
// the SDK's own.
func (c *Client) userAgent() string {
	if c == nil || c.userAgentHeader == "" {
		return sdkUserAgent()
	}
	return c.userAgentHeader
}
