# anthropic-krm-extensions

Kubernetes kinds for the Claude Platform configuration that Anthropic's own
Terraform provider (`anthropics/anthropic`) manages, and for what its API has
beyond that: organization administration (workspaces and their members and
rate limits, users and invites, service accounts, RBAC groups, workload
identity federation, external keys and storage, compliance settings, spend
limits, webhooks, telemetry), Claude Code's managed settings, plugins, user
profiles, and Claude Managed Agents (agents, environments, deployments,
vaults and their credentials, memory stores, MCP tunnels). Anthropic
publishes no Kubernetes operator.

By the numbers: `anthropics/anthropic` 0.1.0 (in beta, first released
2026-12-03) has 33 resources. 28 of this repository's **45 kinds** stand in
for **30 of 33 (91%)** of them; the other 3 are in "Not covered" below. The
API itself has 53 resources that can be declared, and **44 have a kind**
(83%). [docs/coverage](docs/coverage/README.md) lists them all, and
[priority.csv](docs/coverage/priority.csv) says why each of the other 9 has
none.

**Readiness:** every kind is `fake`: proven against the fake API built from
`types.yaml` (`TestEveryKindOnFake`, and the rehearsal cassettes in
`hack/fake/cassettes`), not yet against the real API. The live tests wait on
a test organization's Admin API key (`hack/live/live.yaml`).

## How it works

Anthropic publishes no OpenAPI spec of these APIs, so the kinds are derived
from the two things it does publish that are generated from one (a resource
the provider lacks, from the SDK alone):

- the Terraform provider
  ([anthropics/terraform-provider-anthropic](https://github.com/anthropics/terraform-provider-anthropic),
  Apache-2.0): each resource's model names its wire fields (required,
  optional, create-only, write-only, unions and their discriminators), its
  schema describes them, and its Create, Read, Update and Delete name the
  SDK calls they make;
- the Go SDK ([anthropics/anthropic-sdk-go](https://github.com/anthropics/anthropic-sdk-go),
  Apache-2.0): each call's method, path and `anthropic-beta` header, and its
  request's fields.

`hack/gen/anthropic/refresh.sh` reads both at the versions
`hack/gen/anthropic/pins.yaml` names, with `terraform providers schema
-json`, into `hack/gen/anthropic/provider.json` and `sdk.json`.
`hack/gen/anthropic/derive.py` turns those into one hand-written kind per
resource (`hack/gen/kinds/`, in
[krm-rest-runtime](https://github.com/highfivelabs/krm-rest-runtime)'s format), following `hack/gen/anthropic/kinds.yaml` for what the model alone
cannot say (the API group, a member's ID, a read from a list). The runtime's
generator then writes:

- `types.yaml`: per kind, its API calls, path parameters and Terraform equivalents
- `config/crds/`: one CRD per kind, its spec the API's request body
- `zz_generated.report.md`: the full list

One generic manager (`cmd/manager`) runs every kind on krm-rest-runtime's
reconciler: it creates the resource, reads it back every 10 minutes and puts
back anything changed outside Kubernetes, and deletes it with the object.
Spec fields keep the API's own names, so Anthropic's API reference applies
field for field; a union field takes the API's object form
(`{type: agent_toolset_20260401, ...}`), not the provider's one-block-per-arm
form. Path parameters are spec fields too.

The generator uses wire names, types, and flags from the provider.
Descriptions of KRM behavior live in `hack/gen/vendor.yaml`.
`NOTICE` gives the attribution.

Where the API archives rather than deletes (agents, deployments, tunnels and
their certificates, service accounts, workspaces, federation issuers and
rules), deleting the object archives the resource, as the provider's destroy
does. An archived resource counts as gone, as the provider drops it from
state: the object makes a new one.

Deletion protection works as the provider's `deletion_protection`, which is
on by default. Sixteen kinds whose deletion cannot be undone (Agent,
Environment, MemoryStore, Vault, Tunnel, ClaudeTagSlackChannel, RbacGroup,
ServiceAccount, Workspace, FederationIssuer, FederationRule, Skill,
BetaSkill, Plugin, OrganizationUser and UserProfile) delete or archive their resource only when the object carries
`krm.hfl.dev/deletion-policy: delete`. Without it, deleting the object
sends nothing and leaves it Ready False with reason `DeletionProtected`. `abandon` releases the
resource without deleting it.

## Skills

`Skill` and `BetaSkill` use the current Skills API, as the pinned SDK
does by default for both Terraform resources. Give either kind the full
directory in `spec.files`. Set each entry's
`name` to its path relative to the upload, such as
`example/references/style.txt`. Use a single top-level directory with
`SKILL.md` at its root. Use `content` for text and `contentBase64` for
binary data. Editing the files publishes a version under the same Skill ID.
Set `display_name` at creation. Anthropic's read API returns metadata, so
the controller cannot detect edits to file contents made outside Kubernetes.
See the [Skill example](examples/Skill/directory.yaml) and the
[BetaSkill example](examples/BetaSkill/directory.yaml).

## Moving from Terraform

`cmd/offramp` turns a Terraform state into manifests that take over its
resources without changing them; see
[docs/terraform-migration.md](docs/terraform-migration.md).

```sh
terraform show -json > state.json
go run ./cmd/offramp --namespace claude state.json > claude.yaml
```

## Install

```sh
kubectl kustomize config/default | KO_DOCKER_REPO=<registry> ko resolve -f - | kubectl apply --server-side -f -
```

Then, in each namespace that manages Claude Platform resources, a Secret
with `apiKey` and a Connection named `default`
(`config/samples/connection.yaml`). Organization resources take an Admin API
key (`sk-ant-admin...`); Managed Agents resources take a workspace's API key.
A namespace that manages both has two Connections, and objects name the
other with `spec.connectionRef.name`. Secret values (vault credentials'
tokens, telemetry headers, a deployment's authorization token) go in a
Kubernetes Secret, not the spec: `spec.secretRefs: {<field>: {name, key}}`
fills that body field.

To run only some API groups, install those groups' CRDs from `config/crds`
and pass `--groups` to the manager.

An agent with its environment:

```yaml
apiVersion: environment.anthropic.hfl.dev/v1alpha1
kind: Environment
metadata:
  name: sandbox
spec:
  name: sandbox
  config:
    type: cloud
    networking: {type: limited, allow_package_managers: true}
---
apiVersion: agent.anthropic.hfl.dev/v1alpha1
kind: Agent
metadata:
  name: assistant
spec:
  name: assistant
  model: {id: claude-opus-5-5}
  system: You are a concise, careful assistant.
  tools:
  - type: agent_toolset_20260401
    configs:
    - {type: web_search, enabled: false}
    - {type: web_fetch, enabled: false}
```

## Kinds

| Kind | Terraform equivalent | Shape | Read |
| --- | --- | --- | --- |
| `agent.anthropic.hfl.dev/v1alpha1` `Agent` | `anthropic_beta_agent` | crud | `GET /v1/agents/{id}` |
| `api.anthropic.hfl.dev/v1alpha1` `ApiKey` | none | settings | `GET /v1/organizations/api_keys/{api_key_id}` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeCodeDefaultSettings` | none | settings | `GET /v1/organizations/claude_code/managed_settings/rbac_group_default` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeCodeManagedSettings` | none | settings | `GET /v1/organizations/claude_code/managed_settings/configuration` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeCodeRbacGroupSettings` | none | upsert | `GET /v1/organizations/claude_code/managed_settings/rbac_groups/{rbac_group_id}` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeTagBundle` | none | settings | `GET /v1/organizations/claude_tag/bundles/{bundle_id}` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeTagBundleTarget` | `anthropic_beta_claude_tag_bundle_target` | crud | `GET /v1/organizations/claude_tag/bundles/{bundle_id}/targets/{id}` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeTagSlackChannel` | `anthropic_beta_claude_tag_slack_channel` | crud | `GET /v1/organizations/claude_tag/slack_channels/{id}` |
| `claude.anthropic.hfl.dev/v1alpha1` `ClaudeTagSlackWorkspace` | `anthropic_beta_claude_tag_slack_workspace` | settings | `GET /v1/organizations/claude_tag/slack_workspaces/{id}` |
| `compliance.anthropic.hfl.dev/v1alpha1` `ComplianceSettings` | `anthropic_compliance_settings` | settings | `GET /v1/organizations/compliance_settings` |
| `deployment.anthropic.hfl.dev/v1alpha1` `Deployment` | `anthropic_beta_deployment` | crud | `GET /v1/deployments/{id}` |
| `environment.anthropic.hfl.dev/v1alpha1` `Environment` | `anthropic_beta_environment` | crud | `GET /v1/environments/{id}` |
| `external.anthropic.hfl.dev/v1alpha1` `ExternalKey` | `anthropic_external_key` | crud | `GET /v1/organizations/external_keys/{id}` |
| `external.anthropic.hfl.dev/v1alpha1` `ExternalStorage` | none | crud | `GET /v1/organizations/external_storage/{id}` |
| `federation.anthropic.hfl.dev/v1alpha1` `FederationIssuer` | `anthropic_federation_issuer` | crud | `GET /v1/organizations/federation_issuers/{id}` |
| `federation.anthropic.hfl.dev/v1alpha1` `FederationRule` | `anthropic_federation_rule` | crud | `GET /v1/organizations/federation_rules/{id}` |
| `federation.anthropic.hfl.dev/v1alpha1` `FederationRuleWorkspace` | `anthropic_federation_rule_workspace` | crud | `GET /v1/organizations/federation_rules/{federation_rule_id}/workspaces` (found by `workspace_id`) |
| `file.anthropic.hfl.dev/v1alpha1` `File` | none | crud | `GET /v1/files/{id}` |
| `google.anthropic.hfl.dev/v1alpha1` `GoogleProjectDataControls` | none | settings | `GET /v1/organizations/providers/google/projects/{project_number}/data_controls` |
| `memory.anthropic.hfl.dev/v1alpha1` `Memory` | `anthropic_beta_memory` | crud | `GET /v1/memory_stores/{memory_store_id}/memories/{id}` |
| `memory.anthropic.hfl.dev/v1alpha1` `MemoryStore` | `anthropic_beta_memory_store` | crud | `GET /v1/memory_stores/{id}` |
| `organization.anthropic.hfl.dev/v1alpha1` `OrganizationInvite` | none | crud | `GET /v1/organizations/invites/{id}` |
| `organization.anthropic.hfl.dev/v1alpha1` `OrganizationUser` | none | upsert | `GET /v1/organizations/users/{user_id}` |
| `organization.anthropic.hfl.dev/v1alpha1` `OrganizationWebhook` | `anthropic_beta_organization_webhook` | crud | `GET /v1/organizations/webhooks/{id}` |
| `plugin.anthropic.hfl.dev/v1alpha1` `Plugin` | none | crud | `GET /v1/organizations/plugins/{id}` |
| `plugin.anthropic.hfl.dev/v1alpha1` `PluginInstallationSetting` | none | upsert | `GET /v1/organizations/plugins/{plugin_id}/installation_settings` (found by `target_id`) |
| `plugin.anthropic.hfl.dev/v1alpha1` `PluginMarketplace` | none | settings | `GET /v1/organizations/plugin_marketplaces/{marketplace_id}` |
| `rbac.anthropic.hfl.dev/v1alpha1` `RbacGroup` | `anthropic_rbac_group`, `anthropic_beta_rbac_group` | crud | `GET /v1/organizations/rbac_groups/{id}` |
| `rbac.anthropic.hfl.dev/v1alpha1` `RbacGroupMember` | `anthropic_rbac_group_member`, `anthropic_beta_rbac_group_member` | crud | `GET /v1/organizations/rbac_groups/{rbac_group_id}/members` (found by `user_id`) |
| `service.anthropic.hfl.dev/v1alpha1` `ServiceAccount` | `anthropic_service_account` | crud | `GET /v1/organizations/service_accounts/{id}` |
| `skill.anthropic.hfl.dev/v1alpha1` `BetaSkill` | `anthropic_beta_skill` | crud | `GET /v1/skills/{id}` |
| `skill.anthropic.hfl.dev/v1alpha1` `Skill` | `anthropic_skill` | crud | `GET /v1/skills/{id}` |
| `spend.anthropic.hfl.dev/v1alpha1` `SpendLimit` | `anthropic_beta_spend_limit` | crud | `GET /v1/organizations/spend_limits/{id}` |
| `telemetry.anthropic.hfl.dev/v1alpha1` `TelemetryDestination` | `anthropic_beta_telemetry_destination` | crud | `GET /v1/organizations/telemetry_destinations/{id}` |
| `telemetry.anthropic.hfl.dev/v1alpha1` `TelemetryDestinationWorkspace` | none | upsert | `GET /v1/organizations/telemetry_destinations/{destination_id}/workspaces` (found by `workspace_id`) |
| `tunnel.anthropic.hfl.dev/v1alpha1` `Tunnel` | `anthropic_beta_tunnel` | crud | `GET /v1/tunnels/{id}` |
| `tunnel.anthropic.hfl.dev/v1alpha1` `TunnelCertificate` | `anthropic_beta_tunnel_certificate` | crud | `GET /v1/tunnels/{tunnel_id}/certificates/{id}` |
| `user.anthropic.hfl.dev/v1alpha1` `UserProfile` | none | crud | `GET /v1/user_profiles/{id}` |
| `user.anthropic.hfl.dev/v1alpha1` `UserProfileGoogleDataControls` | none | settings | `GET /v1/user_profiles/{user_profile_id}/providers/google/data_controls` |
| `vault.anthropic.hfl.dev/v1alpha1` `Vault` | `anthropic_beta_vault` | crud | `GET /v1/vaults/{id}` |
| `vault.anthropic.hfl.dev/v1alpha1` `VaultCredential` | `anthropic_beta_vault_credential` | crud | `GET /v1/vaults/{vault_id}/credentials/{id}` |
| `workspace.anthropic.hfl.dev/v1alpha1` `Workspace` | `anthropic_workspace` | crud | `GET /v1/organizations/workspaces/{id}` |
| `workspace.anthropic.hfl.dev/v1alpha1` `WorkspaceMember` | `anthropic_workspace_member` | crud | `GET /v1/organizations/workspaces/{workspace_id}/members/{id}` |
| `workspace.anthropic.hfl.dev/v1alpha1` `WorkspaceRateLimit` | none | settings | `GET /v1/organizations/workspaces/{workspace_id}/rate_limits` (found by `rate_limit_id`) |
| `workspace.anthropic.hfl.dev/v1alpha1` `WorkspaceServiceAccount` | `anthropic_workspace_service_account` | crud | `GET /v1/organizations/workspaces/{workspace_id}/service_accounts/{id}` |

**Notes.** API groups are named for the resource's area, past the release
stage in the Terraform type's name (`anthropic_beta_agent` is
`agent.anthropic.hfl.dev`), so a kind keeps its group when Anthropic takes
the resource out of beta. `RbacGroup` and `RbacGroupMember` stand in for the
generally available types and their `beta` twins, which make the same calls.
A member (`WorkspaceMember`, `RbacGroupMember`, `WorkspaceServiceAccount`,
`FederationRuleWorkspace`) is named by the user's, service account's or
workspace's ID, so its spec names it and the object's ID is that ID. The
API changes a `SpendLimit` by sending its create again (an upsert keyed on
scope and period); this repository does not yet, so a changed limit shows
as drift to fix by re-creating the object. Kinds the API cannot change
(`Tunnel`, `TunnelCertificate`, `ClaudeTagBundleTarget`, the members without
a role) report a changed spec as drift the same way.

What to know of the kinds beyond Terraform:

- `ClaudeCodeRbacGroupSettings` and `ClaudeCodeDefaultSettings` hold the whole
  settings document. A field added elsewhere is removed at the next sync.
  They take effect once `ClaudeCodeManagedSettings` sets the mode to
  `rbac_groups`. Set the default settings first: a member in none of the
  groups gets nothing without them.
- A kind that is only settings (`ClaudeCodeManagedSettings`,
  `ClaudeCodeDefaultSettings`, `ClaudeTagBundle`, `PluginMarketplace`,
  `ApiKey`, `WorkspaceRateLimit`, `GoogleProjectDataControls`,
  `UserProfileGoogleDataControls`) leaves them as they are when the object is
  deleted. To clear a workspace's own rate limits, set `limits: []` first.
- `ApiKey` changes the name and status of a key made in the Claude Console.
  The API makes no keys. Setting `status: archived` is for good.
- `OrganizationUser` sets the role of someone who is already a member, and
  `OrganizationInvite` invites someone. The API deletes only an invite that is
  still pending: to let go of an accepted one, annotate the object with
  `krm.hfl.dev/deletion-policy: abandon` before deleting it.
- A `Plugin` holds its files in the object, and a `File` its content, so
  either is at most about 1 MiB. The manager keeps every object in memory:
  with many large ones, raise its memory limit.
- `ExternalStorage` registers a bucket. Once the bucket is set up, activate the
  storage with the API's `activate` call, which this repository does not make.
- `GoogleProjectDataControls` takes the API key of a user or service account
  that may change these controls: the API refuses an Admin API key. When a
  region's key is replaced or removed, keep the old one usable until the time
  that `status.atProvider` gives for it.
- With `krm.hfl.dev/reconcile-policy: observe`, a kind that is found in a list is
  looked for on the list's first page only, and a `PluginInstallationSetting`
  is not found.

## Not covered

<!-- BEGIN generated: not covered (krmgen.py, from vendor.yaml hardBlocks and draftNotes) -->
3 of the 33 Terraform gap types have no kind: 3 are not built (`hardBlocks` in `hack/gen/vendor.yaml`).

| Terraform | Status | Why |
| --- | --- | --- |
| `anthropic_beta_bedrock_agent` | not built | Claude Managed Agents on Amazon Bedrock: the provider sends these calls through the SDK's Bedrock client, to Amazon Bedrock's endpoint and signed with AWS SigV4, which this manager's client (an Anthropic API key) does not do. |
| `anthropic_beta_bedrock_memory` | not built | On Amazon Bedrock, as anthropic_beta_bedrock_agent. |
| `anthropic_beta_bedrock_memory_store` | not built | On Amazon Bedrock, as anthropic_beta_bedrock_agent. |
<!-- END generated: not covered -->

## For agents (MCP)

`cmd/mcp` serves this repository's kinds over the Model Context Protocol
(stdio), from `types.yaml`, `config/crds` and the live tests' records.
`.mcp.json` registers it, so an agent session opened in this repository has
it without setup. Elsewhere, run it from the repository root:

```sh
go run ./cmd/mcp
```

Its tools: `list_kinds`, `find_kinds_for_terraform`, `describe_kind` (every
field, the REST calls, the live record), `example` (the live-tested spec
where there is one), `validate_manifest` (the CRD schema, as the API server
checks it) and `plan_on_fake` (the controller run against the fake API, with
every REST call it makes). Nothing it does reaches the real API.
krm-rest-runtime's README ("For agents") has the details.

## Regenerate

```sh
hack/gen/generate.sh             # needs python3 + pyyaml, and krm-rest-runtime beside this repo
go test ./...
```

To move to a new provider release: change `hack/gen/anthropic/pins.yaml`
(the provider's version and commit, and the SDK version its `go.mod`
requires), run `hack/gen/anthropic/refresh.sh` (needs git, go and
terraform), then `hack/gen/generate.sh`, and commit what changes.
