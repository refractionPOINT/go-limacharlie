package limacharlie

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

type Payload struct {
	Name      string `json:"name"`
	Oid       string `json:"oid"`
	Size      uint64 `json:"size"`
	By        string `json:"by"`
	CreatedOn uint64 `json:"created"`
}
type payloadsList struct {
	Payloads map[PayloadName]Payload `json:"payloads"`
}
type PayloadName = string
type payloadGetPointer struct {
	URL string `json:"get_url"`
}
type payloadPutPointer struct {
	URL string `json:"put_url"`
}

// List all the Payloads in an LC organization.
func (org *Organization) Payloads() (map[PayloadName]Payload, error) {
	resp := payloadsList{}
	request := makeDefaultRequest(&resp)
	if err := org.client.reliableRequest(context.Background(), http.MethodGet, fmt.Sprintf("payload/%s", org.client.options.OID), request); err != nil {
		return nil, err
	}
	return resp.Payloads, nil
}

// Download the content of a Payload in an LC organization.
func (org *Organization) Payload(name PayloadName) ([]byte, error) {
	httpResp, err := org.getPayload(context.Background(), name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = httpResp.Body.Close() }()
	data, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// PayloadReader is Payload as a stream, for a caller that cannot hold a payload
// of any size in memory. The caller closes it.
func (org *Organization) PayloadReader(ctx context.Context, name PayloadName) (io.ReadCloser, error) {
	httpResp, err := org.getPayload(ctx, name)
	if err != nil {
		return nil, err
	}
	if !isSuccessStatus(httpResp.StatusCode) {
		_ = httpResp.Body.Close()
		return nil, fmt.Errorf("failed to download payload %q: %s", name, httpResp.Status)
	}
	return httpResp.Body, nil
}

// getPayload requests the content of a Payload. The caller closes the body.
func (org *Organization) getPayload(ctx context.Context, name PayloadName) (*http.Response, error) {
	resp := payloadGetPointer{}
	request := makeDefaultRequest(&resp)
	if err := org.client.reliableRequest(ctx, http.MethodGet, fmt.Sprintf("payload/%s/%s", org.client.options.OID, url.PathEscape(name)), request); err != nil {
		return nil, err
	}
	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, resp.URL, nil)
	if err != nil {
		return nil, err
	}
	getReq.Header.Set("User-Agent", org.client.userAgent())
	return http.DefaultClient.Do(getReq)
}

// Delete a Payload from within an LC organization.
func (org *Organization) DeletePayload(name PayloadName) error {
	resp := Dict{}
	request := makeDefaultRequest(&resp)
	if err := org.client.reliableRequest(context.Background(), http.MethodDelete, fmt.Sprintf("payload/%s/%s", org.client.options.OID, url.PathEscape(name)), request); err != nil {
		return err
	}
	return nil
}

// Create a Payload in an LC organization.
func (org *Organization) CreatePayloadFromBytes(name PayloadName, data []byte) error {
	return org.CreatePayloadFromReader(name, bytes.NewBuffer(data))
}

func (org *Organization) CreatePayloadFromReader(name PayloadName, data io.Reader) error {
	resp := payloadPutPointer{}
	request := makeDefaultRequest(&resp)
	if err := org.client.reliableRequest(context.Background(), http.MethodPost, fmt.Sprintf("payload/%s/%s", org.client.options.OID, url.PathEscape(name)), request); err != nil {
		return err
	}
	c := &http.Client{}
	req, err := http.NewRequest(http.MethodPut, resp.URL, data)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", org.client.userAgent())
	httpResp, err := c.Do(req)
	if err != nil {
		return err
	}
	if httpResp.StatusCode != 200 {
		return fmt.Errorf("failed to PUT payload, http status: %d", httpResp.StatusCode)
	}
	return nil
}
