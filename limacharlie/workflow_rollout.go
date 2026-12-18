package limacharlie

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"gopkg.in/yaml.v3"
)

const (
	WorkflowFleetMaxConcurrency = 32
	WorkflowFleetMaxTargets     = 10000
	WorkflowFleetMaxStages      = 100
	WorkflowFleetMaxPageSize    = 500
)

var (
	ErrWorkflowStageBlocked = errors.New("workflow stage blocked")
	ErrWorkflowPlanChanged  = errors.New("workflow plan or target set changed")
	workflowStageNameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

type WorkflowRollout struct {
	Version        int                    `json:"version"`
	Workflow       string                 `json:"workflow"`
	ArtifactSHA256 string                 `json:"artifact_sha256"`
	Concurrency    int                    `json:"concurrency,omitempty"`
	PageSize       int                    `json:"page_size,omitempty"`
	Stages         []WorkflowRolloutStage `json:"stages"`
}

type WorkflowRolloutStage struct {
	Name                   string              `json:"name"`
	Orgs                   []string            `json:"orgs,omitempty"`
	Profile                string              `json:"profile,omitempty"`
	PreviousArtifactSHA256 string              `json:"previous_artifact_sha256,omitempty"`
	Targets                *WorkflowTargetFile `json:"targets,omitempty"`
	Health                 *WorkflowHealthGate `json:"health,omitempty"`
}

type WorkflowTargetFile struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	rows   []WorkflowTarget
}

type WorkflowTarget struct {
	OID                        string `json:"oid"`
	Profile                    string `json:"profile"`
	PreviousArtifactSHA256     string `json:"previous_artifact_sha256"`
	PreviousReleaseSHA256      string `json:"previous_release_sha256,omitempty"`
	ExpectedBindingsSHA256     string `json:"expected_bindings_sha256,omitempty"`
	ExpectedGrantCeilingSHA256 string `json:"expected_grant_ceiling_sha256,omitempty"`
}

// UnmarshalJSON requires an explicit quiet-organization decision.
func (g *WorkflowHealthGate) UnmarshalJSON(raw []byte) error {
	type wire WorkflowHealthGate
	var v wire
	var fields wf.Object
	if workflowStrictDecode(raw, &v) != nil || json.Unmarshal(raw, &fields) != nil || fields["min_runs"] == nil {
		return ErrWorkflowRequest
	}
	*g = WorkflowHealthGate(v)
	return nil
}

type WorkflowHealthGate struct {
	Window     string `json:"window"`
	MinRuns    int    `json:"min_runs"`
	MaxBadRuns int    `json:"max_bad_runs"`
	MaxUnknown int    `json:"max_unknown"`
	MaxPages   int    `json:"max_pages,omitempty"`
}

func (s WorkflowRolloutStage) rows() []WorkflowTarget {
	if s.Targets != nil {
		return s.Targets.rows
	}
	out := make([]WorkflowTarget, len(s.Orgs))
	for i, id := range s.Orgs {
		out[i] = WorkflowTarget{OID: id, Profile: s.Profile, PreviousArtifactSHA256: s.PreviousArtifactSHA256}
	}
	return out
}

func (r WorkflowRollout) Validate() error {
	if r.Version != 2 || !ValidWorkflowName(r.Workflow) || !workflowSHA256Re.MatchString(r.ArtifactSHA256) || r.Concurrency < 0 || r.Concurrency > WorkflowFleetMaxConcurrency || r.PageSize < 0 || r.PageSize > WorkflowFleetMaxPageSize || len(r.Stages) == 0 || len(r.Stages) > WorkflowFleetMaxStages {
		return ErrWorkflowRequest
	}
	names := map[string]bool{}
	ids := map[string]bool{}
	for _, s := range r.Stages {
		if !workflowStageNameRe.MatchString(s.Name) || names[s.Name] || len(s.Orgs) > WorkflowFleetMaxTargets || s.Targets != nil && (s.Orgs != nil || s.Profile != "" || s.PreviousArtifactSHA256 != "") {
			return ErrWorkflowRequest
		}
		names[s.Name] = true
		rows := s.rows()
		if len(rows) == 0 || len(ids)+len(rows) > WorkflowFleetMaxTargets {
			return ErrWorkflowRequest
		}
		for _, t := range rows {
			if ids[t.OID] || !ValidWorkflowOID(t.OID) || !ValidWorkflowName(t.Profile) || !workflowSHA256Re.MatchString(t.PreviousArtifactSHA256) {
				return ErrWorkflowRequest
			}
			for _, pin := range []string{t.ExpectedBindingsSHA256, t.ExpectedGrantCeilingSHA256, t.PreviousReleaseSHA256} {
				if pin != "" && !workflowSHA256Re.MatchString(pin) {
					return ErrWorkflowRequest
				}
			}
			ids[t.OID] = true
		}
		if g := s.Health; g != nil {
			if g.duration() == 0 || g.MinRuns < 0 || g.MaxBadRuns < 0 || g.MaxUnknown < 0 || g.MaxPages < 0 || g.MaxPages > 10000 {
				return ErrWorkflowRequest
			}
		}
	}
	return nil
}

// Convert the JSON subset of YAML before decoding. yaml.Unmarshal into a
// struct would silently coerce numbers and booleans into strings.
func workflowYAML(n *yaml.Node, depth int) (any, error) {
	if depth > 12 || n.Anchor != "" || n.Alias != nil || n.Style&yaml.TaggedStyle != 0 {
		return nil, ErrWorkflowRequest
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := wf.Object{}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			k := key.Value
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || k != strings.ToLower(k) || k == "<<" {
				return nil, ErrWorkflowRequest
			}
			if _, ok := m[k]; ok {
				return nil, ErrWorkflowRequest
			}
			v, e := workflowYAML(n.Content[i+1], depth+1)
			if e != nil {
				return nil, e
			}
			m[k] = v
		}
		return m, nil
	case yaml.SequenceNode:
		a := []any{}
		for _, item := range n.Content {
			v, e := workflowYAML(item, depth+1)
			if e != nil {
				return nil, e
			}
			a = append(a, v)
		}
		return a, nil
	case yaml.ScalarNode:
		if n.Tag == "!!str" {
			return n.Value, nil
		}
		if n.Tag == "!!int" {
			i, e := strconv.ParseUint(n.Value, 10, 31)
			if e == nil && strconv.FormatUint(i, 10) == n.Value {
				return i, nil
			}
		}
	}
	return nil, ErrWorkflowRequest
}

// ParseWorkflowRollout resolves only explicitly named, digest-checked target
// files. The callback must be scoped to a pinned, trusted checkout.
func ParseWorkflowRollout(spec []byte, readFile func(string) ([]byte, error)) (*WorkflowRollout, error) {
	if len(spec) > 2<<20 {
		return nil, ErrWorkflowRequest
	}
	var doc yaml.Node
	d := yaml.NewDecoder(bytes.NewReader(spec))
	if d.Decode(&doc) != nil || len(doc.Content) != 1 || d.Decode(&yaml.Node{}) != io.EOF {
		return nil, ErrWorkflowRequest
	}
	v, e := workflowYAML(doc.Content[0], 0)
	if e != nil {
		return nil, e
	}
	raw, e := wf.Canonical(v)
	var r WorkflowRollout
	if e != nil || workflowStrictDecode(raw, &r) != nil || len(r.Stages) > 100 {
		return nil, ErrWorkflowRequest
	}
	total := 0
	for _, s := range r.Stages {
		file := s.Targets
		if file == nil {
			total += len(s.Orgs)
			continue
		}
		if readFile == nil || !fs.ValidPath(file.File) || file.File == "." || strings.ContainsAny(file.File, "\\:") || !workflowSHA256Re.MatchString(file.SHA256) {
			return nil, ErrWorkflowRequest
		}
		data, e := readFile(file.File)
		if e != nil || len(data) > 10<<20 || wf.Hash(data) != file.SHA256 {
			return nil, ErrWorkflowPlanChanged
		}
		scan := bufio.NewScanner(bytes.NewReader(data))
		prev := ""
		for scan.Scan() {
			var row WorkflowTarget
			line := scan.Bytes()
			total++
			if total > WorkflowFleetMaxTargets || len(line) > 4096 || workflowStrictDecode(line, &row) != nil || row.OID <= prev || !workflowEqual(json.RawMessage(line), row) {
				return nil, ErrWorkflowRequest
			}
			prev = row.OID
			file.rows = append(file.rows, row)
		}
		if scan.Err() != nil {
			return nil, ErrWorkflowRequest
		}
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

type WorkflowFleet struct {
	rollout       WorkflowRollout
	orgs          map[string]*Organization
	stage         map[string]int
	targets       map[string]WorkflowTarget
	stages        [][]string
	rolloutDigest string
}

func cloneWorkflowRollout(r WorkflowRollout) WorkflowRollout {
	r.Stages = slices.Clone(r.Stages)
	for i := range r.Stages {
		s := &r.Stages[i]
		s.Orgs = slices.Clone(s.Orgs)
		sort.Strings(s.Orgs)
		if s.Health != nil {
			h := *s.Health
			s.Health = &h
		}
		if s.Targets != nil {
			t := *s.Targets
			t.rows = slices.Clone(t.rows)
			s.Targets = &t
		}
	}
	return r
}

func NewWorkflowFleet(r WorkflowRollout, orgs map[string]*Organization) (*WorkflowFleet, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	r = cloneWorkflowRollout(r)
	if r.Concurrency == 0 {
		r.Concurrency = 4
	}
	if r.PageSize == 0 {
		r.PageSize = 100
	}
	f := &WorkflowFleet{rollout: r, orgs: maps.Clone(orgs), stage: map[string]int{}, targets: map[string]WorkflowTarget{}}
	for i, s := range r.Stages {
		f.stage[s.Name] = i
		ids := []string{}
		for _, t := range s.rows() {
			org := orgs[t.OID]
			if org == nil || org.client == nil || org.GetOID() != t.OID {
				return nil, ErrWorkflowPlanChanged
			}
			f.targets[t.OID] = t
			ids = append(ids, t.OID)
		}
		f.stages = append(f.stages, ids)
	}
	if len(orgs) != len(f.targets) {
		return nil, ErrWorkflowPlanChanged
	}
	f.rolloutDigest, _ = wf.Digest([]any{r, f.targets})
	return f, nil
}

func (f *WorkflowFleet) Rollout() WorkflowRollout { return cloneWorkflowRollout(f.rollout) }

func (f *WorkflowFleet) StageOrgs(stage string) ([]string, error) {
	i, ok := f.stage[stage]
	if !ok {
		return nil, ErrWorkflowRequest
	}
	return slices.Clone(f.stages[i]), nil
}

func (g WorkflowHealthGate) duration() time.Duration {
	return map[string]time.Duration{
		"5s": 5 * time.Second, "10s": 10 * time.Second, "30s": 30 * time.Second,
		"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute, "30m": 30 * time.Minute,
		"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
	}[g.Window]
}
