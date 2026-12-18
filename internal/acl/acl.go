// Package acl holds the pure permission logic: levels, path rules and
// sealed-folder inheritance. It has no database dependency so every rule
// can be unit tested and reused by the SQL filter builder.
package acl

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Level is an ordered permission: None < Read < Propose < Write.
type Level int8

const (
	None Level = iota
	Read
	Propose
	Write
)

func (l Level) String() string {
	switch l {
	case Read:
		return "read"
	case Propose:
		return "propose"
	case Write:
		return "write"
	default:
		return "none"
	}
}

// ParseLevel accepts none, read, propose or write.
func ParseLevel(s string) (Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "":
		return None, nil
	case "read":
		return Read, nil
	case "propose":
		return Propose, nil
	case "write":
		return Write, nil
	}
	return None, fmt.Errorf("unknown level %q (want none, read, propose or write)", s)
}

// Grant gives a level on every document below Prefix (a folder path ending
// in "/") that shares Prefix's sealed domain.
type Grant struct {
	Prefix string `json:"prefix"`
	Level  Level  `json:"level"`
}

// Policy is everything needed to decide one caller's access.
type Policy struct {
	Admin  bool     // admins get Cap on every path
	Cap    Level    // token ceiling; a token never exceeds this
	Sealed []string // sealed folder paths, each ending in "/"
	Grants []Grant
}

// Domain returns the nearest sealed folder at or above path, or "".
// Grants never cross a sealed boundary: a grant applies to a document only
// when both live in the same domain.
func Domain(sealed []string, path string) string {
	best := ""
	for _, s := range sealed {
		if len(s) > len(best) && strings.HasPrefix(path, s) {
			best = s
		}
	}
	return best
}

// LevelFor returns the effective level for a document or folder path.
func (p *Policy) LevelFor(path string) Level {
	if p.Admin {
		return p.Cap
	}
	d := Domain(p.Sealed, path)
	best := None
	for _, g := range p.Grants {
		if g.Level > best && strings.HasPrefix(path, g.Prefix) && Domain(p.Sealed, g.Prefix) == d {
			best = g.Level
		}
	}
	return min(best, p.Cap)
}

// Scope is a read filter: a document is visible when, for some i, its path
// starts with Prefixes[i] and its sealed domain equals Domains[i].
type Scope struct {
	All      bool
	Prefixes []string
	Domains  []string
}

// ScopeFor returns the filter for documents readable at level min.
func (p *Policy) ScopeFor(minLevel Level) Scope {
	if p.Admin {
		return Scope{All: p.Cap >= minLevel}
	}
	s := Scope{Prefixes: []string{}, Domains: []string{}}
	if p.Cap < minLevel {
		return s
	}
	for _, g := range p.Grants {
		if g.Level >= minLevel {
			s.Prefixes = append(s.Prefixes, g.Prefix)
			s.Domains = append(s.Domains, Domain(p.Sealed, g.Prefix))
		}
	}
	return s
}

var errPath = errors.New("invalid path")

func checkSegments(p string) error {
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w %q: empty, '.' or '..' segment", errPath, p)
		}
		for _, r := range seg {
			if unicode.IsControl(r) || r == '\\' {
				return fmt.Errorf("%w %q: control character or backslash", errPath, p)
			}
		}
	}
	return nil
}

// CleanDocPath validates a document path like "company/hr/policy.md".
// Documents always live inside at least one folder.
func CleanDocPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || !strings.Contains(p, "/") {
		return "", fmt.Errorf("%w %q: want folder/name with no leading or trailing slash", errPath, p)
	}
	if err := checkSegments(p); err != nil {
		return "", err
	}
	return p, nil
}

// CleanFolderPath validates a folder path and normalises it to end in "/".
// The empty string means the whole store.
func CleanFolderPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "", nil
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w %q: no leading slash", errPath, p)
	}
	p = strings.TrimSuffix(p, "/")
	if err := checkSegments(p); err != nil {
		return "", err
	}
	return p + "/", nil
}

// PersonalOwner returns the owner name when path is inside personal/<name>/.
func PersonalOwner(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "personal/")
	if !ok {
		return "", false
	}
	name, _, ok := strings.Cut(rest, "/")
	return name, ok && name != ""
}
