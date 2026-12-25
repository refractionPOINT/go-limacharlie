package limacharlie

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

var workflowLimits = wf.DefaultCatalog().Limits

func workflowInventory(files []wf.UploadFile) ([]wf.UploadFile, error) {
	seen := map[string]uint64{}
	count := map[string]uint64{}
	sizes := map[string]uint64{}
	if len(files) == 0 || len(files) > 2184 {
		return nil, ErrWorkflowRequest
	}
	var slots []wf.UploadFile
	for _, f := range files {
		if !workflowSHA256Re.MatchString(f.SHA256) || f.Size > workflowLimits["wheel_bytes"] {
			return nil, ErrWorkflowRequest
		}
		count[f.Kind]++
		sizes[f.Kind] += f.Size
		switch f.Kind {
		case "source", "wheel":
		case "lock", "plan", "source_map", "suite", "pylock", "project", "tree":
			if sizes[f.Kind] > workflowLimits["source_bytes"] {
				return nil, ErrWorkflowRequest
			}
		default:
			return nil, ErrWorkflowRequest
		}
		if cap, ok := workflowLimits[f.Kind+"_bytes"]; ok && sizes[f.Kind] > cap || count["source"] > workflowLimits["source_files"] || count["wheel"] > workflowLimits["wheels"] {
			return nil, ErrWorkflowRequest
		}
		if prev, ok := seen[f.SHA256]; ok {
			if f.Size != prev {
				return nil, ErrWorkflowRequest
			}
			continue
		}
		seen[f.SHA256] = f.Size
		slots = append(slots, f)
	}
	if len(slots) == 0 {
		return nil, ErrWorkflowRequest
	}
	return slots, nil
}

// workflowStorage is the one host that uploads go to. The service signs every
// upload for one new object there. The URL comes from the authenticated API,
// so its bucket needs no configuration.
const workflowStorage = "https://storage.googleapis.com"

// workflowURLRe allows the characters of a URL only: no space, control character or other alphabet.
var workflowURLRe = regexp.MustCompile(`^[!-~]+$`)

var workflowBucketPathRe = regexp.MustCompile(`^/([a-z0-9][a-z0-9._-]{1,220}[a-z0-9])/.`)

// workflowObjectURL returns the path of a trusted upload URL. The variables
// WORKFLOWS_UPLOAD_ORIGIN and WORKFLOWS_UPLOAD_BUCKET can only narrow what is
// accepted. A local stack names its own origin in
// WORKFLOWS_LOCAL_UPLOAD_ORIGIN.
func workflowObjectURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !workflowURLRe.MatchString(raw) || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawPath != "" || strings.ContainsAny(raw, "#\\") || strings.ContainsAny(u.Path, "\\%") || !fs.ValidPath(strings.TrimPrefix(u.Path, "/")) || u.Path == "/." || !workflowText(u.Path, 4096) {
		return "", false
	}
	origin := u.Scheme + "://" + u.Host
	if local := os.Getenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN"); local != "" {
		return u.Path, (u.Scheme == "http" || u.Scheme == "https") && u.Port() != "" && origin == local
	}
	bucket := workflowBucketPathRe.FindStringSubmatch(u.Path)
	return u.Path, bucket != nil && origin == workflowStorage &&
		origin == cmp.Or(os.Getenv("WORKFLOWS_UPLOAD_ORIGIN"), origin) &&
		bucket[1] == cmp.Or(os.Getenv("WORKFLOWS_UPLOAD_BUCKET"), bucket[1])
}

func workflowSlots(files []wf.UploadFile, upload wf.Upload) error {
	expected, err := workflowInventory(files)
	if err != nil || !workflowID(upload.UploadID) || len(expected) != len(upload.Slots) || upload.ExpiresAtMS <= uint64(time.Now().UnixMilli()) {
		return ErrWorkflowRequest
	}
	ids := map[string]bool{}
	paths := map[string]bool{}
	for i, s := range upload.Slots {
		path, ok := workflowObjectURL(s.URL)
		if !ok || !workflowText(s.Slot, 512) || ids[s.Slot] || paths[path] || s.SHA256 != expected[i].SHA256 || s.Size != expected[i].Size {
			return ErrWorkflowRequest
		}
		ids[s.Slot] = true
		paths[path] = true
	}
	return nil
}

// UploadWorkflowBlobs validates the entire inventory before sending any
// bytes. Slots are private capabilities. Use a separate, cookie-free client.
// A create-only PUT returning 412 yields slot_exists. This does not verify
// the stored bytes. Request a fresh upload or use Publish
// to resume publication with mandatory server verification.
func UploadWorkflowBlobs(ctx context.Context, files []wf.UploadFile, upload wf.Upload, blobs map[string][]byte) error {
	return uploadWorkflowBlobs(ctx, files, upload, blobs, false)
}

// workflowBlobClient sends the files of an upload to the storage service.
var workflowBlobClient = func() *http.Client { return workflowTransport(getHTTPClient()) }

// Only publication with a service-issued create-only slot can continue from
// 412. The subsequent compile_project must Seal every slot before enqueueing.
func uploadWorkflowBlobs(ctx context.Context, files []wf.UploadFile, upload wf.Upload, blobs map[string][]byte, seal bool) error {
	if ctx == nil || workflowSlots(files, upload) != nil {
		return ErrWorkflowRequest
	}
	for _, s := range upload.Slots {
		b, ok := blobs[s.SHA256]
		if !ok || uint64(len(b)) != s.Size || wf.Hash(b) != s.SHA256 {
			return ErrWorkflowRequest
		}
	}
	client := workflowBlobClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithDeadline(ctx, time.UnixMilli(int64(upload.ExpiresAtMS)))
	defer cancel()
	for _, s := range upload.Slots {
		if err := ctx.Err(); err != nil {
			return err
		}
		single, stop := context.WithTimeout(ctx, 2*time.Minute)
		req, err := http.NewRequestWithContext(single, http.MethodPut, s.URL, bytes.NewReader(blobs[s.SHA256]))
		if err != nil {
			stop()
			return ErrWorkflowRequest
		}
		req.GetBody = nil
		req.ContentLength = int64(s.Size)
		req.Header.Set("x-goog-if-generation-match", "0")
		resp, err := client.Do(req)
		if err != nil {
			stop()
			return &WorkflowError{Code: "upload_failed", Unknown: true, cause: ctx.Err()}
		}
		resp.Body.Close()
		stop()
		if resp.StatusCode == http.StatusPreconditionFailed {
			if seal {
				continue
			}
			return &WorkflowError{Operation: "upload", Code: "slot_exists", Status: resp.StatusCode}
		}
		if !isSuccessStatus(resp.StatusCode) {
			return workflowFailure("upload", resp.StatusCode, nil, true)
		}
	}
	return ctx.Err()
}

func workflowWheels(raw []byte) ([]wf.Blob, error) {
	var lock struct {
		Packages []struct {
			Wheels []struct {
				Size   uint64
				Hashes map[string]string
			}
		}
	}
	if len(raw) > 16<<20 || toml.Unmarshal(raw, &lock) != nil || len(lock.Packages) > 128 {
		return nil, ErrWorkflowRequest
	}
	var wheels []wf.Blob
	for _, p := range lock.Packages {
		if len(p.Wheels) != 1 {
			return nil, ErrWorkflowRequest
		}
		w := p.Wheels[0]
		hash := w.Hashes["sha256"]
		if !workflowSHA256Re.MatchString(hash) || w.Size == 0 {
			return nil, ErrWorkflowRequest
		}
		wheels = append(wheels, wf.Blob{SHA256: hash, Size: w.Size})
	}
	return wheels, nil
}

// workflowBundle walks the compiler's exact closure. It never imports code,
// executes a suite, resolves dependencies or opens files named by a manifest.
func workflowBundle(m wf.Manifest, publishing bool, fetch func(wf.Blob) ([]byte, error)) ([]wf.UploadFile, map[string][]byte, wf.CompileProjectRequest, error) {
	var build wf.CompileProjectRequest
	bad := func(err error) ([]wf.UploadFile, map[string][]byte, wf.CompileProjectRequest, error) {
		return nil, nil, build, err
	}
	raw, err := wf.Canonical(m)
	if err != nil || len(raw) > 2<<20 || wf.Validate("Manifest", raw) != nil {
		return bad(ErrWorkflowRequest)
	}
	tree, err := wf.Canonical(m.Source)
	if err != nil {
		return bad(ErrWorkflowRequest)
	}
	build = wf.CompileProjectRequest{SourceTreeSHA256: wf.Hash(tree), RuntimeID: m.Runtime.ID, LockSHA256: m.Lock.SHA256, SuiteSHA256: m.Suite.SHA256}
	blobs := map[string][]byte{build.SourceTreeSHA256: tree}
	files := []wf.UploadFile{{Kind: "tree", SHA256: build.SourceTreeSHA256, Size: uint64(len(tree))}}
	add := func(k string, b wf.Blob) {
		files = append(files, wf.UploadFile{Kind: k, SHA256: b.SHA256, Size: b.Size})
	}
	paths := map[string]bool{}
	prev := ""
	var pyproject string
	for _, f := range m.Source {
		name := strings.Map(func(r rune) rune {
			first := r
			for t := unicode.SimpleFold(r); t != r; t = unicode.SimpleFold(t) {
				first = min(first, t)
			}
			return first
		}, f.Path)
		if f.Path <= prev || paths[name] || !fs.ValidPath(f.Path) || f.Path == "." || strings.ContainsAny(f.Path, "\\:") || strings.HasPrefix(f.Path, ".") || strings.Contains(f.Path, "/.") || !workflowText(f.Path, 256) || strings.ContainsFunc(f.Path, func(r rune) bool { return unicode.Is(unicode.Mn, r) }) {
			return bad(ErrWorkflowRequest)
		}
		prev = f.Path
		paths[name] = true
		if f.Path == "pyproject.toml" {
			pyproject = f.Blob.SHA256
		}
		if f.Path == "workflow.toml" {
			build.ProjectSHA256 = f.Blob.SHA256
			add("project", f.Blob)
		}
		add("source", f.Blob)
	}
	if build.ProjectSHA256 == "" {
		return bad(ErrWorkflowRequest)
	}
	for _, a := range m.Activities {
		if a.Code.SHA256 != build.SourceTreeSHA256 || a.Code.Size != uint64(len(tree)) {
			return bad(ErrWorkflowRequest)
		}
	}
	add("lock", m.Lock)
	add("suite", m.Suite)
	add("plan", m.Plan)
	add("source_map", m.SourceMap)
	load := func(b wf.Blob) error {
		if b.Size > 128<<20 {
			return ErrWorkflowRequest
		}
		data, ok := blobs[b.SHA256]
		if !ok {
			var e error
			data, e = fetch(b)
			if e != nil {
				return e
			}
		}
		if uint64(len(data)) != b.Size || wf.Hash(data) != b.SHA256 {
			return ErrWorkflowRequest
		}
		blobs[b.SHA256] = data
		return nil
	}
	if _, e := workflowInventory(files); e != nil || m.Lock.Size > 16<<20 {
		return bad(ErrWorkflowRequest)
	}
	if e := load(m.Lock); e != nil {
		return bad(e)
	}
	lock, e := wf.Decode[wf.Lock](blobs[m.Lock.SHA256])
	if e != nil || lock.DependencySpecSHA256 != pyproject || lock.Pylock.Size > 16<<20 || !workflowEqual(lock.Runtime, m.Runtime) || !workflowEqual(lock.Compiler, m.Compiler) || !workflowEqual(lock.Adapters, m.Adapters) || !workflowEqual(lock.Catalog, m.Catalog) || !workflowEqual(lock.Children, m.Capabilities.Children) {
		return bad(ErrWorkflowRequest)
	}
	add("pylock", lock.Pylock)
	if e = load(lock.Pylock); e != nil {
		return bad(e)
	}
	wheels, e := workflowWheels(blobs[lock.Pylock.SHA256])
	if e != nil {
		return bad(e)
	}
	for _, w := range wheels {
		add("wheel", w)
	}
	slots, e := workflowInventory(files)
	if e != nil {
		return bad(e)
	}
	for _, s := range slots {
		if !publishing && s.Kind == "wheel" {
			continue
		}
		if e := load(wf.Blob{SHA256: s.SHA256, Size: s.Size}); e != nil {
			return bad(e)
		}
	}
	for _, f := range m.Source {
		if !utf8.Valid(blobs[f.Blob.SHA256]) {
			return bad(ErrWorkflowRequest)
		}
	}
	if wf.Validate("Plan", blobs[m.Plan.SHA256]) != nil || wf.Validate("SourceMap", blobs[m.SourceMap.SHA256]) != nil || wf.Validate("Suite", blobs[m.Suite.SHA256]) != nil {
		return bad(ErrWorkflowRequest)
	}
	if !publishing && len(m.Activities) == 0 {
		// Tree is an upload association, not an extra portable bundle member.
		keep := false
		for _, f := range files {
			if f.Kind != "tree" && f.Kind != "wheel" && f.SHA256 == build.SourceTreeSHA256 {
				keep = true
			}
		}
		if !keep {
			delete(blobs, build.SourceTreeSHA256)
		}
	}
	return files, blobs, build, nil
}

// PackageSHA256 hashes the complete source inventory offline. Include a
// source entry for each manifest file, plus project, lock, pylock, suite
// and each locked wheel. Only source entries have a path.
func PackageSHA256(files []wf.SourceEntry) (string, error) { return wf.PackageID(files) }

// ProfileSHA256 returns the portable digest of a single candidate profile.
func ProfileSHA256(profile wf.Profile) (string, error) {
	b, err := wf.Canonical(profile)
	if err != nil {
		return "", err
	}
	return wf.ProfileDigest(b)
}

// workflowSourceInventory excludes local compiler outputs. The tree is
// uploaded but only its individual source files participate in the digest.
func workflowSourceInventory(source []wf.File, files []wf.UploadFile) ([]wf.UploadFile, string, error) {
	var entries []wf.SourceEntry
	for _, f := range source {
		entries = append(entries, wf.SourceEntry{Role: "source", Path: f.Path, Size: f.Blob.Size, SHA256: f.Blob.SHA256})
	}
	var inputs []wf.UploadFile
	for _, f := range files {
		switch f.Kind {
		case "plan", "source_map":
			continue
		case "source", "tree":
		default:
			entries = append(entries, wf.SourceEntry{Role: f.Kind, Size: f.Size, SHA256: f.SHA256})
		}
		inputs = append(inputs, f)
	}
	digest, err := PackageSHA256(entries)
	return inputs, digest, err
}

// Publish uploads all source inputs and locked wheels once for the specified
// regional targets, then waits for verification and grant delivery. Omit targets
// for this org. An explicit list grants access only to those organizations.
// Use a context deadline: without one the wait ends after 45 minutes with
// context.DeadlineExceeded. A poll that gets no answer is repeated until then; if
// the last ones got none, the error is also a WorkflowError with the code
// "unavailable". A poll that the deadline cut short doesn't count as one of them.
// The last build is returned with any error of the wait: while its State is
// "queued" or "building" it goes on, so poll its BuildID with WorkflowGetBuild.
//
// While the service has no room for another build, or says when to come back after
// too many requests, the same request is sent again for up to 12 minutes, or until
// the context's deadline. The time to send the files does not count. Then the error
// says how to publish again. To publish many packages, publish at most 8 at the same
// time.
//
// The key is for this exact package and these targets. It is good for 15 minutes
// from the upload: after that, use a new one.
func (org *Organization) Publish(ctx context.Context, b wf.Bundle, wheels map[string][]byte, key string, targets ...string) (*wf.Build, error) {
	if !workflowText(key, 128) {
		return nil, ErrWorkflowRequest
	}
	src := maps.Clone(b.Blobs)
	if src == nil {
		return nil, ErrWorkflowRequest
	}
	for h, data := range wheels {
		if wf.Hash(data) != h {
			return nil, ErrWorkflowRequest
		}
		src[h] = data
	}
	files, blobs, build, err := workflowBundle(b.Manifest, true, func(blob wf.Blob) ([]byte, error) {
		data, ok := src[blob.SHA256]
		if !ok {
			return nil, ErrWorkflowRequest
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	for hash, data := range src {
		if _, ok := blobs[hash]; !ok || wf.Hash(data) != hash {
			return nil, ErrWorkflowRequest
		}
	}
	files, digest, err := workflowSourceInventory(b.Manifest.Source, files)
	if err != nil {
		return nil, err
	}
	until := time.Now().Add(workflowRoomTimeout)
	upload, err := workflowWithRoom(ctx, until, time.Time{}, func() (*wf.Upload, error) {
		return org.WorkflowCreateUpload(ctx, wf.CreateUploadRequest{Files: files, Targets: targets, IdempotencyKey: key})
	})
	if err != nil {
		return nil, err
	}
	expires := time.UnixMilli(int64(upload.ExpiresAtMS))
	began := time.Now()
	if err := uploadWorkflowBlobs(ctx, files, *upload, blobs, true); err != nil {
		if ctx != nil && ctx.Err() == nil && !time.Now().Before(expires) {
			return nil, workflowUploadExpired()
		}
		return nil, err
	}
	until = until.Add(time.Since(began)) // sending the files is no wait for room
	build.UploadID = upload.UploadID
	build.IdempotencyKey = wf.Hash([]byte("compile/" + key))
	result, err := workflowWithRoom(ctx, until, expires, func() (*wf.Build, error) {
		return org.WorkflowCompileProject(ctx, build)
	})
	if failure, ok := err.(*WorkflowError); ok && failure.Unknown {
		failure.BuildRequest = &build
		failure.Operation = "compile_project"
		failure.IdempotencyKey = build.IdempotencyKey
	}
	if err != nil {
		return nil, err
	}
	return org.waitForPublication(ctx, result, digest)
}

const (
	// workflowRoomTimeout is how long Publish asks again while the service has no
	// room for it. A place is free when another build ends, which can take minutes.
	// An upload and its key are good for 15 minutes.
	workflowRoomTimeout = 12 * time.Minute
	// workflowRoomPause is where the pauses stop growing. The service may ask for more.
	workflowRoomPause = 10 * time.Second
)

// workflowWithRoom sends a request again, with its key, while the service has no
// room for it, until the time is up or the context's deadline would pass. The
// upload that the request is about ends at expires, zero when there is none yet.
func workflowWithRoom[T any](ctx context.Context, until, expires time.Time, send func() (*T, error)) (*T, error) {
	for least := time.Second; ; least = min(workflowRoomPause, least*2) {
		out, err := send()
		failure, ok := err.(*WorkflowError)
		if !ok || !workflowNoRoom(failure) {
			return out, err
		}
		failure.Unknown = false // the service took nothing
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(until) {
			until = deadline
		}
		pause := max(least, time.Duration(min(failure.RetryAfterMS, 3_600_000))*time.Millisecond)
		// Many publications that begin together must not ask together again.
		pause += rand.N(pause / 2)
		now := time.Now()
		if now.Add(pause).After(until) {
			failure.Message = strings.TrimSuffix(cmp.Or(failure.Message, "the service has no room for another build"), ".") +
				". " + workflowPublishLater(expires, now, pause)
			return nil, failure
		}
		if !expires.IsZero() && !now.Add(pause).Before(expires) {
			return nil, workflowUploadExpired()
		}
		if err := waitForRetry(ctx, pause); err != nil {
			return nil, err
		}
	}
}

// workflowNoRoom reports whether the service took nothing, and may take the same
// request a little later.
func workflowNoRoom(e *WorkflowError) bool {
	return e.Code == "unavailable" && e.Reason == "CAPACITY_BUSY" && e.Retryable ||
		e.Status == http.StatusTooManyRequests && e.RetryAfterMS != 0
}

// workflowPublishLater says what to do when the service took nothing all the time.
// It wants to be left alone for pause.
func workflowPublishLater(expires, now time.Time, pause time.Duration) string {
	if expires.IsZero() {
		return "Nothing was uploaded: publish again later"
	}
	left := expires.Sub(now)
	if minutes := int(left / time.Minute); minutes > 0 && left > pause {
		return fmt.Sprintf("Publish again with the same idempotency key within %d min, or later with a new one", minutes)
	}
	return "Publish again later, with a new idempotency key"
}

// workflowUploadExpired is the end of a publication whose upload is over: the
// service gives no links again for its key.
func workflowUploadExpired() error {
	return &WorkflowError{Code: "upload_expired", Message: "an upload is good for 15 minutes, which were not enough. Publish again with a new idempotency key"}
}

// workflowPublicationTimeout bounds the wait for a build when the caller's
// context has no deadline. The service gives up on a build before this.
var workflowPublicationTimeout = 45 * time.Minute

func (org *Organization) waitForPublication(ctx context.Context, build *wf.Build, digest string) (*wf.Build, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, workflowPublicationTimeout)
		defer cancel()
	}
	began := time.Now()
	deadline, _ := ctx.Deadline()
	var lost *WorkflowError // why the last poll did not show the build
	for delay, failures := time.Duration(0), 0; ; {
		if build.PackageSHA256 != digest {
			return build, &WorkflowError{Code: "package_mismatch"}
		}
		switch build.State {
		case "completed":
			if build.ArtifactSHA256 == "" {
				return build, ErrWorkflowIncomplete
			}
			return build, nil
		case "failed", "cancelled":
			return build, &WorkflowError{Code: "build_" + build.State}
		}
		// Any other state, also one that this version does not know, may still change.
		if err := waitForRetry(ctx, delay); err != nil {
			if lost == nil || !errors.Is(err, context.DeadlineExceeded) {
				return build, err
			}
			why := "got no answer"
			if lost.Status == http.StatusTooManyRequests {
				why = "were refused because of too many requests (" + lost.Message + ")"
			}
			return build, &WorkflowError{
				Code: "unavailable", Reason: lost.Reason, Status: lost.Status, Retryable: true, RetryAfterMS: lost.RetryAfterMS, cause: err,
				Message: "the last polls of build " + build.BuildID + " " + why + ". The service accepted the build, and it may still be running: do not publish it again, go on with WorkflowGetBuild",
			}
		}
		poll, cancel := context.WithTimeout(ctx, workflowPollTimeout)
		next, err := org.WorkflowGetBuild(poll, wf.GetBuildRequest{BuildID: build.BuildID})
		late := poll.Err() != nil
		cancel()
		switch failure, again := workflowLostRead(err); {
		case err == nil:
			build, lost, failures = next, nil, 0
		case ctx.Err() != nil: // the next turn says how the wait ended
		case !again && !(late && failure.Code == "decode_refused"): // a BeforeDecode hook that was cut off gets another turn
			return build, err
		default:
			lost = failure
			failures++
		}
		delay = workflowPollPause(time.Since(began), failures, lost)
		// The last poll is shortly before the deadline, to see a build that ended during a long pause.
		if left := time.Until(deadline) - workflowLastPoll; left > 0 && (lost == nil || lost.RetryAfterMS == 0) {
			delay = min(delay, left)
		}
	}
}

// workflowPollPause is the time until the next poll of a build. All that a caller
// does in an organization shares one hourly limit for reads, so the pause is a tenth
// of the time waited so far, between 1 and 15 seconds. After failures polls in a row
// that failed, the last one with lost, it is never shorter than the service asks for.
func workflowPollPause(waited time.Duration, failures int, lost *WorkflowError) time.Duration {
	const longest = 15 * time.Second
	pause := min(max(time.Second, waited/10), longest)
	if lost != nil {
		pause = max(pause, min(time.Second<<min(failures-1, 4), longest))
		// Here at most an hour.
		pause = max(pause, time.Duration(min(lost.RetryAfterMS, 3_600_000))*time.Millisecond)
	}
	return workflowPollSpread(pause)
}

// workflowPollSpread makes a pause up to a quarter longer, so that publications
// that began together do not poll together.
var workflowPollSpread = func(pause time.Duration) time.Duration { return pause + rand.N(pause/4) }

const workflowLastPoll = 2 * time.Second

// workflowPollTimeout bounds one poll of a build: a small read, so rather ask
// again than wait long for a lost answer.
const workflowPollTimeout = 15 * time.Second

// workflowLostRead reports whether a read failed in a way that says nothing
// about what it reads (no answer, 408, 429 or 5xx), so that it can be repeated.
func workflowLostRead(err error) (*WorkflowError, bool) {
	var e *WorkflowError
	if !errors.As(err, &e) {
		return &WorkflowError{Code: "transport", cause: err}, errors.Is(err, context.DeadlineExceeded)
	}
	return e, e.Code == "transport" || e.Code == "unavailable" ||
		e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500 ||
		e.Code == "invalid_response" && e.cause != nil // the answer was cut
}

func workflowChunk(off, size uint64, data []byte, eof bool, hash string) bool {
	end := off + uint64(len(data))
	return uint64(len(data)) <= workflowLimits["chunk_bytes"] && end <= size && eof == (end == size) && (len(data) > 0 || eof) && (!eof || off != 0 || wf.Hash(data) == hash)
}

func workflowDownload(limit uint64, read func(uint64) (wf.ExportChunk, error)) ([]byte, error) {
	if limit > 256<<20 {
		return nil, ErrWorkflowRequest
	}
	out := []byte{}
	var first wf.ExportChunk
	for range 4096 {
		c, e := read(uint64(len(out)))
		if e != nil {
			return nil, e
		}
		if len(out) == 0 {
			first = c
		}
		if c.Size > limit || c.Size != first.Size || c.SHA256 != first.SHA256 || c.Offset != uint64(len(out)) {
			return nil, ErrWorkflowIncomplete
		}
		out = append(out, c.Data...)
		if c.Eof {
			if uint64(len(out)) != c.Size || wf.Hash(out) != c.SHA256 || c.ExpiresAtMS != 0 && c.ExpiresAtMS <= uint64(time.Now().UnixMilli()) {
				return nil, ErrWorkflowIncomplete
			}
			return out, nil
		}
	}
	return nil, ErrWorkflowIncomplete
}

// WorkflowDownloadPackage verifies the compiler bundle. Dependency wheels are separate publisher inputs.
func (org *Organization) WorkflowDownloadPackage(ctx context.Context, artifact string) (*wf.Bundle, error) {
	a, err := org.WorkflowGetPackage(ctx, wf.GetPackageRequest{ArtifactSHA256: artifact})
	if err != nil {
		return nil, err
	}
	_, blobs, _, err := workflowBundle(a.Manifest, false, func(b wf.Blob) ([]byte, error) {
		return workflowDownload(b.Size, func(offset uint64) (wf.ExportChunk, error) {
			c, e := org.WorkflowGetBlob(ctx, wf.GetBlobRequest{ArtifactSHA256: artifact, SHA256: b.SHA256, Offset: offset})
			if e != nil {
				return wf.ExportChunk{}, e
			}
			return wf.ExportChunk{Offset: c.Offset, SHA256: c.SHA256, Size: c.Size, Data: c.Data, Eof: c.Eof}, nil
		})
	})
	if err != nil {
		return nil, err
	}
	return &wf.Bundle{Manifest: a.Manifest, Blobs: blobs}, nil
}

// WorkflowDownloadEvidence binds every chunk to the same authorized export.
func (org *Organization) WorkflowDownloadEvidence(ctx context.Context, export wf.Export, maxBytes uint64) ([]byte, error) {
	if export.State != "ready" || export.ExpiresAtMS <= uint64(time.Now().UnixMilli()) || maxBytes == 0 {
		return nil, ErrWorkflowRequest
	}
	return workflowDownload(maxBytes, func(offset uint64) (wf.ExportChunk, error) {
		c, e := org.WorkflowReadExport(ctx, wf.ReadExportRequest{ExportID: export.ExportID, Offset: offset})
		if e != nil {
			return wf.ExportChunk{}, e
		}
		if c.EvidenceID != export.EvidenceID || c.ExpiresAtMS != export.ExpiresAtMS {
			return wf.ExportChunk{}, ErrWorkflowIncomplete
		}
		return *c, nil
	})
}
