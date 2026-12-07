package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepoSpecs pins the committed specs to the committed routes. This is the
// same check CI runs, so a facade route rename fails here first.
func TestRepoSpecs(t *testing.T) {
	problems, err := Run(filepath.Join("..", "..", "api", "openapi"), filepath.Join("..", "..", "services"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(problems) > 0 {
		t.Fatalf("specs drifted from the services:\n%s", strings.Join(problems, "\n"))
	}
}

func TestCatchesDrift(t *testing.T) {
	tests := []struct {
		name     string
		spec     string
		routes   string
		wantFrag string
	}{
		{
			name: "documented route not registered",
			spec: specWith(`"/rates": {"get": {"operationId": "catalogue_list", "summary": "s", "responses": {"200": {"description": "ok"}}}}`),
			routes: `package main
func f(mux any) { mux.HandleFunc("POST /rates", h) }`,
			wantFrag: "documented GET /rates is not registered",
		},
		{
			name: "registered route not documented",
			spec: specWith(`"/rates": {"get": {"operationId": "catalogue_list", "summary": "s", "responses": {"200": {"description": "ok"}}}}`),
			routes: `package main
func f(mux any) { mux.HandleFunc("GET /rates", h); mux.HandleFunc("DELETE /rates/{prefix}", h) }`,
			wantFrag: "registers undocumented DELETE /rates/{prefix}",
		},
		{
			name: "missing path parameter",
			spec: specWith(`"/rates/{prefix}": {"delete": {"operationId": "catalogue_del", "summary": "s", "responses": {"204": {"description": "ok"}}}}`),
			routes: `package main
func f(mux any) { mux.HandleFunc("DELETE /rates/{prefix}", h) }`,
			wantFrag: "path template {prefix} has no path parameter",
		},
		{
			name: "unresolved ref",
			spec: specWith(`"/rates": {"get": {"operationId": "catalogue_list", "summary": "s",
				"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Nope"}}}}}}}`),
			routes: `package main
func f(mux any) { mux.HandleFunc("GET /rates", h) }`,
			wantFrag: `unresolved $ref "#/components/schemas/Nope"`,
		},
		{
			name: "duplicate operationId",
			spec: specWith(`"/rates": {"get": {"operationId": "dup", "summary": "s", "responses": {"200": {"description": "ok"}}}},
				"/trunks": {"get": {"operationId": "dup", "summary": "s", "responses": {"200": {"description": "ok"}}}}`),
			routes: `package main
func f(mux any) { mux.HandleFunc("GET /rates", h); mux.HandleFunc("GET /trunks", h) }`,
			wantFrag: `operationId "dup" is already used`,
		},
		{
			name: "wrong openapi version",
			spec: strings.Replace(specWith(`"/rates": {"get": {"operationId": "catalogue_list", "summary": "s", "responses": {"200": {"description": "ok"}}}}`),
				`"openapi": "3.1.0"`, `"openapi": "3.0.3"`, 1),
			routes: `package main
func f(mux any) { mux.HandleFunc("GET /rates", h) }`,
			wantFrag: `openapi is "3.0.3", want 3.1.x`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			specsDir := filepath.Join(root, "api")
			svcDir := filepath.Join(root, "services", "catalogue")
			for _, dir := range []string{specsDir, svcDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(specsDir, "catalogue.json"), []byte(tc.spec), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(svcDir, "main.go"), []byte(tc.routes), 0o644); err != nil {
				t.Fatal(err)
			}
			problems, err := Run(specsDir, filepath.Join(root, "services"))
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !strings.Contains(strings.Join(problems, "\n"), tc.wantFrag) {
				t.Fatalf("want problem containing %q, got %v", tc.wantFrag, problems)
			}
		})
	}
}

func TestRoutesIgnoreBarePatternsAndTests(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"main.go": `package main
func f(mux any) { mux.HandleFunc("GET /rates", h); mux.HandleFunc("/legacy", h); mux.HandleFunc(dynamic, h) }`,
		"main_test.go": `package main
func f(mux any) { mux.HandleFunc("GET /test-only", h) }`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := registeredRoutes(dir)
	if err != nil {
		t.Fatalf("registeredRoutes: %v", err)
	}
	if !got["GET /rates"] {
		t.Fatalf("missing GET /rates in %v", got)
	}
	if len(got) != 1 {
		t.Fatalf("want only the method-qualified non-test route, got %v", got)
	}
}

// specWith builds a minimal valid spec around the given paths object body.
func specWith(paths string) string {
	return `{
	  "openapi": "3.1.0",
	  "info": {"title": "t", "version": "1"},
	  "x-omnifoni-service": "catalogue",
	  "security": [{"bearerAuth": []}],
	  "paths": {` + paths + `}
	}`
}
