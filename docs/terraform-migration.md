# Moving from Terraform

`cmd/offramp` reads a Terraform state and writes one object per
`anthropics/anthropic` resource in it. Each object takes over the resource
that already exists rather than making a new one, and only reads it until
you choose to manage it. Applying the manifests writes nothing to Anthropic.

## Steps

1. **Convert the state.** In the Terraform root, run:

   ```sh
   terraform show -json > state.json
   go run github.com/highfivelabs/anthropic-krm-extensions/cmd/offramp@latest \
     --namespace claude state.json > claude.yaml
   ```

   A raw state file (`terraform.tfstate`, format version 4) works too, and
   `-` reads stdin. The manifests go to stdout. The report goes to stderr:
   resources with no kind, fields to set by hand, and Secrets to create.

   Flags:
   - `--namespace`: the namespace the objects go in.
   - `--connection`: the Connection they use. The default is `default`.
   - `--refs`: where an object's field holds the ID of another object in
     the same state (a member's `workspaceId`), name that object by
     `fieldRefs` instead of by ID. This keeps the dependencies that
     Terraform's references made.
   - `--manage`: write `reconcile-policy: manage` straight away. This is
     not recommended (see step 3).

2. **Apply and observe.** Install the CRDs and the manager (see the README),
   create the Connection and its Admin API key Secret, then apply
   `claude.yaml`. Each object carries:
   - `krm.hfl.dev/adopt-id`: the resource's ID from the state. The object
     reads that resource instead of creating one. A settings kind (its path
     is all spec fields) needs no ID.
   - `krm.hfl.dev/reconcile-policy: observe`: the object only reads. It is
     Ready when the spec is the resource. Otherwise `status.drift` lists
     each field the API holds differently, and `status.unverifiable` lists
     each field no read returns.

   Fix any drift in the manifest, not in the API. When every object is
   Ready, the manifests describe the organization exactly as Terraform
   left it.

3. **Hand over.** Remove the resources from Terraform without destroying
   them: `terraform state rm`, or a `removed` block with
   `destroy = false`. Then set `reconcile-policy: manage` (or delete the
   annotation) on each object. From then on the objects own the resources.

## What carries over, and what does not

- **Values.** Values are copied from the state into the API's own JSON. A
  union written one block per option in Terraform (`auth { static_bearer
  { ... } }`) becomes the API's object with its discriminator
  (`auth: {type: static_bearer, ...}`). A JSON-string attribute
  (`input_schema`) becomes the JSON value. The provider's own settings
  (`deletion_protection`, `*_wo_version`) are not spec fields.
- **Deletion protection.** It carries over. The thirteen protected kinds
  delete only with `krm.hfl.dev/deletion-policy: delete`, the provider's
  `deletion_protection = false`. Where the state has it set to false, the
  object gets that annotation. Otherwise it is protected, as it was in
  Terraform.
- **Archived resources.** These count as gone, as in the provider. If a
  state still lists an archived ID, its object fails with `NotFound` and
  nothing is created. Drop the `adopt-id` to make a new resource.
- **Write-only values.** These are secrets the provider never stores, such
  as a vault credential's token or a telemetry destination's headers. They
  are not in a state. A string field becomes a `secretRefs` entry naming
  `<object>-secrets` and the field's path as the key; the report lists them
  all. Create those Secrets before switching to manage. Anything else
  (a map, or a field inside a list) the report asks you to set by hand.
- **Fields no read returns.** These are write-only values, and fields the
  API takes but never answers (`ca_certificate_pem`, a telemetry
  destination's `workspaces.workspace_ids`). Observed, such an object is
  Ready False with reason `Unverifiable`, because Terraform's state has no
  `krm.hfl.dev/adopt-applied-hash` to vouch for them. The first managed
  reconcile writes them once, with the values the spec holds.
- **Skills.** Inline Terraform `file` blocks become `spec.files` entries.
  For a skill backed by a local file, the report skips the resource.
  Prepare its manifest with the complete directory as inline contents and
  the existing Skill ID in `krm.hfl.dev/adopt-id`.
- **No kind.** Bedrock agents, memories and memory stores have no kind.
  The report lists them as skipped.

## Proof

`cmd/offramp`'s tests check the following against the fake API, for every
kind:

- The resource is made as Terraform would make it, and its state is
  written as the provider holds it.
- The state is converted, and the object is applied to a second cluster.
- Adoption makes no write and finds no drift. Only fields no read returns
  may be unverifiable.

The same tests check that every Terraform type converts back to its kind's
sample. No live organization has run this yet. Every kind is tested
against the fake API only until a test organization's Admin API key
exists.
