// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// tfmapJSON is how each anthropics/anthropic resource type's attributes
// become its kind's spec, written by hack/gen/anthropic/derive.py from the
// provider's own models.
//
//go:embed zz_generated.tfmap.json
var tfmapJSON []byte

type tfmap struct {
	Types map[string]*typeMap `json:"types"`
}

type typeMap struct {
	Kind        string            `json:"kind"`
	APIVersion  string            `json:"apiVersion"`
	Shape       string            `json:"shape"`
	Protected   bool              `json:"protected"`
	ID          string            `json:"id"`
	Params      map[string]string `json:"params"`
	Fields      map[string]*entry `json:"fields"`
	Directories []string          `json:"directories"`
	// Unreadable: the spec's dotted paths no read returns (the kind's
	// writeOnly), whose values only a write can make sure of.
	Unreadable []string `json:"unreadable"`
}

type entry struct {
	JSON      string `json:"json"`
	Node      *node  `json:"node"`
	WriteOnly bool   `json:"writeOnly"`
}

// node is an attribute's shape: s (a scalar), json (a JSON string the API
// takes as a value), obj, list, map, union (one block per arm in Terraform,
// one object with a discriminator on the wire), disc (a string that is the
// discriminator of an object with nothing else) and bare (a list of one
// constant, which the API takes as that constant).
type node struct {
	T      string            `json:"t"`
	Of     *node             `json:"of"`
	Fields map[string]*entry `json:"fields"`
	Key    string            `json:"key"`
	Arms   map[string]*arm   `json:"arms"`
	Const  string            `json:"const"`
}

type arm struct {
	Value string `json:"value"`
	Node  *node  `json:"node"`
}

func loadMap() (*tfmap, error) {
	var m tfmap
	if err := json.Unmarshal(tfmapJSON, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// resource is one instance of a managed resource in a Terraform state.
type resource struct {
	Address string
	Type    string
	Values  map[string]any
}

// readState reads `terraform show -json` output or a raw state file
// (format version 4), and returns the managed resources in address order.
func readState(b []byte) ([]resource, error) {
	var probe struct {
		FormatVersion string          `json:"format_version"`
		Version       int             `json:"version"`
		Values        json.RawMessage `json:"values"`
		Resources     json.RawMessage `json:"resources"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, fmt.Errorf("not a Terraform state: %w", err)
	}
	var out []resource
	switch {
	case probe.FormatVersion != "":
		if len(probe.Values) == 0 {
			return nil, nil // an empty state
		}
		var v struct {
			Root shownModule `json:"root_module"`
		}
		if err := json.Unmarshal(probe.Values, &v); err != nil {
			return nil, err
		}
		v.Root.collect(&out)
	case probe.Version == 4:
		var rs []struct {
			Module    string `json:"module"`
			Mode      string `json:"mode"`
			Type      string `json:"type"`
			Name      string `json:"name"`
			Instances []struct {
				IndexKey   any            `json:"index_key"`
				Attributes map[string]any `json:"attributes"`
			} `json:"instances"`
		}
		if err := json.Unmarshal(probe.Resources, &rs); err != nil {
			return nil, err
		}
		for _, r := range rs {
			if r.Mode != "managed" {
				continue
			}
			base := r.Type + "." + r.Name
			if r.Module != "" {
				base = r.Module + "." + base
			}
			for _, in := range r.Instances {
				addr := base
				switch k := in.IndexKey.(type) {
				case string:
					addr += fmt.Sprintf("[%q]", k)
				case float64:
					addr += fmt.Sprintf("[%d]", int(k))
				}
				out = append(out, resource{Address: addr, Type: r.Type, Values: in.Attributes})
			}
		}
	default:
		return nil, fmt.Errorf("not a Terraform state: want `terraform show -json` output or a version 4 state file")
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out, nil
}

type shownModule struct {
	Resources []struct {
		Address string         `json:"address"`
		Mode    string         `json:"mode"`
		Type    string         `json:"type"`
		Values  map[string]any `json:"values"`
	} `json:"resources"`
	Children []shownModule `json:"child_modules"`
}

func (m shownModule) collect(out *[]resource) {
	for _, r := range m.Resources {
		if r.Mode == "managed" {
			*out = append(*out, resource{Address: r.Address, Type: r.Type, Values: r.Values})
		}
	}
	for _, c := range m.Children {
		c.collect(out)
	}
}

// options are the converter's choices.
type options struct {
	Namespace  string
	Connection string
	Manage     bool // reconcile-policy manage rather than observe
	Refs       bool // name other converted objects by fieldRefs
}

// object is one converted resource.
type object struct {
	Address string
	Kind    string
	Name    string
	ID      string
	Doc     map[string]any
	// Secrets: Secret name -> keys the object's secretRefs read, which
	// Terraform's state cannot hold (write-only attributes).
	Secrets map[string][]string
	Notes   []string
}

// result is what a state converts to.
type result struct {
	Objects []*object
	Skipped []string // addresses, each with why
}

const (
	annAdoptID         = "krm.hfl.dev/adopt-id"
	annReconcilePolicy = "krm.hfl.dev/reconcile-policy"
	annDeletionPolicy  = "krm.hfl.dev/deletion-policy"
)

// convert turns the state's anthropics/anthropic resources into objects
// that adopt them: each names its resource by ID (adopt-id) and, unless
// opts.Manage, only observes it, so applying them changes nothing.
func convert(m *tfmap, rs []resource, opts options) *result {
	res := &result{}
	used := map[string]bool{}
	for _, r := range rs {
		if !strings.HasPrefix(r.Type, "anthropic_") {
			continue
		}
		tm := m.Types[r.Type]
		if tm == nil {
			res.Skipped = append(res.Skipped, r.Address+": no kind stands in for "+r.Type+" (see the README's Terraform coverage)")
			continue
		}
		o := &object{Address: r.Address, Kind: tm.Kind, Secrets: map[string][]string{}}
		o.Name = uniqueName(used, tm.Kind, objectName(r.Address))
		spec := map[string]any{}
		secretRefs := map[string]any{}
		secret := o.Name + "-secrets"
		for attr, e := range tm.Fields {
			v, ok := r.Values[attr]
			if e.WriteOnly {
				o.writeOnly(e.JSON, e.Node, secret, secretRefs)
				continue
			}
			if !ok || v == nil {
				continue
			}
			w, err := wire(v, e.Node, e.JSON, o, secret, secretRefs)
			if err != nil {
				o.Notes = append(o.Notes, fmt.Sprintf("%s: %v; left out, set it by hand", e.JSON, err))
				continue
			}
			if w != nil {
				spec[e.JSON] = w
			}
		}
		if err := checkDirectoryContents(spec, tm.Directories); err != nil {
			res.Skipped = append(res.Skipped, r.Address+": "+err.Error()+". Add the complete directory to a manifest by hand")
			continue
		}
		for attr, field := range tm.Params {
			if v, ok := r.Values[attr].(string); ok && v != "" {
				spec[field] = v
			}
		}
		if len(secretRefs) > 0 {
			spec["secretRefs"] = secretRefs
		}
		var unverifiable []string
		for _, p := range tm.Unreadable {
			if _, ok := secretRefs[p]; ok || dig(spec, p) != nil {
				unverifiable = append(unverifiable, p)
			}
		}
		if len(unverifiable) > 0 {
			o.Notes = append(o.Notes, "no read returns "+strings.Join(unverifiable, ", ")+
				": observed, it is Ready False (Unverifiable) until reconcile-policy: manage writes them once")
		}
		if opts.Connection != "" && opts.Connection != "default" {
			spec["connectionRef"] = map[string]any{"name": opts.Connection}
		}
		ann := map[string]any{}
		if tm.Shape == "crud" {
			id, _ := r.Values[tm.ID].(string)
			if id == "" {
				res.Skipped = append(res.Skipped, r.Address+": the state holds no "+tm.ID+" to adopt it by")
				continue
			}
			o.ID = id
			ann[annAdoptID] = id
		}
		if opts.Manage {
			ann[annReconcilePolicy] = "manage"
		} else {
			ann[annReconcilePolicy] = "observe"
		}
		if tm.Protected {
			// The provider protects it unless deletion_protection = false;
			// so do the kinds, unless the object says delete.
			if dp, ok := r.Values["deletion_protection"].(bool); ok && !dp {
				ann[annDeletionPolicy] = "delete"
			}
		}
		meta := map[string]any{"name": o.Name, "annotations": ann}
		if opts.Namespace != "" {
			meta["namespace"] = opts.Namespace
		}
		o.Doc = map[string]any{"apiVersion": tm.APIVersion, "kind": tm.Kind, "metadata": meta, "spec": spec}
		res.Objects = append(res.Objects, o)
	}
	if opts.Refs {
		link(m, rs, res)
	}
	return res
}

func checkDirectoryContents(spec map[string]any, fields []string) error {
	for _, field := range fields {
		files, _ := spec[field].([]any)
		if len(files) == 0 {
			return fmt.Errorf("%s needs at least one file with inline content", field)
		}
		for i, file := range files {
			f, _ := file.(map[string]any)
			name, _ := f["name"].(string)
			if name == "" {
				return fmt.Errorf("%s[%d] is missing its file path", field, i)
			}
			if _, ok := f["content"].(string); !ok {
				return fmt.Errorf("%s file %q has no inline content in state", field, name)
			}
		}
	}
	return nil
}

// wire turns a Terraform value into the API's own JSON for node n; path is
// the dotted wire path, for secretRefs.
func wire(v any, n *node, path string, o *object, secret string, refs map[string]any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch n.T {
	case "s":
		return v, nil
	case "json":
		s, ok := v.(string)
		if !ok {
			return v, nil
		}
		var out any
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, fmt.Errorf("not JSON: %w", err)
		}
		return out, nil
	case "disc":
		return map[string]any{n.Key: v}, nil
	case "bare":
		if l, ok := v.([]any); ok && len(l) == 1 && l[0] == n.Const {
			return n.Const, nil
		}
		return v, nil
	case "list":
		l, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("want a list, have %T", v)
		}
		out := make([]any, 0, len(l))
		for i, x := range l {
			w, err := wire(x, n.Of, fmt.Sprintf("%s[%d]", path, i), o, secret, refs)
			if err != nil {
				return nil, err
			}
			out = append(out, w)
		}
		return out, nil
	case "map":
		mv, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("want a map, have %T", v)
		}
		out := map[string]any{}
		for k, x := range mv {
			w, err := wire(x, n.Of, path+"."+k, o, secret, refs)
			if err != nil {
				return nil, err
			}
			out[k] = w
		}
		return out, nil
	case "obj":
		mv, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("want an object, have %T", v)
		}
		out := map[string]any{}
		for attr, e := range n.Fields {
			p := path + "." + e.JSON
			if e.WriteOnly {
				o.writeOnly(p, e.Node, secret, refs)
				continue
			}
			x, ok := mv[attr]
			if !ok || x == nil {
				continue
			}
			w, err := wire(x, e.Node, p, o, secret, refs)
			if err != nil {
				return nil, err
			}
			if w != nil {
				out[e.JSON] = w
			}
		}
		return out, nil
	case "union":
		mv, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("want an object, have %T", v)
		}
		var names []string
		for a := range n.Arms {
			if mv[a] != nil {
				names = append(names, a)
			}
		}
		if len(names) != 1 {
			return nil, fmt.Errorf("want one of %s set, have %d", strings.Join(armNames(n), ", "), len(names))
		}
		a := n.Arms[names[0]]
		w, err := wire(mv[names[0]], a.Node, path, o, secret, refs)
		if err != nil {
			return nil, err
		}
		out, _ := w.(map[string]any)
		if out == nil {
			out = map[string]any{}
		}
		out[n.Key] = a.Value
		return out, nil
	}
	return nil, fmt.Errorf("unknown shape %q", n.T)
}

func armNames(n *node) []string {
	var out []string
	for a := range n.Arms {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// writeOnly records a write-only attribute, which Terraform's state never
// holds: a scalar outside a list is read from a Secret (secretRefs);
// anything else is left to set by hand.
func (o *object) writeOnly(path string, n *node, secret string, refs map[string]any) {
	if n.T == "s" && !strings.Contains(path, "[") {
		refs[path] = map[string]any{"name": secret, "key": secretKey(path)}
		o.Secrets[secret] = append(o.Secrets[secret], secretKey(path))
		return
	}
	o.Notes = append(o.Notes, path+": write-only, so not in the state; set it by hand")
}

// dig is the value at a dotted path, or nil.
func dig(m map[string]any, path string) any {
	var cur any = m
	for _, p := range strings.Split(path, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

var notKey = regexp.MustCompile(`[^-._a-zA-Z0-9]`)

func secretKey(path string) string { return notKey.ReplaceAllString(path, "_") }

// link replaces a top-level string field or param that holds another
// converted object's ID with a fieldRef to that object, so the manifests
// keep the graph Terraform's references made.
func link(m *tfmap, rs []resource, res *result) {
	byID := map[string]*object{}
	for _, o := range res.Objects {
		if o.ID != "" {
			if _, dup := byID[o.ID]; dup {
				byID[o.ID] = nil // ambiguous: leave the value
				continue
			}
			byID[o.ID] = o
		}
	}
	for _, o := range res.Objects {
		spec := o.Doc["spec"].(map[string]any)
		refs := map[string]any{}
		keys := make([]string, 0, len(spec))
		for k := range spec {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s, ok := spec[k].(string)
			if !ok || s == "" {
				continue
			}
			to := byID[s]
			if to == nil || to == o {
				continue
			}
			refs[k] = map[string]any{"kind": to.Kind, "name": to.Name}
			delete(spec, k)
		}
		if len(refs) > 0 {
			spec["fieldRefs"] = refs
		}
	}
}

var notName = regexp.MustCompile(`[^a-z0-9-]+`)

// objectName is a DNS-1123 name from a Terraform address: the module path
// and the resource's name and index, not its type (the kind says that).
func objectName(addr string) string {
	var parts []string
	for _, p := range splitAddress(addr) {
		if p == "module" || strings.HasPrefix(p, "anthropic_") || p == "data" {
			continue
		}
		parts = append(parts, p)
	}
	s := strings.ToLower(strings.Join(parts, "-"))
	s = strings.ReplaceAll(s, "_", "-")
	s = notName.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	if s == "" {
		s = "resource"
	}
	return s
}

// splitAddress splits module.a["x"].anthropic_workspace.main[0] into
// module, a, x, anthropic_workspace, main, 0.
func splitAddress(addr string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(addr, func(r rune) bool { return r == '.' || r == '[' || r == ']' }) {
		out = append(out, strings.Trim(f, `"`))
	}
	return out
}

func uniqueName(used map[string]bool, kind, name string) string {
	n := name
	for i := 2; used[kind+"/"+n]; i++ {
		n = fmt.Sprintf("%s-%d", name, i)
	}
	used[kind+"/"+n] = true
	return n
}
