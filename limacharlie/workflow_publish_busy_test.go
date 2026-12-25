package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// publishAttempt is one Publish of the decision package, on a clock that only its pauses move.
type publishAttempt struct {
	uploads, compiles []workflowReply // the first answers. After them the request is taken
	lease             time.Duration   // of the upload, 15 minutes when 0
	deadline          time.Duration   // of the caller's context, none when 0

	err    error
	asked  map[string][]string // the bodies, by the end of the path
	at     []time.Duration     // when each request was sent
	builds int
}

type workflowReply struct {
	status int
	body   any
}

func (p *publishAttempt) run(t *testing.T) {
	t.Helper()
	b, err := wf.Decode[wf.Bundle](decisionPackage)
	require.NoError(t, err)
	files, _, _, digest := testSourceInventory(t, b)
	distinct, err := workflowInventory(files)
	require.NoError(t, err)
	id, err := wf.Digest(b.Manifest)
	require.NoError(t, err)
	objects := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer objects.Close()
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", objects.URL)
	p.asked = map[string][]string{}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				p.builds++
				return workflowResponse(200, wf.Build{BuildID: "build", State: "completed", Revision: "2", PackageSHA256: digest, ArtifactSHA256: id})
			}
			raw, _ := io.ReadAll(r.Body)
			kind := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			p.asked[kind] = append(p.asked[kind], string(raw))
			p.at = append(p.at, time.Since(start))
			replies := &p.compiles
			if kind == "uploads" {
				replies = &p.uploads
			}
			if len(*replies) != 0 {
				reply := (*replies)[0]
				*replies = (*replies)[1:]
				return workflowResponse(reply.status, reply.body)
			}
			if kind == "compile" {
				return workflowResponse(202, wf.Build{BuildID: "build", State: "queued", Revision: "1", PackageSHA256: digest})
			}
			lease := p.lease
			if lease == 0 {
				lease = 15 * time.Minute
			}
			u := wf.Upload{Targets: []string{}, UploadID: "example", ExpiresAtMS: uint64(time.Now().Add(lease).UnixMilli())}
			for i, f := range distinct {
				u.Slots = append(u.Slots, wf.Slot{Slot: fmt.Sprint(i), URL: objects.URL + "/" + f.SHA256, SHA256: f.SHA256, Size: f.Size})
			}
			return workflowResponse(int(workflowRoutes["create_upload"].SuccessStatus), u)
		})
		ctx := t.Context()
		if p.deadline != 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, p.deadline)
			defer cancel()
		}
		_, p.err = org.Publish(ctx, b, nil, "k")
	})
}

// pauses are the times between the requests, without the first answer of each kind.
func (p *publishAttempt) pauses() (out []time.Duration) {
	for i := 1; i < len(p.at); i++ {
		if d := p.at[i] - p.at[i-1]; d != 0 {
			out = append(out, d)
		}
	}
	return out
}

var (
	publishBusy    = workflowReply{503, Dict{"error_code": "unavailable", "reason_code": "CAPACITY_BUSY", "retryable": true, "retry_after_ms": 10000, "message": "16 builds of the organization wait"}}
	publishLimited = workflowReply{429, Dict{"error_code": "budget_exceeded", "reason_code": "LIMIT_REACHED", "retryable": true, "retry_after_ms": 60000, "message": "the limit of requests is reached", "error": "api quota exceeded"}}
)

func TestWorkflowPublishWaitsForRoom(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal workflowReply
		least   time.Duration
	}{"busy": {publishBusy, 10 * time.Second}, "limited": {publishLimited, time.Minute}} {
		t.Run(name, func(t *testing.T) {
			twice := []workflowReply{tc.refusal, tc.refusal}
			p := publishAttempt{uploads: twice, compiles: slices.Clone(twice)}
			p.run(t)
			require.NoError(t, p.err)
			require.Equal(t, 1, p.builds)
			for kind, bodies := range p.asked {
				require.Len(t, bodies, 3, kind)
				require.Len(t, slices.Compact(bodies), 1, "each %s has the same key", kind)
			}
			// Never sooner than the service asks, and not all callers at the same moment.
			pauses := p.pauses()
			require.Len(t, pauses, 4)
			for _, pause := range pauses {
				require.GreaterOrEqual(t, pause, tc.least)
				require.Less(t, pause, tc.least*3/2)
			}
			slices.Sort(pauses)
			require.Greater(t, len(slices.Compact(pauses)), 1)
		})
	}
}

func TestWorkflowPublishWithoutRoom(t *testing.T) {
	for name, tc := range map[string]struct {
		attempt    publishAttempt
		most       time.Duration
		code, says string
	}{
		"upload":               {publishAttempt{uploads: slices.Repeat([]workflowReply{publishBusy}, 100)}, 12 * time.Minute, "unavailable", "16 builds of the organization wait. Nothing was uploaded: publish again later"},
		"upload, short wait":   {publishAttempt{uploads: slices.Repeat([]workflowReply{publishBusy}, 100), deadline: time.Minute}, time.Minute, "unavailable", "Nothing was uploaded"},
		"upload, long wait":    {publishAttempt{uploads: slices.Repeat([]workflowReply{publishBusy}, 100), deadline: time.Hour}, 12 * time.Minute, "unavailable", "Nothing was uploaded"},
		"build":                {publishAttempt{compiles: slices.Repeat([]workflowReply{publishBusy}, 100)}, 12 * time.Minute, "unavailable", "with the same idempotency key within 3 min, or later with a new one"},
		"build, key soon over": {publishAttempt{compiles: slices.Repeat([]workflowReply{publishBusy}, 100), lease: 12*time.Minute + 20*time.Second}, 12 * time.Minute, "unavailable", "Publish again later, with a new idempotency key"},
		"upload expires":       {publishAttempt{compiles: slices.Repeat([]workflowReply{publishBusy}, 100), lease: 2 * time.Minute}, 2 * time.Minute, "upload_expired", "with a new idempotency key"},
	} {
		t.Run(name, func(t *testing.T) {
			p := tc.attempt
			p.run(t)
			require.Equal(t, tc.code, WorkflowErrorCode(p.err))
			require.ErrorContains(t, p.err, tc.says)
			require.False(t, IsWorkflowOutcomeUnknown(p.err), "the service took nothing")
			last := p.at[len(p.at)-1]
			require.LessOrEqual(t, last, tc.most)
			require.Greater(t, last, tc.most-15*time.Second)
		})
	}
}

// Without a time from the service the pauses grow, each with up to half of it more.
func TestWorkflowPublishPausesGrow(t *testing.T) {
	busy := workflowReply{503, Dict{"error_code": "unavailable", "reason_code": "CAPACITY_BUSY", "retryable": true}}
	p := publishAttempt{uploads: slices.Repeat([]workflowReply{busy}, 6)}
	p.run(t)
	require.NoError(t, p.err)
	least := []time.Duration{1, 2, 4, 8, 10, 10}
	require.Len(t, p.pauses(), len(least))
	for i, pause := range p.pauses() {
		require.GreaterOrEqual(t, pause, least[i]*time.Second)
		require.Less(t, pause, least[i]*time.Second*3/2)
	}
}

// The service wants to be left alone for longer than the upload lives: its key is no use then.
func TestWorkflowPublishWaitLongerThanTheUpload(t *testing.T) {
	limited := workflowReply{429, Dict{"error_code": "budget_exceeded", "reason_code": "LIMIT_REACHED", "retryable": true, "retry_after_ms": 20 * 60 * 1000}}
	p := publishAttempt{compiles: []workflowReply{limited}, lease: 10 * time.Minute}
	p.run(t)
	require.ErrorContains(t, p.err, "Publish again later, with a new idempotency key")
	require.Empty(t, p.pauses())
}

// A slow line must not use up the time in which the build may find room.
func TestWorkflowPublishSendingIsNoWaitForRoom(t *testing.T) {
	was := workflowBlobClient
	defer func() { workflowBlobClient = was }()
	puts := 0
	workflowBlobClient = func() *http.Client {
		return &http.Client{Transport: workflowRoundTrip(func(*http.Request) (*http.Response, error) {
			puts++
			time.Sleep(100 * time.Second)
			return workflowResponse(200, Dict{})
		})}
	}
	p := publishAttempt{compiles: slices.Repeat([]workflowReply{publishBusy}, 10), lease: time.Hour}
	p.run(t)
	require.NoError(t, p.err)
	require.Greater(t, time.Duration(puts)*100*time.Second, workflowRoomTimeout, "longer than the wait for room")
	require.Len(t, p.asked["compile"], 11)
}

func TestWorkflowPublishRepeatsNothingElse(t *testing.T) {
	expired := Dict{"error_code": "conflict", "reason_code": "STATE_CHANGED", "field": "idempotency_key", "retryable": false, "message": "the upload has expired; publish again with a new idempotency key"}
	for name, tc := range map[string]struct {
		refusal workflowReply
		code    string
		says    string
		unknown bool
	}{
		// The key is the caller's: no other one is made up for them.
		"key of an expired upload":                     {workflowReply{409, expired}, "conflict", "with a new idempotency key", false},
		"key of an expired upload, an earlier service": {workflowReply{403, Dict{"error_code": "denied", "retryable": false}}, "denied", "", false},
		"another reason":                               {workflowReply{503, Dict{"error_code": "unavailable", "reason_code": "ENGINE_UNAVAILABLE", "retryable": true}}, "unavailable", "", true},
		"not retryable":                                {workflowReply{503, Dict{"error_code": "unavailable", "reason_code": "CAPACITY_BUSY", "retryable": false}}, "unavailable", "", true},
		"no answer":                                    {workflowReply{504, ""}, "invalid_response", "", true},
		"limit of requests":                            {workflowReply{429, Dict{"error": "api quota for this route exceeded"}}, "rate_limited", "the limit for requests of this kind", false},
		"limit of requests, a wait of zero":            {workflowReply{429, Dict{"error_code": "budget_exceeded", "reason_code": "LIMIT_REACHED", "retryable": true, "retry_after_ms": 0, "message": "the limit is reached"}}, "budget_exceeded", "the limit is reached", false},
	} {
		for _, kind := range []string{"uploads", "compile"} {
			t.Run(name+", "+kind, func(t *testing.T) {
				p := publishAttempt{uploads: []workflowReply{tc.refusal}}
				if kind == "compile" {
					p = publishAttempt{compiles: []workflowReply{tc.refusal}}
				}
				p.run(t)
				require.Equal(t, tc.code, WorkflowErrorCode(p.err))
				require.ErrorContains(t, p.err, tc.says)
				require.Equal(t, tc.unknown, IsWorkflowOutcomeUnknown(p.err))
				require.Len(t, p.asked[kind], 1)
				require.Empty(t, p.pauses())
				var sent struct {
					Key string `json:"idempotency_key"`
				}
				require.NoError(t, json.Unmarshal([]byte(p.asked["uploads"][0]), &sent))
				require.Equal(t, "k", sent.Key)
			})
		}
	}
}

// The gateway's own text beside the contract's fields is not a field that this version doesn't know.
func TestWorkflowRateLimitHasNoUnknownFields(t *testing.T) {
	raw, err := json.Marshal(publishLimited.body)
	require.NoError(t, err)
	var e *WorkflowError
	require.ErrorAs(t, workflowFailure("create_upload", 429, raw, true), &e)
	require.Equal(t, "LIMIT_REACHED", e.Reason)
	require.EqualValues(t, 60000, e.RetryAfterMS)
	require.Empty(t, e.UnknownFields)
}

// A credentials file has only the OID, the UID and the key: the rest is the caller's.
func TestClientKeepsOptionsBesideAFile(t *testing.T) {
	in := ClientOptions{Permissions: []string{"workflow.get"}, URL: "https://api.invalid", JWTURL: "https://jwt.invalid", JWTExpiryTime: time.Minute}
	client, err := NewClientFromLoader(in, &LCLoggerEmpty{}, &staticLoader{opt: ClientOptions{OID: testOID, APIKey: workflowTestOID(8), URL: "https://other.invalid"}})
	require.NoError(t, err)
	require.Equal(t, in.Permissions, client.options.Permissions)
	require.Equal(t, in.JWTExpiryTime, client.options.JWTExpiryTime)
	require.Equal(t, []string{in.URL, in.JWTURL}, []string{client.baseURL, client.jwtURL})
	require.Equal(t, workflowTestOID(8), client.options.APIKey)
}
