// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package extensions

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// What the API answers, compared with the spec as the reconciler does.
func TestAnswersCompareWithTheSpec(t *testing.T) {
	for _, c := range []struct{ name, kind, spec, answer, drift string }{
		{"settings as written", "ClaudeCodeRbacGroupSettings", `{"settings":{"permissions":{"deny":["a"]}}}`,
			`{"settings":{"permissions":{"deny":["a"]}},"rbac_group_id":"g"}`, ""},
		{"settings with more, deep inside", "ClaudeCodeRbacGroupSettings", `{"settings":{"permissions":{"deny":["a"]}}}`,
			`{"settings":{"permissions":{"deny":["a"],"allow":["b"]}}}`, "settings"},
		{"settings with more in a list's object", "ClaudeCodeDefaultSettings", `{"settings":{"hooks":[{"a":1}]}}`,
			`{"settings":{"hooks":[{"a":1,"b":2}]}}`, "settings"},
		{"a region's key as written", "GoogleProjectDataControls", `{"cmek":{"type":"enabled","external_key_ids":{"us":"k1"}}}`,
			`{"cmek":{"type":"enabled","external_key_ids":{"us":"k1"},"retired_keys":[]},"storage":{"type":"enabled","buckets":{"eu":{}}}}`, ""},
		{"a region only the API has", "GoogleProjectDataControls", `{"cmek":{"type":"enabled","external_key_ids":{"us":"k1"}}}`,
			`{"cmek":{"type":"enabled","external_key_ids":{"us":"k1","eu":"k2"}}}`, "cmek"},
		{"a bucket only the API has", "UserProfileGoogleDataControls", `{"storage":{"type":"enabled","buckets":{"us":{"bucket_name":"b","project_number":"1"}}}}`,
			`{"storage":{"type":"enabled","buckets":{"us":{"bucket_name":"b","project_number":"1"},"eu":{"bucket_name":"c","project_number":"1"}}}}`, "storage"},
		{"metadata as written", "UserProfile", `{"metadata":{"a":"1"}}`, `{"metadata":{"a":"1"}}`, ""},
		{"metadata only the API has", "UserProfile", `{"metadata":{"a":"1"}}`, `{"metadata":{"a":"1","b":"2"}}`, "metadata"},
		{"metadata the spec leaves alone", "UserProfile", `{"name":"n"}`, `{"name":"n","metadata":{"b":"2"}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			spec := decode(t, c.spec)
			got, _ := exchanged(t, c.kind, spec, http.MethodGet, c.answer)
			k := kindOf(t, c.kind)
			drift := reconciler.Drift(spec, reconciler.Normalize(k, spec, got), nil)
			if (drift == "") != (c.drift == "") || c.drift != "" && drift[:min(len(drift), len(c.drift))] != c.drift {
				t.Errorf("drift %q, want %q", drift, c.drift)
			}
		})
	}
}

// The limits a workspace inherits are not its own, and their order is not the
// spec's.
func TestRateLimitsAreTheWorkspacesOwn(t *testing.T) {
	const page = `{"data":[{"rate_limit_id":"other","limits":[]},{"rate_limit_id":"r1","limits":[
		{"type":"a","value":1,"source":{"type":"organization"}},
		{"type":"b","value":2,"source":{"type":"workspace"}},
		{"type":"c","value":3,"source":{"type":"workspace"}}]}]}`
	for spec, want := range map[string]string{
		`{"limits":[{"type":"c","value":3},{"type":"b","value":2}]}`: `[{"type":"c","value":3},{"type":"b","value":2}]`,
		`{"limits":[{"type":"c","value":3}]}`:                        `[{"type":"c","value":3},{"type":"b","value":2}]`,
		`{"limits":[{"type":"a","value":1},{"type":"b","value":2}]}`: `[{"type":"b","value":2},{"type":"c","value":3}]`,
	} {
		got, _ := exchanged(t, "WorkspaceRateLimit", decode(t, spec), http.MethodGet, page)
		entry := got["data"].([]any)[1].(map[string]any)
		if have := decode(t, `{"limits":`+want+`}`)["limits"]; !reflect.DeepEqual(entry["limits"], have) {
			t.Errorf("spec %s: limits %v, want %v", spec, entry["limits"], have)
		}
	}
}

// What an update sends beside the spec, after a read answered.
func TestUpdatesRemoveWhatTheSpecDropped(t *testing.T) {
	for _, c := range []struct{ name, kind, spec, now, sent string }{
		{"a key's region", "GoogleProjectDataControls", `{"cmek":{"type":"enabled","external_key_ids":{"us":"k1"}}}`,
			`{"cmek":{"type":"enabled","external_key_ids":{"us":"k0","eu":"k2"}}}`,
			`{"cmek":{"type":"enabled","external_key_ids":{"us":"k1","eu":null}}}`},
		{"a control turned off", "GoogleProjectDataControls", `{"cmek":{"type":"disabled"}}`,
			`{"cmek":{"type":"enabled","external_key_ids":{"eu":"k2"}}}`, `{"cmek":{"type":"disabled"}}`},
		{"a metadata key", "UserProfile", `{"metadata":{"a":"1"}}`, `{"metadata":{"b":"2"}}`, `{"metadata":{"a":"1","b":""}}`},
		{"no metadata in the spec", "UserProfile", `{"name":"n"}`, `{"metadata":{"b":"2"}}`, `{"name":"n"}`},
		{"a workspace's limit", "WorkspaceRateLimit", `{"limits":[{"type":"b","value":5}]}`,
			`{"data":[{"rate_limit_id":"r1","limits":[{"type":"a","value":1,"source":{"type":"organization"}},{"type":"b","value":2,"source":{"type":"workspace"}},{"type":"c","value":3,"source":{"type":"workspace"}}]}]}`,
			`{"limits":[{"type":"b","value":5},{"type":"c","value":null}]}`},
		{"a new order, with the version it replaces", "ClaudeCodeManagedSettings", `{"rbac_group_order":["g2","g1"]}`,
			`{"rbac_group_order":["g1","g2"],"rbac_group_order_version":"v7"}`, `{"rbac_group_order":["g2","g1"],"rbac_group_order_version":"v7"}`},
		{"a mode, with no order", "ClaudeCodeManagedSettings", `{"mode":{"type":"rbac_groups"}}`,
			`{"rbac_group_order":["g1"],"rbac_group_order_version":"v7"}`, `{"mode":{"type":"rbac_groups"}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, sent := exchanged(t, c.kind, decode(t, c.spec), http.MethodPost, c.now)
			if want := decode(t, c.sent); !reflect.DeepEqual(sent, want) {
				t.Errorf("sent %v, want %v", sent, want)
			}
		})
	}
}

// Every kind that finds its resource in a list looks on every page.
func TestListsAreReadPageByPage(t *testing.T) {
	for _, c := range []struct {
		kind   string
		params map[string]string
		first  string
		second string
	}{
		{"RbacGroupMember", map[string]string{"rbac_group_id": "g", "id": "u2"}, `{"user_id":"u1"}`, `{"user_id":"u2"}`},
		{"FederationRuleWorkspace", map[string]string{"federation_rule_id": "f", "id": "w2"}, `{"workspace_id":"w1"}`, `{"workspace_id":"w2"}`},
		{"TelemetryDestinationWorkspace", map[string]string{"destination_id": "d", "workspace_id": "w2"}, `{"workspace_id":"w1"}`, `{"workspace_id":"w2"}`},
		{"PluginInstallationSetting", map[string]string{"plugin_id": "p", "target": "g1"},
			`{"target":{"type":"organization"}}`, `{"target":{"type":"rbac_group","rbac_group_id":"g1"}}`},
		{"PluginInstallationSetting", map[string]string{"plugin_id": "p", "target": "organization"},
			`{"target":{"type":"rbac_group","rbac_group_id":"g1"}}`, `{"target":{"type":"organization"}}`},
		{"WorkspaceRateLimit", map[string]string{"workspace_id": "w", "rate_limit_id": "r2"}, `{"rate_limit_id":"r1"}`, `{"rate_limit_id":"r2"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "a b/2" {
				_, _ = io.WriteString(w, `{"data":[`+c.second+`],"next_page":null}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":[`+c.first+`],"next_page":"a b/2"}`)
		}))
		k := kindOf(t, c.kind)
		api := hooked(t, k, srv.URL, c.params, map[string]any{})
		path := must(rest.Expand(k.Read.Path, c.params))
		if _, err := reconciler.FindPaged(t.Context(), api, k, rest.WithQuery(path, k.Read.QueryOf(c.params)), c.params[k.Read.Find.Param]); err != nil {
			t.Errorf("%s: on the second page: %v", c.kind, err)
		}
		srv.Close()
	}
	for _, k := range must(descriptor.Parse(Types)).Kinds {
		if k.Read.Find != nil && len(Hooks[k.Kind]) == 0 {
			t.Errorf("%s finds its resource in a list: it needs the paged hook", k.Kind)
		}
	}
}

// hooked is a client the kind's hooks have prepared for spec.
func hooked(t *testing.T, k *descriptor.Kind, url string, params map[string]string, spec map[string]any) *rest.Client {
	t.Helper()
	api := rest.New(Vendor, url, map[string]string{"apiKey": "k"})
	for _, hook := range Hooks[k.Kind] {
		if err := hook(t.Context(), api, k, params, spec); err != nil {
			t.Fatal(err)
		}
	}
	return api
}

// exchanged reads an object the API answers as answer, then sends spec with
// method if that is not a read: what the last call got, and what was sent.
func exchanged(t *testing.T, kind string, spec map[string]any, method, answer string) (got, sent map[string]any) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if data := must(io.ReadAll(r.Body)); len(data) > 0 {
			sent = decode(t, string(data))
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	api := hooked(t, kindOf(t, kind), srv.URL, map[string]string{"rate_limit_id": "r1"}, spec)
	resp, err := api.Do(t.Context(), http.MethodGet, "/object", nil)
	if err == nil && method != http.MethodGet {
		resp, err = api.Do(t.Context(), method, "/object", spec)
	}
	if err != nil {
		t.Fatal(err)
	}
	got, _ = resp.(map[string]any)
	return got, sent
}

func kindOf(t *testing.T, name string) *descriptor.Kind {
	t.Helper()
	f := must(descriptor.Parse(Types))
	i := slices.IndexFunc(f.Kinds, func(k descriptor.Kind) bool { return k.Kind == name })
	if i < 0 {
		t.Fatalf("no kind %s", name)
	}
	return &f.Kinds[i]
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return m
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
