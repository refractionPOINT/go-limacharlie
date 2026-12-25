package limacharlie

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
)

// Organization holds a connection to the LC cloud organization
type Organization struct {
	workflowAuth      workflowTokenCache
	workflowFleetAuth workflowTokenCache
	// workflowWiderUpload is the last upload whose build needed the token of a fleet call.
	workflowWiderUpload atomic.Pointer[string]
	client              *Client
	logger              LCLogger
	invID               string

	mCachedUrls sync.Mutex
	cachedURLs  *SiteConnectivityInfo
	urlsReady   chan struct{}
	spout       *Spout
	spoutMutex  sync.Mutex
}

// OrganizationInformation has the information about the organization
type OrganizationInformation struct {
	OID            string            `json:"oid,omitempty"`
	SensorVersion  string            `json:"sensor_version,omitempty"`
	LatestVersions map[string]string `json:"latest_versions,omitempty"`
	NumberOutputs  int64             `json:"n_outputs,omitempty"`
	NumberInstKeys int64             `json:"n_installation_keys,omitempty"`
	NumberRules    int64             `json:"n_rules,omitempty"`
	Name           string            `json:"name,omitempty"`
	SensorQuota    int64             `json:"sensor_quota,omitempty"`
}

type NewOrganizationResponse struct {
	Data    NewOrganizationDataResponse `json:"data,omitempty"`
	Success bool                        `json:"success,omitempty"`
}

type NewOrganizationDataResponse struct {
	Oid string `json:"oid,omitempty"`
}

// OnlineCount contains the amount of active sensors for an organization
type OnlineCount struct {
	Count int64 `json:"count,omitempty"`
}

type SiteConnectivityInfo struct {
	URLs     SiteURLs          `json:"url"`
	Certs    map[string]string `json:"certs"`
	SiteName string            `json:"site_name"`
}

// SiteURLs contains the URLs for various LimaCharlie services
type SiteURLs struct {
	Lc               string          `json:"lc"`
	LcWss            string          `json:"lc_wss"`
	EDR              string          `json:"edr"`
	Logs             string          `json:"logs"`
	Artifacts        string          `json:"artifacts"`
	Replay           string          `json:"replay"`
	Live             string          `json:"live"`
	Hooks            string          `json:"hooks"`
	Search           string          `json:"search"`
	Cases            string          `json:"cases"`
	AI               string          `json:"ai"`
	RegionCode       string          `json:"region_code"`
	PrivateEndpoints map[string]bool `json:"private_endpoints,omitempty"`
}

// ToMap converts SiteURLs to a map for backward compatibility
func (s SiteURLs) ToMap() map[string]string {
	return map[string]string{
		"lc":        s.Lc,
		"lc_wss":    s.LcWss,
		"edr":       s.EDR,
		"logs":      s.Logs,
		"artifacts": s.Artifacts,
		"replay":    s.Replay,
		"live":      s.Live,
		"hooks":     s.Hooks,
		"search":    s.Search,
		"cases":     s.Cases,
		"ai":        s.AI,
	}
}

// getServiceRoot resolves the base URL for a micro-service (e.g. "cases", "ai")
// from the organization's URL map. The returned value always includes a scheme:
// if the configured host already carries one it is returned as-is (this is what
// the mock server does), otherwise "https://" is prepended. The result is a base
// host with no trailing slash, suitable for use as a restRequest URL root.
func (o *Organization) getServiceRoot(name string) (string, error) {
	urls, err := o.GetURLs()
	if err != nil {
		return "", err
	}
	host, ok := urls[name]
	if !ok || host == "" {
		return "", fmt.Errorf("%s URL not found in organization URLs", name)
	}
	if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
		host = "https://" + host
	}
	return strings.TrimRight(host, "/"), nil
}

// NewOrganization initialize a link to an organization
func NewOrganization(c *Client) (*Organization, error) {
	return &Organization{
		client: c,
		logger: c.logger,
	}, nil
}

// NewOrganizationFromClientOptions initialize an organization from client options
func NewOrganizationFromClientOptions(opt ClientOptions, logger LCLogger) (*Organization, error) {
	c, err := NewClient(opt, logger)
	if err != nil {
		return nil, err
	}
	return NewOrganization(c)
}

// Get the OID of the organization.
func (o *Organization) GetOID() string {
	return o.client.options.OID
}

// Permission represents the permission granted in LC
type Permission struct {
	Name string
}

// NoPermission is an empty permission slice
func NoPermission() []Permission {
	return make([]Permission, 0)
}

// MakePermissions create a permission slice based on permissions name
func MakePermissions(arr []string) []Permission {
	permissions := make([]Permission, len(arr))
	for i, p := range arr {
		permissions[i] = Permission{p}
	}
	return permissions
}

func arrayExistsInString(key string, arr []string) bool {
	for _, v := range arr {
		if key == v {
			return true
		}
	}
	return false
}

// Authorize validate requested permissions for the organization
func (org *Organization) Authorize(permissionsNeeded []string) (string, []Permission, error) {
	effective := NoPermission()
	result, err := org.client.WhoAmI()
	if err != nil {
		return "", effective, fmt.Errorf("Error with WhoAmI request: %s", err)
	}

	if result.UserPermissions != nil && len(*result.UserPermissions) > 1 {
		// permissions for multiple orgs
		effectiveNames := (*result.UserPermissions)[org.client.options.OID]
		effective = MakePermissions(effectiveNames)
	} else if result.Organizations != nil {
		// machine token
		orgs := *result.Organizations
		found := arrayExistsInString(org.client.options.OID, orgs)
		if found {
			if result.Permissions != nil {
				effective = MakePermissions(*result.Permissions)
			}
		}
	}

	missing := []string{}
	mapEffective := makeSet(effective)
	for _, p := range permissionsNeeded {
		if _, found := mapEffective[p]; !found {
			missing = append(missing, p)
		}
	}

	if len(missing) > 0 {
		return "", NoPermission(), fmt.Errorf("unauthorized, missing permissions: %q", missing)
	}

	ident := ""
	if result.Identity != nil {
		ident = *result.Identity
	}
	return ident, effective, nil
}

// Get detailed permission information about the current auth used.
func (org *Organization) WhoAmI() (WhoAmIJsonResponse, error) {
	return org.client.WhoAmI()
}

func makeSet(arr []Permission) map[string]struct{} {
	m := map[string]struct{}{}
	for _, v := range arr {
		m[v.Name] = struct{}{}
	}
	return m
}

// GetCurrentJWT returns the JWT of the client
func (org *Organization) GetCurrentJWT() string {
	return org.client.GetCurrentJWT()
}

// RefreshJWT returns the refreshed JWT of the client
func (org *Organization) RefreshJWT(duration time.Duration) string {
	jwt, _ := org.client.RefreshJWT(duration)
	return jwt
}

func (org *Organization) WithInvestigationID(invID string) *Organization {
	org.invID = invID
	return org
}

func (o *Organization) GetURLs() (map[string]string, error) {
	return o.GetURLsWithContext(context.Background())
}

// GetURLsWithContext returns the organization's service URLs. The context is
// used when the URLs are not already cached, allowing callers to cancel URL
// discovery and any retries it performs.
func (o *Organization) GetURLsWithContext(ctx context.Context) (map[string]string, error) {
	info, err := o.getSiteConnectivityInfo(ctx)
	if err != nil {
		return nil, err
	}
	return info.URLs.ToMap(), nil
}

func (o *Organization) GetSiteConnectivityInfo() (*SiteConnectivityInfo, error) {
	return o.getSiteConnectivityInfo(context.Background())
}

func (o *Organization) getSiteConnectivityInfo(ctx context.Context) (*SiteConnectivityInfo, error) {
	for {
		o.mCachedUrls.Lock()
		if o.cachedURLs != nil {
			info := o.cachedURLs
			o.mCachedUrls.Unlock()
			return info, nil
		}
		if o.urlsReady != nil {
			ready := o.urlsReady
			o.mCachedUrls.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ready:
				continue
			}
		}

		ready := make(chan struct{})
		o.urlsReady = ready
		o.mCachedUrls.Unlock()

		resp := &SiteConnectivityInfo{}
		err := o.client.reliableRequest(ctx, http.MethodGet, fmt.Sprintf("orgs/%s/url", o.client.options.OID), makeDefaultRequest(resp))

		o.mCachedUrls.Lock()
		if err == nil {
			o.cachedURLs = resp
		}
		o.urlsReady = nil
		close(ready)
		o.mCachedUrls.Unlock()
		return resp, err
	}
}

func (o *Organization) GetInfo() (OrganizationInformation, error) {
	resp := OrganizationInformation{}
	if err := o.client.reliableRequest(context.Background(), http.MethodGet, fmt.Sprintf("orgs/%s", o.client.options.OID), makeDefaultRequest(&resp)); err != nil {
		return OrganizationInformation{}, err
	}
	return resp, nil
}

// GetOnlineCount Gets the amount of online sensor for the organization
func (o *Organization) GetOnlineCount() (OnlineCount, error) {
	resp := OnlineCount{}
	if err := o.client.reliableRequest(context.Background(), http.MethodGet, fmt.Sprintf("online/%s", o.client.options.OID), makeDefaultRequest(&resp)); err != nil {
		return OnlineCount{}, err
	}
	return resp, nil
}

func (o *Organization) CreateOrganization(location, name string, template ...interface{}) (NewOrganizationResponse, error) {
	// If a template is specified, normalize it to a yaml string.
	yamlTemplate := ""
	if len(template) != 0 {
		t := template[0]
		if s, ok := t.(string); ok {
			yamlTemplate = s
		} else {
			b, err := yaml.Marshal(t)
			if err != nil {
				return NewOrganizationResponse{}, err
			}
			yamlTemplate = string(b)
		}
	}
	resp := NewOrganizationResponse{}
	req := Dict{
		"loc":  location,
		"name": name,
	}
	if yamlTemplate != "" {
		req["template"] = yamlTemplate
	}
	request := makeDefaultRequest(&resp).withFormData(req).withTimeout(restCreateOrgTimeout)
	if err := o.client.reliableRequest(context.Background(), http.MethodPost, "orgs/new", request); err != nil {
		return NewOrganizationResponse{}, err
	}
	return resp, nil
}

func (o *Organization) GetDeleteConfirmationToken() (string, error) {
	resp := struct {
		ConfirmationToken string `json:"confirmation,omitempty"`
	}{}
	request := makeDefaultRequest(&resp)
	if err := o.client.reliableRequest(context.Background(), http.MethodGet, fmt.Sprintf("orgs/%s/delete", o.client.options.OID), request); err != nil {
		return "", err
	}
	return resp.ConfirmationToken, nil
}

func (o *Organization) DeleteOrganization(confirmationToken string) (bool, error) {
	resp := struct {
		Success bool `json:"success"`
	}{}
	req := Dict{
		"confirmation": confirmationToken,
	}
	request := makeDefaultRequest(&resp).withQueryData(req)
	if err := o.client.reliableRequest(context.Background(), http.MethodDelete, fmt.Sprintf("orgs/%s/delete", o.client.options.OID), request); err != nil {
		return false, err
	}
	return resp.Success, nil
}
func (o *Organization) SetQuota(quota int64) (bool, error) {
	resp := struct {
		Success bool `json:"success"`
	}{}
	request := makeDefaultRequest(&resp).withQueryData(Dict{
		"quota": quota,
	})
	if err := o.client.reliableRequest(context.Background(), http.MethodPost, fmt.Sprintf("orgs/%s/quota", o.client.options.OID), request); err != nil {
		return false, err
	}
	return resp.Success, nil
}

func (o *Organization) ExtensionRequest(responseData interface{}, extensionName string, action string, data Dict, isImpersonate bool) error {
	return o.client.extensionRequest(responseData, extensionName, action, data, isImpersonate)
}

// AddToGroup Adds this organization to a given group
func (o *Organization) AddToGroup(gid string) (bool, error) {
	resp := struct {
		Success bool `json:"success"`
	}{}
	request := makeDefaultRequest(&resp).withQueryData(Dict{
		"oid": o.client.options.OID,
	})
	if err := o.client.reliableRequest(context.Background(), http.MethodPost, fmt.Sprintf("groups/%s/orgs", gid), request); err != nil {
		return false, err
	}
	return resp.Success, nil
}

func (org *Organization) Close() {
	org.spoutMutex.Lock()
	defer org.spoutMutex.Unlock()
	if org.spout != nil {
		org.spout.Shutdown()
	}
	org.client.httpClient.CloseIdleConnections()
}

// MakeInteractive enables interactive mode on this instance if it was not created with is_interactive.
// This creates a Spout to track tasks sent to sensors in real-time.
func (o *Organization) MakeInteractive() error {
	if o.invID == "" {
		return fmt.Errorf("investigation ID must be set for interactive mode to be enabled")
	}

	// Try to acquire the mutex
	o.spoutMutex.Lock()
	defer o.spoutMutex.Unlock()

	// Check if spout is already initialized
	if o.spout != nil {
		return nil
	}

	// Create a new Spout for event tracking
	spout, err := NewSpout(o, "event", WithInvestigationID(o.invID))
	if err != nil {
		return fmt.Errorf("failed to create spout: %v", err)
	}

	// Start the Spout
	if err := spout.Start(); err != nil {
		return fmt.Errorf("failed to start spout: %v", err)
	}

	// Store the spout reference
	o.spout = spout
	return nil
}
