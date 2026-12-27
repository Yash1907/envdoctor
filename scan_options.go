package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (inv *inventory) addIgnore(file string, line int, comment string, standalone bool) {
	const marker = "envdoctor:ignore"
	comment = strings.TrimSpace(comment)
	if !strings.HasPrefix(comment, marker) {
		return
	}
	names := comment[len(marker):]
	if names != "" && names[0] != ' ' && names[0] != '\t' {
		return
	}
	at := location{file, line}
	if inv.inline[at] == nil {
		inv.inline[at] = make(map[string]bool)
	}
	for _, name := range strings.Split(strings.TrimSpace(names), ",") {
		name = strings.TrimSpace(name)
		if validName(name) || name == "" && strings.TrimSpace(names) == "" {
			inv.inline[at][name] = inv.inline[at][name] || standalone
		}
	}
}

func (inv *inventory) inlineIgnored(p point, name string) bool {
	same := inv.inline[location{p.File, p.Line}]
	_, blanket := same[""]
	_, targeted := same[name]
	previous := inv.inline[location{p.File, p.Line - 1}]
	return blanket || targeted || previous[""] || previous[name]
}

func (inv *inventory) hashComments(file, source string, yaml bool) {
	var quote byte
	blockIndent := -1
	for i, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		indent := len(line) - len(trimmed)
		if blockIndent >= 0 {
			if strings.TrimSpace(trimmed) == "" || indent > blockIndent {
				continue
			}
			blockIndent = -1
		}
		end := len(line)
		for j := 0; j < len(line); j++ {
			b := line[j]
			if quote != 0 {
				if b == '\\' && quote == '"' {
					j++
				} else if b == quote {
					quote = 0
				}
				continue
			}
			if b == '#' && (j == 0 || line[j-1] == ' ' || line[j-1] == '\t') {
				inv.addIgnore(file, i+1, line[j+1:], strings.TrimSpace(line[:j]) == "")
				end = j
				break
			}
			if (b == '\'' || b == '"') && (j == 0 || strings.ContainsRune(" \t=:,[{", rune(line[j-1]))) {
				quote = b
			}
		}
		if yaml && quote == 0 {
			fields := strings.Fields(line[:end])
			if len(fields) >= 2 {
				last, before := fields[len(fields)-1], fields[len(fields)-2]
				if strings.ContainsAny(last[:1], "|>") && (strings.HasSuffix(before, ":") || before == "-") {
					blockIndent = indent
				}
			}
		}
	}
}

func (inv *inventory) syncExample(root string, findings []finding) ([]string, error) {
	keys := make(map[string]bool)
	for _, f := range findings {
		if f.syncable && validName(f.Name) {
			keys[f.Name] = true
		}
	}
	names := make([]string, 0, len(keys))
	for key := range keys {
		names = append(names, key)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return names, nil
	}
	if inv.exampleOpenQuote {
		return nil, fmt.Errorf("could not update .env.example with an unterminated quoted value")
	}
	path := filepath.Join(root, ".env.example")
	flags := os.O_WRONLY | os.O_APPEND
	if inv.example == nil {
		flags |= os.O_CREATE | os.O_EXCL
	} else {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, inv.example) {
			return nil, fmt.Errorf("could not safely update .env.example")
		}
	}
	file, err := os.OpenFile(path, flags, 0644)
	if err != nil {
		return nil, fmt.Errorf("could not safely open .env.example for writing")
	}
	defer file.Close()
	if inv.example != nil {
		info, err := file.Stat()
		if err != nil || !os.SameFile(info, inv.example) || info.Size() != inv.example.Size() ||
			!info.ModTime().Equal(inv.example.ModTime()) {
			return nil, fmt.Errorf(".env.example changed during the scan")
		}
	}
	var appendText strings.Builder
	lineEnding := "\n"
	if inv.exampleCRLF {
		lineEnding = "\r\n"
	}
	if inv.example != nil && !inv.exampleNewline {
		appendText.WriteString(lineEnding)
	}
	for _, name := range names {
		appendText.WriteString(name + "=" + lineEnding)
	}
	if _, err := file.WriteString(appendText.String()); err != nil {
		return nil, fmt.Errorf("could not append to .env.example")
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("could not close .env.example after writing")
	}
	return names, nil
}

func writeSARIF(out io.Writer, findings []finding) error {
	type object = map[string]any
	results := make([]object, 0, len(findings))
	rules := make([]object, 0)
	registered := make(map[string]bool)
	for _, f := range findings {
		if !registered[f.Kind] {
			rules = append(rules, object{"id": f.Kind, "shortDescription": object{"text": f.Kind}})
			registered[f.Kind] = true
		}
		uri := (&url.URL{Path: f.File}).String()
		results = append(results, object{
			"ruleId": f.Kind, "level": f.Severity, "message": object{"text": f.Name + " " + f.detail()},
			"locations": []object{{"physicalLocation": object{
				"artifactLocation": object{"uri": uri}, "region": object{"startLine": f.Line},
			}}},
		})
	}
	return json.NewEncoder(out).Encode(object{
		"$schema": "https://json.schemastore.org/sarif-2.1.0.json",
		"version": "2.1.0",
		"runs":    []object{{"tool": object{"driver": object{"name": "envdoctor", "rules": rules}}, "results": results}},
	})
}
