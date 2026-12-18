package acl

import "testing"

func TestSealedFoldersBreakInheritance(t *testing.T) {
	p := &Policy{
		Cap:    Write,
		Sealed: []string{"company/", "company/hr/", "company/hr/public/", "personal/bob/"},
		Grants: []Grant{
			{"company/", Propose},          // employees
			{"company/projects/x/", Write}, // unsealed subfolder: inherits domain
			{"company/hr/public/", Read},   // nested sealed folder re-opened
			{"personal/bob/", Write},       // own vault
		},
	}
	cases := map[string]Level{
		"company/handbook.md":           Propose,
		"company/projects/x/plan.md":    Write,
		"company/projects/y/plan.md":    Propose,
		"company/hr/salaries.md":        None, // sealed: company/ grant stops here
		"company/hr/public/holidays.md": Read,
		"personal/bob/notes.md":         Write,
		"personal/carol/notes.md":       None,
		"elsewhere/x.md":                None,
	}
	for path, want := range cases {
		if got := p.LevelFor(path); got != want {
			t.Errorf("LevelFor(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestTokenCapAndAdmin(t *testing.T) {
	p := &Policy{Cap: Read, Sealed: []string{"personal/bob/"}, Grants: []Grant{{"personal/bob/", Write}}}
	if got := p.LevelFor("personal/bob/a.md"); got != Read {
		t.Fatalf("capped token got %v, want read", got)
	}
	admin := &Policy{Admin: true, Cap: Write}
	if got := admin.LevelFor("personal/anyone/x.md"); got != Write {
		t.Fatalf("admin got %v", got)
	}
	if s := admin.ScopeFor(Read); !s.All {
		t.Fatal("admin scope should be All")
	}
}

func TestScopeMatchesLevelFor(t *testing.T) {
	p := &Policy{
		Cap:    Write,
		Sealed: []string{"company/", "company/hr/"},
		Grants: []Grant{{"company/", Read}, {"company/hr/", None}},
	}
	s := p.ScopeFor(Read)
	visible := func(path string) bool {
		d := Domain(p.Sealed, path)
		for i := range s.Prefixes {
			if len(path) >= len(s.Prefixes[i]) && path[:len(s.Prefixes[i])] == s.Prefixes[i] && s.Domains[i] == d {
				return true
			}
		}
		return false
	}
	for _, path := range []string{"company/a.md", "company/hr/b.md", "company/x/y/z.md"} {
		if visible(path) != (p.LevelFor(path) >= Read) {
			t.Errorf("scope and LevelFor disagree on %q", path)
		}
	}
}

func TestPaths(t *testing.T) {
	good := []string{"company/a.md", "personal/bob/Æble øl.md"}
	for _, g := range good {
		if _, err := CleanDocPath(g); err != nil {
			t.Errorf("CleanDocPath(%q): %v", g, err)
		}
	}
	bad := []string{"", "/company/a.md", "company/", "a.md", "company/../hr/x.md", "company//x.md", "company/a\x00.md"}
	for _, b := range bad {
		if _, err := CleanDocPath(b); err == nil {
			t.Errorf("CleanDocPath(%q) accepted", b)
		}
	}
	if f, _ := CleanFolderPath("company/hr"); f != "company/hr/" {
		t.Errorf("CleanFolderPath = %q", f)
	}
	if o, ok := PersonalOwner("personal/bob/x.md"); !ok || o != "bob" {
		t.Errorf("PersonalOwner = %q %v", o, ok)
	}
}
