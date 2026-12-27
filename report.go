package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
)

type point struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

type finding struct {
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	point
	Summary string  `json:"summary"`
	Context string  `json:"context,omitempty"`
	Related []point `json:"related,omitempty"`
}

type literalDefault struct {
	at     location
	origin string
	hash   [sha256.Size]byte
}

func (inv *inventory) define(key string, at location) {
	inv.defined[key] = append(inv.defined[key], at)
}

func (inv *inventory) recordDefault(key string, at location, origin, value string) {
	value = strings.TrimSpace(value)
	if value != "" && !strings.Contains(value, "$") {
		mac := hmac.New(sha256.New, inv.driftKey[:])
		mac.Write([]byte(value))
		var hash [sha256.Size]byte
		mac.Sum(hash[:0])
		distinct := 0
		for _, existing := range inv.defaults[key] {
			if existing.origin == origin {
				if existing.hash == hash {
					return
				}
				distinct++
			}
		}
		// Two distinct values per origin suffice to exhibit any cross-origin drift.
		if distinct < 2 {
			inv.defaults[key] = append(inv.defaults[key], literalDefault{at, origin, hash})
		}
	}
}

func toPoint(at location) point { return point{at.file, at.line} }

func newFinding(kind, name string, at location) finding {
	f := finding{Severity: "warning", Kind: kind, Name: name, point: toPoint(at)}
	switch kind {
	case "missing":
		f.Severity, f.Summary = "error", "no declaration found"
	case "potentially-unused":
		f.Summary = "no literal read found"
	case "duplicate-definition":
		f.Summary = "declared more than once in the same dotenv file"
	case "ci-undocumented":
		f.Summary = "CI variable is not documented in the scanned declarations"
	}
	return f
}

func (inv *inventory) findings(ignores []string) []finding {
	ignore := make(map[string]bool)
	for _, key := range ignores {
		ignore[strings.TrimSpace(key)] = true
	}
	all := inv.issues
	for name, uses := range inv.used {
		if len(inv.defined[name]) == 0 && !ignore[name] {
			for _, at := range uses {
				all = append(all, newFinding("missing", name, at))
			}
		}
	}
	for _, read := range inv.conditionalReads {
		unavailableFallback := make([]bool, len(read.branches))
		name := read.branches[0].name
		for i := len(read.branches) - 1; i >= 0; i-- {
			branch := read.branches[i]
			if branch.alternate || branch.defaulted && !unavailableFallback[i] {
				continue
			}
			declared := false
			for _, at := range inv.defined[branch.name] {
				if at != read.at {
					declared = true
					break
				}
			}
			if declared {
				continue
			}
			if branch.parent >= 0 {
				unavailableFallback[branch.parent] = true
			} else if !ignore[name] {
				all = append(all, newFinding("missing", name, read.at))
			}
		}
	}
	for _, use := range inv.ciReads {
		if use.namespace != "env" && len(inv.defined[use.name]) != 0 {
			continue
		}
		f := newFinding("ci-undocumented", use.name, use.at)
		f.Context = use.scope + " " + use.namespace
		if use.namespace == "env" {
			f.Kind, f.Severity, f.Summary = "missing", "error", "no declaration in the visible workflow env scopes"
		}
		all = append(all, f)
	}
	if !inv.dynamic {
		for name, definitions := range inv.defined {
			if len(inv.used[name]) == 0 && !inv.optional[name] && !ignore[name] {
				for _, at := range definitions {
					all = append(all, newFinding("potentially-unused", name, at))
				}
			}
		}
	}
	for name, defaults := range inv.defaults {
		seen := make(map[[2]string]bool)
		for i, left := range defaults {
			for _, right := range defaults[i+1:] {
				pair := [2]string{left.origin, right.origin}
				if pair[0] > pair[1] {
					pair[0], pair[1] = pair[1], pair[0]
				}
				if left.origin == right.origin || left.hash == right.hash || seen[pair] {
					continue
				}
				seen[pair] = true
				f := newFinding("drift", name, left.at)
				f.Summary = "default differs between " + left.origin + " and " + right.origin
				f.Related = []point{toPoint(right.at)}
				all = append(all, f)
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		switch {
		case a.Severity != b.Severity:
			return a.Severity < b.Severity
		case a.Kind != b.Kind:
			return a.Kind < b.Kind
		case a.Name != b.Name:
			return a.Name < b.Name
		case a.File != b.File:
			return a.File < b.File
		case a.Line != b.Line:
			return a.Line < b.Line
		}
		return a.Context < b.Context
	})
	result := make([]finding, 0, len(all))
	for _, f := range all {
		if ignore[f.Name] {
			continue
		}
		if len(result) > 0 {
			last := result[len(result)-1]
			if last.Kind == f.Kind && last.Name == f.Name && last.point == f.point &&
				last.Context == f.Context && last.Summary == f.Summary && len(f.Related) == 0 {
				continue
			}
		}
		result = append(result, f)
	}
	return result
}

func terminal(out io.Writer) bool {
	file, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func displayPoint(p point) string { return fmt.Sprintf("%q:%d", p.File, p.Line) }

func (f finding) detail() string {
	s := f.Summary
	if f.Context != "" {
		s += " (" + f.Context + ")"
	}
	for _, p := range f.Related {
		s += " at " + displayPoint(p)
	}
	return s
}

func githubEscape(s string, property bool) string {
	s = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
	if property {
		s = strings.NewReplacer(":", "%3A", ",", "%2C").Replace(s)
	}
	return s
}

func writeFindings(out io.Writer, format string, findings []finding, color bool) error {
	if format == "json" {
		return json.NewEncoder(out).Encode(findings)
	}
	if format == "table" && len(findings) > 0 {
		table := tabwriter.NewWriter(out, 0, 4, 2, ' ', tabwriter.StripEscape)
		fmt.Fprintln(table, "SEVERITY\tKIND\tNAME\tLOCATION\tDETAIL")
		for _, f := range findings {
			kind := f.Kind
			if color {
				code := "33"
				if f.Severity == "error" {
					code = "31"
				} else if f.Kind == "drift" {
					code = "34"
				}
				kind = "\xff\x1b[" + code + "m\xff" + kind + "\xff\x1b[0m\xff"
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", f.Severity, kind, f.Name, displayPoint(f.point), f.detail())
		}
		return table.Flush()
	}
	for _, f := range findings {
		var err error
		switch {
		case format == "github":
			_, err = fmt.Fprintf(out, "::%s file=%s,line=%d,title=%s::%s\n", f.Severity,
				githubEscape(f.File, true), f.Line, f.Kind, githubEscape(f.Name+" "+f.detail(), false))
		case f.Context == "" && (f.Kind == "missing" || f.Kind == "potentially-unused"):
			_, err = fmt.Fprintf(out, "%s %s %s\n", f.Kind, f.Name, displayPoint(f.point))
		default:
			_, err = fmt.Fprintf(out, "%s %s %s %s\n", f.Kind, f.Name, displayPoint(f.point), f.detail())
		}
		if err != nil {
			return err
		}
	}
	return nil
}
