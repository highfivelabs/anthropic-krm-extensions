#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
# Regenerate hack/gen/kinds, types.yaml, config/crds and
# zz_generated.report.md from hack/gen/anthropic/provider.json. Use the
# generator from the same runtime module that reads the descriptors.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd) root=$(cd "$here/../.." && pwd)
"$here/fetch-specs.sh"
python3 "$here/anthropic/derive.py" "$root"
cd "$root"
module=github.com/highfivelabs/krm-rest-runtime
go mod download "$module"
runtime=$(go list -mod=readonly -m -f '{{.Dir}}' "$module")
python3 "$runtime/gen/krmgen.py" "$here/vendor.yaml" "$root"
python3 "$runtime/gen/examples.py" "$root"
python3 "$here/rbac.py" "$root"
