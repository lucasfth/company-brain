// Package backup exports a tenant's documents to deterministic,
// age-encrypted files for git-backed storage, and restores them. It is pure:
// document data and a Config go in, encrypted files come out. No database,
// no network, no git — the store layer feeds it data and persists the result.
package backup

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"filippo.io/age"
)

// Doc is one document's current state, ready to export.
type Doc struct {
	Path      string
	Rev       int
	Content   string
	Author    string
	UpdatedAt time.Time
}

// SHA256 returns the hex SHA-256 of the document content.
func (d Doc) SHA256() string { return sha256Hex(d.Content) }

// Rev is one revision for the history log. Content is empty for purged
// tombstones: the revision still exists but its content was erased.
type Rev struct {
	Path      string
	Rev       int
	Content   string
	Author    string
	Reason    string
	ValidFrom time.Time
	ValidTo   *time.Time
	Purged    bool
}

// SHA256 returns the hex SHA-256 of the revision content (empty when purged).
func (r Rev) SHA256() string { return sha256Hex(r.Content) }

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Config drives encryption. GitDir/GitRemote/GitToken are consumed by the
// store layer's git persistence (phase 2); they are inert here.
type Config struct {
	NameKey    []byte   // BACKUP_NAME_KEY: HMAC key for blob names
	Recipients []string // age public keys (age1...)
	GitDir     string
	GitRemote  string
	GitToken   string
}

// Reserved blob keys. Their names are constants, so they leak no document
// path; the manifest maps them to their meaning.
const (
	ManifestKey = "__manifest__"
	HistoryKey  = "__history__"
)

// BlobName is the deterministic, path-agnostic filename for a path:
// hex(HMAC-SHA256(NameKey, path)). Two paths collide only if their HMACs do.
func (c Config) BlobName(path string) string {
	mac := hmac.New(sha256.New, c.NameKey)
	mac.Write([]byte(path))
	return hex.EncodeToString(mac.Sum(nil))
}

// Entry maps one encrypted document blob to its path and metadata.
type Entry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Rev       int    `json:"rev"`
	SHA256    string `json:"sha256"`
	Author    string `json:"author,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// Manifest is the encrypted index: blob names to paths, plus the history blob.
type Manifest struct {
	Tenant      string  `json:"tenant"`
	DocCount    int     `json:"doc_count"`
	HistoryName string  `json:"history_name"`
	Documents   []Entry `json:"documents"`
}

// BuildExport produces the deterministic export: documents sorted by path,
// a manifest, and a history JSONL sorted by (path, rev). Unchanged data
// yields a byte-identical manifest and history, so TreeHash is stable.
func BuildExport(cfg Config, tenant string, docs []Doc, history []Rev) (Manifest, []byte, error) {
	sorted := append([]Doc(nil), docs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	m := Manifest{Tenant: tenant, HistoryName: cfg.BlobName(HistoryKey)}
	m.Documents = make([]Entry, 0, len(sorted))
	for _, d := range sorted {
		m.Documents = append(m.Documents, Entry{
			Name:      cfg.BlobName(d.Path),
			Path:      d.Path,
			Rev:       d.Rev,
			SHA256:    d.SHA256(),
			Author:    d.Author,
			UpdatedAt: d.UpdatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	m.DocCount = len(m.Documents)

	sortedHist := append([]Rev(nil), history...)
	sort.Slice(sortedHist, func(i, j int) bool {
		if sortedHist[i].Path != sortedHist[j].Path {
			return sortedHist[i].Path < sortedHist[j].Path
		}
		return sortedHist[i].Rev < sortedHist[j].Rev
	})
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range sortedHist {
		line := struct {
			Path      string `json:"path"`
			Rev       int    `json:"rev"`
			SHA256    string `json:"sha256"`
			Content   string `json:"content,omitempty"` // empty for purged tombstones
			Author    string `json:"author,omitempty"`
			Reason    string `json:"reason,omitempty"`
			ValidFrom string `json:"valid_from"`
			ValidTo   string `json:"valid_to,omitempty"`
			Purged    bool   `json:"purged,omitempty"`
		}{r.Path, r.Rev, r.SHA256(), r.Content, r.Author, r.Reason,
			r.ValidFrom.UTC().Format(time.RFC3339Nano), "", r.Purged}
		if r.ValidTo != nil {
			line.ValidTo = r.ValidTo.UTC().Format(time.RFC3339Nano)
		}
		if err := enc.Encode(line); err != nil {
			return m, nil, err
		}
	}
	return m, buf.Bytes(), nil
}

// HistoryLine is one decoded revision from the history log.
type HistoryLine struct {
	Path      string `json:"path"`
	Rev       int    `json:"rev"`
	SHA256    string `json:"sha256"`
	Content   string `json:"content"`
	Author    string `json:"author"`
	Reason    string `json:"reason"`
	ValidFrom string `json:"valid_from"`
	ValidTo   string `json:"valid_to"`
	Purged    bool   `json:"purged"`
}

// DecodeHistory parses the history JSONL back into revisions.
func DecodeHistory(historyJSON []byte) ([]HistoryLine, error) {
	var out []HistoryLine
	dec := json.NewDecoder(bytes.NewReader(historyJSON))
	for {
		var l HistoryLine
		if err := dec.Decode(&l); err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

// TreeHash is a deterministic hash of the export's (path, rev, sha256) set.
// It changes when — and only when — the data changes, so an unchanged backup
// can skip a git commit. Documents must come from BuildExport (sorted).
func TreeHash(m Manifest) string {
	rows := make([][3]any, len(m.Documents))
	for i, e := range m.Documents {
		rows[i] = [3]any{e.Path, e.Rev, e.SHA256}
	}
	b, _ := json.Marshal(rows)
	return sha256Hex(string(b))
}

// Encrypt encrypts plaintext to the configured age recipients.
func (c Config) Encrypt(plaintext []byte) ([]byte, error) {
	recipients, err := c.parseRecipients()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipients...)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (c Config) parseRecipients() ([]age.Recipient, error) {
	joined := strings.TrimSpace(strings.Join(c.Recipients, "\n"))
	if joined == "" {
		return nil, fmt.Errorf("backup: no recipients configured (BACKUP_AGE_RECIPIENTS)")
	}
	return age.ParseRecipients(strings.NewReader(joined))
}

// Decrypt decrypts an age-encrypted blob with the identity in a file.
func Decrypt(identityFile string, ciphertext []byte) ([]byte, error) {
	f, err := os.Open(identityFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	identities, err := age.ParseIdentities(f)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(ciphertext), identities...)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// WriteStaging writes the encrypted blobs and manifest to dir and returns the
// tree hash. Plaintext never touches disk: content is encrypted in memory.
// It is the phase-1 "export + encrypt + write" flow; git persistence is added
// on top by the store layer.
func WriteStaging(cfg Config, dir, tenant string, docs []Doc, history []Rev) (string, error) {
	manifest, historyJSON, err := BuildExport(cfg, tenant, docs, history)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	write := func(name string, plaintext []byte) error {
		ct, err := cfg.Encrypt(plaintext)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, name), ct, 0o600)
	}
	for _, d := range docs {
		if err := write(cfg.BlobName(d.Path), []byte(d.Content)); err != nil {
			return "", fmt.Errorf("encrypt %s: %w", d.Path, err)
		}
	}
	if err := write(cfg.BlobName(HistoryKey), historyJSON); err != nil {
		return "", fmt.Errorf("encrypt history: %w", err)
	}
	mb, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	if err := write(cfg.BlobName(ManifestKey), mb); err != nil {
		return "", fmt.Errorf("encrypt manifest: %w", err)
	}
	return TreeHash(manifest), nil
}
