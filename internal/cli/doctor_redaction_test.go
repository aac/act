package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aac/act/internal/config"
	"github.com/aac/act/internal/op"
	"github.com/aac/act/internal/redaction"
)

// act-292a5a (docs/redaction-design.md §6.4, §10 U5): the `redaction` doctor
// check, per check positive and negative (spec §7.6). Each test redacts a
// planted string with RunRedact, then puts back on disk the shape the check
// exists to find. Helpers are prefixed `docRed`.

const docRedPlanted = "PLANTED-4417-9902-7731"

// docRedSite makes a tracker with one issue whose create op holds the planted
// string and redacts it. It returns the repo root, the issue id, and the
// pre-redaction create op file: its path relative to .act/ and its bytes.
func docRedSite(t *testing.T) (root, id, origRel string, origBody []byte) {
	t.Helper()
	root = makeCreateRepo(t)
	out, code := RunCreate(root, CreateOptions{
		Title:       "Statement for " + docRedPlanted,
		Description: "Wire from account " + docRedPlanted + ".",
		Type:        "task",
	})
	if code != 0 {
		t.Fatalf("create: exit %d: %+v", code, out)
	}
	id = out.(CreateResult).ID
	paths := config.Layout(root)
	matches, _ := filepath.Glob(filepath.Join(paths.Ops, id, "*", "*-create.json"))
	if len(matches) != 1 {
		t.Fatalf("create op files = %v, want one", matches)
	}
	origBody, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	origRel = docRedRel(t, paths.Root, matches[0])

	res, rcode := RunRedact(root, RedactOptions{Patterns: []string{docRedPlanted}, Stderr: io.Discard})
	if rcode != 0 {
		t.Fatalf("redact: exit %d: %+v", rcode, res)
	}
	if _, err := os.Stat(matches[0]); !os.IsNotExist(err) {
		t.Fatalf("redact left the original create op in place (stat err %v)", err)
	}
	return root, id, origRel, origBody
}

func docRedRel(t *testing.T, base, p string) string {
	t.Helper()
	rel, err := filepath.Rel(base, p)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(rel)
}

func docRedWrite(t *testing.T, p string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// docRedDoctor runs the redaction check alone and returns its findings.
func docRedDoctor(t *testing.T, root string, fix bool) ([]Finding, int) {
	t.Helper()
	out, code := RunDoctor(root, DoctorOptions{Check: CheckRedaction, Fix: fix})
	res, ok := out.(DoctorResult)
	if !ok {
		t.Fatalf("doctor output %T: %+v", out, out)
	}
	for _, f := range res.Findings {
		if strings.Contains(f.Message, docRedPlanted) {
			t.Errorf("finding prints the redacted string: %+v", f)
		}
	}
	return res.Findings, code
}

// docRedShowJSON renders `act show <id> --json` as a string.
func docRedShowJSON(t *testing.T, root, id string) string {
	t.Helper()
	out, code := RunShow(root, ShowOptions{ID: id, AsJSON: true})
	if code != 0 {
		t.Fatalf("show: exit %d: %+v", code, out)
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestDoctor_RedactionLeftover_PositiveAndNegative: after a clean redaction
// the check is silent. With the pre-redaction create op committed back into
// ops/ and a copy set aside under .failed-ops/, it reports one
// redaction-leftover finding for the issue naming both files, exit 1, while
// the fold still ignores the old file. --fix removes both, commits the
// tracked one's removal, and a second run is clean.
func TestDoctor_RedactionLeftover_PositiveAndNegative(t *testing.T) {
	root, id, origRel, origBody := docRedSite(t)
	paths := config.Layout(root)

	// Negative.
	if fs, code := docRedDoctor(t, root, false); code != 0 || len(fs) != 0 {
		t.Fatalf("clean redaction: exit %d findings %+v, want 0 and none", code, fs)
	}

	// Positive: the old file is back, tracked, and a quarantined copy too.
	docRedWrite(t, filepath.Join(paths.Root, filepath.FromSlash(origRel)), origBody)
	mustGit(t, paths.Root, "add", "--", origRel)
	mustGit(t, paths.Root, "commit", "-q", "--no-verify", "-m", "replay the old file")
	quarRel := ".failed-ops/20261128T000000Z/" + origRel
	docRedWrite(t, filepath.Join(paths.Root, filepath.FromSlash(quarRel)), origBody)

	fs, code := docRedDoctor(t, root, false)
	if code != 1 || len(fs) != 1 {
		t.Fatalf("leftover: exit %d findings %+v, want exit 1 and one finding", code, fs)
	}
	f := fs[0]
	if f.Check != CheckRedactionLeftover || f.Severity != "error" || f.IssueID != id {
		t.Errorf("finding = %+v, want an error redaction-leftover for %s", f, id)
	}
	for _, want := range []string{origRel, quarRel, "2 op file(s)", "remove with 'act doctor --fix'"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("finding message lacks %q: %s", want, f.Message)
		}
	}
	if s := docRedShowJSON(t, root, id); strings.Contains(s, docRedPlanted) || !strings.Contains(s, "[redacted]") {
		t.Errorf("show with the leftover present: want [redacted] and not the planted string: %s", s)
	}

	// --fix.
	fs, code = docRedDoctor(t, root, true)
	if code != 0 || len(fs) != 1 || fs[0].Check != CheckRedactionLeftover || fs[0].Severity != "warn" ||
		!strings.Contains(fs[0].Message, "removed 2 superseded op file(s)") {
		t.Fatalf("--fix: exit %d findings %+v, want exit 0 and one warn 'removed 2 superseded op file(s)'", code, fs)
	}
	for _, rel := range []string{origRel, quarRel} {
		if _, err := os.Stat(filepath.Join(paths.Root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("%s still on disk after --fix (stat err %v)", rel, err)
		}
	}
	if tree := mustGitOutput(t, paths.Root, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(tree, origRel) {
		t.Errorf("HEAD still tracks %s after --fix:\n%s", origRel, tree)
	}
	if subj := strings.TrimSpace(mustGitOutput(t, paths.Root, "log", "-1", "--format=%s")); subj != "act-redact: removed 1 superseded op file(s)" {
		t.Errorf("HEAD subject = %q, want the removal commit", subj)
	}
	if st := strings.TrimSpace(mustGitOutput(t, paths.Root, "status", "--porcelain", "--", "ops")); st != "" {
		t.Errorf("ops/ not clean after --fix:\n%s", st)
	}

	if fs, code := docRedDoctor(t, root, false); code != 0 || len(fs) != 0 {
		t.Errorf("after --fix: exit %d findings %+v, want 0 and none", code, fs)
	}
}

// TestDoctor_RedactionConflict_PositiveAndNegative: a slot holding two
// different bodies at the same generation — a second redaction re-issued the
// original independently (§6.3) — is one redaction-conflict finding naming
// both files, exit 1, and --fix leaves both in place.
func TestDoctor_RedactionConflict_PositiveAndNegative(t *testing.T) {
	root, id, origRel, origBody := docRedSite(t)
	paths := config.Layout(root)

	if fs, code := docRedDoctor(t, root, false); code != 0 || len(fs) != 0 {
		t.Fatalf("clean redaction: exit %d findings %+v, want 0 and none", code, fs)
	}

	// The other redaction: the original with a different string removed,
	// at generation 1 like the one already there.
	orig, err := op.UnmarshalTolerant(origBody)
	if err != nil {
		t.Fatal(err)
	}
	other, n, err := redaction.Apply(orig, []string{"Wire from account"})
	if err != nil || n != 1 {
		t.Fatalf("apply: n=%d err=%v", n, err)
	}
	other, err = redaction.Reissue(other, 1)
	if err != nil {
		t.Fatal(err)
	}
	body, err := other.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	otherRel := filepath.ToSlash(filepath.Join(filepath.Dir(origRel), op.Filename(other)))
	docRedWrite(t, filepath.Join(paths.Root, filepath.FromSlash(otherRel)), body)
	mine, _ := filepath.Glob(filepath.Join(paths.Root, filepath.Dir(origRel), "*-create.json"))
	if len(mine) != 2 {
		t.Fatalf("create op files = %v, want the two re-issued bodies", mine)
	}

	for _, fix := range []bool{false, true} {
		fs, code := docRedDoctor(t, root, fix)
		if code != 1 || len(fs) != 1 {
			t.Fatalf("fix=%v: exit %d findings %+v, want exit 1 and one finding", fix, code, fs)
		}
		f := fs[0]
		if f.Check != CheckRedactionConflict || f.Severity != "error" || f.IssueID != id {
			t.Errorf("fix=%v: finding = %+v, want an error redaction-conflict for %s", fix, f, id)
		}
		for _, p := range mine {
			if rel := docRedRel(t, paths.Root, p); !strings.Contains(f.Message, rel) {
				t.Errorf("fix=%v: message does not name %s: %s", fix, rel, f.Message)
			}
		}
		if !strings.Contains(f.Message, "re-run each 'act redact' with its patterns file") {
			t.Errorf("fix=%v: message lacks the remedy: %s", fix, f.Message)
		}
		for _, p := range mine {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("fix=%v: %s gone: %v", fix, p, err)
			}
		}
	}
}

// TestDoctor_RedactionCheck_NeverRedactedTrackerIsSilent: a tracker with no
// redact record and an unmarked byte-identical copy of an op at a second
// path (the colon/dash shape of real trackers) reports nothing.
func TestDoctor_RedactionCheck_NeverRedactedTrackerIsSilent(t *testing.T) {
	root := makeCreateRepo(t)
	id := mustCreate(t, root, "A")
	paths := config.Layout(root)
	matches, _ := filepath.Glob(filepath.Join(paths.Ops, id, "*", "*-create.json"))
	if len(matches) != 1 {
		t.Fatalf("create op files = %v", matches)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	docRedWrite(t, filepath.Join(filepath.Dir(matches[0]), "copy-"+filepath.Base(matches[0])), body)
	if fs, code := docRedDoctor(t, root, false); code != 0 || len(fs) != 0 {
		t.Errorf("exit %d findings %+v, want 0 and none", code, fs)
	}
}

// TestDoctor_RedactionLeftover_FixTakesPathsLiterally: a leftover whose file
// name holds a glob character (`x*.json`) is removed by --fix without git
// matching a tracked sibling the glob would cover (`xsibling.json`): the
// sibling stays tracked and unchanged.
func TestDoctor_RedactionLeftover_FixTakesPathsLiterally(t *testing.T) {
	root, id, origRel, origBody := docRedSite(t)
	paths := config.Layout(root)
	month := filepath.Dir(origRel)

	records, _ := filepath.Glob(filepath.Join(paths.Ops, id, "*", "*-redact.json"))
	if len(records) != 1 {
		t.Fatalf("redact records = %v, want one", records)
	}
	sibBody, err := os.ReadFile(records[0])
	if err != nil {
		t.Fatal(err)
	}
	globRel := filepath.ToSlash(filepath.Join(month, "x*.json"))
	sibRel := filepath.ToSlash(filepath.Join(month, "xsibling.json"))
	docRedWrite(t, filepath.Join(paths.Root, filepath.FromSlash(globRel)), origBody)
	docRedWrite(t, filepath.Join(paths.Root, filepath.FromSlash(sibRel)), sibBody)
	mustGit(t, paths.Root, "add", "--", ":(literal)"+globRel, ":(literal)"+sibRel)
	mustGit(t, paths.Root, "commit", "-q", "--no-verify", "-m", "plant")

	// Path proof: as an ordinary pathspec the leftover's name covers both.
	if got := mustGitOutput(t, paths.Root, "ls-files", "--", globRel); !strings.Contains(got, sibRel) {
		t.Fatalf("premise: pathspec %q does not match %s: %q", globRel, sibRel, got)
	}

	fs, code := docRedDoctor(t, root, false)
	if code != 1 || len(fs) != 1 || !strings.Contains(fs[0].Message, globRel) || strings.Contains(fs[0].Message, sibRel) {
		t.Fatalf("before --fix: exit %d findings %+v, want one leftover naming only %s", code, fs, globRel)
	}
	fs, code = docRedDoctor(t, root, true)
	if code != 0 || len(fs) != 1 || !strings.Contains(fs[0].Message, "removed 1 superseded op file(s)") {
		t.Fatalf("--fix: exit %d findings %+v, want exit 0 and 'removed 1 superseded op file(s)'", code, fs)
	}
	if _, err := os.Stat(filepath.Join(paths.Root, filepath.FromSlash(globRel))); !os.IsNotExist(err) {
		t.Errorf("%s still on disk after --fix (stat err %v)", globRel, err)
	}
	if got, err := os.ReadFile(filepath.Join(paths.Root, filepath.FromSlash(sibRel))); err != nil || string(got) != string(sibBody) {
		t.Errorf("sibling %s changed or gone after --fix (err %v)", sibRel, err)
	}
	tree := mustGitOutput(t, paths.Root, "ls-tree", "-r", "--name-only", "HEAD")
	if !strings.Contains(tree, sibRel) {
		t.Errorf("sibling %s no longer tracked at HEAD after --fix:\n%s", sibRel, tree)
	}
	if strings.Contains(tree, globRel) {
		t.Errorf("%s still tracked at HEAD after --fix", globRel)
	}
	if st := mustGitOutput(t, paths.Root, "status", "--porcelain", "--", "ops"); st != "" {
		t.Errorf("ops/ not clean after --fix:\n%s", st)
	}
}

// TestDocClaim_Redaction_SkippedWhenFoldFails: the check needs the op files
// to parse, so on a store whose fold fails `--check redaction` reports the
// fold failure alone, and the check is not among those that still run.
func TestDocClaim_Redaction_SkippedWhenFoldFails(t *testing.T) {
	root, _ := folderrSeedStore(t)
	res, code := folderrRun(t, root, DoctorOptions{Check: CheckRedaction})
	if code != 1 || len(res.Findings) != 1 || res.Findings[0].Check != CheckFoldError {
		t.Errorf("--check redaction on a failed fold: exit %d findings %+v, want exit 1 and one fold-error finding", code, res.Findings)
	}
	if runsAfterFoldError(CheckRedaction) {
		t.Errorf("redaction is listed as running after a fold failure")
	}
}
