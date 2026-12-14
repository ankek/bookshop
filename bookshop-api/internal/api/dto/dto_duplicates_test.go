package dto

// T011 (red until T012): the duplicates wire types (contracts/wire.md
// "Shapes"). The new types do not exist yet, so the checks read the package
// source (the same technique as TestEveryWireTypeIsRegistered) instead of
// referencing them: the test compiles today and fails on an assertion until
// T012 adds the types, tags and registry entries.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"sort"
	"strings"
	"testing"
)

// wantDuplicateFields is wire.md "Shapes": json name -> Go type shape. "*"
// means a pointer (nullable on the wire), "[]" a slice, anything else a
// non-null scalar or struct.
var wantDuplicateFields = map[string]map[string]string{
	"DuplicateGroup": {
		"id": "string", "confidence": "string", "suggestedKeeperId": "int64", "keeperId": "*int64",
		"keeperDeleted": "bool", "members": "[]DuplicateMember", "hiddenCount": "int",
	},
	"DuplicateMember": {
		"bookId": "int64", "title": "string", "authors": "[]string", "seriesNumber": "*string",
		"language": "*string", "fileType": "string", "sizeBytes": "int64", "inArchive": "bool",
		"archiveName": "*string", "drm": "bool", "isbn13": "*string", "reasons": "[]string",
		"differentIsbn": "bool", "hidden": "bool", "readStatusCount": "int", "coverUrl": "*string",
	},
	"DuplicateHideResult": {
		"hidden": "int", "unchanged": "int", "groups": "int", "hiddenIds": "[]int64",
	},
	"BookCopy": {
		"bookId": "int64", "title": "string", "authors": "[]string", "fileType": "string",
		"sizeBytes": "int64", "inArchive": "bool", "archiveName": "*string", "drm": "bool",
		"files": "[]BookFile",
	},
}

func parseDTOSource(t *testing.T) map[string]*ast.StructType {
	t.Helper()
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*ast.StructType{}
	for _, pkg := range pkgs {
		for path, f := range pkg.Files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.TYPE {
					continue
				}
				for _, sp := range gd.Specs {
					if ts, ok := sp.(*ast.TypeSpec); ok {
						if st, ok := ts.Type.(*ast.StructType); ok {
							out[ts.Name.Name] = st
						}
					}
				}
			}
		}
	}
	return out
}

// TestDTODuplicateTypesDeclared: each type exists with exactly the contract's
// fields, explicit non-omitempty json tags and the contract's nullability.
func TestDTODuplicateTypesDeclared(t *testing.T) {
	structs := parseDTOSource(t)
	for name, want := range wantDuplicateFields {
		st, ok := structs[name]
		if !ok {
			t.Errorf("dto.%s is not declared (wire.md Shapes)", name)
			continue
		}
		got := map[string]string{}
		for _, f := range st.Fields.List {
			if f.Tag == nil {
				t.Errorf("%s has an untagged field", name)
				continue
			}
			tag := reflectTag(f.Tag.Value)
			jn, opts, _ := strings.Cut(tag, ",")
			if strings.Contains(opts, "omitempty") {
				t.Errorf("%s.%s uses omitempty; new keys are always present", name, jn)
			}
			got[jn] = types.ExprString(f.Type)
		}
		for jn, typ := range want {
			if gt, ok := got[jn]; !ok {
				t.Errorf("%s lacks json field %q", name, jn)
			} else if gt != typ {
				t.Errorf("%s.%s is %s, want %s", name, jn, gt, typ)
			}
		}
		for jn := range got {
			if _, ok := want[jn]; !ok {
				t.Errorf("%s has unexpected json field %q", name, jn)
			}
		}
	}
}

func reflectTag(lit string) string {
	lit = strings.Trim(lit, "`")
	const k = `json:"`
	_, after, ok := strings.Cut(lit, k)
	if !ok {
		return ""
	}
	rest := after
	return rest[:strings.Index(rest, `"`)]
}

// TestDTODuplicateTypesRegistered: the four types are listed in allWireTypes
// (tags_test.go), so the tag, casing and omitempty guards cover them.
func TestDTODuplicateTypesRegistered(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "tags_test.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) == 0 || vs.Names[0].Name != "allWireTypes" {
			return true
		}
		for _, v := range vs.Values {
			cl, ok := v.(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, e := range cl.Elts {
				if c, ok := e.(*ast.CompositeLit); ok {
					registered[types.ExprString(c.Type)] = true
				}
			}
		}
		return false
	})
	if len(registered) == 0 {
		t.Fatal("allWireTypes not found in tags_test.go; the scan is not seeing the registry")
	}
	var missing []string
	for name := range wantDuplicateFields {
		if !registered[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("not registered in allWireTypes: %v", missing)
	}
}

// TestDTOBookAndHealthGainKeys: Book.hiddenCopyCount and
// LibraryHealth.duplicates{candidateGroups,candidateBooks,hiddenBooks} are
// always present, zero by default.
func TestDTOBookAndHealthGainKeys(t *testing.T) {
	var book map[string]any
	raw, _ := json.Marshal(Book{})
	_ = json.Unmarshal(raw, &book)
	if v, ok := book["hiddenCopyCount"]; !ok || v != float64(0) {
		t.Errorf("Book{} hiddenCopyCount = %v (present %v), want 0 present", v, ok)
	}

	var health map[string]any
	raw, _ = json.Marshal(LibraryHealth{})
	_ = json.Unmarshal(raw, &health)
	dup, ok := health["duplicates"].(map[string]any)
	if !ok {
		t.Errorf("LibraryHealth{} has no duplicates object: %s", raw)
		return
	}
	for _, k := range []string{"candidateGroups", "candidateBooks", "hiddenBooks"} {
		if v, ok := dup[k]; !ok || v != float64(0) {
			t.Errorf("duplicates.%s = %v (present %v), want 0 present", k, v, ok)
		}
	}
}
