package limacharlie

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"unicode/utf8"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// WorkflowWriteReceipt identifies one acknowledged Hive commit. Matching data
// observed later is not a substitute for this receipt.
type WorkflowWriteReceipt struct {
	RecordID     RecordID `json:"record_id"`
	ETag         string   `json:"etag"`
	WriteVersion string   `json:"write_version"`
}

func validWorkflowWriteVersion(v string) bool {
	return len(v) > 0 && len(v) <= 128 && utf8.ValidString(v)
}

func workflowReceiptMatches(r *WorkflowWriteReceipt, h *HiveData, hive, oid string) bool {
	return r != nil && h != nil && validWorkflowWriteVersion(r.WriteVersion) && r.RecordID.Hive.Name == hive &&
		string(r.RecordID.Hive.Partition) == oid && string(r.RecordID.GUID) == h.SysMtd.GUID &&
		r.ETag == h.SysMtd.Etag && r.WriteVersion == h.SysMtd.WriteVersion
}

func (org *Organization) workflowVersionedCAS(ctx context.Context, hive, name string, data any, etag, version string, mtd UsrMtd) (*WorkflowWriteReceipt, error) {
	if (hive != WorkflowHive && hive != WorkflowPolicyHive) || !ValidWorkflowName(name) || etag == "0" ||
		(etag == "" && version != "") || (etag != "" && !validWorkflowWriteVersion(version)) {
		return nil, ErrWorkflowRequest
	}
	b, err := wf.Canonical(data)
	if err != nil {
		return nil, ErrWorkflowRequest
	}
	m, err := wf.Canonical(workflowMetadata(mtd))
	if err != nil {
		return nil, ErrWorkflowRequest
	}
	creating := etag == ""
	if creating {
		etag = "create-only: the record must not exist"
	}
	form := url.Values{"data": {string(b)}, "usr_mtd": {string(m)}, "etag": {etag}, "expected_version": {version}}
	raw, err := org.workflowHTTP(ctx, "hive", "POST", workflowHivePath(org, hive, name), []byte(form.Encode()), http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, 64<<10, true, 200)
	if err != nil {
		if creating && errors.Is(err, ErrWorkflowRecordChanged) {
			return nil, ErrWorkflowRecordExists
		}
		return nil, err
	}
	var ack WorkflowWriteReceipt
	if workflowStrictDecode(raw, &ack) != nil || ack.RecordID.Hive.Name != hive || string(ack.RecordID.Hive.Partition) != org.GetOID() ||
		string(ack.RecordID.Name) != name || !ValidWorkflowOID(string(ack.RecordID.GUID)) || ack.ETag == "" || ack.ETag == "0" ||
		!validWorkflowWriteVersion(ack.WriteVersion) || ack.WriteVersion == version {
		return nil, &WorkflowError{Code: "invalid_response", Status: http.StatusOK, Unknown: true}
	}
	return &ack, nil
}
