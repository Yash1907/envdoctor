package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
		"app.ts": "const nested = `process.env.RAW ${`a ${process.env.SURE}`} end`;\n",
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
	if code := run([]string{root}, &out, &diagnostics); code != 0 || diagnostics.Len() != 0 ||
		!strings.Contains(out.String(), "check skipped") || strings.Contains(out.String(), "hidden") {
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
	want := "missing AFTER \"app.py\":6\npotentially-unused check skipped because environment usage could not be fully resolved\n"
	if code != 2 || out.String() != want || diagnostics.String() != "incomplete source analysis for \"app.py\"\n" {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestPythonFormattedStringAloneIsIncomplete(t *testing.T) {
	root := project(t, map[string]string{"app.py": "import os\nmessage = f\"{os.getenv('MISSING')}\"\n"})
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
	code := run([]string{root}, &out, &diagnostics)
	want := "missing AFTER \"app.go\":5\nmissing BEFORE \"app.go\":3\n" +
		"potentially-unused check skipped because environment usage could not be fully resolved\n"
	if code != 1 || out.String() != want || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}
