package backup

// Reading a backup back (decrypt) and the git persistence that turns the
// staging directory into versioned, pushable history. Pure filesystem and
// go-git; the store layer calls these.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Restored is a decoded backup directory.
type Restored struct {
	Manifest Manifest
	History  []HistoryLine
	Docs     map[string]string // path -> current content
}

// ReadDir reads and decrypts a backup directory with an age identity file.
// The caller checks out a specific revision first (GitCheckout) when rolling
// back to a point in time.
func ReadDir(cfg Config, dir, identityFile string) (*Restored, error) {
	read := func(name string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		return b, nil
	}
	dec := func(what, name string) ([]byte, error) {
		raw, err := read(name)
		if err != nil {
			return nil, err
		}
		plain, err := Decrypt(identityFile, raw)
		if err != nil {
			return nil, fmt.Errorf("decrypt %s: %w", what, err)
		}
		return plain, nil
	}
	mb, err := dec("manifest", cfg.BlobName(ManifestKey))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		return nil, fmt.Errorf("manifest json: %w", err)
	}
	hb, err := dec("history", cfg.BlobName(HistoryKey))
	if err != nil {
		return nil, err
	}
	hist, err := DecodeHistory(hb)
	if err != nil {
		return nil, fmt.Errorf("history jsonl: %w", err)
	}
	docs := make(map[string]string, len(m.Documents))
	for _, e := range m.Documents {
		plain, err := dec(e.Path, e.Name)
		if err != nil {
			return nil, err
		}
		docs[e.Path] = string(plain)
	}
	return &Restored{Manifest: m, History: hist, Docs: docs}, nil
}

// GitCommit opens or initialises a repo in dir, commits every change, and
// pushes when a remote is configured. It returns the commit hash, or "" when
// nothing changed (so an unchanged night produces no commit).
func (c Config) GitCommit(dir, message string) (string, error) {
	repo, err := openOrInit(dir)
	if err != nil {
		return "", err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return "", err
	}
	if _, err := wt.Add("."); err != nil {
		return "", err
	}
	status, err := wt.Status()
	if err != nil {
		return "", err
	}
	if status.IsClean() {
		return "", nil
	}
	hash, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: "company-brain", Email: "backup@localhost", When: time.Now()},
	})
	if err != nil {
		return "", err
	}
	if c.GitRemote != "" {
		if err := c.gitPush(repo); err != nil {
			return hash.String(), err
		}
	}
	return hash.String(), nil
}

func openOrInit(dir string) (*git.Repository, error) {
	repo, err := git.PlainOpen(dir)
	if err == nil {
		return repo, nil
	}
	if errors.Is(err, git.ErrRepositoryNotExists) {
		return git.PlainInit(dir, false)
	}
	return nil, err
}

func (c Config) gitPush(repo *git.Repository) error {
	if _, err := repo.Remote("origin"); err != nil {
		if _, err := repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{c.GitRemote}}); err != nil {
			return err
		}
	}
	remote, err := repo.Remote("origin")
	if err != nil {
		return err
	}
	opts := &git.PushOptions{}
	if c.GitToken != "" {
		opts.Auth = &githttp.BasicAuth{Username: "company-brain", Password: c.GitToken}
	}
	if err := remote.Push(opts); err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return err
	}
	return nil
}

// GitCheckout checks out a revision (commit hash or ref) so ReadDir sees the
// files as of that point. An empty at leaves the working tree untouched.
func GitCheckout(dir, at string) error {
	if at == "" {
		return nil
	}
	repo, err := git.PlainOpen(dir)
	if err != nil {
		return err
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(at))
	if err != nil {
		return fmt.Errorf("resolve %q: %w", at, err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	return wt.Checkout(&git.CheckoutOptions{Hash: *hash})
}
