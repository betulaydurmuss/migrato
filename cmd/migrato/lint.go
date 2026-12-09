package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/betulaydurmuss/migrato/internal/lint"
	"github.com/betulaydurmuss/migrato/internal/migration"
)

func init() {
	register(command{"lint", "find statements that lock, rewrite or break things in production", lintCmd})
}

func lintCmd(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("lint", stderr, "[file.sql ...]")
	c := addCommon(fs)
	strict := fs.Bool("strict", false, "fail on warnings too, not only errors")
	disable := fs.String("disable", "", "comma-separated rules to skip")
	format := fs.String("format", "text", "text, json or github (annotations for GitHub Actions)")
	rules := fs.Bool("rules", false, "list the rules and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *rules {
		for _, r := range lint.Rules {
			fmt.Fprintf(stdout, "%-28s %-8s %s\n", r.Name, r.Severity, r.Summary)
		}
		return nil
	}
	opt := lint.Options{Disabled: splitList(*disable)}
	for _, d := range opt.Disabled {
		if _, ok := lint.RuleByName(d); !ok {
			return fmt.Errorf("no rule named %q; see migrato lint -rules", d)
		}
	}
	var files []*migration.Migration
	var err error
	if fs.NArg() > 0 {
		files, err = readFiles(fs.Args())
	} else {
		files, err = c.files()
	}
	if err != nil {
		return err
	}
	findings := lint.CheckAll(files, opt)
	switch *format {
	case "json":
		if findings == nil {
			findings = []lint.Finding{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(findings); err != nil {
			return err
		}
	case "github":
		level := map[lint.Severity]string{lint.Error: "error", lint.Warning: "warning", lint.Notice: "notice"}
		for _, f := range findings {
			fmt.Fprintf(stdout, "::%s file=%s,line=%d,title=%s::%s. %s\n", level[f.Severity], f.File, f.Line, f.Rule, f.Message, f.Advice)
		}
	case "text":
		for _, f := range findings {
			fmt.Fprintln(stdout, f.String())
			if f.SQL != "" {
				fmt.Fprintf(stdout, "    %s\n", f.SQL)
			}
			fmt.Fprintf(stdout, "    %s\n", f.Advice)
		}
		n := lint.Count(findings)
		fmt.Fprintf(stdout, "%d file(s): %d error(s), %d warning(s), %d notice(s)\n", len(files), n[lint.Error], n[lint.Warning], n[lint.Notice])
	default:
		return fmt.Errorf("format %q: want text, json or github", *format)
	}
	switch w := lint.Worst(findings); {
	case w == lint.Error, w == lint.Warning && *strict:
		return errFailed
	}
	return nil
}

// readFiles parses files named on the command line, wherever they are.
func readFiles(paths []string) ([]*migration.Migration, error) {
	var out []*migration.Migration
	for _, p := range paths {
		src, err := readFile(p)
		if err != nil {
			return nil, err
		}
		m, err := migration.Parse(baseName(p), src)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}
