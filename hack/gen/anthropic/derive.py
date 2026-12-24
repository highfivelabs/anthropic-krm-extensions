#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""The Anthropic kinds, derived from Anthropic's own Terraform provider.

Anthropic publishes no OpenAPI spec of its Admin and Managed Agents APIs.
What it does publish, under permissive licences, is generated from one: the
Go SDK (anthropics/anthropic-sdk-go, Apache-2.0), whose api.md and service files
name every call's method, path and anthropic-beta header, and the Terraform
provider (anthropics/terraform-provider-anthropic, Apache-2.0), whose
models name each resource's wire fields and say which calls make, read,
change and remove it. This script reads both, at the versions pins.yaml
names, in two steps:

  derive.py refresh PROVIDER_DIR SDK_DIR SCHEMA_JSON
      Writes provider.json beside this file: per Terraform resource type,
      its schema (`terraform providers schema -json`: types and the
      provider's descriptions), its model's structs (wire names and flags,
      unions and their discriminators) and the SDK calls its Create, Read,
      Update and Delete make. refresh.sh fetches the inputs and runs this;
      run it when pins.yaml moves, and commit provider.json.

  derive.py [ROOT]
      Writes hack/gen/kinds/<kind>.yaml, one hand-written kind
      (krm-rest-runtime gen/graphqlgen.py's format) per entry in kinds.yaml,
      from provider.json, or from sdk.json for a resource the provider does
      not have (sdk.py), and resources.json: every resource of the API, which
      docs/coverage counts. generate.sh runs it before the generator, so
      regenerating needs no network.

The provider is Apache-2.0 (NOTICE): its descriptions are used, with the
lines that speak of Terraform's own workflow (plans, state, import) left
out. fetch-specs.sh puts provider.json under hack/gen/specs as the
vendor's spec the descriptions are checked against.
"""
import glob
import json
import os
import re
import sys

import yaml

sys.dont_write_bytecode = True  # sdk.py is source beside this file
import sdk  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
PREFIX = "anthropic_"

# ------------------------------------------------------------------ refresh

FIELD_RE = re.compile(r'^\s*(\w+)\s+(\S+(?:\[[^\]]+\])?)\s+`([^`]*)`', re.M)
STRUCT_RE = re.compile(r'^type (\w+) struct \{\n(.*?)^\}', re.M | re.S)
TAG_RE = re.compile(r'(\w+):"([^"]*)"')


def parse_models(src):
    """The structs of a provider package's model.go: fields with their Go
    type and tags, and for a union (a struct with UnmarshalJSON routing the
    wire object by a discriminator) the discriminator key and each arm's
    value."""
    structs = {}
    for m in STRUCT_RE.finditer(src):
        fields = []
        for f in FIELD_RE.finditer(m.group(2)):
            tags = dict(TAG_RE.findall(f.group(3)))
            if "tfsdk" not in tags:
                continue
            e = {"go": f.group(1), "type": f.group(2), "tfsdk": tags["tfsdk"]}
            for k in ("json", "path", "header", "query"):
                if k in tags:
                    name, *flags = tags[k].split(",")
                    e.update(where=k, name=name, flags=flags)
                    break
            if tags.get("format"):
                e["format"] = tags["format"]
            fields.append(e)
        structs[m.group(1)] = {"fields": fields}
    for m in re.finditer(r'^func \(u \*(\w+)\) UnmarshalJSON\(raw \[\]byte\) error \{\n(.*?)^\}', src, re.M | re.S):
        body = m.group(2)
        key = re.search(r'gjson\.GetBytes\(raw, "([^"]+)"\)', body)
        if not key or m.group(1) not in structs:
            continue
        arms = {}
        for c in re.finditer(r'case "([^"]*)":\n(.*?)(?=\n\tcase |\n\tdefault:)', body, re.S):
            target = re.search(r'apijson\.Unmarshal\(raw, u\.(\w+)\)', c.group(2))
            if target:
                arms[target.group(1)] = c.group(1)
        structs[m.group(1)]["union"] = {"key": key.group(1), "arms": arms}
    return structs


def sdk_calls(sdk_dir):
    """(chain, method name) -> {method, path, beta} from the SDK's api.md
    and its service files."""
    api = open(os.path.join(sdk_dir, "api.md")).read()
    out = {}
    for m in re.finditer(r'<code title="([a-z]+) ([^"]+)">client\.([A-Za-z.]+)<a [^>]*>(\w+)', api):
        out[m.group(3) + m.group(4)] = {"method": m.group(1).upper(), "path": m.group(2)}
    # The anthropic-beta header each service method sends, by its span
    # name's path and method: requestconfig.WithSpan("...", "/v1/...").
    betas = {}
    for fn in glob.glob(os.path.join(sdk_dir, "*.go")):
        if fn.endswith("_test.go"):
            continue
        src = open(fn).read()
        for m in re.finditer(r'^func \(r \*(\w+)\) (\w+)\(ctx context\.Context.*?\n(.*?)^\}', src, re.M | re.S):
            body = m.group(3)
            method = re.search(r'http\.Method(\w+)', body)
            if not method:
                continue
            beta = re.search(r'option\.WithHeader\("anthropic-beta", "([^"]+)"\)', body)
            betas[(m.group(1), m.group(2))] = beta.group(1) if beta else None
    return out, betas


def receiver(chain):
    """client.Beta.Vaults.Credentials -> BetaVaultCredentialService, as the
    SDK names its service types (singular parts, acronyms kept)."""
    parts = chain.split(".")
    sing = []
    for p in parts:
        if p.endswith("ies"):
            p = p[:-3] + "y"
        elif p.endswith("ses") and not p.endswith("sses"):
            p = p[:-2]
        elif p.endswith("s") and not p.endswith("ss"):
            p = p[:-1]
        sing.append(p)
    return "".join(sing) + "Service"


def refresh(provider, sdk_dir, schema_json):
    schema = json.load(open(schema_json))
    rs = next(iter(schema["provider_schemas"].values()))["resource_schemas"]
    calls, betas = sdk_calls(sdk_dir)
    out = {}
    for t in sorted(rs):
        d = os.path.join(provider, "internal", "services", t[len(PREFIX):])
        src = open(os.path.join(d, "resource.go")).read()
        model_src = open(os.path.join(d, "model.go")).read()
        root = re.search(r'^func \(m (\w+)\) MarshalJSON\(\) \(data \[\]byte, err error\) \{', model_src, re.M)
        ops = {}
        for fm in re.finditer(r'^func \(r \*\w+\) (Create|Read|Update|Delete)\(', src, re.M):
            body = src[fm.end():]
            body = body[:re.search(r'^func ', body, re.M).start() if re.search(r'^func ', body, re.M) else len(body)]
            seen = []
            for c in re.findall(r'r\.client\.([A-Za-z.]+)\(', body):
                if c in seen:
                    continue
                seen.append(c)
            got = []
            for c in seen:
                chain, name = c.rsplit(".", 1)
                if c not in calls:
                    sys.exit(f"{t}: {c} is not in the SDK's api.md")
                e = dict(calls[c], call=c)
                rcv = receiver(chain)
                if (rcv, name) not in betas:
                    sys.exit(f"{t}: no {rcv}.{name} in the SDK")
                if betas[(rcv, name)]:
                    e["beta"] = betas[(rcv, name)]
                got.append(e)
            ops[fm.group(1)] = got
        out[t] = {"schema": rs[t]["block"], "root": root.group(1) if root else None,
                  "models": parse_models(model_src), "calls": ops}
        # Deletion protection (deletionprotection.Kind: on unless
        # deletion_protection = false): what deleting loses, as the provider
        # says it.
        prot = re.search(r'^var protection = deletionprotection\.Kind\{(.*?)^\}', src, re.M | re.S)
        if prot:
            loss = re.search(r'\bLoss:\s*((?:"(?:[^"\\]|\\.)*"\s*\+?\s*)+),', prot.group(1))
            verb = re.search(r'\bVerb:\s*"(\w+)"', prot.group(1))
            if not loss or not verb:
                sys.exit(f"{t}: a deletionprotection.Kind with no Verb or Loss")
            out[t]["protection"] = {"verb": verb.group(1),
                                    "loss": "".join(json.loads(s) for s in re.findall(r'"(?:[^"\\]|\\.)*"', loss.group(1)))}
        # A read that drops the resource from state when a field is set
        # (archived_at): the model's Go field.
        rd = re.search(r'^func \(r \*\w+\) Read\((.*?)^\}', src, re.M | re.S)
        gone = re.search(r'if !data\.(\w+)\.IsNull\(\) && !data\.\1\.IsUnknown\(\) \{[^}]*RemoveResource', rd.group(1)) if rd else None
        if gone:
            out[t]["goneIf"] = gone.group(1)
    pins = yaml.safe_load(open(os.path.join(HERE, "pins.yaml")))
    with open(os.path.join(HERE, "provider.json"), "w") as f:
        json.dump({"_source": {"provider": pins["provider"], "sdk": pins["sdk"],
                               "licence": "Apache-2.0 (terraform-provider-anthropic), Apache-2.0 (anthropic-sdk-go v2)"},
                   "resources": out}, f, indent=1, sort_keys=True)
        f.write("\n")


# ------------------------------------------------------------------- derive

# Lines of the provider's descriptions about Terraform's own workflow.
TF_LINE = re.compile(r"\b(plan|plans|Terraform|terraform|state file|import(ed)?|destroy|destroys|re-creates|apply|deletion_protection|_wo_version|write-only attribute)\b")
INNER = re.compile(r"\[([^\]]+)\]$")


def clean(desc):
    if not desc:
        return None
    lines = [ln for ln in desc.split("\n") if not TF_LINE.search(ln)]
    s = "\n".join(lines).strip()
    return s or None


def inner(t):
    m = INNER.search(t)
    return m.group(1) if m else None


def scalar(go, fmt=None):
    base = go.lstrip("*")
    if base in ("types.String", "customfield.CaseInsensitiveString", "customfield.DomainString", "customfield.URLString",
                "customfield.TrimmedString", "string"):
        return {"type": "string"}
    if base == "timetypes.RFC3339":
        return {"type": "string", "format": "date-time"}
    if base == "types.Int64":
        return {"type": "integer"}
    if base in ("types.Float64", "types.Number"):
        return {"type": "number"}
    if base == "types.Bool":
        return {"type": "boolean"}
    if base == "jsontypes.Normalized":
        return {"x-kubernetes-preserve-unknown-fields": True}
    return None


class Deriver:
    def __init__(self, res):
        self.models = res["models"]

    def attr_desc(self, tf):
        return clean((tf or {}).get("description"))

    def tf_children(self, tf):
        nt = (tf or {}).get("nested_type") or {}
        return nt.get("attributes") or {}

    def field_schema(self, f, tf):
        """A wire field's OpenAPI schema, from its Go type (and its
        Terraform attribute's description and nested attributes)."""
        t = f["type"]
        flags = f.get("flags") or []
        s = scalar(t)
        if s is None:
            base = t.lstrip("*")
            item = inner(base)
            if base.startswith("customfield.Map[") or base.startswith("map[string]"):
                vs = scalar(item) or self.struct_schema(item, self.tf_children(tf)) if item else {}
                s = {"type": "object", "additionalProperties": vs or {"type": "string"}}
            elif base.startswith("customfield.NestedObjectMap["):
                s = {"type": "object", "additionalProperties": self.struct_schema(item, self.tf_children(tf))}
            elif base.startswith(("customfield.List[", "customfield.Set[")):
                s = {"type": "array", "items": scalar(item) or {"type": "string"}}
            elif base.startswith(("customfield.NestedObjectList[", "customfield.NestedObjectSet[")):
                s = {"type": "array", "items": self.struct_schema(item, self.tf_children(tf))}
            elif base.startswith("customfield.NestedObject["):
                s = self.struct_schema(item, self.tf_children(tf))
            elif base.startswith("[]"):
                el = base.lstrip("[]*")
                s = {"type": "array", "items": scalar(el) or self.struct_schema(el, self.tf_children(tf))}
            elif base in self.models:
                s = self.struct_schema(base, self.tf_children(tf))
            else:
                sys.exit(f"no schema for Go type {t}")
        s = dict(s)
        for fl in flags:
            if fl.startswith("discriminator_only"):
                # A union whose arms carry nothing else: {"<key>": value}.
                key = fl.split("=", 1)[1] if "=" in fl else "type"
                s = {"type": "object", "properties": {key: s}, "required": [key]}
            if fl.startswith("bare_constant="):
                # The API takes a list or one string constant (all of it).
                s = {"x-kubernetes-preserve-unknown-fields": True}
        if f.get("format") == "date-time" and s.get("type") == "string":
            s["format"] = "date-time"
        d = self.attr_desc(tf)
        if d:
            s["description"] = d
        return s

    def struct_schema(self, name, tf_attrs):
        st = self.models.get(name)
        if st is None:
            sys.exit(f"no struct {name}")
        if st.get("union"):
            return self.union_schema(st, tf_attrs)
        props, req = {}, []
        for f in st["fields"]:
            if f.get("where") != "json" or f["name"] in ("", "-"):
                continue
            tf = tf_attrs.get(f["tfsdk"])
            flags = f.get("flags") or []
            if "computed" in flags and "computed_optional" not in flags and "optional" not in flags and "required" not in flags:
                continue  # answered, never sent
            props[f["name"]] = self.field_schema(f, tf)
            if "required" in flags:
                req.append(f["name"])
        out = {"type": "object", "properties": props}
        if req:
            out["required"] = req
        if not props:
            # No fields of its own (a union arm that is only its
            # discriminator, {type: self}): free-form on its own.
            out = {"type": "object", "x-kubernetes-preserve-unknown-fields": True, "_empty": True}
        return out

    def union_schema(self, st, tf_attrs):
        """The wire object of a union: the discriminator and the fields of
        every arm, merged (a field two arms type differently makes the
        object free-form)."""
        u = st["union"]
        props = {u["key"]: {"type": "string", "enum": sorted(set(u["arms"].values()))}}
        free = False

        def shape(x):
            if isinstance(x, dict):
                return {k: shape(v) for k, v in x.items() if k != "description"}
            if isinstance(x, list):
                return [shape(v) for v in x]
            return x
        for f in st["fields"]:
            arm = u["arms"].get(f["go"])
            if arm is None:
                continue
            tf = tf_attrs.get(f["tfsdk"])
            sub = self.field_schema(f, tf)
            if sub.get("_empty"):
                continue  # only its discriminator
            for k, v in (sub.get("properties") or {}).items():
                if k == u["key"]:
                    continue
                if k in props and shape(props[k]) != shape(v):
                    free = True
                props.setdefault(k, v)
            if sub.get("x-kubernetes-preserve-unknown-fields"):
                free = True
        if free:
            return {"type": "object", "x-kubernetes-preserve-unknown-fields": True,
                    "description": "One of " + ", ".join(f"{u['key']}: {v}" for v in sorted(set(u["arms"].values()))) + "."}
        return {"type": "object", "properties": props, "required": [u["key"]]}


def camel(snake):
    p = snake.split("_")
    return p[0] + "".join(w[:1].upper() + w[1:] for w in p[1:])


def kebab(kind):
    return re.sub(r"(?<!^)([A-Z])", r"-\1", kind).lower()


def derive(root):
    data = json.load(open(os.path.join(HERE, "provider.json")))["resources"]
    cfg = yaml.safe_load(open(os.path.join(HERE, "kinds.yaml")))
    outdir = os.path.join(root, "hack", "gen", "kinds")
    os.makedirs(outdir, exist_ok=True)
    for old in glob.glob(os.path.join(outdir, "*.yaml")):
        os.remove(old)
    tfmap = {}
    api = json.load(open(os.path.join(HERE, "sdk.json")))
    with open(os.path.join(HERE, "resources.json"), "w") as fh:
        json.dump(sdk.resources(api["calls"]), fh, indent=1)
        fh.write("\n")
    for kind, kc in cfg["kinds"].items():
        if kc.get("sdk"):
            write_kind(outdir, kind, "sdk.json", kc["sdk"], from_sdk(kind, kc, api["named"]))
            continue
        tf = kc["terraform"]
        res = data[tf[0]]
        dv = Deriver(res)
        top = {f["tfsdk"]: f for f in res["models"][kc.get("model", res["root"])]["fields"]}
        tfattrs = res["schema"]["attributes"]
        calls = res["calls"]
        one = lambda op, pick=None: next((c for c in calls.get(op) or [] if (pick is None or c["call"].endswith(pick))), None)
        create, delete = one("Create"), one("Delete")
        read = one("Read")
        update = next((c for c in calls.get("Update") or [] if c["method"] != "GET"), None)
        if kc.get("noUpdate"):
            update = None
        shape = kc.get("shape", "crud")
        id_ph = kc.get("idPlaceholder")
        # Path placeholders: the item's own (crud: the ID) and its parents'.
        item_path = (delete if kc.get("read") else (read or update))["path"]
        names = re.findall(r"\{(\w+)\}", item_path)
        if shape == "crud" and not id_ph:
            id_ph = names[-1]
        params = {}
        for n in names:
            if shape == "crud" and n == id_ph:
                continue
            fld = kc.get("paramFields", {}).get(n, camel(n))
            p = {"type": "string"}
            d = dv.attr_desc(tfattrs.get(n) or tfattrs.get("id" if n == id_ph else n))
            if d:
                p["description"] = d
            if fld != n:
                p["placeholder"] = n
            params[fld] = p

        def path(p):
            return p.replace("{" + id_ph + "}", "{id}") if (shape == "crud" and id_ph) else p

        skill_upload = kc.get("skillUpload", False)

        def call(c, extra=None):
            e = {"method": c["method"], "path": path(c["path"])}
            if c.get("beta"):
                e["headers"] = {"anthropic-beta": c["beta"]}
            if skill_upload:
                e.setdefault("headers", {})["anthropic-version"] = "2026-10-21"
            e.update(extra or {})
            return e

        fields, required, write_only, create_only = {}, [], [], []
        placeholders = set(names)
        for tname, f in top.items():
            if f.get("where") != "json" or f["name"] in ("", "-", "id"):
                continue
            flags = f.get("flags") or []
            if "computed" in flags and not ({"optional", "required", "computed_optional"} & set(flags)):
                continue
            if f["name"] in placeholders and f["name"] != kc.get("idFrom"):
                continue
            fields[f["name"]] = dv.field_schema(f, tfattrs.get(tname))
            if "required" in flags:
                required.append(f["name"])
            if "write_only" in flags or "no_refresh" in flags:
                write_only.append(f["name"])
            else:
                # Inside it: a nested secret the API never returns
                # (a vault credential's auth.token), by its dotted path.
                write_only += nested_flagged(res["models"], f["type"], f["name"], {"write_only", "no_refresh"})
            if "create_only" in flags and update:
                create_only.append(f["name"])
            elif update:
                # Inside it: a field the update refuses (a vault
                # credential's auth.mcp_server_url), by its dotted path.
                create_only += nested_flagged(res["models"], f["type"], f["name"], {"create_only"})
        if skill_upload:
            fields["files"] = upload_files()
            required.append("files")
            write_only.append("files")
        for k in kc.get("writeOnly") or []:
            if k not in write_only:
                write_only.append(k)
        for k in kc.get("createOnly") or []:
            if k not in create_only:
                create_only.append(k)
        doc = {"terraform": tf, "kind": kind, "group": kc["group"], "shape": shape}
        if params:
            doc["params"] = params
        if skill_upload:
            doc["multipart"] = {"directories": {"files": "files[]"}}
        doc["fields"] = fields
        if required:
            doc["required"] = required
        if write_only:
            doc["writeOnly"] = sorted(write_only)
        if create_only:
            doc["createOnly"] = sorted(create_only)
        if shape == "crud":
            doc["id"] = kc.get("idFrom", "id")
        if kc.get("sample"):
            doc["sample"] = kc["sample"]
        if kc.get("serverFields"):
            doc["serverFields"] = kc["serverFields"]
        if kc.get("compare"):
            doc["compare"] = kc["compare"]
        if create and shape != "settings":
            doc["create"] = call(create)
        if kc.get("read"):
            doc["read"] = call(read, {"path": kc["read"]["path"], "find": kc["read"]["find"]})
        else:
            doc["read"] = call(read)
        if update:
            doc["update"] = call(update, {"readAfter": True} if skill_upload else None)
        if delete:
            doc["delete"] = call(delete)
            if delete["method"] == "POST" and kc.get("stays"):
                doc["stays"] = kc["stays"]
            if skill_upload:
                doc["protect"] = "Deleting the Skill also deletes all its published versions."
            elif res.get("protection"):
                # On by default in the provider; lifted per object with
                # krm.hfl.dev/deletion-policy: delete.
                doc["protect"] = res["protection"]["loss"]
        elif shape == "crud":
            doc["forget"] = kc["forget"]
        if res.get("goneIf") and shape == "crud":
            gf = next((f["name"] for f in top.values() if f.get("go") == res["goneIf"]), None)
            if not gf:
                sys.exit(f"{kind}: goneIf {res['goneIf']} is not a field of {res['root']}")
            doc["read"]["goneIf"] = [gf]
        write_kind(outdir, kind, f"provider.json ({', '.join(tf)})",
                   {op: c["call"] for op, c in (("create", create), ("read", read), ("update", update), ("delete", delete)) if c}, doc)
        for t in tf:
            tfmap[t] = offramp_entry(kind, kc, doc, data[t], id_ph, names)
    with open(os.path.join(root, "cmd", "offramp", "zz_generated.tfmap.json"), "w") as fh:
        json.dump({"_comment": "Generated by hack/gen/anthropic/derive.py from provider.json. DO NOT EDIT.",
                   "types": tfmap}, fh, indent=1, sort_keys=True)
        fh.write("\n")


def upload_file():
    """One file of a multipart upload."""
    return {"type": "object", "required": ["name"], "properties": {
        n: {"type": "string"} for n in ("name", "content", "contentBase64", "contentType")}}


def upload_files():
    """The files of a multipart upload, each at its path."""
    return {"type": "array", "items": upload_file()}


def write_kind(outdir, kind, source, calls, doc):
    with open(os.path.join(outdir, kebab(kind) + ".yaml"), "w") as fh:
        fh.write(f"# Generated by hack/gen/anthropic/derive.py from {source}. DO NOT EDIT.\n"
                 + "# Calls: " + "; ".join(f"{op} {c}" for op, c in calls.items()) + "\n")
        yaml.safe_dump(unmark(doc), fh, sort_keys=False, width=100, allow_unicode=True)


def from_sdk(kind, kc, named):
    """A kind whose calls and fields the SDK gives: the resource is not in the
    Terraform provider."""
    calls = {op: named[name] for op, name in kc["sdk"].items()}
    shape = kc.get("shape", "crud")
    item = calls["read" if shape == "crud" or "read" not in kc else "update"]["path"]
    names = re.findall(r"\{(\w+)\}", item)
    ident = names.pop() if shape == "crud" else None
    doc = {"kind": kind, "group": kc["group"], "shape": shape}
    params = {camel(n): dict({"type": "string"}, **({"placeholder": n} if camel(n) != n else {})) for n in names}
    if params:
        doc["params"] = params
    if kc.get("pluginUpload"):
        doc["multipart"] = {"directories": {"files": "files[]"}}
    elif kc.get("multipart"):
        doc["multipart"] = kc["multipart"]
    makes = calls.get("create") or calls["update"]
    drop = set(kc.get("dropFields") or ())
    fields = {n: s for n, s in makes.get("body", {}).get("properties", {}).items() if n not in drop}
    required = [n for n in makes.get("body", {}).get("required", ()) if n not in drop]
    if kc.get("pluginUpload"):
        fields["files"] = upload_files()
    for f in kc.get("multipart") or ():
        fields[f] = upload_file()
    doc["fields"] = fields
    if required:
        doc["required"] = required
    write_only = list(kc.get("writeOnly") or ()) + (["files"] if kc.get("pluginUpload") else []) + list(kc.get("multipart") or ())
    if write_only:
        doc["writeOnly"] = sorted(write_only)
    if "create" in calls and "update" in calls:
        fixed = sorted(set(fields) - set(calls["update"]["body"]["properties"]))
        if fixed:
            doc["createOnly"] = fixed
    if ident:
        doc["id"] = "id"
    for key in ("sample", "compare"):
        if kc.get(key):
            doc[key] = kc[key]
    for op, c in calls.items():
        e = {"method": c["method"], "path": c["path"].replace("{%s}" % ident, "{id}") if ident else c["path"]}
        if c.get("beta"):
            e["headers"] = {"anthropic-beta": c["beta"]}
        if op == "read":
            e.update(kc.get("read") or {})
        if op == "update" and kc.get("pluginUpload"):
            e["readAfter"] = True
        doc[op] = e
    if kc.get("protect"):
        doc["protect"] = kc["protect"]
    return doc


# ------------------------------------------------------------------ offramp

def nested_flagged(models, t, prefix, want, depth=0):
    """The dotted wire paths of the fields inside a field of Go type t that
    carry one of the flags in want (write_only, create_only), through objects
    and union arms (whose fields sit in the union's own object), not lists or
    maps, whose items have no dotted path."""
    base = t.lstrip("*")
    if base.startswith("customfield.NestedObject["):
        base = inner(base)
    st = models.get(base)
    if st is None or depth > 24:
        return []
    out = []
    u = st.get("union")
    for f in st["fields"]:
        if u and f["go"] in u["arms"]:
            out += nested_flagged(models, f["type"], prefix, want, depth + 1)
            continue
        if f.get("where") != "json" or f["name"] in ("", "-"):
            continue
        flags = f.get("flags") or []
        path = prefix + "." + f["name"]
        if want & set(flags):
            out.append(path)
        else:
            out += nested_flagged(models, f["type"], path, want, depth + 1)
    return sorted(set(out))

def offramp_entry(kind, kc, doc, res, id_ph, names):
    """How cmd/offramp turns a Terraform state's resource of this type into
    the kind's spec: each attribute's wire name and shape (a union's arm
    block becomes the discriminator, a list of one bare constant the
    constant), the path attributes' spec fields, and the attribute that is
    the ID."""
    models = res["models"]
    top = res["models"][kc.get("model", res["root"])]["fields"]
    tree = TFTree(models)
    fields = {}
    for f in top:
        if f.get("where") != "json" or f["name"] not in doc["fields"]:
            continue
        fields[f["tfsdk"]] = tree.entry(f)
    if kc.get("skillUpload"):
        # The provider stores an inline file as {path, content}. A local
        # source cannot be recovered from state alone.
        fields["file"] = {"json": "files", "node": {"t": "list", "of": {"t": "obj", "fields": {
            "path": {"json": "name", "node": {"t": "s"}},
            "content": {"json": "content", "node": {"t": "s"}},
        }}}}
    params = {}
    for f in top:
        if f.get("where") != "path" or (doc["shape"] == "crud" and f["name"] == id_ph):
            continue
        spec = next((k for k, p in (doc.get("params") or {}).items() if p.get("placeholder", k) == f["name"]), None)
        if spec is None:
            sys.exit(f"{kind}: path attribute {f['tfsdk']} names no param")
        params[f["tfsdk"]] = spec
    ident = None
    if doc["shape"] == "crud":
        want = kc.get("idFrom", "id")
        ident = next((f["tfsdk"] for f in top if f.get("name") == want), None) or "id"
    extra = {"directories": list(doc["multipart"]["directories"])} if kc.get("skillUpload") else {}
    return {"kind": kind, **extra, "apiVersion": doc["group"] + ".anthropic.hfl.dev/v1alpha1", "shape": doc["shape"],
            "protected": bool(doc.get("protect")), "id": ident, "params": params, "fields": fields,
            "unreadable": doc.get("writeOnly") or []}


class TFTree:
    def __init__(self, models):
        self.models = models

    def entry(self, f):
        e = {"json": f["name"], "node": self.node(f, 0)}
        if "write_only" in (f.get("flags") or []):
            e["writeOnly"] = True
        return e

    def node(self, f, depth):
        if depth > 24:
            sys.exit(f"offramp: {f['go']} nests too deep")
        flags = f.get("flags") or []
        for fl in flags:
            if fl.startswith("discriminator_only"):
                return {"t": "disc", "key": fl.split("=", 1)[1] if "=" in fl else "type"}
            if fl.startswith("bare_constant="):
                return {"t": "bare", "const": fl.split("=", 1)[1]}
        return self.type_node(f["type"], depth)

    def type_node(self, t, depth):
        base = t.lstrip("*")
        if base == "jsontypes.Normalized":
            return {"t": "json"}
        if scalar(base):
            return {"t": "s"}
        item = inner(base)
        if base.startswith(("customfield.Map[", "map[string]", "customfield.NestedObjectMap[")):
            return {"t": "map", "of": self.type_node(item, depth + 1)}
        if base.startswith(("customfield.List[", "customfield.Set[", "customfield.NestedObjectList[", "customfield.NestedObjectSet[")):
            return {"t": "list", "of": self.type_node(item, depth + 1)}
        if base.startswith("customfield.NestedObject["):
            return self.type_node(item, depth + 1)
        if base.startswith("[]"):
            return {"t": "list", "of": self.type_node(base[2:], depth + 1)}
        if base in self.models:
            return self.struct(base, depth + 1)
        sys.exit(f"offramp: no shape for Go type {t}")

    def struct(self, name, depth):
        st = self.models[name]
        u = st.get("union")
        if u:
            arms = {}
            for f in st["fields"]:
                if f["go"] in u["arms"]:
                    arms[f["tfsdk"]] = {"value": u["arms"][f["go"]], "node": self.node(f, depth)}
            return {"t": "union", "key": u["key"], "arms": arms}
        fields = {}
        for f in st["fields"]:
            if f.get("where") != "json" or f["name"] in ("", "-"):
                continue
            flags = f.get("flags") or []
            if "computed" in flags and not ({"optional", "required", "computed_optional"} & set(flags)):
                continue
            fields[f["tfsdk"]] = self.entry(dict(f, flags=flags))
        return {"t": "obj", "fields": fields}


def unmark(x):
    if isinstance(x, dict):
        return {k: unmark(v) for k, v in x.items() if k != "_empty"}
    if isinstance(x, list):
        return [unmark(v) for v in x]
    return x


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "refresh":
        refresh(*sys.argv[2:5])
    else:
        derive(sys.argv[1] if len(sys.argv) > 1 else os.path.abspath(os.path.join(HERE, "..", "..", "..")))
