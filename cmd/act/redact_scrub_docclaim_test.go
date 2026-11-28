package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// act-d34152 (docs/redaction-design.md §6.1, §7, §10 U4): a second checkout
// that pulls a redaction deletes and rebuilds its index on its next read,
// after which nothing under its .act/ outside .git holds the string and it
// folds exactly like the redacting checkout. Helpers are prefixed `scrub`;
// the tracker and the redaction come from the `redCmd` helpers.

// scrubSecondCheckout makes checkout B of the tracker at bare through
// `act state import --from-remote`, its own host repo and node id.
func scrubSecondCheckout(t *testing.T, bare string) string {
	t.Helper()
	b := filepath.Join(t.TempDir(), "B")
	redCmdGit(t, "init", "-q", "-b", "main", b)
	redCmdGit(t, "-C", b, "config", "user.email", "scrub-b@example.com")
	redCmdGit(t, "-C", b, "config", "user.name", "Scrub B")
	redCmdGit(t, "-C", b, "config", "commit.gpgsign", "false")
	if out, stderr, code := runActIn(t, b, "state", "import", "--from-remote", bare, b, "--json"); code != 0 {
		t.Fatalf("act state import --from-remote: exit %d\nstdout=%s\nstderr=%s", code, out, stderr)
	}
	return b
}

// scrubActJSON runs act in dir, requires exit 0, and decodes stdout.
func scrubActJSON(t *testing.T, dir string, args ...string) map[string]any {
	t.Helper()
	out, stderr, code := runActIn(t, dir, args...)
	if code != 0 {
		t.Fatalf("act %v in %s: exit %d\nstdout=%s\nstderr=%s", args, dir, code, out, stderr)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("act %v: stdout is not one JSON object: %v\n%s", args, err, out)
	}
	return v
}

// scrubCanon re-encodes v with sorted keys (encoding/json sorts map keys),
// the `jq -S` of the design's comparison.
func scrubCanon(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestDocClaim_Redact_SecondCheckoutConverges(t *testing.T) {
	a, bare, id := redCmdSite(t, true)
	b := scrubSecondCheckout(t, bare)
	if out, stderr, code := runActIn(t, b, "list", "--no-fetch"); code != 0 {
		t.Fatalf("B act list: exit %d\n%s\n%s", code, out, stderr)
	}

	// Premise: B holds the string in its op files and in its index, so the
	// clean result below cannot be vacuous.
	bIndex := filepath.Join(b, ".act", "index.db")
	if raw, err := os.ReadFile(bIndex); err != nil || !bytes.Contains(raw, []byte(redCmdPlanted)) {
		t.Fatalf("premise: B's index.db does not hold the string after one read (read err %v); holders: %v", err, redCmdHolders(t, filepath.Join(b, ".act")))
	}
	if len(redCmdHolders(t, filepath.Join(b, ".act", "ops"))) == 0 {
		t.Fatal("premise: B's op files do not hold the string")
	}
	before, err := os.Stat(bIndex)
	if err != nil {
		t.Fatalf("stat B index: %v", err)
	}
	// A copy `act doctor --fix-index` would have kept: it holds the text too,
	// and the spec says a redaction removes it.
	malformed := filepath.Join(b, ".act", "index.db.malformed-1732800000000000000")
	if raw, err := os.ReadFile(bIndex); err != nil {
		t.Fatalf("read B index: %v", err)
	} else if err := os.WriteFile(malformed, raw, 0o644); err != nil {
		t.Fatalf("plant malformed copy: %v", err)
	}

	res, _, stdout, stderr, code := redCmdRedact(t, a, redCmdPatterns(t, redCmdPlanted))
	if code != 0 || !res.OK || !res.Published {
		t.Fatalf("A act redact: exit %d ok=%v published=%v\nstdout=%s\nstderr=%s", code, res.OK, res.Published, stdout, stderr)
	}

	// B syncs by plain git, which no act event announces, then reads once.
	redCmdGit(t, "-C", filepath.Join(b, ".act"), "pull", "-q", "--rebase", "origin", "main")
	if out, stderr, code := runActIn(t, b, "list", "--no-fetch"); code != 0 {
		t.Fatalf("B act list after pull: exit %d\n%s\n%s", code, out, stderr)
	}

	// The claim: B rebuilt its index — a new file, not the old one updated.
	after, err := os.Stat(bIndex)
	if err != nil {
		t.Fatalf("stat B index after read: %v", err)
	}
	if os.SameFile(before, after) {
		t.Fatal("B's index.db is the same file after the read: it was updated in place, not deleted and rebuilt")
	}
	if _, err := os.Stat(malformed); !os.IsNotExist(err) {
		t.Fatalf("B's kept index.db.malformed-* copy survived the read after the redaction (stat err %v)", err)
	}
	if got := redCmdHolders(t, filepath.Join(b, ".act")); len(got) != 0 {
		t.Fatalf("files under B/.act outside .git still hold the string: %v", got)
	}

	// And B folds exactly as A does.
	listA := scrubActJSON(t, a, "list", "--json", "--no-fetch")["issues"]
	listB := scrubActJSON(t, b, "list", "--json", "--no-fetch")["issues"]
	if ca, cb := scrubCanon(t, listA), scrubCanon(t, listB); ca != cb {
		t.Fatalf("act list --json .issues differs:\nA=%s\nB=%s", ca, cb)
	}
	showA := scrubActJSON(t, a, "show", id, "--json", "--no-fetch")
	showB := scrubActJSON(t, b, "show", id, "--json", "--no-fetch")
	delete(showA, "refresh")
	delete(showB, "refresh")
	if ca, cb := scrubCanon(t, showA), scrubCanon(t, showB); ca != cb {
		t.Fatalf("act show --json differs:\nA=%s\nB=%s", ca, cb)
	}
}
