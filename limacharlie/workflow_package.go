package limacharlie

import (
	"bytes"
	"context"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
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

func workflowObjectURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawPath != "" || strings.ContainsAny(raw, "#\\") || strings.ContainsAny(u.Path, "\\%") || !fs.ValidPath(strings.TrimPrefix(u.Path, "/")) || u.Path == "/." || !workflowText(u.Path, 4096) {
		return "", false
	}
	origin := u.Scheme + "://" + u.Host
	if local := os.Getenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN"); local != "" {
		return u.Path, (u.Scheme == "http" || u.Scheme == "https") && u.Port() != "" && origin == local
	}
	bucket := os.Getenv("WORKFLOWS_UPLOAD_BUCKET")
	return u.Path, u.Scheme == "https" && origin == os.Getenv("WORKFLOWS_UPLOAD_ORIGIN") && bucket != "" && !strings.Contains(bucket, "/") && strings.HasPrefix(u.EscapedPath(), "/"+bucket+"/")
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
// the stored bytes. Request a fresh upload or use WorkflowPublishPackage
// to resume publication with mandatory server verification.
func UploadWorkflowBlobs(ctx context.Context, files []wf.UploadFile, upload wf.Upload, blobs map[string][]byte) error {
	return uploadWorkflowBlobs(ctx, files, upload, blobs, false)
}

// Only publication with a service-issued create-only slot can continue from
// 412. The subsequent create_build must Seal every slot before enqueueing.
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
	client := workflowTransport(getHTTPClient())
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
func workflowBundle(m wf.Manifest, publishing bool, fetch func(wf.Blob) ([]byte, error)) ([]wf.UploadFile, map[string][]byte, wf.CreateBuildRequest, error) {
	var build wf.CreateBuildRequest
	bad := func(err error) ([]wf.UploadFile, map[string][]byte, wf.CreateBuildRequest, error) {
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
	build = wf.CreateBuildRequest{SourceTreeSHA256: wf.Hash(tree), RuntimeID: m.Runtime.ID, PlanSHA256: m.Plan.SHA256, LockSHA256: m.Lock.SHA256, SourceMapSHA256: m.SourceMap.SHA256, SuiteSHA256: m.Suite.SHA256}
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

// WorkflowPublishPackage uploads an offline build and its exact locked wheels.
// The returned build is asynchronous. Verify its final artifact before use.
func (org *Organization) WorkflowPublishPackage(ctx context.Context, b wf.Bundle, wheels map[string][]byte, key string) (*wf.Build, error) {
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
	upload, err := org.WorkflowCreateUpload(ctx, wf.CreateUploadRequest{Files: files, IdempotencyKey: key})
	if err != nil {
		return nil, err
	}
	if err := uploadWorkflowBlobs(ctx, files, *upload, blobs, true); err != nil {
		return nil, err
	}
	build.UploadID = upload.UploadID
	build.IdempotencyKey = wf.Hash([]byte("build/" + key))
	result, err := org.WorkflowCreateBuild(ctx, build)
	if failure, ok := err.(*WorkflowError); ok && failure.Unknown {
		failure.BuildRequest = &build
		failure.Operation = "create_build"
		failure.IdempotencyKey = build.IdempotencyKey
	}
	return result, err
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

// WorkflowInstallPackage uses distinct source and destination principals.
// A queued import is not an installation receipt. Read it on the destination.
func (org *Organization) WorkflowInstallPackage(ctx context.Context, source *Organization, artifact, key string) (*wf.Transfer, error) {
	if org == nil || org.client == nil || source == nil || source.client == nil || source == org || !workflowText(key, 128) {
		return nil, ErrWorkflowRequest
	}
	offer, err := source.WorkflowExportPackage(ctx, wf.ExportPackageRequest{ArtifactSHA256: artifact, TargetOID: org.GetOID(), IdempotencyKey: key})
	if err != nil {
		return nil, err
	}
	if offer.State != "offered" || offer.ExpiresAtMS <= uint64(time.Now().UnixMilli()) {
		return nil, ErrWorkflowIncomplete
	}
	result, err := org.WorkflowImportPackage(ctx, wf.ImportPackageRequest{ArtifactSHA256: artifact, SourceOID: source.GetOID(), TransferID: offer.TransferID, IdempotencyKey: wf.Hash([]byte("import/" + key))})
	if err != nil {
		return offer, err
	}
	if result.ExpiresAtMS != offer.ExpiresAtMS || result.State != "queued" && result.State != "completed" {
		return offer, &WorkflowError{Code: "invalid_response", Unknown: true}
	}
	return result, nil
}
