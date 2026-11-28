package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aac/act/internal/op"
	"github.com/aac/act/internal/redaction"
)

// act-292a5a (docs/redaction-design.md §6.2, §6.4, §10 U5): what a peer
// does with an op file a redaction replaced — `act doctor`'s `redaction`
// check and the `act state export` guard — at the binary boundary. Every
// test redacts the planted string of redCmdSite with the real binary, then
// puts the old file back the way the design says it can come back.
// Helpers are prefixed `docRed`.

// docRedOriginals reads the op files of issue id that hold the planted
// string, before a redaction: path relative to .act/ -> bytes.
func docRedOriginals(t *testing.T, dir, id string) map[string][]byte {
	t.Helper()
	act := filepath.Join(dir, ".act")
	out := map[string][]byte{}
	for _, rel := range redCmdHolders(t, filepath.Join(act, "ops", id)) {
		rel = filepath.ToSlash(filepath.Join("ops", id, rel))
		b, err := os.ReadFile(filepath.Join(act, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		out[rel] = b
	}
	if len(out) == 0 {
		t.Fatalf("premise: no op file of %s holds the planted string", id)
	}
	return out
}

// docRedRedact runs `act redact` with the planted string and requires exit 0.
func docRedRedact(t *testing.T, dir string) {
	t.Helper()
	if res, _, _, stderr, code := redCmdRedact(t, dir, redCmdPatterns(t, redCmdPlanted)); code != 0 || !res.OK {
		t.Fatalf("act redact: exit %d, result %+v\nstderr=%s", code, res, stderr)
	}
}

// docRedFindings returns the findings of res with this check name.
func docRedFindings(res sp6Doctor, check string) []string {
	var out []string
	for _, f := range res.Findings {
		if f.Check == check {
			out = append(out, f.Severity+": "+f.Message)
		}
	}
	return out
}

// TestDocClaim_Redaction_DoctorReportsAndFixRemovesLeftover: the
// pre-redaction create op committed back into ops/ is one error
// redaction-leftover finding (exit 1) while `act show` still renders
// [redacted]; `act doctor --fix` deletes it, commits and publishes the
// removal, and a second run is clean. Also the help and flag text that
// describe this.
func TestDocClaim_Redaction_DoctorReportsAndFixRemovesLeftover(t *testing.T) {
	dir, bare, id := redCmdSite(t, true)
	act := filepath.Join(dir, ".act")
	origRel := strings.TrimPrefix(filepath.ToSlash(pass5CreateOp(t, dir, id)), filepath.ToSlash(act)+"/")
	orig, err := os.ReadFile(filepath.Join(act, filepath.FromSlash(origRel)))
	if err != nil {
		t.Fatal(err)
	}
	docRedRedact(t, dir)
	if res, code := sp6RunDoctor(t, dir); code != 0 || len(res.Findings) != 0 {
		t.Fatalf("doctor after a clean redaction: exit %d findings %v, want 0 and none", code, sp6Checks(res))
	}

	// The old file comes back in a commit.
	if err := os.WriteFile(filepath.Join(act, filepath.FromSlash(origRel)), orig, 0o644); err != nil {
		t.Fatal(err)
	}
	redCmdGit(t, "-C", act, "add", "--", origRel)
	redCmdGit(t, "-C", act, "commit", "-q", "--no-verify", "-m", "replay the old file")

	res, code := sp6RunDoctor(t, dir)
	left := docRedFindings(res, "redaction-leftover")
	if code != 1 || len(left) != 1 || !strings.HasPrefix(left[0], "error: ") {
		t.Fatalf("doctor with the old file back: exit %d, redaction-leftover %v; want exit 1 and one error finding (all: %v)", code, left, sp6Checks(res))
	}
	if !strings.Contains(left[0], origRel) || !strings.HasSuffix(left[0], "remove with 'act doctor --fix'") {
		t.Errorf("finding does not name %s and end with the remedy: %s", origRel, left[0])
	}
	for _, f := range res.Findings {
		if f.Severity == "error" && f.Check != "redaction-leftover" {
			t.Errorf("unexpected error finding: %+v", f)
		}
	}
	if out, _, _ := runActIn(t, dir, "doctor"); strings.Contains(out, redCmdPlanted) {
		t.Errorf("act doctor prints the planted string:\n%s", out)
	}
	show, _, _ := runActIn(t, dir, "show", id, "--no-fetch")
	if strings.Contains(show, redCmdPlanted) || !strings.Contains(show, "Statement for [redacted]") {
		t.Errorf("act show with the old file back does not render [redacted]:\n%s", show)
	}

	// --fix.
	res, code = sp6RunDoctor(t, dir, "--fix")
	left = docRedFindings(res, "redaction-leftover")
	if code != 0 || len(left) != 1 || !strings.HasPrefix(left[0], "warn: removed 1 superseded op file(s)") {
		t.Fatalf("doctor --fix: exit %d, redaction-leftover %v; want exit 0 and one warn 'removed 1 ...' (all: %v)", code, left, sp6Checks(res))
	}
	if _, err := os.Stat(filepath.Join(act, filepath.FromSlash(origRel))); !os.IsNotExist(err) {
		t.Errorf("%s still on disk after --fix (stat err %v)", origRel, err)
	}
	if tree := redCmdGit(t, "-C", act, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(tree, origRel) {
		t.Errorf("HEAD still tracks %s after --fix", origRel)
	}
	if subj := strings.TrimSpace(redCmdGit(t, "-C", act, "log", "-1", "--format=%s")); subj != "act-redact: removed 1 superseded op file(s)" {
		t.Errorf("HEAD subject = %q, want the removal commit", subj)
	}
	if redCmdOriginHolds(t, bare) {
		t.Errorf("origin's tree still holds the planted string: --fix did not publish the removal")
	}
	if res, code := sp6RunDoctor(t, dir); code != 0 || len(res.Findings) != 0 {
		t.Errorf("doctor after --fix: exit %d findings %v, want 0 and none", code, sp6Checks(res))
	}

	// The help and flag text.
	help, _, _ := runActIn(t, dir, "help", "redact")
	if !strings.Contains(redCmdOneLine(help), "'act doctor' reports an old file that reappears (redaction-leftover; 'act doctor --fix' removes it).") {
		t.Errorf("act help redact does not say doctor reports a returning old file:\n%s", help)
	}
	ops, _, _ := runActIn(t, dir, "help", "ops-model")
	if !strings.Contains(redCmdOneLine(ops), "as redaction-leftover, which 'act doctor --fix' deletes, committing and publishing the removal.") {
		t.Errorf("act help ops-model DOCTOR does not describe redaction-leftover:\n%s", ops)
	}
	_, flagHelp, _ := runActIn(t, dir, "doctor", "-h")
	if !strings.Contains(flagHelp, "nested-exclude/redaction-leftover findings") {
		t.Errorf("act doctor -h does not name redaction-leftover under --fix:\n%s", flagHelp)
	}
}

// TestDocClaim_Redaction_DoctorReportsConflict: a second redaction's copy of
// the same original, at the same generation, is one error
// redaction-conflict finding naming both files; --fix leaves both.
func TestDocClaim_Redaction_DoctorReportsConflict(t *testing.T) {
	dir, _, id := redCmdSite(t, false)
	act := filepath.Join(dir, ".act")
	createPath := pass5CreateOp(t, dir, id)
	orig, err := os.ReadFile(createPath)
	if err != nil {
		t.Fatal(err)
	}
	docRedRedact(t, dir)

	env, err := op.UnmarshalTolerant(orig)
	if err != nil {
		t.Fatal(err)
	}
	other, n, err := redaction.Apply(env, []string{"Wire from account"})
	if err != nil || n != 1 {
		t.Fatalf("apply: n=%d err=%v", n, err)
	}
	if other, err = redaction.Reissue(other, 1); err != nil {
		t.Fatal(err)
	}
	body, err := other.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(createPath), op.Filename(other)), body, 0o644); err != nil {
		t.Fatal(err)
	}
	bodies, _ := filepath.Glob(filepath.Join(filepath.Dir(createPath), "*-create.json"))
	if len(bodies) != 2 {
		t.Fatalf("create op files = %v, want two re-issued bodies", bodies)
	}

	for _, extra := range [][]string{{"--check", "redaction"}, {"--check", "redaction", "--fix"}} {
		out, stderr, code := runActIn(t, dir, append([]string{"doctor", "--json"}, extra...)...)
		var res sp6Doctor
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("doctor %v: %v\n%s\n%s", extra, err, out, stderr)
		}
		got := docRedFindings(res, "redaction-conflict")
		if code != 1 || len(got) != 1 || len(res.Findings) != 1 || !strings.HasPrefix(got[0], "error: ") {
			t.Fatalf("doctor %v: exit %d findings %v; want exit 1 and one error redaction-conflict", extra, code, sp6Checks(res))
		}
		for _, p := range bodies {
			rel, _ := filepath.Rel(act, p)
			if !strings.Contains(got[0], filepath.ToSlash(rel)) {
				t.Errorf("doctor %v: finding does not name %s: %s", extra, rel, got[0])
			}
			if _, err := os.Stat(p); err != nil {
				t.Errorf("doctor %v: %s gone: %v", extra, rel, err)
			}
		}
		if !strings.Contains(got[0], "two redactions re-issued this op independently and each may still hold the other's string; re-run each 'act redact' with its patterns file") {
			t.Errorf("doctor %v: finding lacks the remedy: %s", extra, got[0])
		}
	}
	ops, _, _ := runActIn(t, dir, "help", "ops-model")
	if !strings.Contains(redCmdOneLine(ops), "as redaction-conflict, which --fix leaves alone: re-run each 'act redact' with its patterns file.") {
		t.Errorf("act help ops-model DOCTOR does not describe redaction-conflict:\n%s", ops)
	}
}

// TestDocClaim_Redact_HarvestSkipsSupersededFiles: a copy of the tracker
// made before the redaction still holds the original op files. `act state
// export` from it skips them with reason superseded_by_redaction, so the
// host never holds the string again, while an op written in the copy
// afterwards is still exported.
func TestDocClaim_Redact_HarvestSkipsSupersededFiles(t *testing.T) {
	dir, _, id := redCmdSite(t, false)
	act := filepath.Join(dir, ".act")
	origs := docRedOriginals(t, dir, id)

	worker := imxEmptyHost(t)
	if out, stderr, code := runActIn(t, dir, "state", "import", worker, "--json"); code != 0 {
		t.Fatalf("state import: exit %d\n%s\n%s", code, out, stderr)
	}
	// Path proof: before the redaction the same files are already present.
	before := docRedExport(t, dir, worker)
	for rel := range origs {
		if r := before.reason(strings.TrimPrefix(rel, "ops/")); r != "already_present" {
			t.Fatalf("premise: before the redaction %s is %q, want already_present (%+v)", rel, r, before)
		}
	}

	docRedRedact(t, dir)
	newID := createIssue(t, worker, "Written in the copy after the redaction")

	res := docRedExport(t, dir, worker)
	for rel := range origs {
		if r := res.reason(strings.TrimPrefix(rel, "ops/")); r != "superseded_by_redaction" {
			t.Errorf("%s: skipped reason %q, want superseded_by_redaction (%+v)", rel, r, res)
		}
	}
	if len(res.Harvested) != 1 || !strings.HasPrefix(res.Harvested[0], newID+"/") {
		t.Errorf("harvested_ops = %v, want only the op written in the copy (%s)", res.Harvested, newID)
	}
	if h := redCmdHolders(t, act); len(h) != 0 {
		t.Errorf("after the export, files under the host's .act/ hold the planted string: %v", h)
	}
	if out, _, _ := runActIn(t, dir, "show", newID, "--no-fetch"); !strings.Contains(out, "Written in the copy") {
		t.Errorf("the copy's new issue did not arrive:\n%s", out)
	}

	help, _, _ := runActIn(t, dir, "help")
	_, stateHelp, _ := runActIn(t, dir, "state", "export", "-h")
	for what, text := range map[string]string{"act help": help, "act state export -h": stateHelp} {
		if !strings.Contains(redCmdOneLine(text), "superseded_by_redaction") {
			t.Errorf("%s does not name the superseded_by_redaction skip reason:\n%s", what, text)
		}
	}
}

// docRedExportResult is the part of `act state export --json` these tests
// read.
type docRedExportResult struct {
	Harvested []string `json:"harvested_ops"`
	Skipped   []struct {
		Path   string `json:"path"`
		Reason string `json:"reason"`
	} `json:"skipped_ops"`
}

func (r docRedExportResult) reason(rel string) string {
	for _, s := range r.Skipped {
		if filepath.ToSlash(s.Path) == rel {
			return s.Reason
		}
	}
	return ""
}

// docRedExport runs `act state export <worker> --json` in dir.
func docRedExport(t *testing.T, dir, worker string) docRedExportResult {
	t.Helper()
	out, stderr, code := runActIn(t, dir, "state", "export", worker, "--json")
	if code != 0 {
		t.Fatalf("state export: exit %d\n%s\n%s", code, out, stderr)
	}
	var res docRedExportResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("state export: %v\n%s", err, out)
	}
	return res
}
