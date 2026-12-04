// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// offramp turns a Terraform state's anthropics/anthropic resources into
// manifests of this repository's kinds that take them over without
// changing them: each object names its resource by ID
// (krm.hfl.dev/adopt-id) and only observes it
// (krm.hfl.dev/reconcile-policy: observe) until you switch it to manage.
//
//	terraform show -json > state.json
//	offramp [flags] state.json > anthropic.yaml
//
// A raw state file (terraform.tfstate, format version 4) works too; "-"
// reads stdin. The manifests go to stdout and the report (what was left
// out, the Secrets to create) to stderr. See docs/terraform-migration.md.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

func main() {
	var opts options
	flag.StringVar(&opts.Namespace, "namespace", "", "the namespace to put the objects in (default: none, so kubectl's)")
	flag.StringVar(&opts.Connection, "connection", "", `the Connection the objects use (default: "default")`)
	flag.BoolVar(&opts.Manage, "manage", false, "write reconcile-policy: manage rather than observe")
	flag.BoolVar(&opts.Refs, "refs", false, "name other converted objects by fieldRefs rather than by ID")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: offramp [flags] <terraform show -json output | terraform.tfstate | ->")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(flag.Arg(0), opts, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "offramp:", err)
		os.Exit(1)
	}
}

func run(path string, opts options, stdin io.Reader, stdout, stderr io.Writer) error {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(stdin)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	m, err := loadMap()
	if err != nil {
		return err
	}
	rs, err := readState(b)
	if err != nil {
		return err
	}
	res := convert(m, rs, opts)
	out, err := render(res)
	if err != nil {
		return err
	}
	if _, err := stdout.Write(out); err != nil {
		return err
	}
	report(stderr, res, opts)
	return nil
}

// render writes the objects as YAML documents, each under a comment naming
// the Terraform address it stands for.
func render(res *result) ([]byte, error) {
	var buf bytes.Buffer
	for i, o := range res.Objects {
		if i > 0 {
			buf.WriteString("---\n")
		}
		y, err := yaml.Marshal(o.Doc)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&buf, "# terraform: %s\n", o.Address)
		buf.Write(y)
	}
	return buf.Bytes(), nil
}

func report(w io.Writer, res *result, opts options) {
	fmt.Fprintf(w, "offramp: %d objects", len(res.Objects))
	if opts.Manage {
		fmt.Fprintln(w, " (reconcile-policy: manage)")
	} else {
		fmt.Fprintln(w, " (reconcile-policy: observe; nothing is written until you switch to manage)")
	}
	for _, s := range res.Skipped {
		fmt.Fprintln(w, "  skipped", s)
	}
	secrets := map[string][]string{}
	for _, o := range res.Objects {
		for _, n := range o.Notes {
			fmt.Fprintf(w, "  %s %s: %s\n", o.Kind, o.Name, n)
		}
		for s, keys := range o.Secrets {
			secrets[s] = append(secrets[s], keys...)
		}
	}
	if len(secrets) == 0 {
		return
	}
	names := make([]string, 0, len(secrets))
	for s := range secrets {
		names = append(names, s)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "Write-only values are not in a Terraform state. Create these Secrets before switching to manage;")
	fmt.Fprintln(w, "each value is sent once when the object first writes:")
	for _, s := range names {
		keys := secrets[s]
		sort.Strings(keys)
		fmt.Fprintf(w, "  %s: %s\n", s, strings.Join(keys, ", "))
	}
}
