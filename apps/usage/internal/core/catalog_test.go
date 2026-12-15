package core

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func catalogSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	path, err := filepath.Abs("metrics.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := jsonschema.NewCompiler().Compile(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func schemaErr(t *testing.T, s *jsonschema.Schema, raw []byte) error {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return s.Validate(v)
}

// Verifies: usage-metrics AC-2
func TestCatalogRefusesBadEntries(t *testing.T) {
	s := catalogSchema(t)
	if err := schemaErr(t, s, catalogJSON); err != nil {
		t.Fatalf("metrics.json does not pass metrics.schema.json: %v", err)
	}
	if _, err := ParseCatalog(catalogJSON); err != nil {
		t.Fatalf("metrics.json: %v", err)
	}
	if _, ok := Metrics["api_calls"]; !ok {
		t.Fatal("api_calls is not in the catalog")
	}

	entry := func(fields ...string) string { return "{" + strings.Join(fields, ",") + "}" }
	name := func(n string) string { return `"name":"` + n + `"` }
	const (
		unit = `"unit":"request"`
		sum  = `"kind":"sum"`
		plat = `"owner":"platform"`
		dims = `"dimensions":["status_class"]`
	)
	app := `"owner":"kantor"`

	for _, ok := range []string{
		entry(name("api_calls"), unit, sum, plat, dims),
		entry(name("kantor.documents_signed"), `"unit":"document"`, sum, app, `"dimensions":[]`),
		entry(name("storage_bytes"), `"unit":"byte"`, `"kind":"gauge"`, plat, `"dimensions":[]`),
		entry(name("active_users"), `"unit":"user"`, `"kind":"distinct"`, plat, `"dimensions":["user"]`),
	} {
		raw := []byte("[" + ok + "]")
		if err := schemaErr(t, s, raw); err != nil {
			t.Errorf("schema refuses a good entry %s: %v", ok, err)
		}
		if _, err := ParseCatalog(raw); err != nil {
			t.Errorf("ParseCatalog refuses a good entry %s: %v", ok, err)
		}
	}

	for what, c := range map[string]struct {
		entries       string
		schemaRefuses bool
	}{
		"no name":                  {entry(unit, sum, plat, dims), true},
		"no unit":                  {entry(name("api_calls"), sum, plat, dims), true},
		"no kind":                  {entry(name("api_calls"), unit, plat, dims), true},
		"no owner":                 {entry(name("api_calls"), unit, sum, dims), true},
		"no dimensions":            {entry(name("api_calls"), unit, sum, plat), true},
		"unknown kind":             {entry(name("api_calls"), unit, `"kind":"avg"`, plat, dims), true},
		"unknown field":            {entry(name("api_calls"), unit, sum, plat, dims, `"price":1`), true},
		"name not lower case":      {entry(name("Api_Calls"), unit, sum, plat, dims), true},
		"name with two dots":       {entry(name("kantor.docs.signed"), unit, sum, app, dims), true},
		"platform name with a dot": {entry(name("api.calls"), unit, sum, plat, dims), false},
		"app name without its app": {entry(name("documents_signed"), unit, sum, app, dims), false},
		"name of another app":      {entry(name("other.documents_signed"), unit, sum, app, dims), false},
		"duplicate name": {
			entry(name("api_calls"), unit, sum, plat, dims) + "," + entry(name("api_calls"), unit, sum, plat, dims), false,
		},
	} {
		raw := []byte("[" + c.entries + "]")
		if _, err := ParseCatalog(raw); err == nil {
			t.Errorf("%s: ParseCatalog accepted %s", what, raw)
		}
		if c.schemaRefuses && schemaErr(t, s, raw) == nil {
			t.Errorf("%s: metrics.schema.json accepted %s", what, raw)
		}
	}
}
