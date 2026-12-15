// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package extensions

import (
	"encoding/json"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/kindtest"
)

// Every kind's live steps against the runtime's fake API: the kinds in
// hack/live/live.yaml with their live specs, the rest with their samples,
// replayed from hack/fake/cassettes (KRM_FAKE_RECORD=1 records them again).
// A full request and response example of every kind; nothing about the real
// API. How it works: krm-rest-runtime docs/live.md "Rehearsal".
func TestEveryKindRehearsal(t *testing.T) {
	cfg, err := kindtest.ParseLiveConfig(liveYAML)
	if err != nil {
		t.Fatal(err)
	}
	f, err := descriptor.Parse(Types)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, scenario := range cfg.Kinds {
		listed[scenario.Kind] = true
	}
	// Keep the other rehearsals in their existing order. The Skill changes
	// are fake-only and publish a new version with the complete directory.
	for _, k := range f.Kinds {
		if !listed[k.Kind] && k.Kind != "Skill" && k.Kind != "BetaSkill" {
			cfg.Kinds = append(cfg.Kinds, kindtest.LiveKind{Kind: k.Kind, Group: k.Group})
		}
	}
	for _, k := range f.Kinds {
		if k.Kind != "Skill" && k.Kind != "BetaSkill" {
			continue
		}
		sample, ok := k.Sample["files"].([]any)
		if !ok || len(sample) < 2 {
			t.Fatalf("%s rehearsal needs a Skill document and a reference file", k.Kind)
		}
		files := append([]any(nil), sample...)
		files[1] = map[string]any{
			"name": "example/references/style.txt", "content": "Keep the answer to one sentence.",
		}
		cfg.Kinds = append(cfg.Kinds, kindtest.LiveKind{
			Kind: k.Kind, Group: k.Group, Change: map[string]any{"files": files},
		})
	}
	scenarios, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	kindtest.Rehearse(t, Types, Vendor, nil, scenarios)
}
