#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
# The vendor's spec, for the facts-only check (hack/ci.sh): Anthropic
# publishes no OpenAPI spec, and the kinds' descriptions come from its
# Terraform provider's schema (Apache-2.0), kept in
# hack/gen/anthropic/provider.json.
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p specs
cp anthropic/provider.json specs/anthropic-provider.json
