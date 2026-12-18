package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestUsersAndGroupsMultipleGroups verifies that a user in two groups keeps
// its name in both, and that each group keeps only its own members.
func TestUsersAndGroupsMultipleGroups(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tok, err := s.Bootstrap(ctx, "acme", "Acme", "alice", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Authenticate(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"eng", "design"} {
		if err := s.CreatePrincipal(ctx, id, "group", name, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"bob", "carol"} {
		if err := s.CreatePrincipal(ctx, id, "user", name, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddMember(ctx, id, "eng", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, id, "design", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, id, "design", "carol"); err != nil {
		t.Fatal(err)
	}
	users, groups, err := s.UsersAndGroups(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Group{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	if got := byName["eng"].Members; !slices.Equal(got, []string{"bob"}) {
		t.Errorf("eng members = %v, want [bob]", got)
	}
	if got := byName["design"].Members; !slices.Equal(got, []string{"bob", "carol"}) {
		t.Errorf("design members = %v, want [bob carol]", got)
	}
	for _, u := range users {
		if u.Name != "bob" {
			continue
		}
		if got := u.InGroups; !slices.Equal(got, []string{"design", "eng"}) {
			t.Errorf("bob InGroups = %v, want [design eng]", got)
		}
		return
	}
	t.Error("bob missing from users")
}
