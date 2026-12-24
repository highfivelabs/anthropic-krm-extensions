#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# Rewrite provider.json and sdk.json from the provider and SDK that pins.yaml names:
# the provider's source at its commit, the SDK module at its version, and
# the provider's schema from `terraform providers schema -json` (terraform
# checks the provider's signature on init). Needs git, go and terraform.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
pin() { python3 -c "import yaml,sys; d=yaml.safe_load(open('$here/pins.yaml')); print(d['$1']['$2'])"; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git -C "$work" init -q provider
git -C "$work/provider" fetch -q --depth 1 "$(pin provider repo)" "$(pin provider commit)"
git -C "$work/provider" checkout -q FETCH_HEAD

grep -q "$(pin sdk module) $(pin sdk version)$" "$work/provider/go.mod" ||
  { echo "pins.yaml: the provider's go.mod does not require $(pin sdk module) $(pin sdk version)" >&2; exit 1; }
(cd "$work/provider" && go mod download "$(pin sdk module)@$(pin sdk version)")
sdk=$(cd "$work/provider" && go list -m -f '{{.Dir}}' "$(pin sdk module)")

mkdir "$work/tf"
cat >"$work/tf/main.tf" <<EOF
terraform {
  required_providers {
    anthropic = { source = "$(pin provider source)", version = "$(pin provider version)" }
  }
}
EOF
(cd "$work/tf" && terraform init -input=false -no-color >/dev/null && terraform providers schema -json >"$work/schema.json")

python3 "$here/derive.py" refresh "$work/provider" "$sdk" "$work/schema.json"
python3 "$here/sdk.py" "$sdk"
echo "wrote $here/provider.json and $here/sdk.json"
