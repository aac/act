package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aac/act/internal/config"
	"github.com/aac/act/internal/fold"
	"github.com/aac/act/internal/gitops"
	"github.com/aac/act/internal/op"
)

// The `redaction` doctor check (docs/redaction-design.md §6.4). A redaction
// re-issues op files and deletes the originals; the fold's slot rule makes
// an original that is still on disk inert, but its bytes hold the text the
// redaction removed and, if tracked, the next push carries them. This check
// reports such files and two redactions that re-issued one op independently.
//
// It is scoped to issues holding a `*-redact.json` record, found by file
// name, so a tracker that has never redacted pays for one directory walk
// and parses nothing. Slot membership comes from fold.SlotState and
// fold.Superseded, so what doctor calls superseded is exactly what the fold
// ignores.
const (
	// CheckRedaction is the check's name (`act doctor --check redaction`).
	// Its findings carry the two names below, never this one, except for a
	// failure to read the op files.
	CheckRedaction = "redaction"
	// CheckRedactionLeftover: a superseded op file under ops/, or a
	// pre-redaction copy under .failed-ops/ or .collisions/. Error
	// severity; `--fix` removes it.
	CheckRedactionLeftover = "redaction-leftover"
	// CheckRedactionConflict: a slot with two or more different bodies at
	// the same non-zero generation. Error severity; `--fix` does nothing.
	CheckRedactionConflict = "redaction-conflict"
)

// redactionLeftoverFixSubject is the commit subject of `act doctor --fix`'s
// removal, the same subject `act redact` uses when it re-issues nothing.
const redactionLeftoverFixSubject = "act-redact: removed %d superseded op file(s)"

// redactionQuarantineDirs are the directories under .act/ where act sets op
// files aside; they can hold a pre-redaction copy.
var redactionQuarantineDirs = []string{".failed-ops", ".collisions"}

func checkRedaction(paths config.LayoutPaths, fix bool) []Finding {
	fail := func(err error) []Finding {
		return []Finding{{Check: CheckRedaction, Severity: "error", Message: fmt.Sprintf("redaction check: %v", err)}}
	}
	issues, err := redactedIssues(paths.Ops)
	if err != nil {
		return fail(err)
	}
	if len(issues) == 0 {
		return nil
	}
	quarantined, err := redactionQuarantined(paths.Root, issues)
	if err != nil {
		return fail(err)
	}

	leftovers := map[string][]string{} // issue -> paths relative to .act/
	var findings []Finding
	var conflictFindings []Finding
	for _, id := range sortedKeys(issues) {
		superseded, conflicts, err := fold.SlotState(paths.Ops, id)
		if err != nil {
			return fail(err)
		}
		for _, p := range superseded {
			leftovers[id] = append(leftovers[id], redactionRel(paths.Root, p))
		}
		if qs := quarantined[id]; len(qs) > 0 {
			envs, err := redactionIssueEnvelopes(filepath.Join(paths.Ops, id))
			if err != nil {
				return fail(err)
			}
			for _, q := range qs {
				// The quarantined copy is a leftover when the fold's own
				// rule, applied to it beside the issue's ops, drops it.
				if fold.Superseded(append([]op.Envelope{q.env}, envs...))[0] {
					leftovers[id] = append(leftovers[id], q.rel)
				}
			}
		}
		sort.Strings(leftovers[id])
		for _, slot := range conflicts {
			rels := make([]string, len(slot))
			for i, p := range slot {
				rels[i] = redactionRel(paths.Root, p)
			}
			conflictFindings = append(conflictFindings, Finding{
				Check:    CheckRedactionConflict,
				Severity: "error",
				IssueID:  id,
				Message: fmt.Sprintf("one op is stored as %d different bodies at the same redaction generation (%s): two redactions re-issued this op independently and each may still hold the other's string; re-run each 'act redact' with its patterns file",
					len(rels), strings.Join(rels, ", ")),
			})
		}
	}

	var all []string
	for _, id := range sortedKeys(issues) {
		all = append(all, leftovers[id]...)
	}
	if len(all) > 0 && fix {
		pub, err := fixRedactionLeftovers(paths, all)
		if err != nil {
			findings = append(findings, Finding{
				Check: CheckRedactionLeftover, Severity: "error",
				Message: fmt.Sprintf("could not remove %d superseded op file(s): %v", len(all), err),
			})
		} else {
			for _, id := range sortedKeys(issues) {
				if len(leftovers[id]) == 0 {
					continue
				}
				msg := fmt.Sprintf("removed %d superseded op file(s): %s", len(leftovers[id]), strings.Join(leftovers[id], ", "))
				if pub.Deferred {
					msg += "; the removal is committed but not pushed to origin (queued in .act/.pending-pushes; the next write publishes it)"
				}
				findings = append(findings, Finding{Check: CheckRedactionLeftover, Severity: "warn", IssueID: id, Message: msg})
			}
		}
		return append(findings, conflictFindings...)
	}
	for _, id := range sortedKeys(issues) {
		ls := leftovers[id]
		if len(ls) == 0 {
			continue
		}
		findings = append(findings, Finding{
			Check:    CheckRedactionLeftover,
			Severity: "error",
			IssueID:  id,
			Message: fmt.Sprintf("%d op file(s) a redaction replaced are still on disk (%s): the fold ignores them, but they hold the text the redaction removed and, if tracked, the next push carries it; remove with 'act doctor --fix'",
				len(ls), strings.Join(ls, ", ")),
		})
	}
	return append(findings, conflictFindings...)
}

// redactedIssues returns the issues under opsDir that hold a `redact`
// record op, found by file name (`*-redact.json`) without parsing anything.
func redactedIssues(opsDir string) (map[string]bool, error) {
	out := map[string]bool{}
	err := filepath.WalkDir(opsDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if errors.Is(werr, fs.ErrNotExist) {
				return nil
			}
			return werr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), "-redact.json") {
			return nil
		}
		rel, err := filepath.Rel(opsDir, p)
		if err != nil {
			return err
		}
		id, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		out[id] = true
		return nil
	})
	return out, err
}

type redactionQuarantinedFile struct {
	rel string // relative to .act/, slash-separated
	env op.Envelope
}

// redactionQuarantined parses the *.json files under .failed-ops/ and
// .collisions/ and returns those belonging to the given issues, by issue.
// A file that does not parse as an op is not a copy the slot rule can
// place, and is left to `act redact`'s raw scan.
func redactionQuarantined(stateRoot string, issues map[string]bool) (map[string][]redactionQuarantinedFile, error) {
	out := map[string][]redactionQuarantinedFile{}
	for _, dir := range redactionQuarantineDirs {
		root := filepath.Join(stateRoot, dir)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				if errors.Is(werr, fs.ErrNotExist) {
					return nil
				}
				return werr
			}
			if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
				return nil
			}
			body, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			env, err := op.UnmarshalTolerant(body)
			if err != nil || !issues[env.IssueID] {
				return nil
			}
			out[env.IssueID] = append(out[env.IssueID], redactionQuarantinedFile{rel: redactionRel(stateRoot, p), env: env})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// redactionIssueEnvelopes parses every op file under one issue's ops/
// subtree.
func redactionIssueEnvelopes(dir string) ([]op.Envelope, error) {
	var envs []op.Envelope
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if errors.Is(werr, fs.ErrNotExist) {
				return nil
			}
			return werr
		}
		if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		env, err := op.UnmarshalTolerant(body)
		if err != nil {
			return fmt.Errorf("parse %s: %w", p, err)
		}
		envs = append(envs, env)
		return nil
	})
	return envs, err
}

// fixRedactionLeftovers is `act doctor --fix` for redaction-leftover: under
// the write lock it deletes every listed file (relative to .act/), commits
// the removal of the tracked ones in one pathspec-scoped commit and
// publishes it like any write. Untracked files — a quarantined copy, or a
// superseded file a killed pass never committed — are only deleted.
//
// The publish's own deferral warning is not printed: its wording is a write
// command's ("do not re-run"), and doctor reports a deferral in its finding
// instead. The pending-push record is written as for any deferral.
func fixRedactionLeftovers(paths config.LayoutPaths, rels []string) (PublishResult, error) {
	release, err := gitops.AcquireWriteLock(paths.Root)
	if err != nil {
		if msg, _, isTimeout := WriteLockTimeoutDetails(err); isTimeout {
			return PublishResult{}, errors.New(msg)
		}
		return PublishResult{}, err
	}
	defer release()

	gops := gitops.NewActGitOps(paths.Root)
	// Every path reaches git as a literal pathspec: a leftover's name is
	// whatever file sits in the tree, and a `*`, `?`, `[` or leading `:` in
	// it would otherwise match — and remove or commit — other tracked files.
	listed, err := gops.RunGit(append([]string{"ls-files", "-z", "--"}, literalPathspecs(rels)...)...)
	if err != nil {
		return PublishResult{}, fmt.Errorf("list tracked files: %w", err)
	}
	asked := make(map[string]bool, len(rels))
	for _, rel := range rels {
		asked[rel] = true
	}
	var tracked []string
	for _, p := range strings.Split(listed, "\x00") {
		if p == "" {
			continue
		}
		if !asked[p] {
			return PublishResult{}, fmt.Errorf("git listed %q, which is not one of the files to remove; nothing was changed", p)
		}
		tracked = append(tracked, p)
	}
	for _, rel := range rels {
		if err := os.Remove(filepath.Join(paths.Root, filepath.FromSlash(rel))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return PublishResult{}, err
		}
	}
	if len(tracked) == 0 {
		return PublishResult{}, nil
	}
	if _, err := gops.RunGit(append([]string{"rm", "-q", "--cached", "--ignore-unmatch", "--"}, literalPathspecs(tracked)...)...); err != nil {
		return PublishResult{}, fmt.Errorf("stage removal: %w", err)
	}
	subject := fmt.Sprintf(redactionLeftoverFixSubject, len(tracked))
	if _, err := gops.RunGit(append([]string{"commit", "-q", "-m", subject, "--no-verify", "--"}, literalPathspecs(tracked)...)...); err != nil {
		return PublishResult{}, fmt.Errorf("commit: %w", err)
	}
	return PublishCommittedOp(gops, "redact", "", io.Discard), nil
}

// literalPathspecs prefixes each path with git's `:(literal)` magic, so git
// matches it as that exact path and never as a glob or another magic form.
func literalPathspecs(rels []string) []string {
	out := make([]string, len(rels))
	for i, rel := range rels {
		out[i] = ":(literal)" + rel
	}
	return out
}

// redactionRel renders p relative to .act/, slash-separated.
func redactionRel(stateRoot, p string) string {
	if rel, err := filepath.Rel(stateRoot, p); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
