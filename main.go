package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type location struct {
	file string
	line int
}

type inventory struct {
	defined          map[string][]location
	used             map[string][]location
	dynamic          bool
	incomplete       []string
	optional         map[string]bool
	defaults         map[string][]literalDefault
	driftKey         [32]byte
	issues           []finding
	ciReads          []ciReference
	conditionalReads []conditionalRead
}

const maxFileSize = 2 << 20

type config struct {
	Ignore        []string `json:"ignore"`
	SkipDirs      []string `json:"skip_dirs"`
	ExtraEnvFiles []string `json:"extra_env_files"`
}

func validName(name string) bool {
	for i, r := range name {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') &&
			(i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return name != ""
}

func (inv *inventory) reference(file string, line int, name string) {
	if !validName(name) {
		inv.dynamic = true
		return
	}
	inv.used[name] = append(inv.used[name], location{file, line})
}

func readDefinitions(inv *inventory, file string, data io.Reader) error {
	lines := bufio.NewScanner(data)
	lines.Buffer(make([]byte, 4096), 4<<20)
	var quote byte
	seen := make(map[string]location)
	for line := 1; lines.Scan(); line++ {
		s := lines.Text()
		if quote != 0 {
			quote = openQuote(s, quote)
			continue
		}
		s = strings.TrimSpace(strings.TrimPrefix(s, "\ufeff"))
		if strings.HasPrefix(s, "export ") || strings.HasPrefix(s, "export\t") {
			s = strings.TrimSpace(s[len("export"):])
		}
		key, value, ok := strings.Cut(s, "=")
		key = strings.TrimSpace(key)
		if !ok || !validName(key) {
			continue
		}
		at := location{file, line}
		if first, ok := seen[key]; ok {
			issue := newFinding("duplicate-definition", key, at)
			issue.Related = []point{toPoint(first)}
			inv.issues = append(inv.issues, issue)
		} else {
			seen[key] = at
		}
		inv.define(key, at)
		value = strings.TrimSpace(value)
		if len(value) > 0 && (value[0] == '\'' || value[0] == '"') {
			quote = openQuote(value[1:], value[0])
		}
		if quote == 0 && filepath.Base(file) == ".env.example" {
			inv.recordDefault(key, at, ".env.example", dotenvValue(value))
		}
	}
	return lines.Err()
}

func dotenvValue(value string) string {
	if len(value) == 0 || value[0] != '\'' && value[0] != '"' {
		value, _, _ = strings.Cut(value, "#")
		return value
	}
	for i := 1; i < len(value); i++ {
		if value[0] == '"' && value[i] == '\\' {
			i++
		} else if value[i] == value[0] {
			return value[1:i]
		}
	}
	return ""
}

func openQuote(s string, quote byte) byte {
	for i := 0; i < len(s); i++ {
		if quote == '"' && s[i] == '\\' {
			i++
		} else if s[i] == quote {
			return 0
		}
	}
	return quote
}

func boundedRead(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxFileSize+1))
}

func matchesPath(entries []string, file string) bool {
	for _, entry := range entries {
		clean := strings.ReplaceAll(entry, "\\", "/")
		if strings.TrimPrefix(clean, "./") == file || clean == filepath.Base(file) {
			return true
		}
	}
	return false
}

func loadConfig(root, path string) (config, error) {
	var cfg config
	automatic := path == ""
	if automatic {
		path = filepath.Join(root, ".envdoctor.json")
	}
	data, err := boundedRead(path)
	if automatic && os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil || len(data) > maxFileSize || json.Unmarshal(data, &cfg) != nil {
		return cfg, fmt.Errorf("could not read a valid envdoctor JSON configuration")
	}
	return cfg, nil
}

func scan(root string, cfg config, diagnostics io.Writer) (*inventory, error) {
	inv := &inventory{
		defined: make(map[string][]location), used: make(map[string][]location),
		optional: make(map[string]bool), defaults: make(map[string][]literalDefault),
	}
	if _, err := rand.Read(inv.driftKey[:]); err != nil {
		return nil, fmt.Errorf("could not initialize drift comparison")
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file := filepath.ToSlash(relative)
		if entry.IsDir() {
			if path != root && matchesPath(cfg.SkipDirs, file) {
				return filepath.SkipDir
			}
			switch entry.Name() {
			case ".git", ".hg", ".svn", "node_modules", "vendor", ".venv", "venv", "__pycache__", "dist", "build":
				if path != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		ext := filepath.Ext(path)
		isDotenv := dotenvFile(entry.Name()) || matchesPath(cfg.ExtraEnvFiles, file)
		infra := infrastructureFile(file)
		switch ext {
		case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts", ".py", ".go":
		default:
			if !isDotenv && infra == "" {
				return nil
			}
		}
		data, err := boundedRead(path)
		if err != nil {
			return err
		}
		if len(data) > maxFileSize {
			inv.dynamic = true
			inv.incomplete = append(inv.incomplete, file)
			fmt.Fprintf(diagnostics, "skipped %q because it exceeds the 2 MiB file limit\n", file)
			return nil
		}
		switch {
		case isDotenv:
			if err := readDefinitions(inv, file, strings.NewReader(string(data))); err != nil {
				return fmt.Errorf("could not scan dotenv file %q", file)
			}
		case infra != "":
			return scanInfrastructure(inv, file, infra, data)
		case ext == ".go":
			scanGo(inv, file, data)
		default:
			scanScript(inv, file, string(data), ext == ".py")
		}
		return nil
	})
	return inv, err
}

func dotenvFile(name string) bool {
	switch name {
	case ".env", ".env.example", ".env.local", ".env.development", ".env.production", ".env.test", ".env.sample":
		return true
	}
	return strings.HasPrefix(name, ".env.") && strings.HasSuffix(name, ".example")
}

func run(args []string, out, diagnostics io.Writer) int {
	flags := flag.NewFlagSet("envdoctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() { fmt.Fprintln(diagnostics, "Usage: envdoctor [flags] [directory]") }
	format := flags.String("format", "text", "text, table, json, or github")
	noColor := flags.Bool("no-color", false, "disable ANSI colors")
	ci := flags.Bool("ci", false, "disable ANSI colors for CI")
	configPath := flags.String("config", "", "configuration file")
	version := flags.Bool("version", false, "print version")
	var ignores []string
	flags.Func("ignore", "comma-separated variable names (repeatable)", func(value string) error {
		ignores = append(ignores, strings.Split(value, ",")...)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			flags.SetOutput(diagnostics)
			flags.PrintDefaults()
			fmt.Fprintln(diagnostics, "Drift compares defaults in .env.example, Dockerfiles, and Compose. Local .env values are excluded.")
			return 0
		}
		flags.Usage()
		return 2
	}
	switch *format {
	case "text", "table", "json", "github":
	default:
		fmt.Fprintln(diagnostics, "invalid output format (choose text, table, json, or github)")
		return 2
	}
	if flags.NArg() > 1 {
		flags.Usage()
		return 2
	}
	if *version {
		fmt.Fprintln(out, "envdoctor 0.1.0")
		return 0
	}
	root := "."
	if flags.NArg() == 1 {
		root = flags.Arg(0)
	}
	info, err := os.Stat(root)
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 2
	}
	if !info.IsDir() {
		fmt.Fprintln(diagnostics, "envdoctor requires a directory")
		return 2
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 2
	}
	cfg, err := loadConfig(root, *configPath)
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 2
	}
	inv, err := scan(root, cfg, diagnostics)
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 2
	}
	findings := inv.findings(append(cfg.Ignore, ignores...))
	_, envNoColor := os.LookupEnv("NO_COLOR")
	if err := writeFindings(out, *format, findings, !*noColor && !*ci && !envNoColor && terminal(out)); err != nil {
		fmt.Fprintln(diagnostics, "could not write findings")
		return 2
	}
	if inv.dynamic {
		status := diagnostics
		if *format == "text" {
			status = out
		}
		fmt.Fprintln(status, "potentially-unused check skipped because environment usage could not be fully resolved")
	}
	if len(inv.incomplete) > 0 {
		for _, file := range inv.incomplete {
			fmt.Fprintf(diagnostics, "incomplete source analysis for %q\n", file)
		}
		return 2
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
