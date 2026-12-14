package dto

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
	"time"
)

// allWireTypes must list every type in this package that crosses the wire.
// A type added without being registered here is not covered by the tag check.
var allWireTypes = []any{
	LoginRequest{}, TokenResponse{}, RefreshRequest{}, SetupRequest{}, SetupStatus{},
	HealthResponse{},
	User{}, CreateUserRequest{}, UpdateUserRequest{}, ChangePasswordRequest{},
	Library{}, LibraryPath{}, CreateLibraryRequest{}, UpdateLibraryRequest{},
	LibraryHealth{}, ArchiveHealth{}, ArchiveHealthItem{}, WatchHealth{}, PathHealth{}, DirectoryEntry{}, DirectoryListing{},
	DuplicateHealth{}, DuplicateGroup{}, DuplicatePage{}, DuplicateMember{}, DuplicateHideResult{}, BookCopy{},
	Book{}, BookMetadata{}, FieldSources{}, BookFile{}, MediaToken{}, Author{}, Series{},
	Task{}, TaskProgress{}, AuditLog{}, SetReadStatusRequest{}, ReadStatus{},
	PublicSettings{}, AppSettings{}, AppRuntime{}, UpdateSettingsRequest{},
	JobsSettings{}, DeletedBooksCleanupSettings{}, LibraryRescanSettings{}, AuditSettings{},
	MetadataSettings{}, MetadataProviderSettings{}, UpdateMetadataSettings{}, UpdateMetadataProvider{},
	UpdateJobsSettings{}, UpdateDeletedBooksCleanup{}, UpdateLibraryRescan{}, UpdateAuditSettings{},
	// M2 metadata (metadata.go, T010 skeleton).
	UpdateMetadataRequest{}, MetadataSource{}, CandidatesRequest{}, CandidatesResponse{},
	CandidateQuery{}, CandidateProviderStatus{}, Candidate{}, CandidateMetadata{},
	BulkEditRequest{}, BulkEditValues{}, BulkEditLists{}, BulkEditLocks{}, BulkEditResponse{},
	CoverFetchRequest{}, CoverUpdated{}, MetadataRefreshRequest{}, MetadataRefreshSummary{},
	Proposal{}, ProposalField{}, ApplyProposalsRequest{}, ApplyProposalItem{},
	ApplyProposalsResponse{}, ApplyProposalResult{}, SkippedField{},
	RejectProposalsRequest{}, RejectProposalsResponse{}, ProviderStatusList{}, ProviderStatus{},
	// Generic types are registered by one instantiation; the registry check
	// compares the declared name (Optional), not Optional[string].
	Optional[string]{},
}

// notWireTypes are exported structs in this package that deliberately do not
// belong in allWireTypes. Each needs a reason, because the default answer is
// "register it".
var notWireTypes = map[string]string{
	"Time": "a scalar on the wire, not an object: it carries its own " +
		"MarshalJSON and is covered by time_test.go",
}

// This is the mechanism input.md §5 calls for explicitly: "Explicit
// serialization tags on every wire type, with a test that fails on an untagged
// exported field."
//
// Go emits `Title` where Jackson emitted `title`. One missing tag is a broken
// client, and nothing else in the toolchain catches it — the code compiles and
// the wrong name ships.
func TestEveryExportedFieldHasJSONTag(t *testing.T) {
	for _, v := range allWireTypes {
		typ := reflect.TypeOf(v)
		t.Run(typ.Name(), func(t *testing.T) {
			walkStruct(t, typ, typ.Name())
		})
	}
}

func walkStruct(t *testing.T, typ reflect.Type, path string) {
	t.Helper()

	for f := range typ.Fields() {
		if !f.IsExported() {
			continue
		}

		field := path + "." + f.Name
		tag, ok := f.Tag.Lookup("json")
		if !ok {
			t.Errorf("%s has no json tag; Go would emit %q where Jackson emitted %q",
				field, f.Name, lowerFirst(f.Name))
			continue
		}

		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			t.Errorf("%s has an empty json name in tag %q", field, tag)
			continue
		}
		if name != "-" && strings.ToUpper(name[:1]) == name[:1] {
			t.Errorf("%s serializes as %q; the wire is camelCase", field, name)
		}

		walkNested(t, f.Type, field)
	}
}

func walkNested(t *testing.T, ft reflect.Type, field string) {
	t.Helper()

	for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
		ft = ft.Elem()
	}
	if ft.Kind() != reflect.Struct || isTimeType(ft) {
		return
	}
	walkStruct(t, ft, field)
}

// omitempty drops a field entirely when it is the zero value. Jackson emitted
// explicit null and 0 (fail-on-null-for-primitives: false), so a field the
// client reads unconditionally would vanish. Nullable fields are pointers
// instead.
//
// If a field genuinely was omitted by the Java app, add it to the allowlist
// with a comment citing the evidence.
func TestNoReflexiveOmitempty(t *testing.T) {
	allowed := map[string]bool{
		// Claims.Resource is internal to token signing, not a client-facing
		// field, and an empty scope must not appear in session tokens.
	}

	for _, v := range allWireTypes {
		typ := reflect.TypeOf(v)
		checkOmitempty(t, typ, typ.Name(), allowed)
	}
}

func checkOmitempty(t *testing.T, typ reflect.Type, path string, allowed map[string]bool) {
	t.Helper()

	for f := range typ.Fields() {
		if !f.IsExported() {
			continue
		}

		field := path + "." + f.Name
		if strings.Contains(f.Tag.Get("json"), ",omitempty") && !allowed[field] {
			t.Errorf("%s uses omitempty; Jackson emitted explicit null/0 here. "+
				"Use a pointer for a nullable field, or allowlist this with evidence.", field)
		}

		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && !isTimeType(ft) {
			checkOmitempty(t, ft, field, allowed)
		}
	}
}

// isTimeType reports whether t is a timestamp, whose internals are not wire
// fields. dto.Time carries its own MarshalJSON.
func isTimeType(t reflect.Type) bool {
	return t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[Time]()
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// TestEveryWireTypeIsRegistered closes the hole in the mechanism above.
//
// allWireTypes is a hand-maintained list, and every check in this file iterates
// it — so a type added to the package but not to the list is silently exempt
// from the tag check, the casing check, and the omitempty check. That is the
// worst possible failure for a frozen wire contract: the enforcement reports
// green precisely because the new type is invisible to it.
//
// Reflection cannot enumerate a package's types at runtime, so this reads the
// source instead. A new exported struct must be either registered in
// allWireTypes or excused in notWireTypes with a reason.
func TestEveryWireTypeIsRegistered(t *testing.T) {
	registered := map[string]bool{}
	for _, v := range allWireTypes {
		registered[declaredName(reflect.TypeOf(v))] = true
	}

	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", nil, 0)
	if err != nil {
		t.Fatalf("parsing the dto package: %v", err)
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
					name := ts.Name.Name
					if registered[name] {
						continue
					}
					if reason, excused := notWireTypes[name]; excused {
						t.Logf("%s is excluded on purpose: %s", name, reason)
						continue
					}
					t.Errorf("%s is declared in %s but is in neither allWireTypes nor "+
						"notWireTypes, so no tag, casing, or omitempty check covers it",
						name, path)
				}
			}
		}
	}
}

// declaredName is the source-level name of a type: an instantiated generic
// such as Optional[string] reports "Optional", the name the AST declares.
func declaredName(t reflect.Type) string {
	name, _, _ := strings.Cut(t.Name(), "[")
	return name
}

// wireProblems is the pure form of the tag, casing and omitempty rules, so the
// checker itself can be tested. It returns one message per violation. Fields
// named in allowOmit ("Type.Field") may carry omitempty.
func wireProblems(typ reflect.Type, path string, allowOmit map[string]bool) []string {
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
		if ft.Kind() == reflect.Struct && !isTimeType(ft) {
			out = append(out, wireProblems(ft, field, allowOmit)...)
		}
	}
	return out
}

// omitemptyAllowlist lists pre-existing wire fields that may carry omitempty.
// The dto package has none: every field of this release, and every older
// field, is always present on the wire.
var omitemptyAllowlist = map[string]bool{}

// TestWireTypesNoOmitemptyAllowlisted fails if any registered wire type
// (including nested structs) has an untagged field or omitempty outside the
// allowlist.
func TestWireTypesNoOmitemptyAllowlisted(t *testing.T) {
	for _, v := range allWireTypes {
		typ := reflect.TypeOf(v)
		for _, p := range wireProblems(typ, typ.Name(), omitemptyAllowlist) {
			t.Error(p)
		}
	}
}

// TestWireGuardDetectsViolations proves the checker: a broken checker would
// otherwise pass silently.
func TestWireGuardDetectsViolations(t *testing.T) {
	type bad struct {
		Untagged string
		Omit     string `json:"omit,omitempty"`
		Fine     string `json:"fine"`
		Nested   struct {
			Deep int `json:"deep,omitempty"`
		} `json:"nested"`
	}
	got := wireProblems(reflect.TypeFor[bad](), "bad", nil)
	want := []string{"bad.Untagged has no json tag", "bad.Omit uses omitempty", "bad.Nested.Deep uses omitempty"}
	if len(got) != len(want) {
		t.Fatalf("problems = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("problem %d = %q, want %q", i, got[i], want[i])
		}
	}
	if p := wireProblems(reflect.TypeFor[bad](), "bad", map[string]bool{"bad.Omit": true, "bad.Nested.Deep": true}); len(p) != 1 {
		t.Errorf("allowlist not honoured: %v", p)
	}
}

// TestWireReleaseFieldsPresent pins the fields this release added to the
// registered types, so removing one from the guard's reach is noticed.
func TestWireReleaseFieldsPresent(t *testing.T) {
	cases := []struct {
		v      any
		fields []string
	}{
		{WatchHealth{}, []string{"enabled", "mode", "mechanism", "fallbackReason"}},
		{ReadStatus{}, []string{"bookId", "status", "updatedAt"}},
		{BookFile{}, []string{"drmProtected", "archiveEntryPath"}},
		{Library{}, []string{"scanArchives"}},
		{CreateLibraryRequest{}, []string{"scanArchives"}},
		{UpdateLibraryRequest{}, []string{"scanArchives"}},
		{LibraryHealth{}, []string{"archives"}},
		{ArchiveHealth{}, []string{"count", "unreadable", "encryptedEntries", "skippedEntries", "items"}},
		{ArchiveHealthItem{}, []string{"subPath", "status", "errorCode", "skipped", "encrypted"}},
		{Book{}, []string{"readStatus"}},
		// M2 metadata additions (FR-005, contracts/metadata-rest.md).
		{BookMetadata{}, []string{
			"tags", "titleLocked", "subtitleLocked", "authorsLocked", "descriptionLocked",
			"publisherLocked", "publishedDateLocked", "seriesLocked", "isbnLocked",
			"pageCountLocked", "languageLocked", "categoriesLocked", "tagsLocked",
			"coverLocked", "allLocked", "fieldSources", "metadataMatchScore", "externalIds",
		}},
		{FieldSources{}, []string{
			"title", "subtitle", "authors", "description", "publisher", "publishedDate",
			"series", "isbn", "pageCount", "language", "categories", "tags", "cover",
		}},
	}
	for _, c := range cases {
		typ := reflect.TypeOf(c.v)
		have := map[string]bool{}
		for field := range typ.Fields() {
			n, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			have[n] = true
		}
		for _, f := range c.fields {
			if !have[f] {
				t.Errorf("%s lost wire field %q", typ.Name(), f)
			}
		}
	}
	// AuditLog item fields: just require the type to be non-empty and tagged.
	if reflect.TypeFor[AuditLog]().NumField() == 0 {
		t.Error("AuditLog has no fields")
	}
}

// TestFieldSourcesHasThirteenKeys pins the group count: fieldSources carries
// exactly one key per lock group, no more.
func TestFieldSourcesHasThirteenKeys(t *testing.T) {
	if n := reflect.TypeFor[FieldSources]().NumField(); n != 13 {
		t.Errorf("FieldSources has %d fields, want 13", n)
	}
	locks := 0
	typ := reflect.TypeFor[BookMetadata]()
	for field := range typ.Fields() {
		if strings.HasSuffix(field.Name, "Locked") && field.Name != "AllLocked" {
			locks++
		}
	}
	if locks != 13 {
		t.Errorf("BookMetadata has %d <group>Locked fields, want 13", locks)
	}
}

// TestWireGuardCoversOptional proves the guard reaches through Optional: its
// own fields are json:"-" (it serializes itself), but a struct T inside it is
// walked and held to the same rules, and an Optional field needs a tag like
// any other.
func TestWireGuardCoversOptional(t *testing.T) {
	type inner struct {
		Untagged string
		Fine     string `json:"fine"`
	}
	type good struct {
		Title Optional[string]   `json:"title"`
		Tags  Optional[[]string] `json:"tags"`
	}
	if p := wireProblems(reflect.TypeFor[good](), "good", nil); len(p) != 0 {
		t.Errorf("Optional fields flagged: %v", p)
	}
	// Built with reflect.StructOf: `go fix` (omitzero modernizer) strips
	// omitempty from struct-typed fields in a literal struct type, which would
	// silently remove the violation this fixture exists to carry.
	bad := reflect.StructOf([]reflect.StructField{
		{Name: "NoTag", Type: reflect.TypeFor[Optional[string]]()},
		{Name: "Omit", Type: reflect.TypeFor[Optional[string]](), Tag: `json:"omit,omitempty"`},
		{Name: "Deep", Type: reflect.TypeFor[Optional[inner]](), Tag: `json:"deep"`},
	})
	got := wireProblems(bad, "bad", nil)
	want := []string{"bad.NoTag has no json tag", "bad.Omit uses omitempty", "bad.Deep.Value.Untagged has no json tag"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems = %v, want %v", got, want)
	}
	if n := declaredName(reflect.TypeFor[Optional[int]]()); n != "Optional" {
		t.Errorf("declaredName(Optional[int]) = %q", n)
	}
}
