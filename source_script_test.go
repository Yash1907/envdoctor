package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScriptASTJSXTypesAndScope(t *testing.T) {
	root := project(t, map[string]string{
		"view.jsx": "export const view = <div>process.env.JSX_TEXT {process.env.JSX_EXPRESSION}</div>;",
		"view.tsx": "const wrap = <T,>(v: T) => v; const view = <p>{wrap<string>(import.meta.env.TSX_EXPRESSION)}</p>;",
		"app.mts": "interface Env { [key: string]: string };\n" +
			"const source: Env = (global.process.env as Env);\n" +
			"const { A: { nested }, B: renamed = process.env.FALLBACK, ['C']: [first], D = '' } = source;\n" +
			"let env: Env = globalThis.process.env; env.INITIAL;\n" +
			"{ const env = {}; env.BLOCK_SHADOW; }\n" +
			"function f(env: Env) { env.PARAM_SHADOW; }\n" +
			"env = {}; env.AFTER_REASSIGN;\n" +
			"env = import.meta.env; env.RESTORED;\n" +
			"function wrapped(process: { env: Env }) { return process.env.PROCESS_SHADOW; }\n",
		"extra.cjs": "process.env.COMMONJS;",
		"extra.cts": "const name: string = process.env.CTS;",
		"extra.mjs": "process.env.ESM;",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	if code != 1 || diagnostics.Len() != 0 || strings.Contains(out.String(), "check skipped") {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
	for _, name := range []string{"JSX_EXPRESSION", "TSX_EXPRESSION", "A", "B", "C", "D",
		"FALLBACK", "INITIAL", "RESTORED", "COMMONJS", "CTS", "ESM"} {
		if !strings.Contains(out.String(), "missing "+name+" ") {
			t.Errorf("missing finding for %s", name)
		}
	}
	for _, name := range []string{"JSX_TEXT", "BLOCK_SHADOW", "PARAM_SHADOW", "AFTER_REASSIGN", "PROCESS_SHADOW", "nested"} {
		if strings.Contains(out.String(), "missing "+name+" ") {
			t.Errorf("unexpected finding for %s", name)
		}
	}
}

func TestScriptASTPythonScope(t *testing.T) {
	root := project(t, map[string]string{
		"app.py": "import os\n" +
			"def parameter(os):\n    return os.getenv('PARAM_SHADOW')\n" +
			"def local():\n    os.getenv('LOCAL_SHADOW')\n    os = fake\n" +
			"def imported():\n    import os as local_os\n    return local_os.getenv('LOCAL_IMPORT')\n" +
			"def outer():\n    def os(): pass\n    return os.getenv('DEF_SHADOW')\n" +
			"def class_scope():\n    class os: pass\n    return os.getenv('CLASS_SHADOW')\n" +
			"os.getenv('OUTER')\n" +
			"def os(): pass\nos.getenv('MODULE_SHADOW')\n" +
			"import os\nos.getenv('REIMPORTED')\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	if code != 1 || diagnostics.Len() != 0 || strings.Contains(out.String(), "SHADOW") ||
		!strings.Contains(out.String(), "missing LOCAL_IMPORT ") || !strings.Contains(out.String(), "missing OUTER ") ||
		!strings.Contains(out.String(), "missing REIMPORTED ") {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestMalformedScriptASTKeepsFindingsAndBlocksSync(t *testing.T) {
	for file, source := range map[string]string{
		"app.js": "process.env.BEFORE;\nconst broken = ;\nprocess.env.AFTER;",
		"app.ts": "process.env.BEFORE;\nconst broken: = 1;\nprocess.env.AFTER;",
		"app.py": "import os\nos.getenv('BEFORE')\nbroken = )\nos.getenv('AFTER')\n",
	} {
		t.Run(file, func(t *testing.T) {
			root := project(t, map[string]string{file: source})
			var out, diagnostics bytes.Buffer
			code := run([]string{"--sync-example", root}, &out, &diagnostics)
			if code != 2 || !strings.Contains(diagnostics.String(), "incomplete source analysis") ||
				!strings.Contains(out.String(), "missing BEFORE ") || !strings.Contains(out.String(), "missing AFTER ") {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
			if _, err := os.Stat(filepath.Join(root, ".env.example")); !os.IsNotExist(err) {
				t.Fatalf("sync should leave .env.example absent, stat error=%v", err)
			}
		})
	}
}
