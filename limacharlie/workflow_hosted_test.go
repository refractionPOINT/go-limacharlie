package limacharlie

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func hostedTestManifest(t *testing.T) (wf.Manifest, map[string][]byte) {
	t.Helper()
	bundle, err := wf.Decode[wf.Bundle](decisionPackage)
	require.NoError(t, err)
	m := bundle.Manifest
	lock, err := wf.Decode[wf.Lock](bundle.Blobs[m.Lock.SHA256])
	require.NoError(t, err)
	files := map[string][]byte{}
	for _, source := range m.Source {
		files[source.Path] = bundle.Blobs[source.Blob.SHA256]
	}
	files["workflow.lock"] = bundle.Blobs[m.Lock.SHA256]
	files["pylock.toml"] = bundle.Blobs[lock.Pylock.SHA256]
	var project struct{ Suite string }
	require.NoError(t, toml.Unmarshal(files["workflow.toml"], &project))
	files[project.Suite] = bundle.Blobs[m.Suite.SHA256]
	return m, files
}

func hostedTestCatalog(t *testing.T) wf.AuthoringCatalog {
	t.Helper()
	m, _ := hostedTestManifest(t)
	return wf.AuthoringCatalog{Runtime: m.Runtime, Compiler: m.Compiler, Catalog: m.Catalog, Adapters: m.Adapters, Starters: []wf.Starter{{Name: "decision"}}}
}

// moveSuite names another suite in workflow.toml, and moves the file there too when asked.
func moveSuite(t *testing.T, s *wf.StarterProject, to string, file bool) {
	t.Helper()
	var project, moved struct{ Suite string }
	require.NoError(t, toml.Unmarshal(s.Files["workflow.toml"], &project))
	require.NotEmpty(t, project.Suite)
	s.Files["workflow.toml"] = bytes.Replace(s.Files["workflow.toml"], []byte(project.Suite), []byte(to), 1)
	require.NoError(t, toml.Unmarshal(s.Files["workflow.toml"], &moved))
	require.Equal(t, to, moved.Suite)
	if file {
		s.Files[to] = s.Files[project.Suite]
		delete(s.Files, project.Suite)
	}
}

func TestWorkflowHostedStarter(t *testing.T) {
	m, _ := hostedTestManifest(t)
	own, err := wf.Digest(wf.Object{"runtime": m.Runtime, "compiler": m.Compiler, "catalog": m.Catalog})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, asked string
		edit        func(*testing.T, *wf.StarterProject)
		ok          bool
	}{
		{"valid", "", func(*testing.T, *wf.StarterProject) {}, true},
		{"newest", "newest", func(*testing.T, *wf.StarterProject) {}, true},
		{"by ID", own, func(*testing.T, *wf.StarterProject) {}, true},
		{"another generation", oldArtifact, func(*testing.T, *wf.StarterProject) {}, false},
		{"another starter", "", func(_ *testing.T, s *wf.StarterProject) { s.Name = "enrich" }, false},
		{"case", "", func(_ *testing.T, s *wf.StarterProject) { s.Files["FLOW.py"] = s.Files["flow.py"] }, false},
		{"hidden file", "", func(_ *testing.T, s *wf.StarterProject) { s.Files[".env"] = []byte("x") }, false},
		{"no lock", "", func(_ *testing.T, s *wf.StarterProject) { delete(s.Files, "workflow.lock") }, false},
		{"other packages", "", func(_ *testing.T, s *wf.StarterProject) { s.Files["pylock.toml"] = []byte("different lock") }, false},
		{"other dependencies", "", func(_ *testing.T, s *wf.StarterProject) { s.Files["pyproject.toml"] = []byte("[project]\n") }, false},
		{"suite", "", func(_ *testing.T, s *wf.StarterProject) {
			s.Files["workflow.toml"] = []byte("runtime = 'wrong'\nsuite = []\n")
		}, false},
		{"suite that is not there", "", func(t *testing.T, s *wf.StarterProject) { moveSuite(t, s, "tests/other.json", false) }, false},
		{"suite moved", "", func(t *testing.T, s *wf.StarterProject) { moveSuite(t, s, "tests/other.json", true) }, true},
		{"hidden suite", "", func(t *testing.T, s *wf.StarterProject) { moveSuite(t, s, ".tests/workflow.json", true) }, false},
		{"size", "", func(_ *testing.T, s *wf.StarterProject) { s.Files["large.txt"] = make([]byte, 256<<10) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, files := hostedTestManifest(t)
			starter := wf.StarterProject{Name: "decision", Files: files}
			tc.edit(t, &starter)
			calls := 0
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "GET", r.Method)
				require.Equal(t, "/v1/workflows/"+testOID+"/packages/authoring/starters/decision", r.URL.Path)
				require.Equal(t, tc.asked, r.URL.Query().Get("generation"))
				return workflowResponse(200, starter)
			})
			got, err := org.WorkflowGetStarter(t.Context(), wf.GetStarterRequest{Name: "decision", Generation: tc.asked})
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, starter, *got)
			} else {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestWorkflowHostedAuthoring(t *testing.T) {
	for _, change := range []string{"valid", "pin", "duplicate"} {
		t.Run(change, func(t *testing.T) {
			catalog, asked := hostedTestCatalog(t), ""
			switch change {
			case "pin":
				asked = "newest"
				catalog.Generations = []wf.ServedGeneration{{ID: newArtifact, Epoch: 7, Runtime: catalog.Runtime, Compiler: catalog.Compiler, Catalog: catalog.Catalog}}
				catalog.Compiler.Blob.SHA256 = oldArtifact
			case "duplicate":
				catalog.Starters = append(catalog.Starters, catalog.Starters[0])
			}
			calls := 0
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "GET", r.Method)
				require.Equal(t, "/v1/workflows/"+testOID+"/packages/authoring/catalog", r.URL.Path)
				return workflowResponse(200, catalog)
			})
			got, err := org.WorkflowGetAuthoringCatalog(t.Context(), wf.GetAuthoringCatalogRequest{Generation: asked})
			if change == "valid" {
				require.NoError(t, err)
				require.Equal(t, catalog, *got)
			} else {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
			}
			require.Equal(t, 1, calls)
		})
	}
	in := wf.CompileProjectRequest{UploadID: "source-upload", ProjectSHA256: oldArtifact, SourceTreeSHA256: oldArtifact, LockSHA256: oldArtifact, SuiteSHA256: oldArtifact, RuntimeID: "runtime", IdempotencyKey: "compile-once"}
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "POST", r.Method)
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var request wf.CompileProjectRequest
		require.NoError(t, json.Unmarshal(raw, &request))
		require.Equal(t, in, request)
		return workflowResponse(502, `{}`)
	})
	_, err := org.WorkflowCompileProject(t.Context(), in)
	require.True(t, IsWorkflowOutcomeUnknown(err))
	require.Equal(t, 1, calls)
}

func TestWorkflowServedGenerations(t *testing.T) {
	older, newer := strings.Repeat("6", 64), strings.Repeat("7", 64)
	for _, tc := range []struct {
		name, asked string
		edit        func(*wf.AuthoringCatalog)
		ok          bool
	}{
		{"newest", "newest", func(*wf.AuthoringCatalog) {}, true},
		{"by ID", newer, func(*wf.AuthoringCatalog) {}, true},
		{"older by ID", older, func(c *wf.AuthoringCatalog) {
			g := c.Generations
			g[0].Catalog, g[1].Catalog = g[1].Catalog, g[0].Catalog
		}, true},
		{"same epoch", "newest", func(c *wf.AuthoringCatalog) { c.Generations[1].Epoch = 7 }, true},
		{"not asked", "", func(c *wf.AuthoringCatalog) { c.Generations = nil }, true},
		{"not asked, order", "", func(c *wf.AuthoringCatalog) { c.Generations[0].Epoch = 5 }, false},
		{"not asked, twice", "", func(c *wf.AuthoringCatalog) { c.Generations[1].ID = newer }, false},
		{"another one than asked", older, func(*wf.AuthoringCatalog) {}, false},
		{"not in the list", oldArtifact, func(*wf.AuthoringCatalog) {}, false},
		{"no list", "newest", func(c *wf.AuthoringCatalog) { c.Generations = nil }, false},
		{"not the newest", "newest", func(c *wf.AuthoringCatalog) { c.Generations[0].Catalog.SHA256 = oldArtifact }, false},
		{"order", newer, func(c *wf.AuthoringCatalog) { c.Generations[0].Epoch = 5 }, false},
		{"twice", newer, func(c *wf.AuthoringCatalog) { c.Generations[1].ID = newer }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := hostedTestCatalog(t)
			own := wf.ServedGeneration{ID: newer, Epoch: 7, Runtime: catalog.Runtime, Compiler: catalog.Compiler, Catalog: catalog.Catalog}
			old := own
			old.ID, old.Epoch, old.Catalog.SHA256 = older, 6, newArtifact
			catalog.Generations = []wf.ServedGeneration{own, old}
			tc.edit(&catalog)
			query := ""
			if tc.asked != "" {
				query = "generation=" + tc.asked
			}
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, query, r.URL.RawQuery)
				return workflowResponse(200, catalog)
			})
			got, err := org.WorkflowGetAuthoringCatalog(t.Context(), wf.GetAuthoringCatalogRequest{Generation: tc.asked})
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, catalog, *got)
			} else {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
			}
		})
	}
}

func TestWorkflowHostedReportPaging(t *testing.T) {
	for _, changed := range []bool{false, true} {
		calls := 0
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			calls++
			report := wf.BuildReport{BuildID: "tests", ArtifactSHA256: oldArtifact, Revision: "17", Items: []wf.CaseReport{}}
			if calls == 1 {
				report.Cursor = "next"
			} else if changed {
				report.Revision = "19"
			}
			return workflowResponse(200, report)
		})
		visited := 0
		err := org.WorkflowGetBuildReportPages(t.Context(), wf.GetBuildReportRequest{BuildID: "tests"}, 2, func(page *wf.BuildReport) error { visited++; return nil })
		if changed {
			require.Equal(t, "invalid_response", WorkflowErrorCode(err))
			require.Equal(t, 1, visited)
		} else {
			require.NoError(t, err)
			require.Equal(t, 2, visited)
		}
	}
}

func TestWorkflowHostedReleaseDetails(t *testing.T) {
	for _, change := range []string{"valid", "revision", "proof", "endpoint", "limit"} {
		details := wf.ReleaseDetails{ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, BindingsSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "7", Profile: "default", Author: "author", Config: wf.Object{}, Tested: true, PackageSHA256: oldArtifact, IntentSHA256: newArtifact, Bindings: []wf.BindingDetail{{Kind: "connection", Alias: "tickets", Name: "tickets", Endpoint: "https://tickets.invalid"}}, Gate: wf.ReleaseGate{Approved: true}}
		switch change {
		case "revision":
			details.Revision = "8"
		case "proof":
			details.ProofSHA256 = ""
		case "endpoint":
			details.Bindings[0].Endpoint += "/private/path"
		case "limit":
			details.Bindings = append(details.Bindings, details.Bindings[0])
		}
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) { return workflowResponse(200, details) })
		_, err := org.WorkflowGetReleaseDetails(t.Context(), wf.GetReleaseDetailsRequest{ReleaseSHA256: oldArtifact, ExpectedRevision: "7", Limit: 1})
		if change == "valid" {
			require.NoError(t, err)
		} else {
			require.Equal(t, "invalid_response", WorkflowErrorCode(err))
		}
	}
}

func TestWorkflowReleaseInbox(t *testing.T) {
	item := wf.ReleaseSummary{Workflow: "triage", ReleaseSHA256: oldArtifact, ArtifactSHA256: oldArtifact, BindingsSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "1", Profile: "default", Author: "apikey:automation", Review: "awaiting_review", CanReview: true, Blockers: []string{"review_required"}, PackageSHA256: oldArtifact, IntentSHA256: newArtifact, FrozenMS: 1800000000000}
	for _, tc := range []struct {
		name string
		in   wf.ListReleasesRequest
		body string
		edit func(*wf.ReleasePage)
		ok   bool
	}{
		{"default state", wf.ListReleasesRequest{}, `{}`, nil, true},
		{"workflow", wf.ListReleasesRequest{Workflow: "triage", Limit: 1}, `{"limit":1,"workflow":"triage"}`, nil, true},
		{"other state", wf.ListReleasesRequest{State: "approved"}, `{"state":"approved"}`, nil, false},
		{"other workflow", wf.ListReleasesRequest{Workflow: "other"}, `{"workflow":"other"}`, nil, false},
		{"over limit", wf.ListReleasesRequest{Limit: 1}, `{"limit":1}`, func(p *wf.ReleasePage) { p.Items = append(p.Items, p.Items[0]) }, false},
		{"approved", wf.ListReleasesRequest{State: "approved", Cursor: "c1"}, `{"cursor":"c1","state":"approved"}`, func(p *wf.ReleasePage) { p.Items[0].Review = "approved"; p.Items[0].Blockers = []string{} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := wf.ReleasePage{Items: []wf.ReleaseSummary{item}, Cursor: "next"}
			if tc.edit != nil {
				tc.edit(&page)
			}
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "POST", r.Method)
				require.Equal(t, "/v1/workflows/"+testOID+"/releases/search", r.URL.Path)
				sent, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.JSONEq(t, tc.body, string(sent))
				return workflowResponse(200, page)
			})
			got, err := org.WorkflowListReleases(t.Context(), tc.in)
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, page.Items[0].ReleaseSHA256, got.Items[0].ReleaseSHA256)
			} else {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
			}
		})
	}
}
