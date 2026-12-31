package limacharlie

import (
	"io/fs"
	"net/url"
	"strings"
	"unicode"

	"github.com/pelletier/go-toml/v2"
	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

func workflowStarterPath(path string) bool {
	if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, ":\\") || strings.ContainsFunc(path, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r)
	}) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		switch strings.ToLower(part) {
		case "deployment", "deployments", "__pycache__", "node_modules", "captures", "venv", "dist", "build", "wheels":
			return false
		}
	}
	return true
}

// workflowServedGeneration checks that the answer is for the generation that was asked
// for, "" for none, and the order of the list. Two generations may have the same epoch,
// which is only a name for people. The first of the list is the newest.
func workflowServedGeneration(asked string, c *wf.AuthoringCatalog) bool {
	ids := map[string]bool{}
	var own *wf.ServedGeneration
	for i, g := range c.Generations {
		if ids[g.ID] || i > 0 && g.Epoch > c.Generations[i-1].Epoch {
			return false
		}
		ids[g.ID] = true
		if g.ID == asked || i == 0 && asked == "newest" {
			own = &c.Generations[i]
		}
	}
	if asked == "" {
		return true
	}
	// The pins are compared, and no ID is computed: a later service can have fields in them
	// that were left out here.
	return own != nil && workflowEqual(own.Runtime, c.Runtime) && own.Compiler == c.Compiler && own.Catalog == c.Catalog
}

func workflowAuthoringCatalog(c *wf.AuthoringCatalog) bool {
	names := map[string]bool{}
	for _, starter := range c.Starters {
		if names[starter.Name] {
			return false
		}
		names[starter.Name] = true
	}
	return true
}

// workflowStarterProject checks that the answer is the starter that was asked for, and a
// whole project with a lock for that generation, "" and "newest" for the one of the service.
func workflowStarterProject(name, generation string, starter *wf.StarterProject) bool {
	if starter.Name != name {
		return false
	}
	paths, total := map[string]bool{}, 0
	for path, data := range starter.Files {
		folded := strings.ToLower(path)
		if !workflowStarterPath(path) || paths[folded] {
			return false
		}
		paths[folded] = true
		total += len(data)
		if total > 256<<10 {
			return false
		}
	}
	lock, err := wf.Decode[wf.Lock](starter.Files["workflow.lock"])
	if err != nil {
		return false
	}
	if generation != "" && generation != "newest" {
		// The ID of a generation is the hash of its three pins.
		id, err := wf.Digest(wf.Object{"runtime": lock.Runtime, "compiler": lock.Compiler, "catalog": lock.Catalog})
		if err != nil || id != generation {
			return false
		}
	}
	pylock, dependencies := starter.Files["pylock.toml"], starter.Files["pyproject.toml"]
	if len(pylock) == 0 || len(dependencies) == 0 || lock.Pylock.Size != uint64(len(pylock)) || lock.Pylock.SHA256 != wf.Hash(pylock) || lock.DependencySpecSHA256 != wf.Hash(dependencies) {
		return false
	}
	var project struct{ Runtime, Suite string }
	return toml.Unmarshal(starter.Files["workflow.toml"], &project) == nil && project.Runtime == lock.Runtime.ID && workflowStarterPath(project.Suite) && len(starter.Files[project.Suite]) != 0
}

func workflowReleaseDetails(m wf.Object, details *wf.ReleaseDetails) bool {
	if m["expected_revision"] != details.Revision {
		return false
	}
	limit, _ := m["limit"].(float64)
	if limit > 0 && len(details.Bindings) > int(limit) {
		return false
	}
	config, err := wf.Canonical(details.Config)
	if err != nil || len(config) > 64<<10 {
		return false
	}
	for _, binding := range details.Bindings {
		if binding.Endpoint == "" {
			continue
		}
		u, err := url.Parse(binding.Endpoint)
		if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || binding.Endpoint != u.Scheme+"://"+u.Host {
			return false
		}
	}
	return true
}
