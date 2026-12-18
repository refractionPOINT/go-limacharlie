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

func workflowAuthoringCatalog(c *wf.AuthoringCatalog) bool {
	names, total := map[string]bool{}, 0
	for _, starter := range c.Starters {
		if names[starter.Name] {
			return false
		}
		names[starter.Name] = true
		paths := map[string]bool{}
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
		if err != nil || !workflowEqual(lock.Runtime, c.Runtime) || lock.Compiler != c.Compiler || lock.Catalog != c.Catalog {
			return false
		}
		for alias, pin := range lock.Adapters {
			if got, ok := c.Adapters[alias]; !ok || got != pin {
				return false
			}
		}
		pylock, dependencies := starter.Files["pylock.toml"], starter.Files["pyproject.toml"]
		if len(pylock) == 0 || len(dependencies) == 0 || lock.Pylock.Size != uint64(len(pylock)) || lock.Pylock.SHA256 != wf.Hash(pylock) || lock.DependencySpecSHA256 != wf.Hash(dependencies) {
			return false
		}
		var project struct{ Runtime, Suite string }
		if toml.Unmarshal(starter.Files["workflow.toml"], &project) != nil || project.Runtime != lock.Runtime.ID || !workflowStarterPath(project.Suite) || len(starter.Files[project.Suite]) == 0 {
			return false
		}
	}
	return true
}

func workflowReleaseDetails(m wf.Object, details *wf.ReleaseDetails) bool {
	if m["expected_revision"] != details.Revision || details.Tested != (details.TestBuildID != "") {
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
