// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	extensions "github.com/highfivelabs/anthropic-krm-extensions"
	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/fake"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

const ns = "offramp"

// Every Terraform type a kind stands in for is in the map, with the kind's
// group, and nothing else is.
func TestMapCoversEveryKind(t *testing.T) {
	m, f := load(t)
	want := map[string]string{}
	for _, k := range f.Kinds {
		for _, tf := range k.Terraform {
			want[tf] = k.Kind
		}
	}
	if len(m.Types) != len(want) {
		t.Errorf("the map has %d types, the kinds stand in for %d", len(m.Types), len(want))
	}
	for tf, kind := range want {
		tm := m.Types[tf]
		if tm == nil || tm.Kind != kind {
			t.Errorf("%s: want kind %s, have %+v", tf, kind, tm)
			continue
		}
		k := kindByName(f, kind)
		if tm.APIVersion != k.GVK().GroupVersion().String() {
			t.Errorf("%s: apiVersion %s, the kind's is %s", tf, tm.APIVersion, k.GVK().GroupVersion())
		}
	}
}

// For every type, a state holding the kind's sample converts back to the
// sample (less what is write-only, which no state holds).
func TestRoundTrip(t *testing.T) {
	m, f := load(t)
	for tf, tm := range m.Types {
		k := kindByName(f, tm.Kind)
		t.Run(tf, func(t *testing.T) {
			attrs := stateOf(t, tm, k.Sample, "id-1")
			res := convert(m, []resource{{Address: tf + ".this", Type: tf, Values: attrs}}, options{})
			if len(res.Objects) != 1 {
				t.Fatalf("want one object, have %d (skipped: %v)", len(res.Objects), res.Skipped)
			}
			o := res.Objects[0]
			spec := o.Doc["spec"].(map[string]any)
			delete(spec, "secretRefs")
			want := withoutWriteOnly(k.Sample, tm)
			if !reflect.DeepEqual(norm(spec), norm(want)) {
				t.Fatalf("spec\n %v\nwant\n %v", spec, want)
			}
			ann := o.Doc["metadata"].(map[string]any)["annotations"].(map[string]any)
			if ann[annReconcilePolicy] != "observe" {
				t.Errorf("reconcile-policy %v, want observe", ann[annReconcilePolicy])
			}
			if tm.Shape == "crud" && ann[annAdoptID] != attrs[tm.ID] {
				t.Errorf("adopt-id %v, want %v", ann[annAdoptID], attrs[tm.ID])
			}
		})
	}
}

// The offramp is a no-op: for every kind, a resource Terraform made (here,
// made on the fake API), converted from the state the provider would hold,
// is adopted by a fresh cluster with no write and no drift.
func TestAdoptsWithoutAWrite(t *testing.T) {
	m, f := load(t)
	api := fake.New(f)
	srv := httptest.NewServer(api)
	defer srv.Close()
	for i := range f.Reconcilable().Kinds {
		k := &f.Reconcilable().Kinds[i]
		if len(k.Terraform) == 0 {
			continue // no state holds it
		}
		tf := k.Terraform[0]
		tm := m.Types[tf]
		t.Run(k.Kind, func(t *testing.T) {
			// Terraform's apply: the resource exists, and its ID with it.
			src := newCluster(t, f, k, srv.URL)
			src.create(t, "tf", k.Sample, nil, nil)
			made := src.settle(t, "tf")
			id, _, _ := unstructured.NestedString(made.Object, "status", "id")

			// The state, converted.
			st := showJSON(tf, stateOf(t, tm, k.Sample, id))
			var out, report bytes.Buffer
			if err := run("-", options{Namespace: ns}, bytes.NewReader(st), &out, &report); err != nil {
				t.Fatal(err)
			}
			rs := convertBack(t, out.Bytes())
			if len(rs) != 1 {
				t.Fatalf("want one object, have %d\n%s", len(rs), report.String())
			}
			obj := rs[0]

			// Adopted, observed: reads only.
			dst := newCluster(t, f, k, srv.URL)
			for _, s := range secretNames(obj) {
				dst.secret(t, s, obj)
			}
			before := writes(api)
			if err := dst.c.Create(context.Background(), obj); err != nil {
				t.Fatal(err)
			}
			got := dst.settleOr(t, obj.GetName())
			if n := writes(api) - before; n != 0 {
				t.Fatalf("adopting wrote %d times: %v", n, api.Calls)
			}
			if !ready(got) {
				// Only what no read returns may keep it from Ready:
				// Terraform's state has no applied hash to vouch for it.
				un, _, _ := unstructured.NestedStringSlice(got.Object, "status", "unverifiable")
				if len(un) == 0 {
					conds, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
					t.Fatalf("not Ready: %v", conds)
				}
				for _, p := range un {
					if !k.IsWriteOnly(strings.TrimPrefix(p, "spec.")) {
						t.Fatalf("unverifiable %s, which a read returns", p)
					}
				}
			}
			drift, _, _ := unstructured.NestedSlice(got.Object, "status", "drift")
			if len(drift) > 0 {
				t.Fatalf("drift on adoption: %v", drift)
			}
			if gid, _, _ := unstructured.NestedString(got.Object, "status", "id"); k.Shape == descriptor.CRUD && gid != id {
				t.Fatalf("adopted %q, want %q", gid, id)
			}
		})
	}
}

// Both forms of state read alike: terraform show -json and a raw state
// file, with modules and indexes in the address.
func TestReadState(t *testing.T) {
	raw := []byte(`{"version": 4, "resources": [
	 {"module": "module.org", "mode": "managed", "type": "anthropic_workspace", "name": "ws",
	  "instances": [{"index_key": "eu", "attributes": {"id": "wrkspc_1", "name": "EU"}}]},
	 {"mode": "data", "type": "anthropic_workspace", "name": "d", "instances": [{"attributes": {"id": "x"}}]}]}`)
	shown := []byte(`{"format_version": "1.0", "values": {"root_module": {"child_modules": [{"address": "module.org",
	  "resources": [{"address": "module.org.anthropic_workspace.ws[\"eu\"]", "mode": "managed", "type": "anthropic_workspace",
	  "values": {"id": "wrkspc_1", "name": "EU"}}]}]}}}`)
	for name, b := range map[string][]byte{"raw": raw, "shown": shown} {
		rs, err := readState(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(rs) != 1 || rs[0].Address != `module.org.anthropic_workspace.ws["eu"]` || rs[0].Values["id"] != "wrkspc_1" {
			t.Fatalf("%s: %+v", name, rs)
		}
		if n := objectName(rs[0].Address); n != "org-ws-eu" {
			t.Fatalf("%s: name %q", name, n)
		}
	}
	if _, err := readState([]byte(`{"version": 3}`)); err == nil {
		t.Fatal("a version 3 state: want an error")
	}
}

// A workspace member names its workspace by fieldRef with --refs; a
// protected kind whose deletion_protection is false says delete; a
// write-only attribute becomes a secretRef; a type with no kind is skipped.
func TestConvertChoices(t *testing.T) {
	m, _ := load(t)
	rs := []resource{
		{Address: "anthropic_workspace.ws", Type: "anthropic_workspace", Values: map[string]any{"id": "wrkspc_1", "name": "ws", "deletion_protection": false}},
		{Address: "anthropic_workspace_member.a", Type: "anthropic_workspace_member", Values: map[string]any{"workspace_id": "wrkspc_1", "user_id": "user_1", "workspace_role": "workspace_user"}},
		{Address: "anthropic_beta_vault_credential.c", Type: "anthropic_beta_vault_credential", Values: map[string]any{"id": "vcrd_1", "vault_id": "vlt_1",
			"auth": map[string]any{"static_bearer": map[string]any{"mcp_server_url": "https://mcp.example.com", "token_wo": nil}, "mcp_oauth": nil, "environment_variable": nil}}},
		{Address: "anthropic_skill.s", Type: "anthropic_skill", Values: map[string]any{"id": "skill_1"}},
	}
	res := convert(m, rs, options{Refs: true, Connection: "org"})
	if len(res.Objects) != 3 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "anthropic_skill.s") {
		t.Fatalf("objects %d, skipped %v", len(res.Objects), res.Skipped)
	}
	ws, member, cred := res.Objects[0], res.Objects[1], res.Objects[2]
	if ann := ws.Doc["metadata"].(map[string]any)["annotations"].(map[string]any); ann[annDeletionPolicy] != "delete" {
		t.Errorf("workspace: deletion-policy %v, want delete", ann[annDeletionPolicy])
	}
	spec := member.Doc["spec"].(map[string]any)
	if _, has := spec["workspaceId"]; has {
		t.Errorf("member: workspaceId %v, want a fieldRef", spec["workspaceId"])
	}
	if ref := spec["fieldRefs"].(map[string]any)["workspaceId"]; !reflect.DeepEqual(ref, map[string]any{"kind": "Workspace", "name": "ws"}) {
		t.Errorf("member: fieldRef %v", ref)
	}
	if spec["connectionRef"].(map[string]any)["name"] != "org" {
		t.Errorf("member: connectionRef %v", spec["connectionRef"])
	}
	cs := cred.Doc["spec"].(map[string]any)
	if auth := cs["auth"].(map[string]any); auth["type"] != "static_bearer" || auth["mcp_server_url"] != "https://mcp.example.com" {
		t.Errorf("credential: auth %v", auth)
	}
	if ref := cs["secretRefs"].(map[string]any)["auth.token"]; !reflect.DeepEqual(ref, map[string]any{"name": "c-secrets", "key": "auth.token"}) {
		t.Errorf("credential: secretRef %v", ref)
	}
}

// ---------------------------------------------------------------- helpers

func load(t *testing.T) (*tfmap, *descriptor.File) {
	t.Helper()
	m, err := loadMap()
	if err != nil {
		t.Fatal(err)
	}
	f, err := descriptor.Parse(extensions.Types)
	if err != nil {
		t.Fatal(err)
	}
	return m, f
}

func kindByName(f *descriptor.File, kind string) *descriptor.Kind {
	for i := range f.Kinds {
		if f.Kinds[i].Kind == kind {
			return &f.Kinds[i]
		}
	}
	return nil
}

// stateOf is the provider's state for a resource whose spec is spec: the
// inverse of the converter.
func stateOf(t *testing.T, tm *typeMap, spec map[string]any, id string) map[string]any {
	t.Helper()
	attrs := map[string]any{}
	for attr, e := range tm.Fields {
		if v, ok := spec[e.JSON]; ok && !e.WriteOnly {
			attrs[attr] = unwire(t, v, e.Node)
		}
	}
	for attr, field := range tm.Params {
		if v, ok := spec[field]; ok {
			attrs[attr] = v
		}
	}
	if _, has := attrs[tm.ID]; tm.ID != "" && !has {
		attrs[tm.ID] = id
	}
	if tm.Protected {
		attrs["deletion_protection"] = true
	}
	return attrs
}

func unwire(t *testing.T, v any, n *node) any {
	t.Helper()
	switch n.T {
	case "json":
		b, _ := json.Marshal(v)
		return string(b)
	case "disc":
		return v.(map[string]any)[n.Key]
	case "bare":
		if v == n.Const {
			return []any{v}
		}
		return v
	case "list":
		var out []any
		for _, x := range v.([]any) {
			out = append(out, unwire(t, x, n.Of))
		}
		return out
	case "map":
		out := map[string]any{}
		for k, x := range v.(map[string]any) {
			out[k] = unwire(t, x, n.Of)
		}
		return out
	case "obj":
		out := map[string]any{}
		mv := v.(map[string]any)
		for attr, e := range n.Fields {
			if x, ok := mv[e.JSON]; ok && !e.WriteOnly {
				out[attr] = unwire(t, x, e.Node)
			}
		}
		return out
	case "union":
		mv := v.(map[string]any)
		out := map[string]any{}
		for attr, a := range n.Arms {
			if a.Value != mv[n.Key] {
				out[attr] = nil
				continue
			}
			rest := map[string]any{}
			for k, x := range mv {
				if k != n.Key {
					rest[k] = x
				}
			}
			out[attr] = unwire(t, rest, a.Node)
		}
		return out
	}
	return v
}

func withoutWriteOnly(spec map[string]any, tm *typeMap) map[string]any {
	out := map[string]any{}
	for k, v := range spec {
		out[k] = v
	}
	for _, e := range tm.Fields {
		if e.WriteOnly {
			delete(out, e.JSON)
		}
	}
	return out
}

// norm makes numbers compare alike, whichever way they were decoded.
func norm(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func showJSON(tf string, values map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"format_version": "1.0", "values": map[string]any{"root_module": map[string]any{
		"resources": []any{map[string]any{"address": tf + ".this", "mode": "managed", "type": tf, "name": "this", "values": values}}}}})
	return b
}

func convertBack(t *testing.T, out []byte) []*unstructured.Unstructured {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, doc := range strings.Split(string(out), "\n---\n") {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(doc), &u.Object); err != nil {
			t.Fatalf("%v\n%s", err, doc)
		}
		objs = append(objs, u)
	}
	return objs
}

func secretNames(obj *unstructured.Unstructured) []string {
	refs, _, _ := unstructured.NestedMap(obj.Object, "spec", "secretRefs")
	seen := map[string]bool{}
	var out []string
	for _, r := range refs {
		n := r.(map[string]any)["name"].(string)
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// writes counts the fake API's calls that are not reads.
func writes(api *fake.Server) int {
	n := 0
	for call, c := range api.Calls {
		if !strings.HasPrefix(call, "GET ") {
			n += c
		}
	}
	return n
}

type cluster struct {
	c client.Client
	r *reconciler.Reconciler
	k *descriptor.Kind
}

func newCluster(t *testing.T, f *descriptor.File, k *descriptor.Kind, baseURL string) *cluster {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(k.GVK(), meta.RESTScopeNamespace)
	mapper.Add(f.ConnectionGVK(), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	creds := map[string][]byte{}
	for _, key := range extensions.Vendor.CredentialKeys {
		creds[key] = []byte("test-" + key)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "creds"}, Data: creds}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(f.ConnectionGVK())
	conn.SetNamespace(ns)
	conn.SetName("default")
	_ = unstructured.SetNestedField(conn.Object, baseURL, "spec", "baseURL")
	_ = unstructured.SetNestedField(conn.Object, "creds", "spec", "secretRef", "name")
	proto := &unstructured.Unstructured{}
	proto.SetGroupVersionKind(k.GVK())
	c := crfake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).
		WithObjects(secret, conn).WithStatusSubresource(proto).Build()
	r := &reconciler.Reconciler{Client: c, Kind: k, Vendor: extensions.Vendor, Connection: f.ConnectionGVK(),
		Hooks: extensions.Hooks[k.Kind], Kinds: reconciler.KindsByName(f)}
	r.Wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return &cluster{c: c, r: r, k: k}
}

func (cl *cluster) create(t *testing.T, name string, spec map[string]any, ann map[string]string, _ []string) {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(cl.k.GVK())
	obj.SetNamespace(ns)
	obj.SetName(name)
	obj.SetAnnotations(ann)
	obj.Object["spec"] = runtime.DeepCopyJSONValue(spec)
	if err := cl.c.Create(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

// secret makes a Secret with a value for each key the object's secretRefs
// read from it.
func (cl *cluster) secret(t *testing.T, name string, obj *unstructured.Unstructured) {
	t.Helper()
	refs, _, _ := unstructured.NestedMap(obj.Object, "spec", "secretRefs")
	data := map[string][]byte{}
	for _, r := range refs {
		m := r.(map[string]any)
		if m["name"] == name {
			data[m["key"].(string)] = []byte("from-the-secret")
		}
	}
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: data}
	if err := cl.c.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
}

// settle reconciles the object until it is Ready, and returns it.
func (cl *cluster) settle(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	obj := cl.settleOr(t, name)
	if !ready(obj) {
		conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
		t.Fatalf("%s: not Ready: %v", name, conds)
	}
	return obj
}

// settleOr reconciles the object until it is Ready, at most six times, and
// returns it, Ready or not.
func (cl *cluster) settleOr(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(cl.k.GVK())
	for i := 0; i < 6; i++ {
		if _, err := cl.r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("reconcile %s: %v", name, err)
		}
		if err := cl.c.Get(context.Background(), req.NamespacedName, obj); err != nil {
			t.Fatal(err)
		}
		if ready(obj) {
			return obj
		}
	}
	return obj
}

func ready(obj *unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		m := c.(map[string]any)
		if m["type"] == "Ready" && m["status"] == "True" {
			return true
		}
	}
	return false
}

func TestSkillFilesFromState(t *testing.T) {
	m, _ := load(t)
	for _, typ := range []string{"anthropic_skill", "anthropic_beta_skill"} {
		t.Run(typ, func(t *testing.T) {
			r := resource{Address: typ + ".example", Type: typ, Values: map[string]any{
				"id": "skill_123",
				"file": []any{
					map[string]any{"path": "example/SKILL.md", "content": "instructions"},
					map[string]any{"path": "example/references/info.txt", "content": ""},
				},
			}}
			res := convert(m, []resource{r}, options{})
			if len(res.Objects) != 1 {
				t.Fatalf("expected an adoptable Skill, skipped %v", res.Skipped)
			}
			spec := res.Objects[0].Doc["spec"].(map[string]any)
			want := []any{
				map[string]any{"name": "example/SKILL.md", "content": "instructions"},
				map[string]any{"name": "example/references/info.txt", "content": ""},
			}
			if !reflect.DeepEqual(spec["files"], want) {
				t.Fatalf("files = %#v, want %#v", spec["files"], want)
			}

			r.Values["file"].([]any)[1] = map[string]any{"path": "example/references/info.txt", "source": "info.txt"}
			res = convert(m, []resource{r}, options{})
			if len(res.Objects) != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "example/references/info.txt") {
				t.Fatalf("incomplete directory was not reported: %+v", res)
			}
		})
	}
}
