// Package cli — `act doctor` consistency checks.
//
// Implements act-40ae per the spec §"act doctor". The doctor walks the on-disk
// op log and the SQLite index, surfaces drift, and offers safe auto-remediation
// for the two index-related findings (index-divergence, index-schema).
package cli

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aac/act/internal/config"
	"github.com/aac/act/internal/fold"
	"github.com/aac/act/internal/gitops"
	"github.com/aac/act/internal/index"
	"github.com/aac/act/internal/op"
)

// DoctorOptions captures the flag knobs for `act doctor`.
type DoctorOptions struct {
	// Check restricts the run to a single named check; empty runs all
	// every check in spec order.
	Check string
	// Fix enables auto-remediation for the two index checks, for
	// nested-exclude, and for redaction's redaction-leftover finding.
	Fix bool
	// AsJSON toggles the JSON output envelope.
	AsJSON bool
	// Strict promotes all `warn` findings to `error` severity (and
	// therefore exit 1). Use in CI to catch regressions that the
	// interactive review step tolerates. Per Phase 1 reconcile-lite
	// (docs/coordination-plane-design.md "Doctor reconciliation",
	// act-37f7).
	Strict bool
	// NoFetch suppresses the inline `git fetch --dry-run` probe used
	// by Phase 2 doctor cases (g) and (h). Under --no-fetch, case (g)
	// is downgraded to a warning (exit 0) and case (h) is suppressed
	// entirely (drift detection requires a successful upstream fetch).
	// Per Phase 2 ticket 9 (act-aa4f19) §5 addendum.
	NoFetch bool
	// FixIndex enables auto-remediation for the `index-malformed` check:
	// when the on-disk `.act/index.db` fails Open or IntegrityCheck, the
	// existing file is renamed to `.act/index.db.malformed-<unix-ts>`
	// and a fresh index is rebuilt from `.act/ops/`. Without --fix-index,
	// the malformed-image case surfaces as an error-severity finding
	// whose message names the canonical remediation command. Per act-f2f93a.
	FixIndex bool
}

// Finding is a single doctor finding.
type Finding struct {
	Check    string `json:"check"`
	Severity string `json:"severity"` // "error" | "warn"
	IssueID  string `json:"issue_id,omitempty"`
	Message  string `json:"message"`
}

// DoctorResult is the JSON shape returned by RunDoctor on a successful walk.
//
// RemoteStatus carries the Phase 2 ticket 9 (act-aa4f19) remote-status
// block: case-(f) unpushed count, case-(g) reachability, case-(h)
// upstream drift, and the slow-writes-last-hour summary. The field is
// always emitted (no `omitempty`) so JSON consumers can rely on the
// key existing — its inner fields default to RemoteReachable=true and
// 0/"" for the rest, including on a run where phase2-reconciliation
// did not run at all (a failed fold, `--check <another check>`).
//
// NodeID is this checkout's claim identity (config.ResolveNodeID): the
// node_id its claims and op files carry. Empty only when it cannot be
// resolved.
type DoctorResult struct {
	Findings     []Finding    `json:"findings"`
	Count        int          `json:"count"`
	NodeID       string       `json:"node_id"`
	RemoteStatus RemoteStatus `json:"remote_status"`
}

// DoctorErrorOutput is the structured failure envelope (e.g. missing .act/).
type DoctorErrorOutput struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// allChecks is the fixed run order. Determinism matters for stable JSON output.
var allChecks = []string{
	"stale-git-lock",
	"orphan-close",
	"orphan-ops",
	"dangling-deps",
	"time-travel",
	"cycle",
	"unknown-op-version",
	"index-malformed",
	"index-divergence",
	"index-schema",
	// act-fec192: the index-vs-ops checks above compare the index only
	// against the op files on disk. status-vs-oplog adds the third view
	// — the committed history of the nested .act/ repo — because that is
	// the only one that survives a sweep, a rollback, or another machine.
	"status-vs-oplog",
	"gitignore-effective",
	// act-1d3110: act's own working files (.write.lock, .slow-writes, ...)
	// listed in the nested repo's info/exclude. Honours --fix.
	CheckNestedExclude,
	// act-292a5a (docs/redaction-design.md §6.4): op files a redaction
	// replaced that are back on disk, and two redactions of one op.
	// Fold-dependent; honours --fix for redaction-leftover. Before
	// phase2-reconciliation so a --fix publish is what that check sees.
	CheckRedaction,
	// Phase 2 ticket 9 (act-aa4f19): cases (a'), (c'), (f), (g), (h)
	// share one walk (single git-config read + nested-repo stat) and
	// surface under the umbrella name `phase2-reconciliation`. The
	// per-case Finding.Check identifiers (CheckRemoteAttachedOrchestrator
	// etc.) name the individual cases; `--check phase2-reconciliation`
	// runs them all.
	"phase2-reconciliation",
}

// CheckFoldError labels the finding emitted when the op log cannot be folded.
// It is not in allChecks because it has no pass of its own in a default run:
// the finding appears whenever a selected check needs the fold and the fold
// fails. `--check fold-error` selects it alone — it folds and reports only
// that finding (act-bd1d30; the finding used to borrow the `orphan-ops` name).
const CheckFoldError = "fold-error"

// validChecks indexes allChecks (plus CheckFoldError) for O(1) name validation.
var validChecks = func() map[string]bool {
	m := make(map[string]bool, len(allChecks)+1)
	for _, c := range allChecks {
		m[c] = true
	}
	m[CheckFoldError] = true
	return m
}()

// runsAfterFoldError reports whether a check still runs when the fold has
// failed. Only checks that never read the fold, write nothing under any flag,
// and cannot raise the exit code above 1 qualify. The fold consumers cannot
// run; the index checks are left out because they rebuild from the same
// unreadable op log and carry --fix / --fix-index side effects;
// phase2-reconciliation is left out because it fetches and can exit 4.
func runsAfterFoldError(name string) bool {
	switch name {
	case "stale-git-lock", "time-travel", "unknown-op-version", "gitignore-effective":
		return true
	}
	return false
}

// RunDoctor implements `act doctor`. It returns either a DoctorResult or a
// DoctorErrorOutput plus an exit code.
//
// Exit codes:
//   - 0: no error-severity findings (warnings are acceptable)
//   - 1: at least one error-severity finding
//   - 3: missing .act/ (or repo root)
func RunDoctor(repoRoot string, opts DoctorOptions) (output any, exitCode int) {
	paths := config.Layout(repoRoot)
	if _, err := os.Stat(paths.Root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return DoctorErrorOutput{
				Error:   "act_not_initialized",
				Message: fmt.Sprintf("act doctor: %s/.act not initialized; run `act init` first", repoRoot),
			}, 3
		}
		return DoctorErrorOutput{
			Error:   "act_not_initialized",
			Message: fmt.Sprintf("act doctor: stat %s: %v", paths.Root, err),
		}, 3
	}

	// Choose the check set.
	var run []string
	if opts.Check == "" {
		run = allChecks
	} else {
		if !validChecks[opts.Check] {
			return DoctorErrorOutput{
				Error:   "bad_flag",
				Message: fmt.Sprintf("act doctor: --check %q: unknown", opts.Check),
			}, 2
		}
		run = []string{opts.Check}
	}

	var findings []Finding

	// Pre-fold the ops once; most checks consume the same view.
	var foldRes *fold.FoldResult
	if foldNeeded(run) {
		fr, err := fold.Fold(paths.Ops, fold.ApplyDispatch)
		if err != nil {
			// A fold error is itself a doctor finding (op-log corrupt),
			// reported under its own name. The checks that consume the
			// fold cannot run; the read-only ones that never touch it
			// still do (act-f95d6e, act-bd1d30) — unknown-op-version
			// among them, the usual explanation for the abort (an op
			// from a newer act fails envelope validation). No fix is
			// applied: nothing that honours --fix or --fix-index is
			// left in the run.
			findings = append(findings, Finding{
				Check:    CheckFoldError,
				Severity: "error",
				Message:  fmt.Sprintf("fold error: %v", err),
			})
			var kept []string
			for _, name := range run {
				if runsAfterFoldError(name) {
					kept = append(kept, name)
				}
			}
			run = kept
		} else {
			foldRes = fr
		}
	}

	// Start from the no-probe value: remote_reachable is false only when
	// the case-(g) probe ran and failed. A run that never reaches
	// phase2-reconciliation (a failed fold, `--check <another check>`)
	// probed nothing and must not report origin as unreachable (act-e5d6b4).
	remoteStatus := RemoteStatus{RemoteReachable: true}
	var phase2Exit int
	for _, name := range run {
		switch name {
		case "stale-git-lock":
			findings = append(findings, checkStaleGitLock(paths)...)
		case "orphan-close":
			findings = append(findings, checkOrphanClose(repoRoot, foldRes)...)
		case "orphan-ops":
			findings = append(findings, checkOrphanOps(paths.Ops, foldRes)...)
		case "dangling-deps":
			findings = append(findings, checkDanglingDeps(foldRes)...)
		case "time-travel":
			findings = append(findings, checkTimeTravel(paths.Ops)...)
		case "cycle":
			findings = append(findings, checkCycle(foldRes)...)
		case "unknown-op-version":
			findings = append(findings, checkUnknownOpVersion(paths.Ops)...)
		case "index-malformed":
			findings = append(findings, checkIndexMalformed(paths, opts.FixIndex)...)
		case "index-divergence":
			findings = append(findings, checkIndexDivergence(paths, opts.Fix)...)
		case "index-schema":
			findings = append(findings, checkIndexSchema(paths, opts.Fix)...)
		case CheckStatusVsOplog:
			findings = append(findings, checkStatusVsOplog(paths, foldRes)...)
		case "gitignore-effective":
			findings = append(findings, checkGitignoreEffective(repoRoot)...)
		case CheckNestedExclude:
			findings = append(findings, checkNestedExclude(paths.Root, opts.Fix)...)
		case CheckRedaction:
			findings = append(findings, checkRedaction(paths, opts.Fix)...)
		case "phase2-reconciliation":
			p2Findings, p2Status, p2Exit := checkPhase2Reconciliation(repoRoot, opts.NoFetch)
			findings = append(findings, p2Findings...)
			remoteStatus = p2Status
			if p2Exit > phase2Exit {
				phase2Exit = p2Exit
			}
		}
	}

	// Strict mode: promote warn → error before computing exit code. We do
	// this in a second pass (rather than at emission time) so each check
	// can reason about its own severity in isolation; --strict is a
	// presentation policy, not a check-level decision.
	if opts.Strict {
		for i := range findings {
			if findings[i].Severity == "warn" {
				findings[i].Severity = "error"
			}
		}
	}

	exit := 0
	for _, f := range findings {
		if f.Severity == "error" {
			exit = 1
			break
		}
	}
	// Phase 2 case (g): origin-unreachable promotes exit to 4
	// (precedence over the generic error→1 rule above). The exit
	// code is computed by checkPhase2Reconciliation and propagated
	// here so future Phase 2 cases that need their own non-1 exit
	// can share the same precedence pattern.
	if phase2Exit > exit {
		exit = phase2Exit
	}
	nodeID, _ := config.ResolveNodeID(paths)
	return DoctorResult{
		Findings:     findings,
		Count:        len(findings),
		NodeID:       nodeID,
		RemoteStatus: remoteStatus,
	}, exit
}

// foldNeeded reports whether any of the requested checks consumes a fold.
func foldNeeded(run []string) bool {
	for _, n := range run {
		switch n {
		case "orphan-close", "orphan-ops", "dangling-deps", "cycle",
			CheckStatusVsOplog, CheckRedaction, CheckFoldError:
			return true
		}
	}
	return false
}

// checkOrphanClose implements Phase 1's "doctor reconcile-lite" table
// (docs/coordination-plane-design.md "Doctor reconciliation", act-37f7).
// Despite the historic name, this check covers cases (a), (b), and (d)
// of the table — they share the same two indexes (markers + act state)
// and folding them into one walk avoids re-scanning git log per case.
// Cases (c) and (e) are inherently ignored — multiple markers on the
// same id and claims newer than the latest code commit are normal
// states, not anomalies, and don't need explicit handling.
//
// Case (a): marker in code with no matching issue in act state. Warn.
// Suppressed under the external-PR heuristic (commit author not in the
// host repo's recent contributor set) since fork PRs cite their own
// act ids and aren't expected to reconcile here.
//
// Case (b): closed issue in act state with no closing marker anywhere
// (host log + nested act log both empty). Warn. Suppressed when the
// issue is `type=tracking` (no-code-by-design) or the close op carried
// `no_code=true` (legitimate no-code close — wrong-claim retraction,
// doc correction, obsoleted issue).
//
// Case (d): marker references an id that doesn't exist in act state
// (typo, deleted issue, cross-repo reference). Warn. Suppressed under
// the same external-PR heuristic as (a) — fork PRs commonly cite ids
// from their own act state.
//
// Marker forms (post-act-c4c5):
//   - Trailer form `Act-Id: act-<hex>` in the commit body — the only
//     emission shape going forward.
//   - Historical subject-line form `(act-<hex>)` — still matched so
//     pre-migration history in existing repos resolves cleanly. The
//     nested .act/ repo's op-commits also carry this form.
//
// Implementation: HostGitOps.AllMarkers scans the host log once,
// returning (sha, subject, author_email, issue_id). We do the same
// against the nested act repo. From those two indexes plus the fold,
// each case becomes a set-difference check.
//
// --strict promotion is a global pass in RunDoctor; this function emits
// the design-spec severity unchanged.
func checkOrphanClose(repoRoot string, fr *fold.FoldResult) []Finding {
	if fr == nil {
		return nil
	}
	host := gitops.NewHostGitOps(repoRoot)
	nestedActPath := filepath.Join(repoRoot, ".act")
	var nestedHost *gitops.HostGitOps
	if _, err := os.Stat(filepath.Join(nestedActPath, ".git")); err == nil {
		nestedHost = gitops.NewHostGitOps(nestedActPath)
	}

	// Step 1: build the marker indexes for host log and nested log.
	hostMarkers, _ := host.AllMarkers()
	// Index host markers by the canonical short id (`act-<MinShortHex>`)
	// since act state ids are emitted at MinShortHexLen but historic
	// markers may carry shorter or longer hex tails. We index by both
	// the as-seen id and the truncated-to-MinShortHexLen short id so
	// either lookup direction works.
	hostMarkerByID := map[string][]gitops.MarkerCommit{}
	for _, m := range hostMarkers {
		hostMarkerByID[m.IssueID] = append(hostMarkerByID[m.IssueID], m)
	}
	nestedMarkerByID := map[string][]gitops.MarkerCommit{}
	if nestedHost != nil {
		nestedMarkers, _ := nestedHost.AllMarkers()
		for _, m := range nestedMarkers {
			nestedMarkerByID[m.IssueID] = append(nestedMarkerByID[m.IssueID], m)
		}
	}

	// Step 2: internal contributors for the external-PR suppression.
	// An empty set (fresh repo with no commits) collapses to "every
	// commit is external," which would silence all (a)/(d) warnings —
	// that's the right call for a brand-new repo with no history to
	// distinguish from. The doctor is liberal in what it accepts.
	internal, _ := host.InternalContributors(50)

	// Step 3: build the act-state id-space. We compare against this for
	// case (a) and (d) directly.
	known := map[string]*fold.IssueState{}
	for id, st := range fr.Issues {
		if st != nil && !st.Tombstoned {
			known[id] = st
		}
	}

	var findings []Finding

	// Case (b): closed issues in act state with no closing marker.
	for _, id := range sortedIssueIDs(fr.Issues) {
		st := known[id]
		if st == nil {
			continue
		}
		status, _ := st.Fields["status"].(string)
		if status != "closed" {
			continue
		}
		// Suppress: type=tracking is no-code-by-design.
		if t, _ := st.Fields["type"].(string); t == "tracking" {
			continue
		}
		// Suppress: explicit no_code close marker. The fold stores it
		// as the bool `closed_no_code` (see internal/fold/apply.go).
		if v, ok := st.Fields["closed_no_code"]; ok {
			if b, _ := v.(bool); b {
				continue
			}
		}
		short := ShortIssueID(id)
		if markerMatchesShort(hostMarkerByID, short) {
			continue
		}
		if markerMatchesShort(nestedMarkerByID, short) {
			continue
		}
		findings = append(findings, Finding{
			Check:    "orphan-close",
			Severity: "warn",
			IssueID:  id,
			Message:  fmt.Sprintf("closed issue %s has no commit referencing (%s); pass --no-code to act close for legitimate no-code closes", id, short),
		})
	}

	// Cases (a) and (d): markers in host code log that don't resolve.
	// (a) = marker present, issue exists in act state but we already
	// covered the inverse in (b). Concretely: if the marker resolves
	// to a known issue, the marker is fine; if it doesn't resolve to a
	// known id at all (case d), warn unless suppressed.
	//
	// The wording in the design table distinguishes (a) "marker in code,
	// no matching issue" from (d) "marker referencing unknown id" — in
	// practice they collapse to the same observation under Phase 1
	// (there's no second act state to cross-reference). We treat any
	// marker whose id doesn't resolve as a single (a)/(d) class.
	reported := map[string]bool{}
	for _, m := range hostMarkers {
		// Resolve the marker's id to a known act state id. We compare
		// by the short-id (MinShortHexLen) form so different-length
		// markers for the same id collapse.
		if _, ok := known[m.IssueID]; ok {
			continue
		}
		// Try resolving as a prefix: an issue with full id
		// `act-<longer-hex>` may carry a shorter marker. Build a
		// canonical short form for the marker and lookup.
		if resolved, found := resolveMarkerToKnown(m.IssueID, known); found {
			_ = resolved
			continue
		}
		// External-PR heuristic: suppress when the commit's author email
		// is not in the recent-contributors set. We log the maintainer-
		// audit info on the finding via the Message so a `--strict` CI
		// run keeps the suppression intact for fork PRs but a manual
		// review can still see what got filtered.
		if len(internal) > 0 {
			if _, isInternal := internal[m.AuthorEmail]; !isInternal {
				// Suppressed; we don't emit a finding. (The audit
				// trail is left to git log filtered on author — adding
				// a "suppressed for external PR" warn-info finding
				// would defeat the suppression.)
				continue
			}
		}
		key := m.SHA + "\x00" + m.IssueID
		if reported[key] {
			continue
		}
		reported[key] = true
		findings = append(findings, Finding{
			Check:    "orphan-close",
			Severity: "warn",
			IssueID:  m.IssueID,
			Message:  fmt.Sprintf("commit %s carries marker %s but no matching issue exists in act state", shortSHA(m.SHA), m.IssueID),
		})
	}

	return findings
}

// markerMatchesShort reports whether any marker in idx matches the issue
// short-id `short`. The short form is `act-<MinShortHexLen-hex>` (see
// ShortIssueID). Markers may carry longer or shorter hex tails so we
// compare by the marker's id starting with the short form's hex prefix.
// "Both have to start with `act-`" is implicit in AllMarkers's output.
func markerMatchesShort(idx map[string][]gitops.MarkerCommit, short string) bool {
	// Fast path: exact match on short id.
	if _, ok := idx[short]; ok {
		return true
	}
	// Fallback: a longer-id marker (e.g. full-id) for an id whose
	// short form is `short`.
	for id := range idx {
		if strings.HasPrefix(id, short) {
			return true
		}
	}
	return false
}

// resolveMarkerToKnown checks whether the marker's id is a prefix of, or
// has-as-prefix, any known full id. Returns the full id on match.
//
// Marker hex tails are 4..fullLen chars. The act-state id is the
// canonical full id (or a shorter id from before the floor widened).
// Either direction can be a prefix of the other, so check both.
func resolveMarkerToKnown(markerID string, known map[string]*fold.IssueState) (string, bool) {
	for fullID := range known {
		if strings.HasPrefix(fullID, markerID) || strings.HasPrefix(markerID, fullID) {
			return fullID, true
		}
	}
	return "", false
}

// checkGitignoreEffective probes the host repo to confirm `.act/` is
// actually gitignored. Doctor delta item 7 (Phase 1) requires this as a
// sanity probe: a missed .gitignore entry would leak nested act state
// into the host's tracked history, defeating the "outside contributors
// see exactly the code" property. We test by running
// `git check-ignore .act/` — exit 0 = ignored (good), exit 1 = NOT
// ignored (bad, surface as error with the remediation recipe).
//
// The error finding is severity=error directly (not warn): a tracked
// .act/ is a hard policy violation. The remedy recipe
// `git rm -r --cached .act/` matches docs/coordination-plane-design.md
// "Public-repo concerns" delta item 7. (act-37f7).
// checkStaleGitLock detects a stale git lock file (index.lock / HEAD.lock) in
// the nested .act/ repo's git dir — the wedge from act-8fe6eb. An interrupted
// auto-commit (session death, Ctrl-C, a reaped worktree agent, a full disk, or
// a sandbox that denied git's temp-file unlink) can leave one of these behind,
// after which every act write fails until it's removed. doctor itself is
// read-only (fold + index), so it still runs while the tracker is wedged —
// which is exactly when an agent reaches for it. Before this check, doctor
// caught the index divergence a stale lock tends to cause but never named the
// lock that caused it (grep confirmed no HEAD.lock/index.lock reference in the
// codebase); this closes that asymmetry.
//
// Conservative by design (no auto-remove, even under --fix): reliably proving
// that no live git process holds the lock is not portable — a lock legitimately
// held by a concurrent git operation is indistinguishable, from a stat, from a
// stale one, and removing a live lock corrupts the in-flight operation. So the
// finding names the file and the remedy and lets the agent remove it after
// confirming no git process is running (the README recovery sequence). This is
// the "explicit decision records why not" branch of the ticket's acceptance.
func checkStaleGitLock(paths config.LayoutPaths) []Finding {
	gitDir := filepath.Join(paths.Root, ".git")
	var findings []Finding
	// index.lock (git add / stage) and HEAD.lock (ref update at commit) are
	// the two locks act's auto-commit path can strand. Checked in a fixed
	// order for deterministic output.
	for _, lock := range []string{"index.lock", "HEAD.lock"} {
		lockPath := filepath.Join(gitDir, lock)
		if _, err := os.Stat(lockPath); err != nil {
			continue // absent (or unreadable) → not a finding
		}
		lockRel := filepath.ToSlash(filepath.Join(".act", ".git", lock))
		findings = append(findings, Finding{
			Check:    "stale-git-lock",
			Severity: "error",
			Message: fmt.Sprintf(
				"stale git lock blocks the tracker: %s exists — every act write fails until it is removed. "+
					"%s. Then remove it and recover the stranded ops "+
					"(a write that failed on the lock moved its op to .act/.failed-ops/<timestamp>/ops/): "+
					"rm -f %s && cp -R .act/.failed-ops/<timestamp>/ops/. .act/ops/ && git -C .act add ops && git -C .act commit -m \"recover stranded ops\" && act doctor --fix",
				lockRel, strings.ToUpper(StaleLockConfirmStep[:1])+StaleLockConfirmStep[1:], lockRel),
		})
	}
	return findings
}

func checkGitignoreEffective(repoRoot string) []Finding {
	// Only meaningful when the host repo has a .act/ dir at all. A
	// repo without .act (CI bootstrap, doc-only fork) trivially
	// satisfies the check.
	actPath := filepath.Join(repoRoot, ".act")
	if _, err := os.Stat(actPath); err != nil {
		return nil
	}
	host := gitops.NewHostGitOps(repoRoot)
	ignored, err := host.CheckIgnored(".act/")
	if err != nil {
		return []Finding{{
			Check:    "gitignore-effective",
			Severity: "error",
			Message:  fmt.Sprintf("gitignore-effective probe failed: %v", err),
		}}
	}
	if ignored {
		return nil
	}
	return []Finding{{
		Check:    "gitignore-effective",
		Severity: "error",
		Message:  ".act/ is NOT ignored by the host repo's .gitignore; nested act state will leak into tracked history. Remedy: add '.act/' to .gitignore and run: git rm -r --cached .act/",
	}}
}

// checkOrphanOps: for each issue dir under .act/ops/, find no `create` op.
//
// Tombstone-only issues (the issue was deleted via a tombstone op, leaving
// residual op files but no create op) are expected residue of the delete
// workflow, not corruption. Those findings are downgraded to warn so
// `act doctor` exits 0. An orphan ops directory for a live (non-tombstoned)
// issue is still an error — that indicates unexpected op log corruption.
// (act-11986a)
func checkOrphanOps(opsDir string, fr *fold.FoldResult) []Finding {
	var findings []Finding
	entries, err := os.ReadDir(opsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return []Finding{{
			Check: "orphan-ops", Severity: "error",
			Message: fmt.Sprintf("read %s: %v", opsDir, err),
		}}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		issueID := e.Name()
		hasCreate := false
		root := filepath.Join(opsDir, issueID)
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".json") {
				return nil
			}
			_, _, opType, perr := op.Parse(d.Name())
			if perr == nil && opType == "create" {
				hasCreate = true
			}
			return nil
		})
		if !hasCreate {
			// If the fold knows this issue and it is tombstoned, the
			// missing-create is expected residue of deletion — downgrade
			// to warn so plain `act doctor` exits 0.
			sev := "error"
			if fr != nil {
				if st := fr.Issues[issueID]; st != nil && st.Tombstoned {
					sev = "warn"
				}
			}
			findings = append(findings, Finding{
				Check: "orphan-ops", Severity: sev,
				IssueID: issueID,
				Message: fmt.Sprintf("issue %s has no create op (orphan ops directory)", issueID),
			})
		}
	}
	return findings
}

// checkDanglingDeps: for each issue, for each blocks/relates/supersedes parent,
// finding if the parent issue does not exist in the fold.
//
// A dangling dep on a fully-closed issue is treated as a warning rather than
// an error: the parent may have been deleted/tombstoned after the issue was
// closed, and since the issue is terminal it can no longer block anything —
// the edge is cosmetically stale, not operationally harmful. Open or
// in-progress issues with dangling deps still surface as errors because the
// edge could block forward progress or mislead an orchestrator. (act-48d57f)
func checkDanglingDeps(fr *fold.FoldResult) []Finding {
	if fr == nil {
		return nil
	}
	known := map[string]bool{}
	for id, st := range fr.Issues {
		if st != nil && !st.Tombstoned {
			known[id] = true
		}
	}
	var findings []Finding
	for _, id := range sortedIssueIDs(fr.Issues) {
		st := fr.Issues[id]
		if st == nil || st.Tombstoned {
			continue
		}
		deps := extractDeps(st)
		for _, d := range deps {
			if !known[d.parent] {
				// A dangling dep on a fully-closed issue is benign: the
				// issue is terminal and cannot block anything. Downgrade
				// to warn so `act doctor` exits 0. Open/in-progress
				// issues with dangling deps remain errors.
				sev := "error"
				if status, _ := st.Fields["status"].(string); status == "closed" {
					sev = "warn"
				}
				findings = append(findings, Finding{
					Check: "dangling-deps", Severity: sev,
					IssueID: id,
					Message: fmt.Sprintf("issue %s has %s edge to unknown parent %s", id, d.edge, d.parent),
				})
			}
		}
	}
	return findings
}

// dep is a normalized dep edge.
type dep struct {
	parent string
	edge   string
}

// extractDeps reads deps from the rendered fold state. The fold engine
// stores deps in Fields["deps"] as []map[string]string (per fold/lww).
func extractDeps(st *fold.IssueState) []dep {
	if st == nil {
		return nil
	}
	raw, ok := st.Fields["deps"]
	if !ok {
		return nil
	}
	var out []dep
	switch v := raw.(type) {
	case []map[string]string:
		for _, m := range v {
			out = append(out, dep{parent: m["parent"], edge: m["edge_type"]})
		}
	case []any:
		for _, e := range v {
			if m, ok := e.(map[string]string); ok {
				out = append(out, dep{parent: m["parent"], edge: m["edge_type"]})
			} else if m, ok := e.(map[string]any); ok {
				p, _ := m["parent"].(string)
				et, _ := m["edge_type"].(string)
				out = append(out, dep{parent: p, edge: et})
			}
		}
	}
	return out
}

// checkTimeTravel: for each op file, parse the filename timestamp, compare to
// the file mtime; finding if drift > 5 minutes.
func checkTimeTravel(opsDir string) []Finding {
	var findings []Finding
	const budget = 5 * time.Minute
	_ = filepath.WalkDir(opsDir, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		ts, _, _, perr := op.Parse(d.Name())
		if perr != nil {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		drift := info.ModTime().Sub(ts)
		if drift < 0 {
			drift = -drift
		}
		if drift > budget {
			findings = append(findings, Finding{
				Check: "time-travel", Severity: "warn",
				Message: fmt.Sprintf("op %s drift %s exceeds %s", filepath.Base(path), drift, budget),
			})
		}
		return nil
	})
	return findings
}

// checkCycle: DFS over the blocks subgraph; finding per cycle detected.
func checkCycle(fr *fold.FoldResult) []Finding {
	if fr == nil {
		return nil
	}
	adj := make(map[string][]string)
	ids := sortedIssueIDs(fr.Issues)
	for _, id := range ids {
		st := fr.Issues[id]
		if st == nil || st.Tombstoned {
			continue
		}
		for _, d := range extractDeps(st) {
			if d.edge == "blocks" {
				adj[id] = append(adj[id], d.parent)
			}
		}
	}
	// Tarjan-style: detect any back-edge in DFS tree.
	color := map[string]int{} // 0=white,1=gray,2=black
	var findings []Finding
	var dfs func(node string, stack []string) bool
	dfs = func(node string, stack []string) bool {
		color[node] = 1
		stack = append(stack, node)
		for _, n := range adj[node] {
			if color[n] == 1 {
				// Cycle: from index of n in stack to end + n.
				idx := -1
				for i, s := range stack {
					if s == n {
						idx = i
						break
					}
				}
				path := append([]string{}, stack[idx:]...)
				path = append(path, n)
				findings = append(findings, Finding{
					Check: "cycle", Severity: "error",
					IssueID: node,
					Message: fmt.Sprintf("cycle in blocks subgraph: %s", strings.Join(path, " -> ")),
				})
				return true
			}
			if color[n] == 0 {
				if dfs(n, stack) {
					// Continue searching for more cycles from other roots.
				}
			}
		}
		color[node] = 2
		return false
	}
	for _, id := range ids {
		if color[id] == 0 {
			dfs(id, nil)
		}
	}
	return findings
}

// checkUnknownOpVersion: for each op file, finding if op_version > 1.
// --fix is not honoured for this check.
func checkUnknownOpVersion(opsDir string) []Finding {
	var findings []Finding
	_ = filepath.WalkDir(opsDir, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		// We can't use op.Unmarshal because Validate rejects op_version!=1.
		// Decode just the op_version field manually.
		ver := extractOpVersion(body)
		if ver > op.CurrentOpVersion {
			findings = append(findings, Finding{
				Check: "unknown-op-version", Severity: "error",
				Message: fmt.Sprintf("op %s has op_version=%d > %d (cannot fix)", filepath.Base(path), ver, op.CurrentOpVersion),
			})
		}
		return nil
	})
	return findings
}

// extractOpVersion reads "op_version" from raw envelope JSON without full
// validation. Returns 0 on parse failure.
func extractOpVersion(body []byte) int {
	// Minimal parser: look for "op_version":N.
	s := string(body)
	idx := strings.Index(s, `"op_version"`)
	if idx < 0 {
		return 0
	}
	rest := s[idx+len(`"op_version"`):]
	// Skip whitespace and colon.
	rest = strings.TrimLeft(rest, " \t\r\n")
	if !strings.HasPrefix(rest, ":") {
		return 0
	}
	rest = strings.TrimLeft(rest[1:], " \t\r\n")
	n := 0
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// checkIndexMalformed: detect a corrupt `.act/index.db` and, with --fix-index,
// back it up and rebuild from `.act/ops/`. Two failure shapes are caught:
//
//  1. Open/Ping fails with the SQLITE_NOTADB code (truncated file, scrambled
//     header). The driver's error string carries "file is not a database".
//  2. Open succeeds but a subsequent read trips SQLITE_CORRUPT — page-tree
//     damage. IntegrityCheck surfaces this with the canonical phrase
//     "database disk image is malformed".
//
// index.IsMalformed encapsulates both substring matches so the doctor stays
// resilient if the driver versions its error format.
//
// On detection without --fix-index: emit one error-severity finding whose
// Message ends with the literal remediation hint
// `rebuild with 'act doctor --fix-index'` (the stderr-literal claim
// docs/spec.md "act doctor index-malformed" pins).
//
// On detection WITH --fix-index: rename the malformed file to
// `.act/index.db.malformed-<unix-ts>` (no destruction — the old file is
// preserved for post-mortem), then Open a fresh path and Rebuild from
// paths.Ops. Emit a warn-severity finding naming the backup path and the
// count of issues folded. Per act-f2f93a acceptance criteria.
//
// Implementation note: this check runs BEFORE checkIndexDivergence and
// checkIndexSchema in allChecks, so when --fix-index repairs the file, the
// later checks operate on the rebuilt copy and report cleanly. When run
// without --fix-index on a malformed file, the later checks short-circuit
// via their own IsMalformed sniff to avoid stderr noise duplication.
func checkIndexMalformed(paths config.LayoutPaths, fixIndex bool) []Finding {
	if _, err := os.Stat(paths.IndexDB); err != nil {
		// No on-disk index — nothing to repair. The first read after
		// this doctor pass will create one fresh.
		return nil
	}

	// Step 1: try Open + IntegrityCheck. Either failure is the signal.
	var probeErr error
	current, openErr := index.Open(paths.IndexDB)
	if openErr != nil {
		probeErr = openErr
	} else {
		icErr := current.IntegrityCheck()
		_ = current.Close()
		if icErr != nil {
			probeErr = icErr
		}
	}
	if probeErr == nil {
		return nil
	}
	// Belt-and-braces: only act on errors that look like a real
	// malformed-image signal. A different kind of Open failure (perms,
	// missing dir, etc.) is a separate class — pass it through as an
	// error finding without invoking the rebuild path.
	if !index.IsMalformed(probeErr) {
		return []Finding{{
			Check:    "index-malformed",
			Severity: "error",
			Message:  fmt.Sprintf("index probe failed: %v", probeErr),
		}}
	}

	if !fixIndex {
		return []Finding{{
			Check:    "index-malformed",
			Severity: "error",
			Message:  "index: .act/index.db is malformed; rebuild with 'act doctor --fix-index'",
		}}
	}

	// Fix path: backup, then rebuild. The backup name is stamped with
	// unix-nano so concurrent doctor invocations (rare) don't collide.
	backup := fmt.Sprintf("%s.malformed-%d", paths.IndexDB, time.Now().UnixNano())
	if err := os.Rename(paths.IndexDB, backup); err != nil {
		return []Finding{{
			Check:    "index-malformed",
			Severity: "error",
			Message:  fmt.Sprintf("index: backup before rebuild failed: %v", err),
		}}
	}
	// Also remove any stray journal/WAL siblings so the fresh open
	// starts clean. Failures are non-fatal — modernc's open will
	// regenerate.
	for _, sib := range []string{paths.IndexDB + "-wal", paths.IndexDB + "-shm", paths.IndexDB + "-journal"} {
		_ = os.Remove(sib)
	}

	fresh, ferr := index.Open(paths.IndexDB)
	if ferr != nil {
		return []Finding{{
			Check:    "index-malformed",
			Severity: "error",
			Message:  fmt.Sprintf("index: rebuild open failed: %v (backup at %s)", ferr, filepath.Base(backup)),
		}}
	}
	if rerr := fresh.Rebuild(paths.Ops); rerr != nil {
		_ = fresh.Close()
		return []Finding{{
			Check:    "index-malformed",
			Severity: "error",
			Message:  fmt.Sprintf("index: rebuild from ops failed: %v (backup at %s)", rerr, filepath.Base(backup)),
		}}
	}
	// Count what we folded for a useful summary.
	var n int
	if row := fresh.DB().QueryRow(`SELECT COUNT(*) FROM issues WHERE tombstoned = 0`); row != nil {
		_ = row.Scan(&n)
	}
	_ = fresh.Close()
	return []Finding{{
		Check:    "index-malformed",
		Severity: "warn",
		Message:  fmt.Sprintf("index: rebuilt %d issues from .act/ops/ (malformed copy preserved at %s)", n, filepath.Base(backup)),
	}}
}

// checkIndexDivergence: open .act/index.db, rebuild into temp; row-by-row diff.
// With --fix, replace .act/index.db with the rebuilt copy.
func checkIndexDivergence(paths config.LayoutPaths, fix bool) []Finding {
	if _, err := os.Stat(paths.IndexDB); err != nil {
		// No on-disk index — nothing to diverge from. Treat as warn.
		return nil
	}
	current, err := index.Open(paths.IndexDB)
	if err != nil {
		if index.IsMalformed(err) {
			// The index-malformed check owns this surface; stay
			// quiet here so the operator sees one finding, not two.
			return nil
		}
		return []Finding{{Check: "index-divergence", Severity: "error", Message: err.Error()}}
	}
	if icErr := current.IntegrityCheck(); icErr != nil && index.IsMalformed(icErr) {
		_ = current.Close()
		return nil
	}
	defer current.Close()

	tmpPath := filepath.Join(paths.Root, ".doctor-rebuild.db")
	_ = os.Remove(tmpPath)
	rebuilt, err := index.Open(tmpPath)
	if err != nil {
		return []Finding{{Check: "index-divergence", Severity: "error", Message: err.Error()}}
	}
	if err := rebuilt.Rebuild(paths.Ops); err != nil {
		_ = rebuilt.Close()
		_ = os.Remove(tmpPath)
		return []Finding{{Check: "index-divergence", Severity: "error", Message: err.Error()}}
	}

	diff := diffIssueRows(current.DB(), rebuilt.DB())
	_ = rebuilt.Close()

	var findings []Finding
	if diff != "" {
		sev := "error"
		if fix {
			// Apply the rebuilt db over the canonical path.
			_ = current.Close()
			if err := os.Rename(tmpPath, paths.IndexDB); err == nil {
				sev = "warn"
				findings = append(findings, Finding{
					Check: "index-divergence", Severity: sev,
					Message: "index diverged; replaced with rebuilt copy",
				})
				return findings
			}
		}
		findings = append(findings, Finding{
			Check: "index-divergence", Severity: sev,
			Message: fmt.Sprintf("index diverged: %s", diff),
		})
	}
	_ = os.Remove(tmpPath)
	return findings
}

// diffIssueRows pulls (id, status, title) rows from each db and returns a
// short summary if they differ. Empty means equivalent.
func diffIssueRows(a, b *sql.DB) string {
	rowsA := snapshotIssues(a)
	rowsB := snapshotIssues(b)
	if rowsA == rowsB {
		return ""
	}
	return fmt.Sprintf("current=%q rebuilt=%q", truncate(rowsA, 200), truncate(rowsB, 200))
}

func snapshotIssues(db *sql.DB) string {
	if db == nil {
		return ""
	}
	rows, err := db.Query(`SELECT id, COALESCE(status,''), COALESCE(title,'') FROM issues ORDER BY id`)
	if err != nil {
		return fmt.Sprintf("ERR:%v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, status, title string
		if err := rows.Scan(&id, &status, &title); err != nil {
			return fmt.Sprintf("ERR:%v", err)
		}
		fmt.Fprintf(&b, "%s|%s|%s;", id, status, title)
	}
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// checkIndexSchema: open .act/index.db, list tables; drop+rebuild if missing.
func checkIndexSchema(paths config.LayoutPaths, fix bool) []Finding {
	if _, err := os.Stat(paths.IndexDB); err != nil {
		return nil
	}
	idx, err := index.Open(paths.IndexDB)
	if err != nil {
		if index.IsMalformed(err) {
			// The index-malformed check owns this surface; defer to it.
			return nil
		}
		return []Finding{{Check: "index-schema", Severity: "error", Message: err.Error()}}
	}
	if icErr := idx.IntegrityCheck(); icErr != nil && index.IsMalformed(icErr) {
		_ = idx.Close()
		return nil
	}
	defer idx.Close()

	expected := []string{"issues", "issue_accept", "issue_deps", "issue_meta", "fts"}
	have := map[string]bool{}
	// sqlite_master reports both regular tables and FTS5 virtual tables with
	// type='table'; the `sql` column distinguishes them ("CREATE VIRTUAL TABLE
	// ... USING fts5(...)" for the FTS index). A plain type='table' filter is
	// sufficient to enumerate both — see act-cc65 for the prior wrong query
	// that masked this with a redundant OR.
	rows, err := idx.DB().Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		if index.IsMalformed(err) {
			return nil
		}
		return []Finding{{Check: "index-schema", Severity: "error", Message: err.Error()}}
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			have[n] = true
		}
	}
	rows.Close()

	var missing []string
	for _, t := range expected {
		if !have[t] {
			missing = append(missing, t)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	if fix {
		_ = idx.Close()
		_ = os.Remove(paths.IndexDB)
		fresh, ferr := index.Open(paths.IndexDB)
		if ferr != nil {
			return []Finding{{Check: "index-schema", Severity: "error", Message: ferr.Error()}}
		}
		if rerr := fresh.Rebuild(paths.Ops); rerr != nil {
			_ = fresh.Close()
			return []Finding{{Check: "index-schema", Severity: "error", Message: rerr.Error()}}
		}
		_ = fresh.Close()
		return []Finding{{
			Check: "index-schema", Severity: "warn",
			Message: fmt.Sprintf("index schema missing %v; rebuilt", missing),
		}}
	}
	return []Finding{{
		Check: "index-schema", Severity: "error",
		Message: fmt.Sprintf("index schema missing tables: %v", missing),
	}}
}

// sortedIssueIDs returns the keys of the issues map in lexicographic order.
func sortedIssueIDs(issues map[string]*fold.IssueState) []string {
	out := make([]string, 0, len(issues))
	for id := range issues {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// FormatDoctorHuman renders a DoctorResult as one line per finding.
// The trailing newline is included so callers can pipe directly to stdout.
func FormatDoctorHuman(res DoctorResult) string {
	if len(res.Findings) == 0 {
		return "act doctor: 0 findings\n"
	}
	var b strings.Builder
	for _, f := range res.Findings {
		issue := f.IssueID
		if issue == "" {
			issue = "-"
		}
		fmt.Fprintf(&b, "[%s] [%s] %s %s\n", f.Severity, f.Check, issue, f.Message)
	}
	fmt.Fprintf(&b, "%d findings\n", len(res.Findings))
	return b.String()
}
