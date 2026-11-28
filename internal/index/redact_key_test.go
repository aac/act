package index

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/aac/act/internal/fold"
	"github.com/aac/act/internal/hlc"
	"github.com/aac/act/internal/op"
)

// act-d34152 (docs/redaction-design.md §7, §10 U4): when a `redact` record
// op lands, the index and the other derived files are deleted and rebuilt,
// not updated in place. Helpers are prefixed `scrub`.

// scrubSeedRedactRecord writes a `redact` record op for issue id into the
// ops tree, under a name ending -redact.json, the way `act redact` does.
func scrubSeedRedactRecord(t *testing.T, opsRoot, id string, wallMs int64) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ops_rewritten": 1, "replacements": 1})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	env := op.Envelope{
		OpVersion:     op.CurrentOpVersion,
		SchemaVersion: op.CurrentSchemaVersion,
		WriterVersion: op.WriterVersion,
		OpType:        "redact",
		IssueID:       id,
		Payload:       body,
		HLC:           hlc.HLC{Wall: wallMs, Logical: 0, NodeID: "0123abcd"},
		NodeID:        "0123abcd",
	}
	raw, err := env.Marshal()
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	dir := filepath.Join(opsRoot, id, "2026-04")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	p := filepath.Join(dir, "2026-04-01T00-00-00.000Z-0badf00d-redact.json")
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

// scrubPlantSentinel creates a table no rebuild ever writes or clears. Only a
// new database file is without it.
func scrubPlantSentinel(t *testing.T, idx *Index) {
	t.Helper()
	if _, err := idx.DB().Exec(`CREATE TABLE scrub_sentinel (x TEXT); INSERT INTO scrub_sentinel VALUES ('old file')`); err != nil {
		t.Fatalf("create sentinel table: %v", err)
	}
}

// scrubHasSentinel reports whether the sentinel table is in the database the
// handle now refers to.
func scrubHasSentinel(t *testing.T, idx *Index) bool {
	t.Helper()
	var n int
	if err := idx.DB().QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'scrub_sentinel'`,
	).Scan(&n); err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	return n > 0
}

// TestRedactKey_ChangeRecreatesTheIndexFile: a redact record appearing under
// ops makes the next EnsureCurrent delete the index file and build a new one
// — the sentinel table planted in the old file is gone — and record the
// redact key, so the read after it rebuilds nothing.
func TestRedactKey_ChangeRecreatesTheIndexFile(t *testing.T) {
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops")
	seedCreateOp(t, ops, "act-aaaa", "alpha", 1700000000000)
	idx := openIndexAt(t, dir)
	if _, err := idx.EnsureCurrent(ops); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if got := idx.readRedactKey(); got != "" {
		t.Fatalf("redact_key before any redaction = %q, want empty", got)
	}
	scrubPlantSentinel(t, idx)
	checkpoint := filepath.Join(dir, "fold-checkpoint.json")
	if err := os.WriteFile(checkpoint, []byte(`{"old":"checkpoint"}`), 0o644); err != nil {
		t.Fatalf("write checkpoint: %v", err)
	}

	scrubSeedRedactRecord(t, ops, "act-aaaa", 1700000001000)
	rebuilt, err := idx.EnsureCurrent(ops)
	if err != nil {
		t.Fatalf("EnsureCurrent after a redact record: %v", err)
	}
	if !rebuilt {
		t.Fatal("EnsureCurrent reported no rebuild after a redact record landed")
	}
	if scrubHasSentinel(t, idx) {
		t.Fatal("the sentinel table survived: the index was updated in place, not recreated")
	}
	if _, err := os.Stat(checkpoint); !os.IsNotExist(err) {
		t.Fatalf("fold-checkpoint.json survived the scrub (stat err = %v)", err)
	}
	sigs, err := fold.OpsSignatures(ops)
	if err != nil {
		t.Fatalf("signatures: %v", err)
	}
	if sigs.RedactKey == "" {
		t.Fatal("OpsSignatures returned an empty RedactKey for a tree holding a -redact.json file")
	}
	if got := idx.readRedactKey(); got != sigs.RedactKey {
		t.Fatalf("redact_key = %q, want the tree's %q", got, sigs.RedactKey)
	}
	if n := countIssues(t, idx); n != 1 {
		t.Fatalf("rebuilt index holds %d issues, want 1", n)
	}

	// The key now matches: nothing is rebuilt, and a table planted in the
	// new file stays (no second scrub).
	scrubPlantSentinel(t, idx)
	rebuilt, err = idx.EnsureCurrent(ops)
	if err != nil {
		t.Fatalf("second EnsureCurrent: %v", err)
	}
	if rebuilt {
		t.Fatal("second EnsureCurrent rebuilt with the redact key unchanged")
	}
	if !scrubHasSentinel(t, idx) {
		t.Fatal("second EnsureCurrent scrubbed with the redact key unchanged")
	}

	// A fresh handle on the same file agrees: the key is in the database.
	_ = idx.Close()
	again := openIndexAt(t, dir)
	rebuilt, err = again.EnsureCurrent(ops)
	if err != nil {
		t.Fatalf("EnsureCurrent on a reopened handle: %v", err)
	}
	if rebuilt || !scrubHasSentinel(t, again) {
		t.Fatalf("reopened handle rebuilt=%v sentinel=%v; want no rebuild and the sentinel kept", rebuilt, scrubHasSentinel(t, again))
	}
}

// TestRedactKey_DirectRebuildDoesNotAdvanceKey: Rebuild rewrites rows inside
// the existing file, so it must not record the tree's redact key — that
// would mark a file whose free pages may still hold the text as clean and
// switch off the scrub. A Rebuild that runs across a redaction leaves the
// key where it was, and the next EnsureCurrent still recreates the file.
func TestRedactKey_DirectRebuildDoesNotAdvanceKey(t *testing.T) {
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops")
	seedCreateOp(t, ops, "act-aaaa", "alpha", 1700000000000)
	idx := openIndexAt(t, dir)
	if _, err := idx.EnsureCurrent(ops); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if _, err := idx.DB().Exec(`CREATE TABLE scrub_sentinel (x TEXT); INSERT INTO scrub_sentinel VALUES ('PLANTED-4417-9902-7731')`); err != nil {
		t.Fatalf("create sentinel table: %v", err)
	}

	scrubSeedRedactRecord(t, ops, "act-aaaa", 1700000001000)
	if err := idx.Rebuild(ops); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if got := idx.readRedactKey(); got != "" {
		t.Fatalf("a direct Rebuild advanced redact_key to %q without scrubbing the file", got)
	}
	if !scrubHasSentinel(t, idx) {
		t.Fatal("precondition: Rebuild is expected to update in place; the sentinel is already gone")
	}

	rebuilt, err := idx.EnsureCurrent(ops)
	if err != nil {
		t.Fatalf("EnsureCurrent after the direct Rebuild: %v", err)
	}
	if !rebuilt || scrubHasSentinel(t, idx) {
		t.Fatalf("EnsureCurrent after a direct Rebuild: rebuilt=%v sentinel kept=%v; want the file recreated", rebuilt, scrubHasSentinel(t, idx))
	}
	sigs, err := fold.OpsSignatures(ops)
	if err != nil {
		t.Fatalf("signatures: %v", err)
	}
	if got := idx.readRedactKey(); got != sigs.RedactKey {
		t.Fatalf("redact_key after the scrub = %q, want %q", got, sigs.RedactKey)
	}
}

// TestRedactKey_NoRecordsNeverScrubs: on a tree with no redact record the key
// is empty on both sides, so ordinary changes refresh the existing file and
// never delete it.
func TestRedactKey_NoRecordsNeverScrubs(t *testing.T) {
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops")
	seedCreateOp(t, ops, "act-aaaa", "alpha", 1700000000000)
	idx := openIndexAt(t, dir)
	if _, err := idx.EnsureCurrent(ops); err != nil {
		t.Fatalf("prime: %v", err)
	}
	scrubPlantSentinel(t, idx)

	seedCreateOp(t, ops, "act-bbbb", "beta", 1700000002000)
	rebuilt, err := idx.EnsureCurrent(ops)
	if err != nil {
		t.Fatalf("EnsureCurrent: %v", err)
	}
	if !rebuilt {
		t.Fatal("EnsureCurrent did not pick up a new op")
	}
	if n := countIssues(t, idx); n != 2 {
		t.Fatalf("issues = %d, want 2", n)
	}
	if err := idx.Rebuild(ops); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if !scrubHasSentinel(t, idx) {
		t.Fatal("the index file was recreated on a tree with no redact record")
	}
	sigs, err := fold.OpsSignatures(ops)
	if err != nil {
		t.Fatalf("signatures: %v", err)
	}
	if sigs.RedactKey != "" {
		t.Fatalf("RedactKey = %q on a tree with no redact record, want empty", sigs.RedactKey)
	}
	if got := idx.readRedactKey(); got != "" {
		t.Fatalf("redact_key = %q, want empty", got)
	}
}

// scrubTouch writes a small file at rel under root, creating directories.
func scrubTouch(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// scrubListFiles returns every regular file under root, slash-separated and
// relative, sorted.
func scrubListFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	sort.Strings(out)
	return out
}

// TestScrubDerived_RemovesExactlyTheDerivedSet: every file of §7's list is
// removed from the state root, and nothing else is — not act's other working
// files, not op files, not a derived name below the top level, not a
// directory.
func TestScrubDerived_RemovesExactlyTheDerivedSet(t *testing.T) {
	root := t.TempDir()
	derived := []string{
		"index.db",
		"index.db-wal",
		"index.db-shm",
		"index.db-journal",
		"index.db.malformed-1732800000000000000",
		".doctor-rebuild.db",
		".doctor-rebuild.db-wal",
		".doctor-rebuild.db-shm",
		"fold-checkpoint.json",
		"fold-checkpoint.json.tmp",
		".slow-writes",
	}
	kept := []string{
		".pending-pushes",
		".write.lock",
		".sync-log",
		".bootstrap-meta.json",
		"config.json",
		"hooks/post-create",
		"ops/act-aaaa/2026-04/act-aaaa-create.json",
		"ops/index.db",
		".failed-ops/.slow-writes",
		"snapshots/fold-checkpoint.json",
		"index.db.malformed-dir/inner",
	}
	for _, rel := range append(append([]string{}, derived...), kept...) {
		scrubTouch(t, root, rel)
	}

	if err := ScrubDerived(root); err != nil {
		t.Fatalf("ScrubDerived: %v", err)
	}
	got := scrubListFiles(t, root)
	want := append([]string{}, kept...)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("files after scrub:\n got %q\nwant %q", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("files after scrub:\n got %q\nwant %q", got, want)
		}
	}

	// Idempotent, and a missing state root is not an error.
	if err := ScrubDerived(root); err != nil {
		t.Fatalf("second ScrubDerived: %v", err)
	}
	if err := ScrubDerived(filepath.Join(root, "absent")); err != nil {
		t.Fatalf("ScrubDerived on a missing root: %v", err)
	}

	// A derived file that cannot be removed is an error, not a silent skip.
	if os.Geteuid() != 0 {
		locked := t.TempDir()
		scrubTouch(t, locked, "index.db")
		if err := os.Chmod(locked, 0o555); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		if err := ScrubDerived(locked); err == nil {
			t.Fatal("ScrubDerived returned nil with index.db not removable")
		}
	}
}
