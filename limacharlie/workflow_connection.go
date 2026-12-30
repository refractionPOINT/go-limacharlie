package limacharlie

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// WorkflowMaxConnections bounds a policy's connections.
	WorkflowMaxConnections = 16
)

// The kinds of credential a policy connection holds, and what its secret's
// value must be.
const (
	// WorkflowConnectionBearer: the secret is a raw token.
	WorkflowConnectionBearer = "bearer"
	// WorkflowConnectionBasic: the secret is user:password.
	WorkflowConnectionBasic = "basic"
	// WorkflowConnectionAPIKey: the secret is a raw key, sent in Header.
	WorkflowConnectionAPIKey = "api_key"
	// WorkflowConnectionOAuth2: the secret is JSON
	// {"client_id", "client_secret"}, and "refresh_token" if the service needs
	// one. The access token comes from TokenURL.
	WorkflowConnectionOAuth2 = "oauth2"
)

// The kinds that only a workflow_connection record can have, and no connection
// that a policy declares inline. The service signs each request, and no code of
// a workflow sees the key.
const (
	// WorkflowConnectionAWS: the secret is JSON {"access_key_id",
	// "secret_access_key"}, of a user or role of AWS.
	WorkflowConnectionAWS = "aws"
	// WorkflowConnectionGoogle: the secret is the whole key file of a Google
	// service account.
	WorkflowConnectionGoogle = "google_service_account"
)

// How an oauth2 connection proves to its token service which client it is.
const (
	// WorkflowClientAuthBody: the client's ID and secret in the form of the
	// request. The default.
	WorkflowClientAuthBody = "body"
	// WorkflowClientAuthBasic: both in the Authorization header.
	WorkflowClientAuthBasic = "basic"
	// WorkflowClientAuthPrivateKey: the client signs with a private key and sends
	// no secret, as Okta and Microsoft Entra ID can ask for. The secret of the
	// connection is JSON {"client_id", "private_key"}, and "key_id" (Okta) or
	// "certificate" (Microsoft) if the token service needs one of them. The key is
	// PEM without a passphrase: RSA of 2048 to 4096 bits, or EC P-256.
	WorkflowClientAuthPrivateKey = "private_key_jwt"
)
const workflowSecretPrefix = "hive://secret/"

var (
	// workflowHeaderRe is an HTTP header name (an RFC 9110 token).
	workflowHeaderRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,128}$")
	// workflowFQDNLabelRe is one label of a public host name.
	workflowFQDNLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// WorkflowConnection is a named credential a policy lets the workflow use
// for one host. Its secret's value never appears in the source. It is the form
// that a policy declares inline. Read and write a workflow_connection record as
// a WorkflowSharedConnection: it also holds the record's test_secret, which a
// policy does not accept.
type WorkflowConnection struct {
	// Host is the public host name the connection is for. The policy's
	// http_hosts must list it.
	Host string `json:"host"`
	// Secret is hive://secret/<name>. Granting it requires read access to
	// that secret.
	Secret string `json:"secret"`
	// Kind is one of the WorkflowConnection* constants. WorkflowConnectionAWS and
	// WorkflowConnectionGoogle are for a WorkflowSharedConnection only.
	Kind string `json:"kind"`
	// Header is the header an api_key connection sends its key in. Required
	// for api_key and refused for any other kind.
	Header string `json:"header,omitempty"`
	// TokenURL is where an oauth2 connection gets its access token:
	// an absolute https URL whose host http_hosts lists. Required for
	// oauth2 and refused for any other kind.
	TokenURL string `json:"token_url,omitempty"`
}

// workflowReservedHeader reports whether the HTTP client sets the header itself.
func workflowReservedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "host", "content-length", "transfer-encoding", "connection", "keep-alive", "te", "trailer", "upgrade", "proxy-connection", "expect":
		return true
	}
	return false
}

func workflowSecretRef(field, ref string) error {
	name, ok := strings.CutPrefix(ref, workflowSecretPrefix)
	if !ok || len(name) == 0 || len(name) > 256 || !utf8.ValidString(name) || name == "." || name == ".." || strings.ContainsAny(name, "$}{?#*[]%/\\") || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("%s must be hive://secret/<name>", field)
	}
	return nil
}

// workflowPublicHost checks that host is a lowercase public DNS name: no IP
// literal, no port, no single-label or local name.
func workflowPublicHost(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !workflowFQDNLabelRe.MatchString(l) {
			return false
		}
	}
	tld := labels[len(labels)-1]
	if strings.Trim(tld, "0123456789") == "" || strings.HasPrefix(tld, "0x") && strings.Trim(tld[2:], "0123456789abcdef") == "" {
		return false
	}
	switch tld {
	case "local", "localhost", "internal", "localdomain", "arpa":
		return false
	}
	return true
}

// validate checks one connection. hosts, when not nil, are the policy's
// http_hosts, which must list the connection's host and token URL host.
func (c WorkflowConnection) validate(path string, hosts map[string]bool) error {
	if !workflowPublicHost(c.Host) {
		return fmt.Errorf("%s.host must be a public host name (lowercase, no IP, no port)", path)
	}
	if hosts != nil && !hosts[c.Host] {
		return fmt.Errorf("%s.host must also be listed in http_hosts", path)
	}
	if err := workflowSecretRef(path+".secret", c.Secret); err != nil {
		return err
	}
	switch c.Kind {
	case WorkflowConnectionBearer, WorkflowConnectionBasic, WorkflowConnectionAPIKey, WorkflowConnectionOAuth2:
	default:
		return fmt.Errorf("%s.kind must be bearer, basic, api_key or oauth2", path)
	}
	if c.Kind == WorkflowConnectionAPIKey {
		if workflowReservedHeader(c.Header) {
			return fmt.Errorf("%s.header is reserved", path)
		}
		if !workflowHeaderRe.MatchString(c.Header) {
			return fmt.Errorf("%s.header is required for api_key and must be a header name", path)
		}
	} else if c.Header != "" {
		return fmt.Errorf("%s.header is only for api_key connections", path)
	}
	if c.Kind == WorkflowConnectionOAuth2 {
		host, ok := workflowTokenURLHost(c.TokenURL)
		if !ok {
			return fmt.Errorf("%s.token_url is required for oauth2 and must be an absolute https URL on a public host", path)
		}
		if hosts != nil && !hosts[host] {
			return fmt.Errorf("%s.token_url's host must also be listed in http_hosts", path)
		}
	} else if c.TokenURL != "" {
		return fmt.Errorf("%s.token_url is only for oauth2 connections", path)
	}
	return nil
}

// workflowTokenURLHost returns the host of an oauth2 token URL, and whether
// the URL is an absolute https URL on a public host.
func workflowTokenURLHost(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || strings.Contains(raw, "#") || !workflowPublicHost(u.Host) {
		return "", false
	}
	return u.Host, true
}
