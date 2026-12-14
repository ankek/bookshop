package metadata

import "testing"

var wantGroups = []Group{
	"title", "subtitle", "authors", "description", "publisher", "publishedDate", "series",
	"isbn", "pageCount", "language", "categories", "tags", "cover",
}

func TestGroupsOrderAndCount(t *testing.T) {
	got := Groups()
	if len(got) != 13 {
		t.Fatalf("Groups() has %d entries, want 13", len(got))
	}
	for i, g := range wantGroups {
		if i < len(got) && got[i] != g {
			t.Errorf("Groups()[%d] = %q, want %q", i, got[i], g)
		}
	}
}

func TestRegistryCoversAllGroups(t *testing.T) {
	reg := Registry()
	if len(reg) != 13 {
		t.Fatalf("Registry() has %d entries, want 13", len(reg))
	}
	for i, g := range wantGroups {
		if i >= len(reg) {
			break
		}
		f := reg[i]
		if f.Group != g {
			t.Errorf("Registry()[%d].Group = %q, want %q", i, f.Group, g)
		}
		if len(f.Columns) == 0 {
			t.Errorf("%s: no columns", g)
		}
		if f.Validate == nil {
			t.Errorf("%s: no validator", g)
		}
	}
}

func TestRegistryMultiValuedFlag(t *testing.T) {
	multi := map[Group]bool{GroupAuthors: true, GroupCategories: true, GroupTags: true}
	for _, g := range wantGroups {
		f, ok := Lookup(g)
		if !ok {
			t.Errorf("Lookup(%q) not found", g)
			continue
		}
		if f.Multi != multi[g] {
			t.Errorf("%s: Multi = %v, want %v", g, f.Multi, multi[g])
		}
	}
}

func TestRegistryColumnCounts(t *testing.T) {
	for g, n := range map[Group]int{GroupSeries: 3, GroupISBN: 2, GroupTitle: 1, GroupCover: 1} {
		f, _ := Lookup(g)
		if len(f.Columns) != n {
			t.Errorf("%s: %d columns, want %d", g, len(f.Columns), n)
		}
	}
}

func TestParseGroup(t *testing.T) {
	for _, g := range wantGroups {
		got, ok := ParseGroup(string(g))
		if !ok || got != g {
			t.Errorf("ParseGroup(%q) = %q, %v", g, got, ok)
		}
	}
	for _, bad := range []string{"", "Title", "isbn10", "author", "locked"} {
		if _, ok := ParseGroup(bad); ok {
			t.Errorf("ParseGroup(%q) accepted", bad)
		}
	}
}

func TestLookupUnknown(t *testing.T) {
	if _, ok := Lookup("nope"); ok {
		t.Error("Lookup(nope) found")
	}
	// the stub must also fail for a known group
	if _, ok := Lookup(GroupTitle); !ok {
		t.Error("Lookup(title) not found")
	}
}
