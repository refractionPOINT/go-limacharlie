package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// cloudAdapterHive holds the cloud adapters: the only hive with leases.
const cloudAdapterHive = "cloud_sensor"

// ErrRestartOutcomeUnknown says that it is not known whether a cloud adapter
// was asked to restart. Do not send the restart again: read the lease, and
// compare its holder with the one before.
var ErrRestartOutcomeUnknown = errors.New("it is not known whether the adapter was asked to restart: compare the holder in its lease with the one before")

func (org *Organization) cloudAdapterCall(ctx context.Context, method, name, action string, request restRequest) error {
	path := fmt.Sprintf("hive/%s/%s/%s/%s", cloudAdapterHive, org.GetOID(), url.PathEscape(name), action)
	return org.client.reliableRequest(ctx, method, path, request)
}

// GetCloudAdapterLease returns who runs a cloud adapter now. name is the key of
// its cloud_sensor record. Holder is an opaque text, a new one at every start
// of the adapter. It needs cloudsensor.get.mtd.
func (org *Organization) GetCloudAdapterLease(ctx context.Context, name string) (*wf.AdapterLease, error) {
	lease := &wf.AdapterLease{}
	if err := org.cloudAdapterCall(ctx, http.MethodGet, name, "lease", makeDefaultRequest(lease)); err != nil {
		return nil, fmt.Errorf("failed to read the lease of cloud adapter %q: %w", name, err)
	}
	if lease.Name != name {
		return nil, fmt.Errorf("failed to read the lease of cloud adapter %q: the answer is not about it", name)
	}
	return lease, nil
}

// RestartCloudAdapter restarts a cloud adapter that stays enabled: the host that
// runs it lets go of it, and a host takes it again. A few events may arrive
// twice meanwhile. It needs cloudsensor.get.mtd and cloudsensor.set.mtd.
//
// The answer says only that the restart was asked for. It is done once
// GetCloudAdapterLease shows IsHeld with another Holder than HolderBefore.
//
// A restart is never repeated after an attempt that may have worked. The error
// then matches ErrRestartOutcomeUnknown. Any other error means that the
// adapter was not touched, for example because it is disabled or has just
// started.
func (org *Organization) RestartCloudAdapter(ctx context.Context, name string) (*wf.AdapterRestartReply, error) {
	failed := func(err error) error { return fmt.Errorf("failed to restart cloud adapter %q: %w", name, err) }
	if err := ctx.Err(); err != nil {
		return nil, failed(err)
	}
	reply := &wf.AdapterRestartReply{}
	request := makeDefaultRequest(reply)
	request.noAmbiguousRetry = true
	// Once more after an expired token or a rate limit, which come before the
	// request is handled.
	request.nRetries = 1
	// Get the token here: without one nothing is sent.
	if c := org.client; c.options.JWT == "" && c.options.APIKey != "" {
		if _, err := c.RefreshJWT(c.options.JWTExpiryTime); err != nil {
			return nil, failed(err)
		}
		request.tokenFresh = true
	}
	if err := org.cloudAdapterCall(ctx, http.MethodPost, name, "restart", request); err != nil {
		if restartNotSent(err) {
			return nil, failed(err)
		}
		return nil, failed(fmt.Errorf("%w (%w)", ErrRestartOutcomeUnknown, err))
	}
	if reply.Name != name {
		return nil, failed(ErrRestartOutcomeUnknown) // an empty answer, or one about something else
	}
	return reply, nil
}

// restartNotSent reports whether a failed restart certainly left the adapter
// alone: a refusal, or an API gateway that says it did not pass it on. A 503 of
// anything else on the way can come after the restart was asked for.
func restartNotSent(err error) bool {
	var answer RESTError
	if !errors.As(err, &answer) {
		return false
	}
	status := answer.StatusCode()
	if status == http.StatusServiceUnavailable {
		var gateway struct {
			Retry bool `json:"retry"`
		}
		return json.Unmarshal([]byte(answer.body), &gateway) == nil && gateway.Retry
	}
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}
