// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package extensions

import (
	"net/http"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// Vendor is how the manager reaches the Claude API. Every call sends the
// API key in x-api-key and pins the API version, as Anthropic's SDKs do;
// beta resources add their anthropic-beta header per call (types.yaml).
// Organization resources (workspaces, members, service accounts, groups,
// federation) take an Admin API key; Managed Agents resources take a
// workspace's API key.
var Vendor = &rest.Vendor{
	Name:           "anthropic",
	DefaultBaseURL: "https://api.anthropic.com",
	// AllowedHosts: under the "public" endpoint policy (--endpoints),
	// only the Claude API's host.
	AllowedHosts:   []string{"api.anthropic.com"},
	CredentialKeys: []string{"apiKey"},
	Authorize:      func(r *http.Request, c map[string]string) { r.Header.Set("x-api-key", c["apiKey"]) },
	Headers:        map[string]string{"anthropic-version": "2023-06-01"},
}
