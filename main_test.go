package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeProvidedNames(t *testing.T) {
	root := project(t, map[string]string{
		"app.js": "process.env.CI; process.env.NODE_ENV; process.env.PATH; process.env.GITHUB_STEP_SUMMARY; " +
			"process.env.CI_CUSTOM; process.env.API_KEY;\n",
		"compose.yml":                "services:\n  app:\n    environment:\n      - BIN_DIR=${HOME_FALLBACK:-${HOME}}\n",
		".github/workflows/test.yml": "env:\n  A: ${{ env.CI }}\n  B: ${{ vars.CI }}\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	want := "missing API_KEY \"app.js\":1\nmissing CI_CUSTOM \"app.js\":1\n" +
		"ci-undocumented CI \".github/workflows/test.yml\":3 CI variable is not documented in the scanned declarations (workflow vars)\n" +
		"potentially-unused BIN_DIR \"compose.yml\":4\n"
	if code != 1 || diagnostics.Len() != 0 || out.String() != want {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestSkipTestsKeepsProductionSourcesAndDotenv(t *testing.T) {
	root := project(t, map[string]string{
		"app.ts":                  "process.env.PRODUCTION; process.env.TEST_CONFIG; process.env.TEST_EXAMPLE;\n",
		"app.test.ts":             "process.env.TS_TEST;\n",
		"app.spec.js":             "process.env.JS_SPEC;\n",
		"app_test.go":             "package app\nimport \"os\"\nvar testValue = os.Getenv(\"GO_TEST\")\n",
		"test/app.py":             "import os\nos.getenv('PY_TEST')\n",
		"pkg/tests/app.js":        "process.env.NESTED_TEST;\n",
		"pkg/__tests__/helper.js": "process.env.JS_HELPER;\n",
		".env.test":               "TEST_CONFIG=\n",
		".env.test.example":       "TEST_EXAMPLE=\n",
	})
	var out, diagnostics bytes.Buffer
	if code := run([]string{root}, &out, &diagnostics); code != 1 || diagnostics.Len() != 0 {
		t.Fatalf("default scan code=%d, stderr=%q", code, &diagnostics)
	}
	for _, name := range []string{"TS_TEST", "JS_SPEC", "GO_TEST", "PY_TEST", "NESTED_TEST", "JS_HELPER"} {
		if !strings.Contains(out.String(), "missing "+name+" ") {
			t.Errorf("default scan did not report %s", name)
		}
	}
	out.Reset()
	code := run([]string{"--skip-tests", root}, &out, &diagnostics)
	if code != 1 || diagnostics.Len() != 0 || out.String() != "missing PRODUCTION \"app.ts\":1\n" {
		t.Fatalf("filtered scan code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestScriptAliasesAndFormattedExpressions(t *testing.T) {
	root := project(t, map[string]string{
		"app.ts": `const env = process.env;
let e = import.meta.env
const { A, B: alias, C = 'hidden-fallback' } = process.env;
console.log(env.READ, e['BRACKET']);
env.WRITE = 'hidden-assignment';
delete e.DELETE;
{ const env = {}; console.log(env.SHADOW); }
`,
		"app.py": `import os as platform_os
from os import getenv as get, environ
from os import (environ as variables, getenv)
platform_os.getenv('ALIAS')
get('GET')
environ['DIRECT']
variables.get('MAPPED')
getenv('NORMAL')
variables['PY_WRITE'] = 'hidden-python'
del environ['PY_DELETE']
message = f"{get('FORMAT')!r:{int(f'{getenv("WIDTH")}')}} {variables['DEBUG']=}"
plain = f"{{os.getenv('NOT_A_READ')}}"
`,
		".env.example": "UNUSED=\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	for _, name := range []string{"A", "B", "C", "READ", "BRACKET", "ALIAS", "GET", "DIRECT", "MAPPED", "NORMAL", "FORMAT", "WIDTH", "DEBUG"} {
		if !strings.Contains(out.String(), "missing "+name+" ") {
			t.Errorf("missing expected finding for %s", name)
		}
	}
	for _, name := range []string{"WRITE", "DELETE", "SHADOW", "PY_WRITE", "PY_DELETE", "NOT_A_READ"} {
		if strings.Contains(out.String(), "missing "+name+" ") {
			t.Errorf("unexpected missing finding for %s", name)
		}
	}
	if code != 1 || !strings.Contains(out.String(), "potentially-unused UNUSED ") || diagnostics.Len() != 0 ||
		strings.Contains(out.String(), "hidden-") {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestMalformedPythonFormattedStringIsIncomplete(t *testing.T) {
	root := project(t, map[string]string{"app.py": "message = f\"{os.getenv('BROKEN')\"\n"})
	var out, diagnostics bytes.Buffer
	if code := run([]string{root}, &out, &diagnostics); code != 2 ||
		!strings.Contains(diagnostics.String(), "incomplete source analysis") {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestPackageScopeUsesNearestManifestAndSharedRoot(t *testing.T) {
	root := project(t, map[string]string{
		".env.example":     "SHARED=\n",
		"a/package.json":   "{}",
		"a/.env":           "LOCAL=\n",
		"a/src/app.js":     "process.env.LOCAL; process.env.SHARED;",
		"a/nested/go.mod":  "module nested\n",
		"a/nested/app.js":  "process.env.LOCAL;",
		"b/pyproject.toml": "",
		"b/app.py":         "os.getenv('LOCAL')\nos.getenv('SHARED')\n",
		"b/Dockerfile":     "ENV DOCKER_LOCAL=\n",
		"b/compose.yml":    "services: {worker: {environment: {COMPOSE_LOCAL: ''}}}",
		"b/worker.js":      "process.env.DOCKER_LOCAL; process.env.COMPOSE_LOCAL;",
		"c/Cargo.toml":     "",
		"c/app.js":         "process.env.DOCKER_LOCAL; process.env.COMPOSE_LOCAL;",
	})
	for _, scope := range []string{"global", "package"} {
		var out, diagnostics bytes.Buffer
		code := run([]string{"--scope", scope, root}, &out, &diagnostics)
		if scope == "global" {
			if code != 0 || out.Len() != 0 || diagnostics.Len() != 0 {
				t.Fatalf("global code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
			continue
		}
		var lines int
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if strings.HasPrefix(line, "missing ") {
				lines++
			}
		}
		if code != 1 || lines != 4 || !strings.Contains(out.String(), "package a/nested") ||
			!strings.Contains(out.String(), "package b)") || !strings.Contains(out.String(), "package c)") ||
			strings.Contains(out.String(), "missing SHARED") || diagnostics.Len() != 0 {
			t.Fatalf("package code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
		}
	}
}

func TestPackageScopeKeepsSiblingUnusedChecks(t *testing.T) {
	root := project(t, map[string]string{
		".env.example":   "SHARED_MAYBE=\n",
		"a/package.json": "{}",
		"a/.env":         "MAYBE=\n",
		"a/app.js":       "process.env[name];",
		"b/package.json": "{}",
		"b/.env":         "UNUSED=\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{"--scope", "package", root}, &out, &diagnostics)
	if code != 1 || !strings.Contains(out.String(), "potentially-unused UNUSED \"b/.env\":1") ||
		strings.Contains(out.String(), "MAYBE") || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestInlineIgnoreComments(t *testing.T) {
	root := project(t, map[string]string{
		"app.js": `// envdoctor:ignore JS_HIDDEN, JS_OTHER
process.env.JS_HIDDEN; process.env.JS_VISIBLE;
const copy = "// envdoctor:ignore";
process.env.JS_AFTER;
`,
		"app.py":      "os.getenv('PY_VISIBLE') # envdoctor:ignore\nos.getenv('PY_VISIBLE')\n",
		"app.go":      "package app\nimport \"os\"\n// envdoctor:ignore GO_HIDDEN\nvar _ = os.Getenv(\"GO_HIDDEN\")\nvar _ = os.Getenv(\"GO_VISIBLE\")\n",
		".env":        "DOTENV_HIDDEN=hidden-secret # envdoctor:ignore DOTENV_HIDDEN\nDOTENV_VISIBLE=hidden-secret\n",
		"Dockerfile":  "# envdoctor:ignore DOCKER_HIDDEN\nENV A=$DOCKER_HIDDEN\nENV B=$DOCKER_VISIBLE\n",
		"compose.yml": "services:\n  web:\n    environment:\n      - COMPOSE_HIDDEN # envdoctor:ignore COMPOSE_HIDDEN\n      - COMPOSE_VISIBLE\n",
		".github/workflows/ci.yml": "jobs:\n  test:\n    steps:\n      # envdoctor:ignore CI_HIDDEN\n" +
			"      - run: echo '${{ secrets.CI_HIDDEN }} ${{ vars.CI_VISIBLE }}'\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	for _, name := range []string{"JS_VISIBLE", "JS_AFTER", "PY_VISIBLE", "GO_VISIBLE", "DOTENV_VISIBLE", "DOCKER_VISIBLE", "COMPOSE_VISIBLE", "CI_VISIBLE"} {
		if !strings.Contains(out.String(), name) {
			t.Errorf("expected finding for %s", name)
		}
	}
	if code != 1 || strings.Contains(out.String(), "HIDDEN") || strings.Contains(out.String(), "hidden-secret") || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
	if strings.Contains(out.String(), "missing PY_VISIBLE \"app.py\":1") ||
		!strings.Contains(out.String(), "missing PY_VISIBLE \"app.py\":2") {
		t.Fatalf("the trailing Python ignore should affect only its own line: %s", &out)
	}
}

func TestTrailingSlashIgnoreDoesNotApplyToNextLine(t *testing.T) {
	root := project(t, map[string]string{
		"app.js": "process.env.SAME; // envdoctor:ignore SAME\nprocess.env.SAME;\n",
		"app.go": "package app\nimport \"os\"\nvar _ = os.Getenv(\"SAME\") // envdoctor:ignore SAME\nvar _ = os.Getenv(\"SAME\")\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	if code != 1 || out.String() != "missing SAME \"app.go\":4\nmissing SAME \"app.js\":2\n" ||
		diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestSyncExamplePreservesCRLF(t *testing.T) {
	for _, tc := range []struct{ name, ending string }{
		{"with trailing newline", "\r\n"},
		{"without trailing newline", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const existing = "# existing\r\nALREADY=kept"
			root := project(t, map[string]string{
				".env.example": existing + tc.ending,
				"app.js":       "process.env.ALREADY; process.env.ADD; process.env.BONUS;",
			})
			var out, diagnostics bytes.Buffer
			code := run([]string{"--sync-example", root}, &out, &diagnostics)
			data, err := os.ReadFile(filepath.Join(root, ".env.example"))
			if code != 1 || err != nil || string(data) != existing+"\r\nADD=\r\nBONUS=\r\n" {
				t.Fatalf("expected CRLF additions and exit 1, got code %d and read error %v", code, err)
			}
		})
	}
}

func TestSARIFUsesSafeLocationsAndMessages(t *testing.T) {
	root := project(t, map[string]string{
		"src/spaced name.js": "process.env.REQUIRED ?? 'hidden-fallback';",
		".env":               "UNUSED=hidden-value\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{"--format", "sarif", root}, &out, &diagnostics)
	var log struct {
		Schema  string `json:"$schema"`
		Version string
		Runs    []struct {
			Tool    struct{ Driver struct{ Name string } }
			Results []struct {
				RuleID, Level string
				Message       struct{ Text string }
				Locations     []struct {
					PhysicalLocation struct {
						ArtifactLocation struct{ URI string }
						Region           struct{ StartLine int }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &log); err != nil || log.Schema == "" || log.Version != "2.1.0" ||
		len(log.Runs) != 1 || log.Runs[0].Tool.Driver.Name != "envdoctor" || len(log.Runs[0].Results) != 2 ||
		code != 1 || diagnostics.Len() != 0 || strings.Contains(out.String(), "hidden-") || strings.Contains(out.String(), "snippet") {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
	first := log.Runs[0].Results[0]
	if first.RuleID != "missing" || first.Level != "error" || !strings.Contains(first.Message.Text, "REQUIRED") ||
		len(first.Locations) != 1 || first.Locations[0].PhysicalLocation.ArtifactLocation.URI != "src/spaced%20name.js" ||
		first.Locations[0].PhysicalLocation.Region.StartLine != 1 {
		t.Fatalf("unexpected result: %+v", first)
	}
}

func TestSyncExampleAppendsOnlySortedMissingNames(t *testing.T) {
	root := project(t, map[string]string{
		".env":         "USED=local-secret\n",
		".env.example": "# keep\nUSED=example-secret",
		"app.js": "process.env.Z_LAST; process.env.A_FIRST; process.env.USED; process.env.A_FIRST;\n" +
			"process.env.SKIP_CLI; process.env.SKIP_INLINE; // envdoctor:ignore SKIP_INLINE\n",
	})
	example := filepath.Join(root, ".env.example")
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(example)
		if err != nil || string(data) != want {
			t.Fatal("unexpected .env.example contents")
		}
	}
	const original = "# keep\nUSED=example-secret"
	var out, diagnostics bytes.Buffer
	args := []string{"--ignore", "SKIP_CLI", root}
	run(args, &out, &diagnostics)
	check(original)
	out.Reset()
	diagnostics.Reset()
	args = append([]string{"--sync-example", "--format", "sarif"}, args...)
	if code := run(args, &out, &diagnostics); code != 1 ||
		diagnostics.String() != "synced .env.example, added A_FIRST, Z_LAST\n" ||
		strings.Contains(out.String(), "secret") || !json.Valid(out.Bytes()) {
		t.Fatalf("unexpected sync result, code=%d, stderr=%q", code, &diagnostics)
	}
	const want = original + "\nA_FIRST=\nZ_LAST=\n"
	check(want)
	out.Reset()
	diagnostics.Reset()
	if code := run(args, &out, &diagnostics); code != 0 {
		t.Fatalf("repeat sync returned %d", code)
	}
	check(want)
}

func TestSyncExampleCreatesFileAndRefusesIncompleteScan(t *testing.T) {
	root := project(t, map[string]string{
		"app.js": "process.env.NEW;",
		"app.py": "x = f\"{os.getenv(key)}\"\n",
	})
	var out, diagnostics bytes.Buffer
	args := []string{"--sync-example", root}
	example := filepath.Join(root, ".env.example")
	if code := run(args, &out, &diagnostics); code != 2 {
		t.Fatalf("expected incomplete scan, got %d", code)
	}
	if _, err := os.Stat(example); !os.IsNotExist(err) {
		t.Fatal("incomplete scan wrote an example file")
	}
	if err := os.WriteFile(filepath.Join(root, "app.py"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if code := run(args, &out, &diagnostics); code != 1 {
		t.Fatalf("expected pre-sync findings, got %d", code)
	}
	if data, err := os.ReadFile(example); err != nil || string(data) != "NEW=\n" {
		t.Fatal("sync did not create the expected file")
	}
}

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRunReportsLocationsWithoutValues(t *testing.T) {
	root := project(t, map[string]string{
		".env":              "\ufeff# settings\r\nexport SHARED=hidden-value\r\nLOCAL_ONLY='first\r\nLOOKS_LIKE_KEY=secret\r\nlast'\r\n",
		"sub/.env.example":  "DEPLOY_ONLY=\nSHARED=example-secret\n",
		"api/main.go":       "package api\nimport runtimeOS \"os\"\nvar one = runtimeOS.Getenv(`SHARED`)\nvar two, _ = runtimeOS.LookupEnv(\"GO_MISSING\")\nfunc fake(runtimeOS struct{ Getenv func(string) string }) { runtimeOS.Getenv(\"SHADOW\") }\n",
		"app.ts":            "// process.env.COMMENT\nconst copy = 'process.env.STRING';\nconst re = /process.env.REGEX/;\nconst shared = process.env['SHARED'];\nconst missing = import.meta.env.JS_MISSING;\n",
		"srv.py":            "import os\n'''os.getenv('DOCSTRING')'''\n# os.environ['COMMENT']\nshared = os.getenv('SHARED', 'value')\nfirst = os.environ.get('PY_MISSING')\nsecond = os.environ[\"PY_MISSING\"]\n",
		"vendor/ignored.go": "package vendor\nimport \"os\"\nvar val = os.Getenv(\"VENDORED\")\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	want := "missing GO_MISSING \"api/main.go\":4\n" +
		"missing JS_MISSING \"app.ts\":5\n" +
		"missing PY_MISSING \"srv.py\":5\n" +
		"missing PY_MISSING \"srv.py\":6\n" +
		"potentially-unused DEPLOY_ONLY \"sub/.env.example\":1\n" +
		"potentially-unused LOCAL_ONLY \".env\":3\n"
	if code != 1 || out.String() != want || diagnostics.Len() != 0 {
		t.Fatalf("code=%d\nstdout:\n%s\nstderr:\n%s", code, &out, &diagnostics)
	}
}

func TestDynamicReferencesKeepLiteralFindings(t *testing.T) {
	tests := map[string]string{
		"app.js": "const name = 'MAYBE';\nprocess.env[name];\nprocess.env.SURE;\n",
		"app.ts": "const nested = `process.env.RAW ${`a ${process.env.SURE}`} end`;\nprocess.env[key];\n",
		"app.py": "import os\nos.environ.get('prefix_' + suffix)\nos.getenv('SURE')\n",
		"app.go": "package app\nimport \"os\"\nvar getter = os.Getenv\nvar known = os.Getenv(\"SURE\")\n",
	}
	for name, contents := range tests {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{".env": "MAYBE=hidden\n", name: contents})
			var out, diagnostics bytes.Buffer
			code := run([]string{root}, &out, &diagnostics)
			got := out.String()
			if code != 1 || diagnostics.Len() != 0 || !strings.Contains(got, "missing SURE ") ||
				!strings.Contains(got, "potentially-unused check skipped") ||
				strings.Contains(got, "MAYBE") || strings.Contains(got, "hidden") || strings.Contains(got, "RAW") {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, got, &diagnostics)
			}
		})
	}
}

func TestRunCleanAndErrorExitCodes(t *testing.T) {
	root := project(t, map[string]string{".env.example": "CONFIGURED=\n", "app.js": "process.env.CONFIGURED"})
	for _, tt := range []struct {
		name string
		args []string
		code int
	}{
		{"clean", []string{root}, 0},
		{"help", []string{"-h"}, 0},
		{"missing directory", []string{filepath.Join(root, "absent")}, 2},
		{"file", []string{filepath.Join(root, "app.js")}, 2},
		{"extra argument", []string{root, root}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			if code := run(tt.args, &out, &diagnostics); code != tt.code || out.Len() != 0 {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
		})
	}
}

func TestMalformedSourceDoesNotEchoSourceText(t *testing.T) {
	root := project(t, map[string]string{".env": "MAYBE=hidden\n", "app.go": "package app\nvar secret = \"hidden\n"})
	var out, diagnostics bytes.Buffer
	if code := run([]string{root}, &out, &diagnostics); code != 2 ||
		diagnostics.String() != "incomplete source analysis for \"app.go\"\n" ||
		!strings.Contains(out.String(), "check skipped") || strings.Contains(out.String()+diagnostics.String(), "hidden") {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestOversizedInputsAreIncomplete(t *testing.T) {
	for _, file := range []string{"oversized.go", ".env"} {
		t.Run(file, func(t *testing.T) {
			root := project(t, map[string]string{file: strings.Repeat("x", maxFileSize+1)})
			var out, diagnostics bytes.Buffer
			code := run([]string{"--format", "json", root}, &out, &diagnostics)
			if code != 2 || out.String() != "[]\n" ||
				!strings.Contains(diagnostics.String(), "2 MiB file limit") ||
				!strings.Contains(diagnostics.String(), "incomplete source analysis for \""+file+"\"") {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
		})
	}
}

func TestPythonFormattedStringPreservesFollowingFindings(t *testing.T) {
	root := project(t, map[string]string{
		".env": "POSSIBLY_USED=hidden\n",
		"app.py": `import os
message = f"{os.environ["POSSIBLY_USED"]:{len(f"{2}")}}"
another = rf"""os.getenv('FAKE')
{ {"key": "value"}["key"] }
"""
os.getenv("AFTER")
`,
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	want := "missing AFTER \"app.py\":6\n"
	if code != 1 || out.String() != want || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestPythonFormattedStringWithComputedEnvironmentKeyIsIncomplete(t *testing.T) {
	root := project(t, map[string]string{"app.py": "import os\nmessage = f\"{os.getenv(key)}\"\n"})
	var out, diagnostics bytes.Buffer
	if code := run([]string{root}, &out, &diagnostics); code != 2 ||
		!strings.Contains(out.String(), "check skipped") || diagnostics.String() != "incomplete source analysis for \"app.py\"\n" {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestSequenceTargetsPreserveReadsInExpressions(t *testing.T) {
	tests := map[string]struct {
		source string
		want   string
	}{
		"app.py": {
			source: `import os
os.environ["BARE"], other = os.environ["RHS"], ""
(os.environ["TUPLE"], [other, os.environ["NESTED"]]) = data
array[os.environ["INDEX"], other] = val
foo(os.environ["ARG"], named=value)
x = os.environ['MISSING'], lambda arg=1: arg
os.environ["TARGET"], mapping[lambda arg=1: arg] = data
`,
			want: "missing ARG \"app.py\":5\nmissing INDEX \"app.py\":4\nmissing MISSING \"app.py\":6\nmissing RHS \"app.py\":2\n",
		},
		"app.js": {
			source: `[process.env.ARRAY, [other, process.env.NESTED]] = data;
({ [process.env.KEY]: process.env.OBJECT, init: other = process.env.DEFAULT } = data);
array
  [process.env.INDEX] = value;
[process.env.RHS, other].forEach(consume);
`,
			want: "missing DEFAULT \"app.js\":2\nmissing INDEX \"app.js\":4\nmissing KEY \"app.js\":2\nmissing RHS \"app.js\":5\n",
		},
	}
	for file, tt := range tests {
		t.Run(file, func(t *testing.T) {
			root := project(t, map[string]string{file: tt.source})
			var out, diagnostics bytes.Buffer
			if code := run([]string{root}, &out, &diagnostics); code != 1 ||
				out.String() != tt.want || diagnostics.Len() != 0 {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
		})
	}
}

func TestDetectsReadsAndIgnoresWriteOnlyTargets(t *testing.T) {
	inputs := map[string]string{
		"app.py": `import os
os.environ['ASSIGN'] = os.getenv('RHS')
del (os.environ['DELETE'])
os.environ[name] = 'value'
os.environ['COMPOUND'] += 'suffix'
os.environ['EQUALITY'] == 'value'
del os.environ['BASE'].attribute
`,
		"app.ts": `process.env.ASSIGN = process.env.RHS;
delete (globalThis.process.env['DELETE']);
process.env[keys[i]] = 'value';
process.env['COMPOUND'] ??= 'value';
import.meta.env.EQUALITY === 'value';
delete process.env.BASE.attribute;
process.env.POSTFIX++;
`,
	}
	for file, contents := range inputs {
		t.Run(file, func(t *testing.T) {
			root := project(t, map[string]string{".env": "ASSIGN=hidden\n", file: contents})
			var out, diagnostics bytes.Buffer
			code := run([]string{root}, &out, &diagnostics)
			want := "missing BASE \"" + file + "\":6\n"
			if file == "app.py" {
				want = "missing BASE \"app.py\":7\nmissing COMPOUND \"app.py\":5\nmissing EQUALITY \"app.py\":6\nmissing RHS \"app.py\":2\n"
			} else {
				want += "missing COMPOUND \"app.ts\":4\nmissing EQUALITY \"app.ts\":5\nmissing POSTFIX \"app.ts\":7\nmissing RHS \"app.ts\":1\n"
			}
			want += "potentially-unused ASSIGN \".env\":1\n"
			if code != 1 || out.String() != want || diagnostics.Len() != 0 {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
		})
	}
}

func TestGoReportsReadsFromPartialParse(t *testing.T) {
	root := project(t, map[string]string{
		".env": "POSSIBLY_USED=hidden\n",
		"app.go": "package app\nimport \"os\"\nvar before = os.Getenv(\"BEFORE\")\n" +
			"var broken = )\nvar after = os.Getenv(\"AFTER\")\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{"--sync-example", root}, &out, &diagnostics)
	want := "missing AFTER \"app.go\":5\nmissing BEFORE \"app.go\":3\n" +
		"potentially-unused check skipped because environment usage could not be fully resolved\n"
	if code != 2 || out.String() != want || diagnostics.String() != "incomplete source analysis for \"app.go\"\n" {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
	if _, err := os.Stat(filepath.Join(root, ".env.example")); !os.IsNotExist(err) {
		t.Fatal("an incomplete Go scan must not write .env.example")
	}
}
