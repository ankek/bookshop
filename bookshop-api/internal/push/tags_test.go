package push

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
)

// pushWireTypes lists every type declared in package push that is serialized
// onto a websocket frame. Payloads that reuse dto types (task progress,
// library health, books) are guarded by the dto tests. The rule mirrors
// internal/api/dto/tags_test.go; it is duplicated here because a test helper
// shared between packages would make production code depend on test code.
var pushWireTypes = []any{
	Envelope{}, ClientFrame{}, AuthenticatedPayload{}, ControlErrorPayload{},
	SessionRevokedPayload{}, BooksPayload{}, BooksRemovePayload{},
	BookCoverUpdatePayload{}, LogLine{}, LogPayload{},
}

// pushNotWire are exported structs in package push that are not frames.
var pushNotWire = map[string]string{
	"Conn":                "connection state",
	"Coalescer":           "in-process batching",
	"BookEvents":          "emitter wiring",
	"LibraryHealthEvents": "emitter wiring",
	"Hub":                 "in-process fan-out",
	"Entry":               "topic registry row",
	"Registry":            "topic registry",
	"Options":             "hub construction options",
}

// pushOmitAllowlist: pre-existing omitempty fields in client-facing frames.
var pushOmitAllowlist = map[string]bool{
	"ClientFrame.Token":      true, // only the auth frame carries a token
	"ClientFrame.Topic":      true, // only subscribe/unsubscribe carry a topic
	"LogLine.Attrs":          true,
	"LogPayload.Lines.Attrs": true, // same field, reached through LogPayload // a log entry with no attributes omits the key
}

func pushWireProblems(typ reflect.Type, path string, allowOmit map[string]bool) []string {
	var out []string
	for f := range typ.Fields() {
		if !f.IsExported() {
			continue
		}
		field := path + "." + f.Name
		tag, ok := f.Tag.Lookup("json")
		if !ok {
			out = append(out, field+" has no json tag")
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			out = append(out, field+" has an empty json name")
		} else if name != "-" && strings.ToUpper(name[:1]) == name[:1] {
			out = append(out, field+" is not camelCase")
		}
		for o := range strings.SplitSeq(opts, ",") {
			if o == "omitempty" && !allowOmit[field] {
				out = append(out, field+" uses omitempty")
			}
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			out = append(out, pushWireProblems(ft, field, allowOmit)...)
		}
	}
	return out
}

func TestPushWireTypesTagsAndOmitempty(t *testing.T) {
	for _, v := range pushWireTypes {
		typ := reflect.TypeOf(v)
		for _, p := range pushWireProblems(typ, typ.Name(), pushOmitAllowlist) {
			t.Error(p)
		}
	}
}

func TestPushWireGuardDetectsViolations(t *testing.T) {
	type bad struct {
		Untagged string
		Omit     string `json:"omit,omitempty"`
		Upper    string `json:"Upper"`
		Fine     string `json:"fine"`
	}
	got := pushWireProblems(reflect.TypeFor[bad](), "bad", nil)
	if len(got) != 3 {
		t.Fatalf("problems = %v, want 3", got)
	}
	if p := pushWireProblems(reflect.TypeFor[bad](), "bad", map[string]bool{"bad.Omit": true}); len(p) != 2 {
		t.Errorf("allowlist not honoured: %v", p)
	}
}

// TestPushEveryWireTypeIsRegistered fails when a new exported struct in
// package push is neither registered nor excused.
func TestPushEveryWireTypeIsRegistered(t *testing.T) {
	registered := map[string]bool{}
	for _, v := range pushWireTypes {
		registered[reflect.TypeOf(v).Name()] = true
	}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		for path, file := range pkg.Files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.TYPE {
					continue
				}
				for _, spec := range gen.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || !ts.Name.IsExported() {
						continue
					}
					if _, ok := ts.Type.(*ast.StructType); !ok {
						continue
					}
					n := ts.Name.Name
					if registered[n] {
						continue
					}
					if _, ok := pushNotWire[n]; ok {
						continue
					}
					t.Errorf("%s (%s) is in neither pushWireTypes nor pushNotWire", n, path)
				}
			}
		}
	}
}
