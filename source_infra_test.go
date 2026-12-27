package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeConsumedFlagsStillReportDriftAndDuplicates(t *testing.T) {
	root := project(t, map[string]string{
		"Dockerfile":   "ENV PYTHONUNBUFFERED=1 UV_COMPILE_BYTECODE=1 UV_NO_DEV=1 UV_LINK_MODE=copy UV_LINK_MODE_CUSTOM=copy PATH=/bin\n",
		".env.example": "UV_NO_DEV=0\nUV_LINK_MODE=link\nPATH=/usr/bin\n",
		".env":         "UV_LINK_MODE=\nUV_LINK_MODE=\nPATH=\nPATH=\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{"--format", "json", root}, &out, &diagnostics)
	var findings []finding
	if code != 1 || diagnostics.Len() != 0 || json.Unmarshal(out.Bytes(), &findings) != nil {
		t.Fatalf("code=%d, stderr=%q", code, &diagnostics)
	}
	seen := make(map[string]bool)
	for _, f := range findings {
		if f.Kind == "potentially-unused" && (f.Name == "PYTHONUNBUFFERED" || f.Name == "UV_COMPILE_BYTECODE" || f.Name == "UV_LINK_MODE") {
			t.Errorf("unexpected unused warning for %s", f.Name)
		}
		seen[f.Kind+" "+f.Name] = true
	}
	for _, want := range []string{"drift UV_NO_DEV", "drift UV_LINK_MODE", "drift PATH", "duplicate-definition UV_LINK_MODE",
		"duplicate-definition PATH", "potentially-unused UV_LINK_MODE_CUSTOM"} {
		if !seen[want] {
			t.Errorf("missing finding %q", want)
		}
	}
}

func TestInfrastructureFindings(t *testing.T) {
	root := project(t, map[string]string{
		".env.example": "PORT=example-value\nOPTIONAL=unused-fallback\nDOCUMENTED=\n",
		".env":         "PORT=local-secret\nDOCUMENTED=first-secret\nDOCUMENTED=second-secret\n",
		"ops/Dockerfile.dev": "FROM scratch\nARG BASE\nARG DOCKER_ARG=arg-secret\n" +
			"ENV PORT=docker-default \\\n  DOCKER_KEY=\"docker secret\" \\\n  TARGET=${UNDEFINED_DOCKER}\nENV LEGACY \"$BASE\"\n",
		"compose.yaml": `services:
  web:
    environment:
      PORT: "${PORT:-compose-default}"
      TARGET: "${REQUIRED_COMPOSE}"
      YAML_KEY: compose-secret
  worker:
    environment:
      - PASSTHROUGH
      - WORKER_KEY=worker-secret
      - OPTIONAL=${OPTIONAL:-fallback-secret}
`,
		".github/workflows/a.yml": `env:
  WORKFLOW_ONLY: workflow-secret
jobs:
  first:
    env:
      JOB_ONLY: job-secret
    steps:
      - env:
          STEP_ONLY: step-secret
        run: |
          echo '${{ env.WORKFLOW_ONLY }} ${{ env.JOB_ONLY }} ${{ env.STEP_ONLY }}'
          echo '${{ secrets.DOCUMENTED }} ${{ secrets.CI_SECRET }} ${{ vars.CI_VAR }}'
          echo '${{ env.GITHUB_TOKEN }} ${{ env.RUNNER_TEMP }}'
      - run: echo '${{ env.STEP_ONLY }}'
  second:
    steps:
      - run: echo '${{ env.JOB_ONLY }}'
`,
	})
	t.Setenv("NO_COLOR", "1")
	for _, format := range []string{"text", "table", "json", "github"} {
		t.Run(format, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			code := run([]string{"--ci", "--no-color", "--format", format, root}, &out, &diagnostics)
			if code != 1 || diagnostics.Len() != 0 {
				t.Fatalf("code=%d, stderr=%q", code, &diagnostics)
			}
			for _, forbidden := range []string{
				"local-secret", "first-secret", "second-secret", "arg-secret", "example-value",
				"docker-default", "docker secret", "compose-default", "compose-secret", "unused-fallback",
				"worker-secret", "fallback-secret", "workflow-secret", "job-secret", "step-secret",
				"GITHUB_TOKEN", "RUNNER_TEMP", "WORKFLOW_ONLY", "\x1b",
			} {
				if strings.Contains(out.String()+diagnostics.String(), forbidden) {
					t.Errorf("unexpected source text or ANSI escape in %s output", format)
				}
			}
			for _, expected := range []string{"drift", "duplicate-definition", "PASSTHROUGH",
				"REQUIRED_COMPOSE", "UNDEFINED_DOCKER", "ci-undocumented", "CI_SECRET", "CI_VAR", "STEP_ONLY", "JOB_ONLY"} {
				if !strings.Contains(out.String(), expected) {
					t.Errorf("missing %s in %s output", expected, format)
				}
			}
			switch format {
			case "json":
				var findings []finding
				if err := json.Unmarshal(out.Bytes(), &findings); err != nil {
					t.Fatal("invalid JSON findings")
				}
				var misses, drifts int
				for _, f := range findings {
					if f.Kind == "drift" && f.Name == "PORT" {
						drifts++
						if f.Line < 1 || len(f.Related) != 1 || f.Related[0].Line < 1 ||
							f.File == ".env" || f.Related[0].File == ".env" {
							t.Error("invalid drift locations")
						}
					}
					if f.Kind == "missing" && f.Context != "" {
						misses++
						if f.Name == "STEP_ONLY" && f.Line != 14 || f.Name == "JOB_ONLY" && f.Line != 17 {
							t.Errorf("unexpected scoped finding %+v", f)
						}
					}
					if f.Name == "UNDEFINED_DOCKER" && f.Line != 6 {
						t.Errorf("unexpected Dockerfile line %d", f.Line)
					}
				}
				if misses != 2 || drifts != 3 {
					t.Errorf("scoped misses=%d, PORT drifts=%d", misses, drifts)
				}
			case "github":
				if !strings.Contains(out.String(), "::error file=compose.yaml,line=5,title=missing::") {
					t.Error("missing GitHub annotation")
				}
			case "table":
				if !strings.HasPrefix(out.String(), "SEVERITY") {
					t.Error("missing table header")
				}
			}
		})
	}
}

func TestConfigIgnoresAndFileDiscovery(t *testing.T) {
	root := project(t, map[string]string{
		".envdoctor.json":   `{"ignore":["CONFIG_IGNORE"],"skip_dirs":["custom"],"extra_env_files":["settings/vars"]}`,
		"settings/vars":     "EXTRA=custom-value\n",
		".env.local":        "LOCAL=\n",
		".env.development":  "DEVELOPMENT=\n",
		".env.production":   "PRODUCTION=\n",
		".env.test":         "TEST=\n",
		".env.test.example": "TEST_EXAMPLE=\n",
		".env.sample":       "SAMPLE=\n",
		"test.js": "process.env.EXTRA; process.env.LOCAL; process.env.DEVELOPMENT; process.env.PRODUCTION; process.env.TEST; process.env.TEST_EXAMPLE; process.env.SAMPLE;" +
			"process.env.CONFIG_IGNORE; process.env.CLI_ONE; process.env.CLI_TWO; process.env.CLI_THREE;",
		"custom/no.js": "process.env.SKIPPED;",
		"dist/no.js":   "process.env.SKIPPED;",
		"build/no.js":  "process.env.SKIPPED;",
	})
	var out, diagnostics bytes.Buffer
	if code := run([]string{"--ignore", "CLI_ONE, CLI_TWO", "--ignore", "CLI_THREE", root}, &out, &diagnostics); code != 0 ||
		out.Len() != 0 || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
	if code := run([]string{"--version"}, &out, &diagnostics); code != 0 || out.String() != "envdoctor 0.1.0\n" {
		t.Fatalf("version code=%d, stdout=%q", code, &out)
	}
}

func TestMalformedInputDiagnosticsAreRedacted(t *testing.T) {
	for _, filename := range []string{"compose.yml", ".envdoctor.json"} {
		t.Run(filename, func(t *testing.T) {
			const confidential = "confidential-value"
			root := project(t, map[string]string{filename: "%INVALID " + confidential})
			for _, format := range []string{"text", "table", "json", "github"} {
				var out, diagnostics bytes.Buffer
				code := run([]string{"--format", format, root}, &out, &diagnostics)
				if code != 2 || diagnostics.Len() == 0 || out.Len() != 0 ||
					strings.Contains(diagnostics.String(), confidential) {
					t.Errorf("%s: expected a redacted diagnostic and exit 2", format)
				}
			}
		})
	}
}

func TestExplicitConfigAndNoColor(t *testing.T) {
	root := project(t, map[string]string{"app.js": "process.env.HIDDEN; process.env.VISIBLE;"})
	cfg := filepath.Join(root, "custom.json")
	if err := os.WriteFile(cfg, []byte(`{"ignore":["HIDDEN"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	code := run([]string{"--config", cfg, "--format", "table", "--no-color", root}, &out, &diagnostics)
	if code != 1 || diagnostics.Len() != 0 || !strings.Contains(out.String(), "VISIBLE") ||
		strings.Contains(out.String(), "HIDDEN") || strings.Contains(out.String(), "\x1b") {
		t.Fatalf("unexpected table output, code=%d", code)
	}
}

func TestComposeEmptyAssignmentsAndPassThrough(t *testing.T) {
	root := project(t, map[string]string{
		"app.js": "process.env.EMPTY_MAPPING; process.env.EMPTY_SEQUENCE; process.env.WHITESPACE;",
		"compose.yml": `services:
  mapping:
    environment:
      EMPTY_MAPPING: ''
      WHITESPACE: ' '
      NULL_MAPPING:
  sequence:
    environment:
      - EMPTY_SEQUENCE=
      - BARE_SEQUENCE
`,
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	want := "missing BARE_SEQUENCE \"compose.yml\":10\nmissing NULL_MAPPING \"compose.yml\":6\n"
	if code != 1 || out.String() != want || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestComposeYAMLAliasesAndMergePrecedence(t *testing.T) {
	root := project(t, map[string]string{
		"app.js": "process.env.OVERRIDE; process.env.PRECEDENCE; process.env.COPY; process.env.INHERITED;",
		"compose.yml": `x-value: &scalar '${NEEDED}'
x-first: &first
  OVERRIDE: '${IGNORED_EXPLICIT}'
  PRECEDENCE: ''
  COPY: *scalar
x-second: &second
  PRECEDENCE: '${IGNORED_LATE_MERGE}'
  INHERITED: ''
x-service: &service
  environment:
    <<: [*first, *second]
    OVERRIDE: ''
x-services: &services
  app: *service
  inherited:
    <<: *service
services: *services
`,
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	if code != 1 || !strings.Contains(out.String(), "missing NEEDED ") ||
		strings.Contains(out.String(), "IGNORED_") || strings.Contains(out.String(), "missing COPY") ||
		strings.Contains(out.String(), "missing INHERITED") || strings.Contains(out.String(), "missing PRECEDENCE") ||
		strings.Contains(out.String(), "missing OVERRIDE") || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestComposeUnresolvableYAMLIsIncomplete(t *testing.T) {
	for name, source := range map[string]string{
		"cycle":         "services: {app: &app {<<: *app, environment: [KNOWN]}}",
		"invalid merge": "services: {app: {<<: invalid, environment: [KNOWN]}}",
		"budget": "x0: &a [a]\nx1: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]\n" +
			"x2: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]\n" +
			"x3: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]\n" +
			"x4: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]\n" +
			"x5: [*e, *e, *e, *e, *e, *e, *e, *e, *e, *e]\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{"compose.yml": source, "app.js": "process.env.OTHER;"})
			var out, diagnostics bytes.Buffer
			code := run([]string{root}, &out, &diagnostics)
			if code != 2 || diagnostics.String() != "incomplete source analysis for \"compose.yml\"\n" ||
				!strings.Contains(out.String(), "missing OTHER ") ||
				(name != "budget" && !strings.Contains(out.String(), "missing KNOWN ")) {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
			}
		})
	}
}

func TestNestedInterpolation(t *testing.T) {
	root := project(t, map[string]string{
		".env.example": "OUTER=\n",
		"compose.yml":  "services: {app: {environment: {PORT: '${OUTER:-${INNER}}', ESCAPED: '${OUTER:-$${LITERAL}}', SIMPLE: '${PLAIN}'}}}",
		"Dockerfile":   "ENV NAME=${UNSET:-${ALSO_MISSING}}\n",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	got := out.String()
	if code != 1 || !strings.Contains(got, "missing UNSET \"Dockerfile\":1") ||
		!strings.Contains(got, "missing PLAIN \"compose.yml\":1") ||
		strings.Contains(got, "OUTER") || strings.Contains(got, "LITERAL") ||
		strings.Contains(got, "INNER") || strings.Contains(got, "ALSO_MISSING") ||
		strings.Contains(got, "drift") || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestConditionalInterpolationFindings(t *testing.T) {
	for _, dialect := range []string{"compose", "docker"} {
		t.Run(dialect, func(t *testing.T) {
			for _, tc := range []struct {
				name, expression, definitions, want string
			}{
				{"outer declared", "${OUTER:-${INNER}}", "OUTER=set\n", ""},
				{"both absent", "${OUTER:-${INNER}}", "", "missing OUTER"},
				{"fallback declared", "${OUTER-${INNER}}", "INNER=set\n", ""},
				{"fallback absent", "${OUTER-${INNER}}", "", "missing OUTER"},
				{"alternate with outer declared", "${OUTER:+${INNER}}", "OUTER=set\n", ""},
				{"alternate with outer absent", "${OUTER+${INNER}}", "", ""},
				{"nested literal fallback", "${OUTER:-${INNER:-default}}", "", ""},
				{"nested fallback declared", "${OUTER:-${INNER:-${LAST}}}", "LAST=set\n", ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					files := map[string]string{
						".env":   tc.definitions,
						"app.js": "process.env.RESULT;",
					}
					file := "compose.yml"
					files[file] = "services: {app: {environment: {RESULT: '" + tc.expression + "'}}}"
					line := "1"
					if dialect == "docker" {
						delete(files, file)
						file, line = "Dockerfile", "2"
						files[file] = "FROM scratch\nENV RESULT=" + tc.expression + "\n"
					}
					root := project(t, files)
					var out, diagnostics bytes.Buffer
					code := run([]string{root}, &out, &diagnostics)
					want, wantCode := "", 0
					if tc.want != "" {
						want, wantCode = tc.want+" \""+file+"\":"+line+"\n", 1
					}
					if code != wantCode || out.String() != want || diagnostics.Len() != 0 {
						t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
					}
				})
			}
		})
	}
}

func TestConditionalInterpolationDoesNotSatisfyItself(t *testing.T) {
	root := project(t, map[string]string{
		"compose.yml": "services: {app: {environment: {OUTER: '${OUTER:-${INNER}}'}}}",
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	if code != 1 || out.String() != "missing OUTER \"compose.yml\":1\n" || diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestWorkflowBuiltInExemptionOnlyAppliesToEnv(t *testing.T) {
	root := project(t, map[string]string{
		".github/workflows/a.yml": `jobs:
  check:
    steps:
      - run: echo '${{ env.GITHUB_TOKEN }} ${{ env.RUNNER_TEMP }} ${{ secrets.GITHUB_TOKEN }} ${{ secrets.GITHUB_PRIVATE }} ${{ vars.RUNNER_CUSTOM }}'
`,
	})
	var out, diagnostics bytes.Buffer
	code := run([]string{root}, &out, &diagnostics)
	got := out.String()
	if code != 1 || strings.Contains(got, "GITHUB_TOKEN") || strings.Contains(got, "RUNNER_TEMP") ||
		!strings.Contains(got, "ci-undocumented GITHUB_PRIVATE") || !strings.Contains(got, "ci-undocumented RUNNER_CUSTOM") ||
		diagnostics.Len() != 0 {
		t.Fatalf("code=%d, stdout=%q, stderr=%q", code, &out, &diagnostics)
	}
}

func TestDriftFingerprintsUseFreshRunKey(t *testing.T) {
	const value = "1234"
	root := project(t, map[string]string{
		".env.example": "PIN=" + value + "\n",
		"Dockerfile":   "ENV PIN=" + value + "\n",
	})
	first, err := scan(root, config{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := scan(root, config{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := first.defaults["PIN"], second.defaults["PIN"]
	if len(a) != 2 || len(b) != 2 {
		t.Fatal("expected both origins to record a fingerprint")
	}
	mac := hmac.New(sha256.New, first.driftKey[:])
	mac.Write([]byte(value))
	if first.driftKey == second.driftKey || a[0].hash == b[0].hash ||
		a[0].hash != a[1].hash || !hmac.Equal(a[0].hash[:], mac.Sum(nil)) {
		t.Fatal("expected matching HMACs within a scan and fresh fingerprints across scans")
	}
}
