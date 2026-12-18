package backup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func testConfig(t *testing.T) (Config, string) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(f, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{NameKey: []byte("test-name-key"), Recipients: []string{id.Recipient().String()}}, f
}

func sampleDocs() []Doc {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	return []Doc{
		{Path: "company/b.md", Rev: 2, Content: "# B\nsecond", Author: "alice", UpdatedAt: base.Add(time.Hour)},
		{Path: "company/a.md", Rev: 1, Content: "# A\nfirst", Author: "bob", UpdatedAt: base},
	}
}

func sampleHistory() []Rev {
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	v2 := base.Add(2 * time.Hour)
	return []Rev{
		{Path: "company/a.md", Rev: 1, Content: "# A\nfirst", Author: "bob", ValidFrom: base},
		{Path: "company/b.md", Rev: 1, Content: "# B\nfirst", Author: "alice", ValidFrom: base, ValidTo: &v2},
		{Path: "company/b.md", Rev: 2, Content: "# B\nsecond", Author: "alice", ValidFrom: v2},
	}
}

func TestBlobNameDoesNotLeakPath(t *testing.T) {
	cfg, _ := testConfig(t)
	a := cfg.BlobName("company/hr/private-policy.md")
	b := cfg.BlobName("company/eng/runbook.md")
	if a == b {
		t.Fatalf("distinct paths collided: %s", a)
	}
	for _, name := range []string{a, b} {
		if len(name) != 64 {
			t.Fatalf("blob name not hex sha256 (len %d): %s", len(name), name)
		}
		if strings.ContainsAny(name, "/.") || strings.Contains(name, "policy") || strings.Contains(name, "runbook") {
			t.Fatalf("blob name leaks path: %s", name)
		}
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	cfg, identityFile := testConfig(t)
	plain := []byte("# A\nfirst\n\na distinctive secret paragraph that must not appear in ciphertext\n")
	ct, err := cfg.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("distinctive secret paragraph")) {
		t.Fatal("ciphertext contains plaintext")
	}
	got, err := Decrypt(identityFile, ct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round trip mismatch: %q", got)
	}
}

func TestBuildExportDeterministic(t *testing.T) {
	cfg, _ := testConfig(t)
	docs, hist := sampleDocs(), sampleHistory()
	m1, h1, err := BuildExport(cfg, "acme", docs, hist)
	if err != nil {
		t.Fatal(err)
	}
	m2, h2, err := BuildExport(cfg, "acme", docs, hist)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatal("manifest not deterministic")
	}
	if !bytes.Equal(h1, h2) {
		t.Fatal("history not deterministic")
	}
	if m1.Documents[0].Path != "company/a.md" || m1.Documents[1].Path != "company/b.md" {
		t.Fatalf("docs not sorted by path: %+v", m1.Documents)
	}
	if m1.DocCount != 2 {
		t.Fatalf("doc count: %d", m1.DocCount)
	}
	if TreeHash(m1) != TreeHash(m2) {
		t.Fatal("tree hash not stable for identical data")
	}
	// History is JSONL, one line per revision, sorted by (path, rev).
	lines := strings.Split(strings.TrimSpace(string(h1)), "\n")
	if len(lines) != 3 {
		t.Fatalf("history lines: %d", len(lines))
	}
}

func TestTreeHashChangesWithData(t *testing.T) {
	cfg, _ := testConfig(t)
	docs := sampleDocs()
	m1, _, err := BuildExport(cfg, "acme", docs, sampleHistory())
	if err != nil {
		t.Fatal(err)
	}
	docs2 := sampleDocs()
	docs2[1].Content = "# A\nchanged" // company/a.md
	m2, _, err := BuildExport(cfg, "acme", docs2, sampleHistory())
	if err != nil {
		t.Fatal(err)
	}
	if TreeHash(m1) == TreeHash(m2) {
		t.Fatal("tree hash did not change with content")
	}
}

func TestWriteStaging(t *testing.T) {
	cfg, identityFile := testConfig(t)
	dir := t.TempDir()
	docs, hist := sampleDocs(), sampleHistory()
	treeHash, err := WriteStaging(cfg, dir, "acme", docs, hist)
	if err != nil {
		t.Fatal(err)
	}
	if treeHash == "" {
		t.Fatal("empty tree hash")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 { // 2 docs + history + manifest
		t.Fatalf("expected 4 blobs, got %d", len(entries))
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "company") || strings.HasSuffix(e.Name(), ".md") {
			t.Fatalf("filename leaks path: %s", e.Name())
		}
	}
	manifestBlob, err := os.ReadFile(filepath.Join(dir, cfg.BlobName(ManifestKey)))
	if err != nil {
		t.Fatal(err)
	}
	mb, err := Decrypt(identityFile, manifestBlob)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatal(err)
	}
	if m.Tenant != "acme" || m.DocCount != 2 {
		t.Fatalf("bad manifest: %+v", m)
	}
	docBlob, err := os.ReadFile(filepath.Join(dir, cfg.BlobName("company/a.md")))
	if err != nil {
		t.Fatal(err)
	}
	content, err := Decrypt(identityFile, docBlob)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "# A\nfirst" {
		t.Fatalf("doc content: %q", content)
	}
	// Re-running with the same data yields the same tree hash.
	th2, err := WriteStaging(cfg, dir, "acme", docs, hist)
	if err != nil {
		t.Fatal(err)
	}
	if th2 != treeHash {
		t.Fatal("tree hash changed on re-run with identical data")
	}
}
