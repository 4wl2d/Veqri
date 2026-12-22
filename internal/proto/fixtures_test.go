package proto

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "write protocol/fixtures")

const fixtures = "../../protocol/fixtures"

// The TypeScript and Kotlin clients decode these files in their own tests, so a
// difference here is a change of the protocol. After a wanted change run
// go test ./internal/proto -update.
func TestFixtures(t *testing.T) {
	expected := map[string][]byte{}
	for _, e := range examples() {
		file := e.name + ".json"
		if expected[file] != nil {
			t.Fatalf("two examples are named %s", e.name)
		}
		expected[file] = encode(t, e)
	}
	entries, err := os.ReadDir(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if expected[entry.Name()] != nil {
			continue
		}
		if !*update {
			t.Errorf("no example writes %s", entry.Name())
		} else if err := os.Remove(filepath.Join(fixtures, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	for file, want := range expected {
		path := filepath.Join(fixtures, file)
		if *update {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the Go types:\n%s", file, want)
		}
	}
}

func encode(t *testing.T, e example) []byte {
	t.Helper()
	body, err := json.Marshal(e.body)
	if err != nil {
		t.Fatalf("%s: %v", e.name, err)
	}
	if bytes.Contains(body, []byte("null")) {
		t.Errorf("%s contains null; a list must be [] and an optional field absent: %s", e.name, body)
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(e.frame(body)); err != nil {
		t.Fatalf("%s: %v", e.name, err)
	}
	return text.Bytes()
}

// The core reads what clients write with the same types, so nothing may be lost
// on the way back.
func TestExamplesSurviveDecoding(t *testing.T) {
	for _, e := range examples() {
		body, err := json.Marshal(e.body)
		if err != nil {
			t.Fatal(err)
		}
		decoded := reflect.New(reflect.TypeOf(e.body))
		strict := json.NewDecoder(bytes.NewReader(body))
		strict.DisallowUnknownFields()
		if err := strict.Decode(decoded.Interface()); err != nil {
			t.Errorf("%s: %v", e.name, err)
			continue
		}
		again, err := json.Marshal(decoded.Interface())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, again) {
			t.Errorf("%s changed:\n%s\n%s", e.name, body, again)
		}
	}
}

// A client learns that a field is optional only if one example has it and
// another one does not.
func TestExamplesShowOptionalFieldsBothWays(t *testing.T) {
	present, absent := map[string]bool{}, map[string]bool{}
	for _, e := range examples() {
		visit(reflect.ValueOf(e.body), present, absent)
		visit(reflect.ValueOf(e.frame(json.RawMessage("{}"))), present, absent)
	}
	for field := range present {
		if !absent[field] {
			t.Errorf("%s is never absent", field)
		}
	}
	for field := range absent {
		if !present[field] {
			t.Errorf("%s is never present", field)
		}
	}
}

func visit(v reflect.Value, present, absent map[string]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			visit(v.Elem(), present, absent)
		}
	case reflect.Slice:
		for i := range v.Len() {
			visit(v.Index(i), present, absent)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if strings.Contains(field.Tag.Get("json"), ",omitempty") {
				name := v.Type().Name() + "." + field.Name
				if v.Field(i).IsZero() {
					absent[name] = true
				} else {
					present[name] = true
				}
			}
			visit(v.Field(i), present, absent)
		}
	}
}
