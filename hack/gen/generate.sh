#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
# Regenerate hack/gen/kinds, types.yaml, config/crds and
# zz_generated.report.md from hack/gen/anthropic/{provider,sdk}.json. Use the
# generator from the same runtime module that reads the descriptors.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd) root=$(cd "$here/../.." && pwd)
"$here/fetch-specs.sh"
python3 "$here/anthropic/derive.py" "$root"
cd "$root"
module=github.com/highfivelabs/krm-rest-runtime
go mod download "$module"
runtime=$(go list -mod=readonly -m -f '{{.Dir}}' "$module")
# Counting the API's resources from the SDK, and kinds the Terraform provider
# does not have, are a patch on a copy of the pinned generator until it does
# both itself (HFL-1640).
generator=$(mktemp -d)
trap 'rm -rf "$generator"' EXIT
cp "$runtime"/gen/*.py "$generator/"
chmod u+w "$generator"/*.py
patch -s -f -F 0 -d "$generator" -p1 < "$here/generator.patch" ||
  { echo "generator.patch does not apply to $runtime: go.mod and hfl-ci.yml name the runtime it is for" >&2; exit 1; }
python3 "$generator/krmgen.py" "$here/vendor.yaml" "$root"
python3 "$runtime/gen/examples.py" "$root"
python3 "$here/rbac.py" "$root"
