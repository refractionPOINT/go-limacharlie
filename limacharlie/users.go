package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// OrgUserInfo represents detailed information about a direct user in an organization
type OrgUserInfo struct {
	Email       string   `json:"email,omitempty"`
	UID         string   `json:"uid,omitempty"`
	Permissions []string `json:"perms,omitempty"`
	MFAEnabled  bool     `json:"MFA_enabled,omitempty"`
	MFATypes    []string `json:"MFA_types,omitempty"`
}

// OrgGroupUserInfo represents a user who has access via groups
type OrgGroupUserInfo struct {
	Email           string          `json:"email,omitempty"`
	Groups          map[string]bool `json:"groups,omitempty"`
	MFAEnabled      bool            `json:"MFA_enabled,omitempty"`
	MFATypes        []string        `json:"MFA_types,omitempty"`
	HasDirectAccess bool            `json:"hasDirectAccess,omitempty"`
}

// OrgGroupBrief contains brief group info within permissions response
type OrgGroupBrief struct {
	Name        string   `json:"name,omitempty"`
	Permissions []string `json:"perms,omitempty"`
	Owners      []string `json:"owners,omitempty"`
}

// OrgUsersPermissions contains the full permissions response for an organization
type OrgUsersPermissions struct {
	UserPermissions map[string][]string         `json:"user_permissions,omitempty"`
	DirectUsers     []OrgUserInfo               `json:"direct_users,omitempty"`
	FromGroups      map[string]OrgGroupUserInfo `json:"from_groups,omitempty"`
	GroupInfo       map[string]OrgGroupBrief    `json:"group_info,omitempty"`
}

// AddUserResponse contains the response from adding a user
type AddUserResponse struct {
	Success    bool   `json:"success,omitempty"`
	Role       string `json:"role,omitempty"`
	InviteSent bool   `json:"invite_sent,omitempty"`
}

// InviteUserResponse is the answer of `POST /invite/user`. At most one field
// is set:
//
//   - neither: no account existed, it was created and a set-password link
//     was emailed.
//   - Exists: the account already existed, nothing was created or sent.
//   - SSORequired: the email domain enforces single sign-on, so no account
//     was created and nothing was sent; the person signs in once with their
//     company SSO, and can then be added.
type InviteUserResponse struct {
	Exists      bool `json:"exists,omitempty"`
	SSORequired bool `json:"sso_required,omitempty"`
}

// AccountCreated reports whether the call created a new account (and so
// emailed a set-password link).
func (r *InviteUserResponse) AccountCreated() bool {
	return r != nil && !r.Exists && !r.SSORequired
}

// SetUserRoleResponse contains the response from setting user role
type SetUserRoleResponse struct {
	Success     bool     `json:"success,omitempty"`
	Role        string   `json:"role,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

// Valid user roles in LimaCharlie
const (
	UserRoleOwner         = "Owner"
	UserRoleAdministrator = "Administrator"
	UserRoleOperator      = "Operator"
	UserRoleViewer        = "Viewer"
	UserRoleBasic         = "Basic"
)

// GetUsers retrieves the list of user emails with access to this organization
func (org *Organization) GetUsers() ([]string, error) {
	var response struct {
		Users []string `json:"users"`
	}
	urlPath := fmt.Sprintf("orgs/%s/users", org.GetOID())

	request := makeDefaultRequest(&response)

	if err := org.client.reliableRequest(context.Background(), http.MethodGet, urlPath, request); err != nil {
		return nil, err
	}

	return response.Users, nil
}

// InviteUser creates a LimaCharlie account for an email address that has none
// and emails the person a link to set a password (`POST /invite/user`). It is
// idempotent: for an existing account nothing is created or sent
// (`Exists`), and for an email domain that enforces single sign-on nothing is
// created or sent either (`SSORequired`).
//
// Call it before AddUser, or Group.AddMember/AddOwner, with inviteMissing set,
// to give a person who has no account access in one step. Those calls alone
// only email a "sign up, then ask again" notice when the account is missing.
// Once the account exists the add can still answer that notice, in the rare
// case the account cannot be resolved yet; check the add's answer.
//
// This is a user-level call: it needs the credentials of a person. With an
// organization API key the API answers 401 ("only users can invite users"),
// which comes back as a RESTError whose StatusCode is 401 (the add calls
// still work with such a key, but then only email the notice).
//
// Only a 401 (after a JWT refresh) or 429 is retried; any other failure,
// including a transport error, a 5xx or an answer that cannot be parsed, is
// returned as is and the call is not replayed:
// the account may have been created and the email sent before the answer was
// lost, and a replay would answer `Exists`. Check the account (or call again
// knowing the second answer says `Exists`) before reporting it as pre-existing.
// An answer that is not a JSON object is an error.
func (c *Client) InviteUser(email string) (*InviteUserResponse, error) {
	var raw json.RawMessage

	data := map[string]interface{}{
		"user_email": email,
	}
	request := makeDefaultRequest(&raw).withFormData(data).withoutAmbiguousRetry()

	if err := c.reliableRequest(context.Background(), http.MethodPost, "invite/user", request); err != nil {
		return nil, err
	}

	// An empty body or null must not read as "account created".
	var response InviteUserResponse
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("invite user: unexpected response %q", string(trimmed))
	}
	if err := json.Unmarshal(trimmed, &response); err != nil {
		return nil, fmt.Errorf("invite user: %w", err)
	}

	return &response, nil
}

// InviteUser is Client.InviteUser, for callers that only hold an Organization.
// It is still a user-level call, not scoped to this organization.
func (org *Organization) InviteUser(email string) (*InviteUserResponse, error) {
	return org.client.InviteUser(email)
}

// AddUser adds a user to the organization
// email: the user's email address
// inviteMissing: if true and the user has no LimaCharlie account, the API only
// emails a legacy "sign up, then get added again" notice and returns
// InviteSent (use InviteUser first to create the account instead)
// role: the role to assign (Owner, Administrator, Operator, Viewer, Basic)
//
// Only a 401 (after a JWT refresh) or 429 is retried; a transport error, a
// 5xx or an answer that cannot be parsed is returned and not replayed. The
// first attempt may have made the add (or sent the legacy invite email)
// before the answer was lost, and a replay would answer "already a member",
// without the role, or send the email twice. After such an error, check the
// user list before concluding the person was not added.
func (org *Organization) AddUser(email string, inviteMissing bool, role string) (*AddUserResponse, error) {
	var response AddUserResponse
	urlPath := fmt.Sprintf("orgs/%s/users", org.GetOID())

	data := map[string]interface{}{
		"email": email,
		"role":  role,
	}
	if inviteMissing {
		data["invite_missing"] = "true"
	}

	// Never replayed after an ambiguous failure: a replay of an add that the
	// first attempt already made answers "already a member" with no role
	// echoed, and can send the legacy invite email twice.
	request := makeDefaultRequest(&response).withFormData(data).withoutAmbiguousRetry()

	if err := org.client.reliableRequest(context.Background(), http.MethodPost, urlPath, request); err != nil {
		return nil, err
	}

	return &response, nil
}

// RemoveUser removes a user from the organization
// email: the user's email address to remove
func (org *Organization) RemoveUser(email string) error {
	urlPath := fmt.Sprintf("orgs/%s/users", org.GetOID())

	data := map[string]interface{}{
		"email": email,
	}

	request := makeDefaultRequest(nil).withFormData(data)

	if err := org.client.reliableRequest(context.Background(), http.MethodDelete, urlPath, request); err != nil {
		return err
	}

	return nil
}

// GetUsersPermissions retrieves detailed permission information for all users
// This includes direct users, users from groups, and group info
func (org *Organization) GetUsersPermissions() (*OrgUsersPermissions, error) {
	var response OrgUsersPermissions
	urlPath := fmt.Sprintf("orgs/%s/users/permissions", org.GetOID())

	request := makeDefaultRequest(&response)

	if err := org.client.reliableRequest(context.Background(), http.MethodGet, urlPath, request); err != nil {
		return nil, err
	}

	return &response, nil
}

// AddUserPermission adds a specific permission to a user
// email: the user's email address
// perm: the permission to add
func (org *Organization) AddUserPermission(email, perm string) error {
	urlPath := fmt.Sprintf("orgs/%s/users/permissions", org.GetOID())

	data := map[string]interface{}{
		"email": email,
		"perm":  perm,
	}

	request := makeDefaultRequest(nil).withFormData(data)

	if err := org.client.reliableRequest(context.Background(), http.MethodPost, urlPath, request); err != nil {
		return err
	}

	return nil
}

// RemoveUserPermission removes a specific permission from a user
// email: the user's email address
// perm: the permission to remove
func (org *Organization) RemoveUserPermission(email, perm string) error {
	urlPath := fmt.Sprintf("orgs/%s/users/permissions", org.GetOID())

	data := map[string]interface{}{
		"email": email,
		"perm":  perm,
	}

	request := makeDefaultRequest(nil).withFormData(data)

	if err := org.client.reliableRequest(context.Background(), http.MethodDelete, urlPath, request); err != nil {
		return err
	}

	return nil
}

// SetUserRole sets the role for a user in the organization
// email: the user's email address
// role: the role to set (Owner, Administrator, Operator, Viewer, Basic)
func (org *Organization) SetUserRole(email, role string) (*SetUserRoleResponse, error) {
	var response SetUserRoleResponse
	urlPath := fmt.Sprintf("orgs/%s/users/role", org.GetOID())

	data := map[string]interface{}{
		"email": email,
		"role":  role,
	}

	request := makeDefaultRequest(&response).withFormData(data)

	if err := org.client.reliableRequest(context.Background(), http.MethodPut, urlPath, request); err != nil {
		return nil, err
	}

	return &response, nil
}
