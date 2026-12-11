package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// httpMethods are the operation keys OpenAPI allows under a path item.
var httpMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"options": true, "head": true, "patch": true, "trace": true,
}

var openapi31 = regexp.MustCompile(`^3\.1\.\d+$`)
var statusKey = regexp.MustCompile(`^([1-5]\d{2}|default)$`)

// Run validates every spec in specsDir and compares it with the routes
// registered by the service named in x-omnifoni-service under servicesDir.
func Run(specsDir, servicesDir string) ([]string, error) {
	entries, err := os.ReadDir(specsDir)
	if err != nil {
		return nil, fmt.Errorf("read specs: %w", err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no *.json specs in %s", specsDir)
	}

	var problems []string
	operationIDs := map[string]string{} // operationId -> "spec:method path"
	var specs []*loadedSpec

	for _, name := range files {
		sp, err := loadSpec(filepath.Join(specsDir, name))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		sp.name = name
		specs = append(specs, sp)
		problems = append(problems, sp.validate(operationIDs)...)
	}

	for _, sp := range specs {
		svcDir := filepath.Join(servicesDir, sp.service)
		if st, err := os.Stat(svcDir); err != nil || !st.IsDir() {
			problems = append(problems, fmt.Sprintf("%s: service directory %s does not exist", sp.name, svcDir))
			continue
		}
		registered, err := registeredRoutes(svcDir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: scan routes: %v", sp.name, err))
			continue
		}
		problems = append(problems, sp.compareRoutes(registered)...)
	}

	sort.Strings(problems)
	return problems, nil
}

type loadedSpec struct {
	name    string
	doc     map[string]any
	service string
	ops     map[string]string // "METHOD /path" -> operationId
}

func loadSpec(path string) (*loadedSpec, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	sp := &loadedSpec{doc: doc, ops: map[string]string{}}
	sp.service, _ = doc["x-omnifoni-service"].(string)
	return sp, nil
}

func (sp *loadedSpec) validate(operationIDs map[string]string) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, sp.name+": "+fmt.Sprintf(format, args...))
	}

	version, _ := sp.doc["openapi"].(string)
	if !openapi31.MatchString(version) {
		add("openapi is %q, want 3.1.x", version)
	}
	info, ok := sp.doc["info"].(map[string]any)
	if !ok {
		add("info is missing")
	} else {
		if s, _ := info["title"].(string); s == "" {
			add("info.title is missing")
		}
		if s, _ := info["version"].(string); s == "" {
			add("info.version is missing")
		}
	}
	if sp.service == "" {
		add("x-omnifoni-service is missing")
	}

	// Every $ref must resolve inside the same document; cross-file refs would
	// break both this checker and single-file tooling.
	checkRefs(sp.doc, sp.doc, "", &out, sp.name)

	paths, ok := sp.doc["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		add("paths is missing or empty")
		return out
	}

	for _, path := range sortedKeys(paths) {
		if !strings.HasPrefix(path, "/") {
			add("path %q does not start with /", path)
			continue
		}
		item, ok := paths[path].(map[string]any)
		if !ok {
			add("path %q is not an object", path)
			continue
		}
		pathParams := sp.paramSet(item["parameters"])
		for _, method := range sortedKeys(item) {
			if !httpMethods[method] {
				continue
			}
			op, ok := item[method].(map[string]any)
			if !ok {
				add("%s %s is not an object", strings.ToUpper(method), path)
				continue
			}
			key := strings.ToUpper(method) + " " + path
			id, _ := op["operationId"].(string)
			if id == "" {
				add("%s has no operationId", key)
			} else if prev, dup := operationIDs[id]; dup {
				add("operationId %q is already used by %s", id, prev)
			} else {
				operationIDs[id] = sp.name + " " + key
			}
			sp.ops[key] = id
			if s, _ := op["summary"].(string); s == "" {
				add("%s has no summary", key)
			}
			if op["security"] == nil && sp.doc["security"] == nil {
				add("%s has no security requirement", key)
			}
			out = append(out, sp.checkResponses(key, op)...)
			out = append(out, sp.checkPathParams(key, path, pathParams, sp.paramSet(op["parameters"]))...)
		}
	}
	return out
}

func (sp *loadedSpec) checkResponses(key string, op map[string]any) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, sp.name+": "+key+": "+fmt.Sprintf(format, args...))
	}
	responses, ok := op["responses"].(map[string]any)
	if !ok || len(responses) == 0 {
		add("responses is missing or empty")
		return out
	}
	has2xx := false
	for _, code := range sortedKeys(responses) {
		if !statusKey.MatchString(code) {
			add("response key %q is not a status code or default", code)
		}
		// A redirect is a success for flows like OIDC login, so 3xx counts.
		if len(code) == 3 && (code[0] == '2' || code[0] == '3') {
			has2xx = true
		}
		resp, ok := responses[code].(map[string]any)
		if !ok {
			add("response %s is not an object", code)
			continue
		}
		if _, isRef := resp["$ref"]; !isRef {
			if s, _ := resp["description"].(string); s == "" {
				add("response %s has no description", code)
			}
		}
	}
	if !has2xx {
		add("has no 2xx or 3xx response")
	}
	return out
}

func (sp *loadedSpec) checkPathParams(key, path string, inherited, own map[string]any) []string {
	var out []string
	declared := map[string]any{}
	for name, p := range inherited {
		declared[name] = p
	}
	for name, p := range own {
		declared[name] = p
	}
	for _, name := range pathTemplate(path) {
		p, ok := declared[name]
		if !ok {
			out = append(out, fmt.Sprintf("%s: path template {%s} has no path parameter", sp.name+": "+key, name))
			continue
		}
		obj, _ := p.(map[string]any)
		if in, _ := obj["in"].(string); in != "path" {
			out = append(out, fmt.Sprintf("%s: parameter %q is not in:path", sp.name+": "+key, name))
		}
		if req, _ := obj["required"].(bool); !req {
			out = append(out, fmt.Sprintf("%s: path parameter %q must be required", sp.name+": "+key, name))
		}
	}
	return out
}

// paramSet indexes a parameters array by name, following local $refs into
// components/parameters. Entries that stay malformed are skipped here and
// reported by checkRefs or the required-in:path check.
func (sp *loadedSpec) paramSet(raw any) map[string]any {
	out := map[string]any{}
	list, _ := raw.([]any)
	for _, item := range list {
		obj, _ := item.(map[string]any)
		if ref, _ := obj["$ref"].(string); ref != "" {
			resolved, ok := resolvePointer(sp.doc, ref)
			if !ok {
				continue
			}
			obj, _ = resolved.(map[string]any)
		}
		name, _ := obj["name"].(string)
		if name != "" {
			out[name] = obj
		}
	}
	return out
}

func pathTemplate(path string) []string {
	var names []string
	for {
		i := strings.IndexByte(path, '{')
		if i < 0 {
			return names
		}
		rest := path[i+1:]
		j := strings.IndexByte(rest, '}')
		if j < 0 {
			return names
		}
		names = append(names, rest[:j])
		path = rest[j+1:]
	}
}

func (sp *loadedSpec) compareRoutes(registered map[string]bool) []string {
	var out []string
	for key := range sp.ops {
		if !registered[key] {
			out = append(out, fmt.Sprintf("%s: documented %s is not registered by service %q", sp.name, key, sp.service))
		}
	}
	for key := range registered {
		if _, ok := sp.ops[key]; !ok {
			out = append(out, fmt.Sprintf("%s: service %q registers undocumented %s", sp.name, sp.service, key))
		}
	}
	return out
}

// checkRefs walks every node and records unresolvable or non-local $refs.
func checkRefs(root map[string]any, node any, at string, out *[]string, specName string) {
	switch n := node.(type) {
	case map[string]any:
		if ref, ok := n["$ref"].(string); ok {
			if !strings.HasPrefix(ref, "#/") {
				*out = append(*out, fmt.Sprintf("%s: non-local $ref %q at %s", specName, ref, at))
			} else if _, ok := resolvePointer(root, ref); !ok {
				*out = append(*out, fmt.Sprintf("%s: unresolved $ref %q at %s", specName, ref, at))
			}
		}
		for _, k := range sortedKeys(n) {
			checkRefs(root, n[k], at+"/"+k, out, specName)
		}
	case []any:
		for i, v := range n {
			checkRefs(root, v, at+"/"+strconv.Itoa(i), out, specName)
		}
	}
}

// resolvePointer resolves a local JSON pointer ("#/components/schemas/X").
func resolvePointer(root any, ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	cur := root
	for _, raw := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		token := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		switch n := cur.(type) {
		case map[string]any:
			next, ok := n[token]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(n) {
				return nil, false
			}
			cur = n[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
