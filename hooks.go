// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package extensions

import (
	"context"
	"strings"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// Hooks are for what a descriptor can't say about a kind: a read that answers
// another shape than the spec's, an update that merges where the spec is the
// whole, and lists of more than one page.
var Hooks = map[string][]reconciler.Hook{
	"ClaudeCodeManagedSettings":     {orderVersion},
	"ClaudeCodeDefaultSettings":     {wholeSettings},
	"ClaudeCodeRbacGroupSettings":   {wholeSettings},
	"FederationRuleWorkspace":       {paged},
	"GoogleProjectDataControls":     {regions},
	"PluginInstallationSetting":     {installationTarget},
	"RbacGroupMember":               {paged},
	"TelemetryDestinationWorkspace": {paged},
	"UserProfile":                   {metadata},
	"UserProfileGoogleDataControls": {regions},
	"WorkspaceRateLimit":            {rateLimits},
}

// paged: the resource is found in a list, on whichever page it is.
func paged(_ context.Context, api *rest.Client, _ *descriptor.Kind, _ map[string]string, _ map[string]any) error {
	exchange{}.with(api)
	return nil
}

// orderVersion: a new order of the groups is taken only with the version of
// the order it replaces.
func orderVersion(_ context.Context, api *rest.Client, _ *descriptor.Kind, _ map[string]string, _ map[string]any) error {
	exchange{update: func(body, seen map[string]any) error {
		if version, ok := seen["rbac_group_order_version"]; ok && body["rbac_group_order"] != nil {
			body["rbac_group_order_version"] = version
		}
		return nil
	}}.with(api)
	return nil
}

// wholeSettings: a write replaces the settings document, so what the stored
// one has beyond the spec's is a difference.
func wholeSettings(_ context.Context, api *rest.Client, _ *descriptor.Kind, _ map[string]string, spec map[string]any) error {
	exchange{answer: func(got map[string]any) error {
		if hasMore(got["settings"], spec["settings"]) {
			got["settings"] = nil
		}
		return nil
	}}.with(api)
	return nil
}

// hasMore reports whether got has a field, at any depth, that want lacks.
func hasMore(got, want any) bool {
	switch g := got.(type) {
	case map[string]any:
		w, ok := want.(map[string]any)
		if !ok {
			return false // another value altogether: drift finds it
		}
		for name, v := range g {
			if inner, ok := w[name]; !ok || hasMore(v, inner) {
				return true
			}
		}
	case []any:
		w, _ := want.([]any)
		for i := range min(len(g), len(w)) {
			if hasMore(g[i], w[i]) {
				return true
			}
		}
	}
	return false
}

// regions: an update keeps the regions it leaves out, and removes one that is
// null. The spec's regions are all of them.
func regions(_ context.Context, api *rest.Client, _ *descriptor.Kind, _ map[string]string, spec map[string]any) error {
	wholeMaps(api, spec, nil, []string{"cmek", "external_key_ids"}, []string{"storage", "buckets"})
	return nil
}

// metadata: an update keeps the keys it leaves out, and removes one whose
// value is empty. The spec's keys are all of them.
func metadata(_ context.Context, api *rest.Client, _ *descriptor.Kind, _ map[string]string, spec map[string]any) error {
	wholeMaps(api, spec, "", []string{"metadata"})
	return nil
}

// wholeMaps makes the maps at paths, where the spec sets them, all there is: a
// key only the API has is a difference, and an update sends removed for it.
func wholeMaps(api *rest.Client, spec map[string]any, removed any, paths ...[]string) {
	extra := func(want, got map[string]any, path []string) []string {
		w, ok := descriptor.Dig(want, strings.Join(path, "/")).(map[string]any)
		if !ok {
			return nil
		}
		g, _ := descriptor.Dig(got, strings.Join(path, "/")).(map[string]any)
		var keys []string
		for key := range g {
			if _, ok := w[key]; !ok {
				keys = append(keys, key)
			}
		}
		return keys
	}
	exchange{
		update: func(body, seen map[string]any) error {
			for _, path := range paths {
				for _, key := range extra(body, seen, path) {
					descriptor.Dig(body, strings.Join(path, "/")).(map[string]any)[key] = removed
				}
			}
			return nil
		},
		answer: func(got map[string]any) error {
			for _, path := range paths {
				if len(extra(spec, got, path)) == 0 {
					continue
				}
				holder := got
				for _, name := range path[:len(path)-1] {
					holder = holder[name].(map[string]any)
				}
				holder[path[len(path)-1]] = nil
			}
			return nil
		},
	}.with(api)
}

// installationTarget: a setting is addressed by its target, and the list
// gives that as an object. target_id is what the path names it by.
func installationTarget(_ context.Context, api *rest.Client, _ *descriptor.Kind, _ map[string]string, _ map[string]any) error {
	exchange{answer: func(got map[string]any) error {
		for _, e := range list(got["data"]) {
			setting, _ := e.(map[string]any)
			target, _ := setting["target"].(map[string]any)
			if target == nil {
				continue
			}
			if setting["target_id"] = target["type"]; target["type"] == "rbac_group" {
				setting["target_id"] = target["rbac_group_id"]
			}
		}
		return nil
	}}.with(api)
	return nil
}

// rateLimits: the list has the limits a workspace inherits beside its own, in
// the API's order, and an update keeps those it leaves out. The spec's limits
// are all of the workspace's own.
func rateLimits(_ context.Context, api *rest.Client, _ *descriptor.Kind, params map[string]string, spec map[string]any) error {
	// own is the workspace's own limits of the group, by type.
	own := func(entry map[string]any) map[any]any {
		out := map[any]any{}
		for _, e := range list(entry["limits"]) {
			limit, _ := e.(map[string]any)
			if source, _ := limit["source"].(map[string]any); source["type"] != "organization" {
				out[limit["type"]] = limit["value"]
			}
		}
		return out
	}
	entry := func(answer map[string]any) map[string]any {
		for _, e := range list(answer["data"]) {
			if got, _ := e.(map[string]any); got["rate_limit_id"] == params["rate_limit_id"] {
				return got
			}
		}
		return nil
	}
	exchange{
		update: func(body, seen map[string]any) error {
			limits := list(body["limits"])
			gone := own(entry(seen))
			for _, e := range limits {
				delete(gone, e.(map[string]any)["type"])
			}
			for kind := range gone {
				limits = append(limits, map[string]any{"type": kind, "value": nil})
			}
			body["limits"] = limits
			return nil
		},
		answer: func(got map[string]any) error {
			if _, page := got["data"]; page {
				got = entry(got)
			}
			if got == nil {
				return nil
			}
			has := own(got)
			limits := []any{}
			add := func(kind any) {
				if value, ok := has[kind]; ok {
					limits = append(limits, map[string]any{"type": kind, "value": value})
					delete(has, kind)
				}
			}
			for _, e := range list(spec["limits"]) {
				if limit, _ := e.(map[string]any); limit != nil {
					add(limit["type"])
				}
			}
			for kind := range has {
				add(kind)
			}
			got["limits"] = limits
			return nil
		},
	}.with(api)
	return nil
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}
