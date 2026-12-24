#!/usr/bin/env python3
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""What Anthropic's Go SDK says of the API, for what its Terraform provider
does not cover: every resource the API has, which docs/coverage counts, and
the kinds of kinds.yaml that name SDK calls (sdk:) in place of a Terraform type.

  sdk.py SDK_DIR
      Writes sdk.json beside this file, from the SDK at the version pins.yaml
      names (Apache-2.0): every call of the API (api.md: method and path) and,
      for the calls kinds.yaml names, the request's fields: names, types,
      allowed values and which are required. No descriptions.
      refresh.sh runs it.

derive.py reads sdk.json (resources, schema), so regenerating needs no network.
"""
import glob
import json
import os
import re
import sys

import yaml

HERE = os.path.dirname(os.path.abspath(__file__))
FIELD = re.compile(r'^\t(\w+)\s+(\S+(?: \S+)*?)\s+`([^`]*)`', re.M)
TAG = re.compile(r'(\w+):"([^"]*)"')
SCALAR = {"string": "string", "bool": "boolean", "int64": "integer", "float64": "number"}


def norm(path):
    """A path without its placeholders' names."""
    return re.sub(r"\{[^}]*\}", "{}", path)


# --------------------------------------------------------------- the resources

def resources(calls):
    """Every resource among the API's calls, by the rule docs/coverage states:
    what a call makes and another reads, singly or in a list (crud), what is
    written in place and removed (upsert), and what is written in place and
    stays (settings). A write is a POST, PUT or PATCH to the resource's path."""
    ops = {}
    for c in calls:
        ops.setdefault(norm(c["path"]), {"path": c["path"]})[c["method"]] = True
    out = []
    for key, o in sorted(ops.items()):
        writes = any(m in o for m in ("POST", "PUT", "PATCH"))
        if key.endswith("/{}"):
            parent = ops.get(key[:-3], {})
            read = "GET" in o or "GET" in parent
            if "POST" in parent and read:
                shape = "crud"
            elif writes and read:
                shape = "upsert" if "DELETE" in o else "settings"
            else:
                continue
        elif writes and "GET" in o and key + "/{}" not in ops:
            shape = "upsert" if "DELETE" in o else "settings"
        else:
            continue
        out.append({"item": o["path"], "shape": shape})
    return out


# ------------------------------------------------------------------- the types

class Types:
    """The SDK's Go types, as JSON schemas."""

    def __init__(self, sdk):
        self.src = {}
        for fn in glob.glob(os.path.join(sdk, "*.go")):
            if not fn.endswith("_test.go"):
                for m in re.finditer(r"^type (\w+) (struct \{\n.*?^\}|[^\n]+)", open(fn).read(), re.M | re.S):
                    self.src[m.group(1)] = m.group(2)

    def fields(self, name):
        """A struct's fields that go in the JSON body: [(name, schema, required)]."""
        out, note = [], []
        for line in self.src[name].split("\n")[1:]:
            if line.strip().startswith("//"):
                note.append(line.strip()[2:].strip())
                continue
            m = FIELD.match(line)
            tags = dict(TAG.findall(m.group(3))) if m else {}
            wire = tags.get("json", "-").split(",")[0]
            if m and wire not in ("-", ""):
                schema = {"type": "string", "enum": [tags["default"]]} if "default" in tags else self.schema(m.group(2), name)
                if tags.get("format") == "date-time":
                    schema["format"] = "date-time"
                # "Any of "a", "b".": the values a field takes.
                any_of = re.search(r'Any of ((?:"[^"]+"(?:,\s*)?)+)\.', " ".join(note))
                if any_of and schema.get("type") == "string":
                    schema["enum"] = re.findall(r'"([^"]+)"', any_of.group(1))
                out.append((wire, schema, "required" in tags.get("api", "") or "default" in tags))
            note = []
        return out

    def schema(self, go, seen=""):
        go = go.lstrip("*")
        opt = re.fullmatch(r"param\.Opt\[(.+)\]", go)
        if opt:
            return self.schema(opt.group(1), seen)
        if go.startswith("[]"):
            return {"type": "array", "items": self.schema(go[2:], seen)}
        if go.startswith("map[string]"):
            value = go[len("map[string]"):]
            return {"type": "object", "additionalProperties": True if value == "any" else self.schema(value, seen)}
        if go in SCALAR:
            return {"type": SCALAR[go]}
        if go == "time.Time":
            return {"type": "string", "format": "date-time"}
        if go == "io.Reader":
            return {"type": "string", "format": "binary"}
        src = self.src.get(go)
        if src is None or go == seen:
            sys.exit(f"sdk.py: no schema for the Go type {go}")
        if not src.startswith("struct"):
            return self.schema(src.lstrip("= ").strip(), go)
        arms = re.findall(r"^\tOf\w+\s+(\*?\w+)\s+`json:\",omitzero,inline\"`", src, re.M)
        return self.union([self.object(a.lstrip("*")) for a in arms]) if arms else self.object(go)

    def object(self, name):
        fields = self.fields(name)
        out = {"type": "object", "properties": {n: s for n, s, _ in fields}}
        required = [n for n, _, r in fields if r]
        if required:
            out["required"] = required
        return out

    def union(self, arms):
        """An object of every variant's fields, told apart by its type; what
        only some of the variants require the API checks."""
        out = {"type": "object", "properties": {}, "required": [n for n in arms[0].get("required", ())
                                                                if all(n in a.get("required", ()) for a in arms)]}
        for a in arms:
            for n, s in a["properties"].items():
                had = out["properties"].setdefault(n, dict(s))
                if "enum" in had and s.get("enum"):
                    had["enum"] = had["enum"] + [v for v in s["enum"] if v not in had["enum"]]
        return out


# --------------------------------------------------------------------- sdk.json

def refresh(sdk):
    sys.dont_write_bytecode = True
    from derive import receiver, sdk_calls
    calls, betas = sdk_calls(sdk)
    services = "\n".join(open(f).read() for f in glob.glob(os.path.join(sdk, "*.go")) if not f.endswith("_test.go"))
    types = Types(sdk)
    named = {}
    for kind, kc in yaml.safe_load(open(os.path.join(HERE, "kinds.yaml")))["kinds"].items():
        for name in (kc.get("sdk") or {}).values():
            if name not in calls:
                sys.exit(f"{kind}: {name} is not in the SDK's api.md")
            chain, method = name.rsplit(".", 1)
            rcv = receiver(chain)
            sig = re.search(rf"^func \(r \*{rcv}\) {method}\(ctx context\.Context(.*?), opts ", services, re.M)
            if not sig or (rcv, method) not in betas:
                sys.exit(f"{kind}: no {rcv}.{method} in the SDK")
            e = dict(calls[name])
            if betas[(rcv, method)]:
                e["beta"] = betas[(rcv, method)]
            params = re.search(r" (\w+Params)$", sig.group(1))
            if e["method"] != "GET" and params:
                e["body"] = types.object(params.group(1))
            named[name] = e
    every = {(c["method"], c["path"]) for c in calls.values()}
    pins = yaml.safe_load(open(os.path.join(HERE, "pins.yaml")))
    with open(os.path.join(HERE, "sdk.json"), "w") as f:
        json.dump({"_source": {"sdk": pins["sdk"], "licence": "Apache-2.0 (anthropic-sdk-go v2)"},
                   "calls": [{"method": m, "path": p} for m, p in sorted(every, key=lambda c: (c[1], c[0]))],
                   "named": named}, f, indent=1, sort_keys=True)
        f.write("\n")


if __name__ == "__main__":
    refresh(sys.argv[1])
