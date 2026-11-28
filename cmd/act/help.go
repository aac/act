package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// runHelp dispatches `act help` and `act help <topic>`.
//
// Distinct from `act --help` / `act -h` (the conventional short usage
// line, handled by usage()): `act help` is the agent-onboarding tutorial.
// A new agent in a new repo can run it once and learn enough to start
// being useful, without consulting any external doc.
//
// Topics: workflow, ops-model, errors. Anything else is a usage error.
//
// Output goes to stdout (this is documentation, not an error).
func runHelp(args []string) int {
	return runHelpTo(os.Stdout, os.Stderr, args)
}

// runHelpTo is runHelp with explicit writers, for testing.
func runHelpTo(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	rest := fs.Args()
	topic := ""
	if len(rest) > 0 {
		topic = strings.ToLower(rest[0])
	}
	switch topic {
	case "":
		fmt.Fprint(stdout, helpOverview)
	case "workflow":
		fmt.Fprint(stdout, helpWorkflow)
	case "ops-model", "opsmodel", "ops_model":
		fmt.Fprint(stdout, helpOpsModel)
	case "errors", "error", "error-envelope":
		fmt.Fprint(stdout, helpErrors)
	case "machines", "machine", "hosts":
		fmt.Fprint(stdout, helpMachines)
	case "redact", "redaction":
		fmt.Fprint(stdout, helpRedact)
	default:
		fmt.Fprintf(stderr, "act help: unknown topic %q\n", rest[0])
		fmt.Fprintln(stderr, "topics: workflow, ops-model, errors, machines, redact")
		return 2
	}
	return 0
}

const helpOverview = `act — agent task tracker

WHAT THIS IS
  act is an agent-first task tracker. State lives as an append-only
  op-log in .act/ inside a normal git repo. Concurrent writes from
  different sessions or machines merge with plain git pull --rebase.
  Agents are the primary user; humans interact through the agents,
  not the tracker.

GETTING STARTED
  The canonical install is the act plugin — it bundles this binary,
  the workflow skill, and the MCP server:

    /plugin marketplace add aac/act
    /plugin install act@act

  If you want just the binary (no plugin), go install bootstraps it:

    go install github.com/aac/act/cmd/act@latest

  Then, in any git repo:

    act init                 # creates .act/, mints this checkout's node_id
    act ready                # the canonical first loop step

  Other binary-only alternates (brew tap, prebuilt release binaries)
  are tracked separately and are not the recommended path for new
  agent sessions. See README.md for the rationale and the tradeoffs.

THE CANONICAL WORK LOOP (use this in every session)
  1. act ready                    # what's unblocked HERE, ordered by priority
  2. act update --claim <id>      # take it (atomic; concurrent claimers
                                  #          resolve via last-write-wins)
  3. <do the work, write tests, run them>
  4. act close <id> [--reason "..."]
                                  # writes the close op + commits it
                                  # standalone in the nested .act/ repo.
  5. git commit -m "<summary>" -m "Act-Id: act-<short-id>" -- <paths you changed>
                                  # your separate work commit in the host
                                  # repo. Name the paths you wrote. Do NOT
                                  # commit with -a: when several sessions
                                  # share one checkout, "all modified
                                  # files" is another session's in-flight
                                  # work, and -a sweeps it into your
                                  # commit. The 'Act-Id: act-XXXX' trailer
                                  # in the commit body lets 'act doctor'
                                  # correlate work commits with closed
                                  # issues. Use two -m flags so the
                                  # trailer becomes its own paragraph in
                                  # the body (separated from the subject
                                  # by a blank line).
  6. git push                     # publish for the other agents.

  Prefer the composed verbs when you can: 'act next' bundles steps
  1-2 (ready + claim + show) and 'act finish' is 'act close' (step 4):
  it commits the close op and pushes THAT op to the .act/ tracker
  remote. It does NOT push your host work commit (the one carrying the
  'Act-Id:' trailer from step 5) — you still 'git push' your code
  yourself (step 6), or the orchestrator's merge publishes it. So a
  session drives the loop with 'act next' / work / commit / 'act
  finish' / 'git push'. The composed verbs mirror the act_next /
  act_finish MCP tools, so both interfaces offer the same flow.

  In an MCP context, prefer act_next + act_finish — they compose the
  steps above into single tool calls and return commit_marker for free.

SURVEYING WITHOUT CLAIMING
  'act next' CLAIMS the issue it shows — that is the point of the verb,
  and orchestrator drains depend on it. When you are only looking at
  what is available — screening a pool, sweeping several repos, deciding
  where to send a worker — use 'act next --peek', which shows the same
  issue and claims nothing: it writes no op and leaves the issue open
  and unassigned. 'act ready' and 'act list --status open' are the other
  read-only views. A spurious claim is not cosmetic: for as long as it
  stands, a session that actually wants that work is told it is taken,
  and a surveying session that exits before releasing leaves it standing
  with nobody to release it. If you claimed by accident, release it with
  'act update <id> --unclaim'.

WHEN TO FILE FOLLOW-UPS
  Mid-task discovery of a real bug or surface gap → 'act create' with
  type=bug or task; do NOT halt the current task on it. File it, keep
  working. The dogfood signal is the bug landing in the backlog with
  a clear repro, not a half-finished current task.

ACCEPTANCE CRITERIA
  Each issue has a list of acceptance criteria; they define done.
  Before closing: confirm each is satisfied or explicitly waived in
  the close --reason. Don't close on partial — file follow-ups for
  the unsatisfied criteria instead.

CONCURRENCY
  Multiple sessions/machines can run act simultaneously. Each write
  is a new op file with a hash-derived name; new files never conflict
  textually in git. Logical conflicts (e.g. two claim ops on the same
  issue) resolve deterministically: last-write-wins by HLC timestamp,
  ties broken by op hash. There is no manual merge step.

IDENTITY
  Each checkout of a tracker has a node_id, minted on first use and
  kept in .act/.git/config (act.nodeId); it never travels with a clone.
  'assignee' strings tag work with the checkout that holds it. The MCP
  composed tools resolve identity automatically.

DEEPER DIVES
  act help machines         # work that can only run on one machine
  act help workflow         # the loop in detail with copy-pastable examples
  act help ops-model        # how the op log folds into state
  act help errors           # error-envelope contract (--json error shape & codes)
  act help redact           # remove a string from stored op files
  act <subcommand> --help   # flag reference for any subcommand

  Subcommands (comma-separated; "dep add" is one multi-word
  subcommand, not three items):
    init, version, log, list, search, ready, mine, show,
    blocks, blocked-by, create, close, reopen, delete, redact,
    update, next, finish, dep add, doctor, import, mcp,
    state import, state export, remote

  'act mine' lists issues currently assigned to your node that are
  in_progress or blocked. 'act ready --mine' filters the ready queue
  to issues already assigned to you. Both default to this checkout's
  node_id (act.nodeId in .act/.git/config); --as <id> overrides.

IMPORTING STATE INTO A DIRECTORY
  'act state import' copies this repo's .act/ state tree into another
  directory so a process working out of that directory can run act
  commands against state that mirrors this repo's view. It is
  directory-scoped: act serializes its own state into <dir>/.act/ and
  does not care what the directory is for (a git worktree, a sandbox, a
  backup — the caller's concern, not act's).

    act state import <dir>          # seed <dir>/.act/ from cwd
    act state import <dir> --force  # replace a non-empty <dir>/.act/
    act state import <dir> --json   # machine-readable summary
    act state import --from-remote <url> <dir>
                                    # clone .act/ from a remote URL
    act state import --from-cwd <source-path>
                                    # seed the CURRENT directory from
                                    # <source-path> (rebuilds index.db
                                    # locally)

  The copy stages into <dir>/.act.bootstrap/ first and atomic-renames
  to <dir>/.act/ on success, so a mid-copy failure never leaves a
  partial state behind. After the rename, an 'act ready' fold runs
  against the new directory as a round-trip validation; if validation
  fails, the directory is torn down. A small .act/.bootstrap-meta.json
  records the source root, copied_at timestamp, and a dispatch_hlc that
  'act state export' may later use as a fallback ordering signal.

  --from-remote bypasses the cwd resolver: 'git clone --depth 1 <url>'
  populates the staging dir, the rename atomic-commits it, then
  act.role=worker is written to the new clone's nested .git/config so
  the post-receive hook and upstream-sync trigger know their role. The
  clone is bounded by act.bootstrapTimeoutSeconds (default 30s; override
  via --timeout-seconds N for tests); a stalled clone past the budget is
  killed, .act.bootstrap/ is torn down, and the command exits 4 with
  envelope code 'bootstrap_timeout'. A <dir> with a non-empty
  pre-existing .act/ exits 2 with 'target_not_empty' unless --force is
  passed.

  --from-cwd inverts source and target: run it from inside the
  destination directory, name <source-path> as the source, and the
  target defaults to cwd. Use this instead of a raw
  'cp -r <source>/.act .' — that copies the source's live index.db and
  causes silent op-write loss. --from-cwd copies only the op log +
  config and rebuilds index.db locally, which is always correct.

EXPORTING STATE FROM A DIRECTORY
  Mirror of 'act state import'. 'act state export' pulls new ops from
  another directory's .act/ back into this repo:

    act state export <dir>            # copy new ops + commit + re-fold
    act state export <dir> --dry-run  # list what would be exported
    act state export <dir> --json     # machine-readable summary

  Identity is by op filename (HLC + content hash); export computes the
  set difference between <dir>/.act/ops/ and this repo's .act/ops/,
  copies new files in, stages them, and produces a single commit on the
  nested .act/.git with message 'act state export: <N> ops from
  <basename>'. Re-folds the index afterward; a fold failure is surfaced
  in the JSON envelope but does not roll back the copy or commit —
  export is one-way append.

  Re-running export with no new ops is a no-op (zero ops, exit 0). An op
  whose filename exists in this repo with divergent content is rejected
  with code op_filename_collision (a corruption signal, not a silent
  overwrite). Export does NOT push this repo's commit to its git remote
  — that's the caller's responsibility.

  Push-attached source: when the source directory's .act/.git/config has
  act.role=worker AND its remote.origin.url matches this repo's
  canonical .act/.git path (resolved from cwd of the export
  invocation), export short-circuits with the literal stderr line
  "harvest skipped, worker was push-attached" and emits an empty
  envelope (harvested_ops=[], skipped_ops=[], skipped=true,
  skip_reason=worker_push_attached). The source already pushed its ops
  directly during execution; there is nothing left to copy. A source
  with no act.role config (or an origin that doesn't match) falls
  through to the file-diff-and-copy path above — the safe default.

  The --json envelope carries:

    harvested_ops      list of op file paths (relative to .act/ops/) that
                       were newly copied into this repo this run. On
                       --dry-run, the set that WOULD be copied.
    skipped_ops        list of {path, reason} entries for source ops not
                       copied: reason already_present when this repo
                       already has the file, superseded_by_redaction when
                       an 'act redact' here replaced it (copying it back
                       would put the removed text on disk again).
    fold_diff_summary  {issues_indexed, ops_added} counts captured from
                       the index rebuild after the export commit. Zero
                       on --dry-run and on zero-op no-ops.

ACT REMOTE (PHASE 2 COORDINATION PLANE)
  The 'act remote' subcommand toggles the small set of git-config keys
  that wire the nested .act/.git repo into the Phase 2 coordination
  plane: receive behaviour, scalar timeouts/thresholds, and the
  load-bearing 'act.role' key (orchestrator | worker) that closes v1
  open-question #4.

    act remote enable               # set canonical keys + install post-receive hook
    act remote disable              # unset keys + remove post-receive hook
    act remote sync                 # push .act/.git to origin-upstream (fail-soft)
    act remote add-upstream <url>   # configure origin-upstream + initial push
    act remote add-upstream <url> --force-public
                                    # override the curated public-URL refusal
    act remote enable --json        # machine-readable summary

  Enable writes the following keys to .act/.git/config:

    act.role=orchestrator                          # role marker
    receive.denyCurrentBranch=updateInstead        # accept worker pushes
    act.readCacheTTLSeconds=5
    act.bootstrapTimeoutSeconds=30
    act.fetchTimeoutSeconds=10
    act.slowWriteThresholdMs=1000
    act.upstreamDriftThresholdCommits=50
    act.upstreamDriftThresholdSeconds=3600

  Enable also installs .act/.git/hooks/post-receive (detaches a
  background 'act remote sync' so each worker push to the orchestrator
  is republished to origin-upstream) and runs 'act doctor' as a
  verification pass. Disable unsets every key and
  removes the hook file. Both verbs are idempotent: running disable
  twice exits zero both times; running enable on an already-enabled
  repo re-writes the keys to defaults.

  'act remote sync' pushes the orchestrator's .act/.git to the
  'origin-upstream' remote if configured, and is a no-op when the
  upstream ref already matches origin. Failure is fail-soft: an
  unreachable upstream appends a JSON-line entry to .act/.sync-log and
  the verb still exits zero, so the post-receive hook's background
  invocation never blocks a worker push on upstream connectivity. The
  only non-zero exit is configuration: 'no origin-upstream configured'
  (exit 2, envelope upstream_not_configured).

  'act remote add-upstream <url>' wires the orchestrator's
  origin-upstream to <url> and does an initial 'git push origin-upstream
  <branch>' so the mirror is seeded immediately. The command refuses
  URLs that match the curated public-host patterns in
  internal/config/upstream_patterns.go (envelope upstream_public,
  exit 2, stderr literal 'refusing public upstream; pass --force-public
  to override') so an agent doesn't accidentally publish op-log churn
  to a public repo. Pass --force-public to override. Unlike 'sync',
  add-upstream's initial push is NOT fail-soft: a push failure exits 3
  so the agent learns immediately if the URL is unreachable.

  If 'act.role' is unset (legacy or hand-crafted repo), the default
  parsed value is 'worker' (safe — workers don't trigger upstream
  sync). No filesystem-path heuristic; the config key is the only
  mechanism for role decision.

GETTING THE SKILL
  The canonical Claude Code / Codex skill for act (SKILL.md plus
  reference docs) ships with the plugin — install it and agents pick
  the skill up automatically:

    /plugin install act@act

  Running just the binary (go install, or a copied bin/act-*) does not install the
  skill: the binary is CLI-only. To use the skill without the plugin,
  clone the repo and copy skills/act/ into your skills directory
  (~/.claude/skills/ or ~/.codex/skills/), or point your agent at it.
`

const helpWorkflow = `act — workflow

THE LOOP IN DETAIL

  Pulling work
    $ act ready --json
    Returns the unblocked frontier ordered by priority. Empty result
    means there is nothing to claim — either everything is closed or
    everything open is waiting on a dep.

  Claiming
    $ act update --claim <id>
    Writes a claim op + assignee=$node + status=in_progress in one
    auto-commit. If two sessions claim the same issue concurrently,
    the loser learns by running 'act show' and seeing a different
    assignee. 'act show <id>' is cheap; check it after claim if the
    work is expensive to redo. Exit 6 (claim_unconfirmed) means origin
    has not seen the claim: it is not yours yet — re-run it to confirm,
    or take other work.

  Releasing a claim
    $ act update --unclaim <id>
    Reverses a claim: returns an in_progress issue to open and clears
    the assignee, handing the ticket back to the ready pool. Use it when
    you claimed work you can't finish — releasing is honest where closing
    would falsely mark it done. Idempotent: unclaiming an issue that
    isn't in_progress is a no-op. (Closed issues stay closed — reopen,
    not unclaim, is the exit from closed.)

  Doing the work
    Implement, write tests, run them. The work commit's message must
    embed the issue's commit_marker as a trailer in the body so
    'act doctor' can correlate:

      git commit -m "implement <thing>" -m "Act-Id: act-XXXX" \
        -- path/one path/two

    Name the paths you changed after '--'. Committing with -a is
    unsafe wherever several sessions share one checkout: "all
    modified files" includes whatever a sibling session has dirty
    at that instant, and those edits land in your commit.

    Two -m flags produce a body paragraph for the trailer (separated
    from the subject by a blank line). The Act-Id trailer form
    replaces the pre-migration '(act-XXXX)' subject-line suffix;
    doctor still resolves the old form for back-compat, but new
    commits should always use the trailer.

    Under Phase 1, 'act close' commits the close op standalone in
    the nested .act/ git repo, and the agent's separate work commit
    in the host repo is independent. The two commits live in
    different repos and don't interleave; order between them is
    free.

    If you find a bug or surface gap mid-flight, file it as a
    follow-up but keep working on the current issue:

      $ act create "<follow-up title>" --type bug \
          --description "<repro>" --accept "<resolution criterion>"

  Annotating an issue
    $ act update <id> --description-append "<note>"
    Appends a note to the issue's description, separated from the
    existing body by a blank line. Use this to leave provenance on a
    ticket mid-flight — what you found, what you verified, what the
    next session needs to know.

  Retitling an issue whose scope moved
    $ act update <id> --title "<new title>"
    A listing shows the title and nothing else of the body, so a
    title that has gone stale misleads every reader before they
    reach the correction. Retitle instead of appending a note that
    says the title is wrong. Retitling is id-safe: commit markers
    and 'act doctor' key on the 'Act-Id:' trailer, never the title.

    'act log' is a read-only op-log viewer, NOT a place to write a
    note: 'act log <id> "message"' is rejected (exit 2) rather than
    silently dropping the message. The same rejection applies to a
    stray positional on any read-only verb (log, show, list, ready,
    mine, search).

  WHAT 'act list' SHOWS
    'act list' lists the WORKING SET: open, in_progress and blocked.
    Closed issues are excluded from the default listing — a tracker
    accumulates closed work indefinitely, and a default that carried
    it buried the rows anyone can act on.

      $ act list                    # the working set
      $ act list --status closed    # finished work only
      $ act list --all              # every status

    Under --all, closed rows sort AFTER everything still open,
    whatever --sort says: the grouping is fixed so live work is
    never pushed below finished work.

    'act list --under <id>' scopes the listing to the descendants of
    <id> at any depth, the same subtree 'act ready --under' uses, with
    list's status filters in place of the ready test. A closed child
    still links its open grandchild, so one call answers "does this
    epic have any open work left?":

      $ act list --under <epic> --json --limit 0   # every non-closed descendant

  COUNTING FROM A LISTING
    'act list' caps its output at 200 rows by default. A capped
    listing prints a WARNING to stderr naming how many issues were
    hidden — but the rows on stdout are still short, so any count
    taken from a capped listing is wrong.

      $ act list --limit 0          # no limit: every match
      $ act list --status open      # narrow, then count

    Never derive a count by piping a default 'act list' into a
    filter: the filter runs on rows the cap already dropped, and the
    dropped rows are systematically the low-priority ones. Filter
    with act's own flags (--status/--assignee/--type), which apply
    BEFORE the cap, or pass --limit 0. Under --json the result
    carries "total" (pre-limit match count) and "truncated".

    'act ready' caps at 50 rows and obeys the same contract: a
    capped ready set warns on stderr, --json carries "total" and
    "truncated", and 'act ready --limit 0' returns every ready
    issue.

  DEP DIRECTION PRIMER
    The canonical (child, parent) reading for dep add is:

      $ act dep add A B --type blocks
        # A is blocked by B; A is hidden from ready until B closes.

    The positional ordering is always (child, parent). For
    edge_type=blocks the natural-English direction is "child IS
    BLOCKED BY parent", not "child blocks parent" — output strings
    on 'act dep add' and 'act show' render in this direction
    ("Added: A is blocked by B"; 'dep: blocked-by B'). Two
    directional aliases preserve subject-first phrasing for callers
    that prefer it:

      $ act dep add A --blocked-by B    # same as A B --type blocks
      $ act dep add A --blocks B        # inverts: B becomes child,
                                         # A becomes parent.

    To file a follow-up AND link it as blocked by an existing issue
    in one atomic commit (replaces a separate 'act dep add' call):

      $ act create "<title>" --blocked-by <id> [--blocked-by <id>...]

    The flag is repeatable; duplicate ids fold to one edge. The
    create + add_dep ops are written under the new issue's id and
    bundled into a single commit; on any failure between op-write
    and commit-success, the partial state rolls back so the new
    issue never exists without its declared blocking edges. Same
    semantic as 'act_block --blocked-by' (the new issue is the one
    being blocked).

    For the inverse direction — a follow-up that BLOCKS an existing
    issue (e.g. a critic-review finding that must land before its
    parent fanout meta-ticket runs) — use --blocks, the mirror flag:

      $ act create "<title>" --blocks <id> [--blocks <id>...]

    Direction is unambiguous from the flag name. --blocks records
    "new ticket blocks <id>", so <id> drops out of 'act ready' until
    the new ticket closes. The add_dep op lands under <id>'s shard
    (its deps[] is what grew), not the new issue's. The two flags
    compose on a single create call when the new issue both is
    blocked by some prereqs and gates some downstream work; an id
    appearing in both is rejected as a 2-cycle.

  Closing
    $ act close <id> --reason "<one-liner>"

    Writes the close op file, runs .act/hooks/close (if present),
    stages the op, and commits it standalone in the nested .act/
    repo. Two outcomes:

      - Default: close commits standalone in the nested .act/ repo.
        The CloseResult includes commit_marker (the 'Act-Id: act-XXXX'
        trailer) for the agent's separate host-repo work commit.
      - --no-commit: op file written, not staged, not committed.

    With an origin configured on the nested .act/ repo, the close (and
    'act finish') pushes that commit itself — there is no separate
    'git push' step for the close op. With no origin remote, close and
    'act finish' commit locally and skip the push with no network: the
    close still succeeds (exit 0) and nothing reaches the wire.

    'act finish' passes on what close reports besides the close:
    'act finish --json' carries close's warnings, push_deferred and
    push_deferred_reason keys, and without --json the same warnings
    are stderr lines that start 'act finish: warning:'.

    --reason is capped at 500 bytes. The cap is deliberate: reasons
    are audit-trail summaries, intended to be readable at a glance
    from git log and 'act show'. If you want more room, the work
    commit message or a follow-up issue is the right home. Same cap
    applies to --reason on 'act reopen' and each --accept on 'act
    create'.

EXAMPLE SESSION (CLI)
  $ act ready --json | jq -r '.ready[0].id'
  act-c26a01
  $ act update --claim act-c26a01
  $ # ... edit code, write tests, run them ...
  $ act close act-c26a01 --reason "all 5 acceptance criteria green"
  Closed act-c26a01: all 5 acceptance criteria green
  $ git commit -m "implement --blocked-by flag" -m "Act-Id: act-c26a01" \
      -- internal/cli/dep.go internal/cli/dep_test.go
  $ git push

COMMIT MARKER INVARIANTS
  Emission form: 'Act-Id: act-<short>' as a trailer in the commit body
  (separated from the subject by a blank line). The short string is the
  issue's shortest-unique prefix as computed by
  ids.ShortestUniquePrefixes — variable length, minimum 6 hex chars for
  newly minted ids (4 hex chars for historical ids; both shapes remain
  valid on disk). Use
  'act show <id> --commit-marker' (or the commit_marker field on
  act_next's response) to get the canonical string;
  do NOT slice the id by hand.

  'act doctor' orphan-close greps commit messages for either the new
  'Act-Id: act-XXXX' trailer or the historical '(act-XXXX)' subject-
  line marker (back-compat for resolution, not for emission). The
  grep keys on the issue's canonical marker prefix (6 hex chars for
  new ids, the full id for historical sub-floor ids) and matches as
  a substring, so unique-prefix growth from id collisions still finds
  the right commits. Hand-rolled shapes ('issue act-XXXXXX' or 'closes
  #XXXXXX') do not match — use the canonical trailer.

  The trailer form was chosen for OSS-friendliness: it survives
  squash-merge intact, is invisible to conventional-commit linters,
  is ignored by semantic-release CHANGELOGs, and is safe for
  external contributors to ignore.

QUERYING THE BLOCK GRAPH
  Two read-only queries emit a bare, newline-separated list of issue ids
  — built for shell pipes (| xargs, $(...), while read), not for humans.
  For structured output use 'act show <id> --json'.

    act blocked-by <id>   # ids that block <id> (its blocks-edge parents)
    act blocks <id>       # ids that <id> blocks (issues blocked by <id>)

  Direction matches 'act dep add': for an edge "A blocked-by B",
  'act blocked-by A' lists B and 'act blocks B' lists A. Both accept a
  full id or unique prefix, dedupe and sort their output, and an id with
  no matching edges prints nothing and exits 0.

EXTERNAL DEPS
  Sometimes an act issue is blocked on work tracked in a sibling system
  act doesn't import — a Linear ticket, a GitHub issue in another repo,
  a Jira card, anything with its own canonical id. Attach an opaque ref
  as a blocking external dep with 'act dep add --external' — the same
  verb as internal blockers, so "blocked by X" is one command whether X
  is an act id or an external ref:

    $ act dep add <id> --external "linear:ENG-123"
    $ act dep add <id> --external "gh:org/other-repo#42" --external "..."

  Each --external writes one add_external_dep op. The ref is stored
  verbatim — act doesn't interpret it. Re-adding an already-attached
  ref is idempotent at the apply layer.

  An issue with at least one external dep is excluded from 'act ready'
  the same way an unresolved internal block excludes. The caller owns
  the lifecycle: when the upstream work is done, clear the ref with
  'act update --ext-rm' (also idempotent on absence, so an orchestrator
  can fire the clear twice without erroring):

    $ act update <id> --ext-rm "linear:ENG-123"

  The surfaces are symmetric with internal blockers: 'act dep add' adds
  the edge (--blocked-by for an act id, --external for a cross-tracker
  ref); 'act update' removes it (--dep-rm for internal, --ext-rm for
  external). An issue may carry both kinds; either keeps it out of
  'act ready' until cleared.

  One kind of ref act does look up: an ask id. A dep whose whole ref
  is 'ask-XXXX' or 'ask:ask-XXXX' (this repo's ask store) or
  '<repo>:ask-XXXX' (the store of a sibling repo) stops blocking once
  ask reports that ask resolved — act checks at read time and
  never removes the dep. An unknown is not a yes: no ask binary, a
  timeout, an open ask, or an ask closed without being resolved all
  keep it blocking. The freed ticket is marked in 'act ready' and
  'act next' output (freed_by in --json) with the ask's answer, and
  'act show' marks the freed dep's line and prints the answer. Read
  it first: close the ticket if the answer made it moot, otherwise
  clear the dep with --ext-rm and work it.

ESCAPE HATCHES
  Halt the loop and surface to the human when:
    - acceptance criteria are ambiguous or conflict
    - the fix needs a behavior change that isn't strictly additive
    - the issue's scope turns out to depend on another open issue's fix
    - tests reveal a defect deeper than the issue describes
  Otherwise: keep going.
`

const helpOpsModel = `act — ops model

EVERY WRITE IS AN OP FILE
  Issues are not stored as monolithic JSON. Each state change writes
  a new file under:
    .act/ops/<issue-id>/<yyyy-mm>/<hlc>-<hash>-<type>.json
  A file is never modified after creation. 'act redact' is the one
  command that replaces files: it writes each affected op again under a
  new name and deletes the old one (act help redact). Folding the op
  stream in HLC order produces the current state.

WHY THIS SHAPE
  Two sessions writing different ops to the same issue produce two
  different files. Git merges them trivially because new files never
  textually conflict. This gets cell-level merge semantics without
  Dolt or any custom merge driver.

HLC ORDERING
  Each op has a Hybrid Logical Clock stamp: (wall_ms, logical_counter,
  node_id). HLC combines physical wall-clock time with a Lamport-style
  logical counter so writers on different machines, with imperfectly
  synchronised clocks, still produce a deterministic order. Comparison
  is wall first, logical second, op_hash as tiebreak. This is what lets
  the fold function produce identical state from any permutation of the
  same op set.

LOGICAL CONFLICTS
  Two ops touching the same field (e.g. both setting priority)
  produce two files. The fold function applies LWW by HLC timestamp,
  ties broken by op hash. There is no manual resolution step; you
  cannot see a "merge conflict" from this.

AUTO-COMMIT
  By default each op file is committed immediately so concurrent
  sessions see each other's writes after a fetch. Use --no-commit on
  any write command to bundle multiple ops into one commit (useful
  during a bootstrap or migration).

  --branch <ref> on any write command (create, update, close, dep-add,
  reopen, delete) pins both the auto-commit and the subsequent push to
  a named branch in the nested .act/ repo, independent of HEAD or
  tracking-config defaults. A worker whose own .act/ copy lives in its
  linked git worktree passes --branch <worktree-branch> so concurrent
  agents don't fan their op commits onto a shared origin/main; the
  branch stays checked out in that copy. On a shared checkout (a
  nested .act/ not inside a linked git worktree) every write command
  refuses --branch with exit 2 (bad_flag), naming the checkout and
  writing nothing, so the checkout every session writes through
  never leaves its branch.

INDEX
  .act/index.db is a SQLite cache rebuilt on demand from the op log.
  It accelerates 'act ready' and 'act list --status closed'. It is
  derived state, gitignored, and the source of truth is always the
  ops directory.

DOCTOR
  'act doctor' verifies git history vs tracker state, including
  orphan-close detection (a commit's message references an issue
  that is still open). The 'Act-Id: act-XXXX' trailer (or, for
  back-compat, the historical '(act-XXXX)' subject-line marker) is
  what doctor greps for; including the trailer in work-commit
  messages is what makes this check work.

  The 'redaction' check reports an op file that 'act redact' replaced
  and that is back on disk, or set aside under .act/.failed-ops/ or
  .act/.collisions/, as redaction-leftover, which 'act doctor --fix'
  deletes, committing and publishing the removal. It reports two
  redactions that rewrote the same op independently as
  redaction-conflict, which --fix leaves alone: re-run each
  'act redact' with its patterns file.

  A STATUS THE OP LOG DOES NOT SUPPORT
  The 'status-vs-oplog' check compares, for every issue, the status
  the index answers with against the status the op log supports —
  both the op files on disk and the committed history of the nested
  .act/ repo. The committed history is the view that survives a
  sweep, a rollback, or another machine, and nothing else in act
  compares against it.

  Two shapes, and they mean opposite things:

    - 'this status is not durable yet' (warn): an op file is in
      .act/ops/ but is not committed. Normal for the instant a write
      takes; not normal for the minutes a slow pre-close gate runs,
      and during that window every reader sees a status that a
      rollback can still take back.
    - 'an op was retracted with no record of the retraction' (error):
      HEAD carries an op file the working tree no longer has. That is
      loss. The finding names the file and the 'git -C .act show'
      command that recovers it.

  Both messages are echoed bare to stderr, like the other
  load-bearing doctor findings, so a session can see them without
  parsing the bracketed human output.

  'act show' CARRIES THE SAME WARNING
  You should not have to think to run doctor. 'act show' folds the op
  FILES under .act/ops/, so it can answer with a status that exists on
  disk and nowhere durable — normally for the milliseconds between
  writing an op and committing it, but for the whole run of a
  pre-close gate that runs a test suite. When this issue's op files
  and the nested repo's HEAD disagree, show prints to stderr, in both
  human and --json modes:

    WARNING: this status (closed) is NOT DURABLE yet: 1 op file in
    .act/ops/ (<name>) is not committed. It is invisible to every
    other machine, and a failed gate or rollback can still take it
    back — do not report it as verified.

  and the mirror image, 'is BEHIND the committed op log', when HEAD
  tracks an op file .act/ops/ no longer has. Under --json the same
  facts appear as a 'durability' object; the key is absent when there
  is nothing to say, so a clean read is byte-identical to before.

CWD ROBUSTNESS
  All act commands resolve the host repo root from any working
  directory inside the project tree, including from inside .act/
  itself. Persistent-shell harnesses (tmux, Claude Code's Bash tool)
  occasionally leave cwd inside .act/ after a cd; act skips the
  nested .act/.git and finds the real host repo above it so commands
  continue to work correctly.
`

const helpErrors = `act — error-envelope contract

WHAT THIS IS
  Every act subcommand that fails under --json emits a single JSON
  object on stdout and exits non-zero. stderr stays empty so an agent
  parsing stdout never has to also drain stderr. Without --json, the
  same failure prints a one-line human-readable message to stderr.

  This page is the canonical contract. If you are implementing a new
  error path, you should not need to read internal/cli/errors.go to
  do it correctly — the shape, the code list, and the length rules
  are all here.

ENVELOPE SHAPE
  {
    "error":   "<code-slug>",     // required, stable identifier (snake_case)
    "message": "<human-readable>", // required, may be empty string
    "details": { ... }             // required key; always an object,
                                   // possibly empty {}.  Never null,
                                   // never absent.
  }

  Field order in the encoded JSON is fixed (error, message, details)
  to keep golden tests stable. The "details" key is always present
  even when empty so downstream parsers can rely on it.

ERROR CODES (STABLE; RENAMING IS A BREAKING CHANGE)
  Two tiers, both surfaced verbatim in the "error" field:

  Spec canonical codes (per spec.md §error-envelope):
    not_in_git              act run outside a git repo; also what the act_show,
                            act_log and act_search MCP tools answer when the
                            repo has no .act/ (the CLI commands exit 0 there)
    act_not_initialized    .act/ missing in this repo
    issue_not_found         id resolved to nothing
    id_ambiguous            short id matched 2+ issues
    version_skew            an op's writer_version is newer than this binary's;
                            reported only by 'act version --check-repo' (exit 4)
    claim_lost              concurrent claim won the race
    claim_unconfirmed       claim op committed and queued, but origin has not
                            seen it (exit 6); re-run the claim to confirm
    cycle_detected          dep edge would close a cycle
    dep_not_found           dep target id resolved to nothing
    hook_failed             a .act/hooks/<event> script exited non-zero or timed out
    import_invalid_jsonl    'act import' could not parse a line

  Internal / per-command codes (also stable; tests pin them):
    bad_flag                argparse rejected a flag/value
    cycle                   legacy alias used by 'dep add'
    claim_failed            claim could not be written, committed or rebased
                            (a fetch or push that does not reach origin makes a
                            won claim claim_unconfirmed, exit 6; not this)
                            (a stale index.lock/HEAD.lock blocking the claim
                            answers stale_git_lock, also exit 1; not this)
    config_read_failed      .act/config.json unreadable, or node_id
                            unreadable/unwritable in .act/.git/config
    index_open_failed       SQLite open failed
    index_query_failed      SQLite query failed
    index_rebuild_failed    cache rebuild failed
    envelope_invalid        op file's envelope schema invalid
    payload_invalid         op file's payload failed Validate()
    marshal_failed          json.Marshal returned an error
    fold_failed             folding op log into state failed
    ops_scan_failed         walking .act/ops failed
    ops_walk_failed         walking .act/ops failed (alt site)
    ops_read_failed         reading an op file failed
    push_failed             git push returned non-zero
    write_failed            os.WriteFile failed
    stat_failed             os.Stat failed
    walk_failed             generic filepath.Walk failure
    no_repo                 no .act/ where the command looked (or, from an MCP
                            tool call, no host git repo)
    import_failed           'act import' wrote nothing usable
    tracker_not_checked_out tracker remote exists; this checkout lacks it
    act_already_initialized 'act init' on a repo that already has .act/config.json
    act_state_not_initialized 'act state import' source has no nested .act/.git
    bad_input               'act migrate' got a --from/--to pair it cannot use;
                            'act redact' patterns file breaks a rule (no
                            patterns, one under 8 bytes, one inside [redacted])
    blocked_by_external_dep close or claim of an issue with an open external dep
    blocked_requires_dep    'act update --status blocked' with no blocked-by edge
    bootstrap_timeout       'act state import --from-remote' clone ran past its budget
    bootstrap_validation_failed 'act state import' result failed its own check
    branch_failed           'act close --branch' could not switch to the branch
    commit_failed           'act close' could not commit its op
    doctor_failed           'act remote enable' stopped on a doctor error finding
    file_not_found          --description-file (or its append twin), or
                            'act redact --patterns-file', names no file
    fts_parse               'act search' query the index rejected
    has_descendants         'act delete' of an issue with live children, no --cascade
    hash_failed             'act close' could not hash its op for the hook
    id_collision            'act create' could not find a free id in 8 tries
    init_dirs_failed        'act init' could not create the .act/ directories
    init_hooks_failed       'act init' could not write .act/hooks/close.sample
    init_ops_failed         'act init' could not write .act/ops/.gitkeep
    internal                a command got a result of a type it does not handle
    invalid_flag            'act search' rejected --in, --limit or an empty query
    io_failure              'act migrate' could not read .act/ops
    migration_not_found     'act migrate' has no migration for (from, to) (exit 5)
    nested_init_failed      'act init' could not create the nested .act/ git repo
    nonce_failed            'act create' could not generate a nonce
    op_filename_collision   'act state export' found an op file with other content
    query_failed            'act search' query failed in SQLite
    redact_failed           'act redact' step failed (the message names it);
                            re-run it: a partial pass is finished by the next
    redact_residual         'act redact' found a listed string where it does not
                            rewrite; details.paths names the files
    redact_unconfirmed      'act redact' redacted and committed here, but origin
                            has not seen it (exit 6); re-run once it is reachable
    remote_unreachable      'act state import --from-remote' clone failed, or
                            'act redact' could not fetch origin (nothing changed)
    stage_failed            'act close' could not git-add its op file
    stale_git_lock          a leftover index.lock / HEAD.lock blocks the write
    target_not_empty        'act state import' target .act/ is not empty, no --force
    tombstoned              'act show --commit-marker' of a deleted issue
    transform_failed        'act migrate' transform returned an error
    unknown                 a failure that supplied no code of its own
    upstream_not_configured 'act remote sync' with no origin-upstream
    upstream_public         'act remote add-upstream' URL matches a public-host pattern
    worker_state_not_found  'act state export' of a directory with no .act/
    write_config_failed     'act init' could not write .act/config.json
    write_lock_timeout      another act process held .act/.write.lock too long

  MCP-only codes (the "error" of an isError tool result; never a CLI exit):
    bad_args                tool arguments missing or of the wrong type
    block_failed            act_block could not write its dep op
    method_not_allowed      write tool called on a --read-only server
    read_only_violation     composed write tool called with read_only set
    unknown_tool            tools/call named a tool the server lacks

  These rows are every code the source emits and no other: a constant
  that nothing emits has no row. docs/spec.md "1. Error handling" gives
  each code's exit code, message format and details keys.

NO ACT STATE IN THIS CHECKOUT
  .act/ is gitignored, so a fresh clone has no tracker and read commands
  say "this is normal in CI / fresh clones" and exit 0. If you keep each
  project's tracker in a git remote, tell act where, once per machine:

    export ACT_TRACKER_REMOTE='ssh://host/srv/trackers/{repo}.git'
    # or the first line of $XDG_CONFIG_HOME/act/tracker-remote
    # (default ~/.config/act/tracker-remote)

  {repo} is the host repo's directory name; a leading ~/ is expanded.
  Inside a linked git worktree, {repo} is the main repo's directory name.
  When that remote exists but this checkout has no .act/ (or no
  .act/config.json), every guarded command exits 3 with
  tracker_not_checked_out, naming the remote and the recovery command,
  instead of calling it normal. When the remote does not exist, the
  fresh-clone wording is unchanged. act ships no default location.
  act mcp still starts; its tool calls return the same error envelope.
  act init refuses too, printing the clone recovery, rather than start a
  divergent tracker; act init --force-new starts a new tracker anyway.

  When in doubt, add a new constant in internal/cli/errors.go rather
  than reusing one. Callers pin codes; rename = breakage.

DETAILS KEYS PROMOTED VERBATIM
  Normalize() lifts these well-known keys from legacy payloads into
  details automatically; new code should also place them under
  details rather than at the top level:

    candidates, path, winner, winner_node_id, winner_hlc,
    stderr_tail, issue_id, query, prefix, target, exit_code, hook

  stderr_tail is capped at MaxStderrTail = 4096 bytes (last N bytes
  preserved — most recent output is most diagnostic).

LENGTHS ARE BYTE-COUNTED
  All length checks across act use Go's len() on the raw string,
  which counts BYTES, not runes. Precedent lives in
  internal/op/payloads.go (e.g. create.title <= 256, accept[i] <= 500,
  close.reason <= 500). Apply the same rule when adding new
  validations: a 200-byte cap with a multibyte UTF-8 string may
  reject before 200 user-visible characters, and that is intentional —
  it gives a stable, language-independent ceiling for op file size.
  Document any rune-counted exception explicitly in the error
  message.

EMITTING AN ERROR
  - Build an Envelope via cli.New(code, message, details). nil
    details is fine (encodes as {}).
  - Call cli.Emit(env, asJSON, stdout, stderr). With asJSON=true the
    JSON goes to stdout and stderr stays empty; with asJSON=false
    a single line goes to stderr (message if non-empty, else code,
    no period, no ANSI).
  - For legacy / ad-hoc payload shapes, cli.Normalize(payload)
    squashes them into the canonical envelope without losing fields.

EXIT CODES
  exit 0   success
  exit 1   runtime failure (generic; not covered by a more specific code)
  exit 2   usage error (bad flags, usage conflict, or missing prerequisite)
           blocked_by_external_dep — issue has ≥1 open external dep; clear
             with --ext-rm or override with --force on update --claim / close
  exit 3   issue_not_found — id resolved to nothing (zero prefix matches)
  exit 4   bootstrap_timeout — 'act state import' clone exceeded its budget
  exit 5   claim_lost — concurrent claimer won; this claim lost the race
  exit 6   claim_unconfirmed — the claim op is committed and queued, but
           origin has not seen it (reason origin_unreachable or push_failed),
           so it is not yours yet. Do not dispatch on it: re-run the same
           claim later (it writes no second op and answers 0, 5 or 6) or
           take other work. Not under --isolated or --offline.
  exit 6   redact_unconfirmed — 'act redact' redacted and committed this
           checkout, but the push did not reach origin, so origin and every
           other checkout still hold the text. Re-run the same command once
           origin is reachable.
  The envelope is emitted before exit; success paths emit no envelope at all.

  A FAILED PUSH IS NOT A FAILED WRITE. Once a write's op is committed in
  the nested .act/ repo it is durable, so a push that can't reach origin
  exits 0: the commit is queued in .act/.pending-pushes, an
  'act: WARNING:' block on stderr says so, and 'act close --json' and
  'act update --json' set push_deferred: true. Do NOT re-run the command
  — re-running duplicates the op.
  The next write without --offline or --isolated
  publishes the backlog; 'act remote sync' does not (it pushes to
  origin-upstream, never to origin).
  'act create', 'act reopen', 'act dep add' and 'act delete' --json set
  push_deferred: true and push_deferred_reason the same way.
  A CLAIM IS THE EXCEPTION. A claim is the fleet's mutual-exclusion
  signal, so one origin has not seen is not a win: 'act update --claim',
  'act next' and MCP act_next answer exit 6 claim_unconfirmed (the op
  still committed and queued). Re-running the claim is how to confirm
  it: a re-claim writes no second op.
  Failures BEFORE the commit — op write, staging, hook, commit — still
  exit non-zero, because nothing landed. (The old push_exhausted exit-4
  envelope was retired for exactly this reason; see act help errors.)

AN OP WHOSE COMMIT FAILED IS INVISIBLE
  The other half of that contract. When the stage or commit step fails,
  act moves the op file it had written OUT of .act/ops before
  returning, so no later read can fold it: a non-zero exit and a later
  'act show' / 'act list' always agree that the write did not happen.
  Ops that DID land locally — the --offline / pending-push path — are
  untouched by this; only the op whose own write just failed is
  withdrawn.

  A STAGE failure follows the same rule. Its usual cause is a stale
  .act/.git/index.lock; the stale_git_lock remedy, and the README's
  "If a write is interrupted" runbook, copy the op back from
  .act/.failed-ops/ once the lock is removed.

  'act update --claim' follows it too: a claim whose stage or commit
  failed leaves the issue unclaimed. A stale HEAD.lock, which fails the
  commit step rather than the stage, also reports stale_git_lock.

  Confirm the lock is really stale before removing it. act serializes
  its own writers on .act/.write.lock, so once no act command is
  mid-write in this checkout (an idle 'act mcp' server holds no lock)
  the only live owner can be a git process: check with
  pgrep -fl '(^|/)git( |$)' and wait for any match to exit. Deleting a
  lock a live git process holds corrupts its operation, which is why
  the stale_git_lock remedy puts this check before the rm.

  The envelope is preserved, not deleted. It is moved intact to
  .act/.failed-ops/<timestamp>/ops/... and that path is reported back:
  under --json as details.quarantined_op, and in the plain-text message
  as '(op file preserved at <path>; nothing was recorded)'. Copy it
  back under .act/ops/ and commit it to replay the write verbatim, or
  ignore it and simply re-run the command — re-running is safe here,
  precisely because nothing was recorded.
`

// helpRedact is `act help redact` (docs/redaction-design.md §9).
const helpRedact = `act — redact

WHAT IT DOES
  'act redact' removes a string from every stored op file that holds it.
  An edit with 'act update' only adds a newer op; the older files, the
  create op included, keep the old text, and 'act log' still prints it.
  Redaction replaces the string with [redacted] inside those files:
  each is written again as a new op file, the old file is deleted, and
  a 'redact' op on each issue records that it happened. 'act show' and
  'act log' then render [redacted] in its place.

USAGE
    act redact --patterns-file PATH [--dry-run] [--json]

  PATH lists the strings to remove, one per line; '-' reads stdin. They
  are never taken from the command line: a positional argument is
  refused (exit 2) without being echoed. act prints counts only — never
  a pattern, the text it matched, or the text around it.

  Patterns are literal and case-sensitive, not regular expressions.
  Surrounding spaces and tabs are trimmed and blank lines skipped. Each
  must be at least 8 bytes; give a shorter secret together with the
  words written next to it. List every written form (with and without
  dashes or spaces) on its own line. To build the file without
  displaying the secret, extract it straight into the file, e.g.
    grep -rhoE '<its shape>' .act/ops | sort -u > /tmp/patterns
  and delete the file afterwards.

  --dry-run prints the counts a run would produce and changes nothing.

WHAT IT REWRITES
  Titles, descriptions, acceptance criteria, close/reopen/unclaim
  reasons and external dep refs, in every issue, plus the op files act
  set aside under .act/.failed-ops/ and .act/.collisions/. It then
  deletes and rebuilds .act/index.db. If a string also occurs somewhere
  act does not rewrite (an assignee, a machine label, a hook script, a
  compaction snapshot under .act/snapshots/), nothing is changed and
  the command exits 1 (redact_residual), naming the files. Exit 0 means
  a final scan found none of the strings in any file under .act/
  outside .act/.git. Running it again is a no-op and is how to check.

OTHER MACHINES
  The rewrite is one commit, pushed like any write; origin must be
  reachable or nothing is changed (exit 3). Another checkout drops the
  old files and receives the rewritten ones on its next sync, and
  rebuilds its index on its next read; until then it still holds and
  shows the old text. Run the same command on any checkout that had
  unpublished work.
  'act doctor' reports an old file that reappears (redaction-leftover;
  'act doctor --fix' removes it).

  Exit 6 (redact_unconfirmed): this checkout is redacted but the push
  did not reach origin, so origin and every other checkout still hold
  the text. Re-run the same command once origin is reachable.

WHAT IT DOES NOT REMOVE
  act redact does not rewrite git history. Every commit of the nested
  .act/ repo made before the redaction still holds the original text —
  in this checkout, on origin, on any upstream, in every clone and in
  every backup of them — and 'git -C .act log -p' prints it. Treat a
  redacted secret as still readable by anyone who can read those
  repositories, and rotate it if it can be rotated.
  An issue's id is derived from its original create op, so for a string
  that was in an issue's first title or description the id remains a
  24-bit fingerprint of it.
  Text copied out of the tracker (host-repo commits, handoff docs,
  transcripts) is outside act.

EXIT CODES
  0  done and verified (or nothing matched)
  1  redact_residual, redact_failed
  2  usage: bad flag, positional argument, bad patterns file
  3  origin unreachable (nothing changed), no tracker, file not found
  6  redact_unconfirmed
`

// helpMachines is `act help machines`: the whole machine-affinity contract
// in one screen, for an agent that has just been told a queue is empty and
// wants to know whether to believe it (act-2c7be3).
const helpMachines = `WORK THAT CAN ONLY RUN ON ONE MACHINE

  An issue can be PINNED to a machine. 'act ready' and 'act next' on any
  OTHER machine exclude it; 'act list' and 'act show' still show it
  everywhere. The point is to keep a work queue honest: a ticket that can
  only be done on the laptop is not ready work on the mini, and offering
  it there costs a session that surveys, finds nothing it can do, and
  exits.

  The default is "runs anywhere", and every issue filed before this
  existed means exactly that. A pin only ever SUBTRACTS from where work
  can run.

PINNING

    act create --machine laptop "..."   # at filing time — when it is known
    act update <id> --machine laptop    # later
    act update <id> --machine ""        # un-pin

  Labels are free-form: printable ASCII, no spaces, 64 bytes or less,
  compared case-insensitively.

THIS MACHINE'S LABEL

    act machine                # print it, and where it came from
    act machine --set mini     # name this machine

  Resolution order: $ACT_MACHINE, then $XDG_CONFIG_HOME/act/machine
  (default ~/.config/act/machine), then the short hostname.

  act SHIPS NO MAPPING from hostnames to labels — it cannot know your
  fleet. It ships the mechanism; you name the machines.

WHEN A MACHINE HAS NO LABEL, NOTHING IS EXCLUDED

  Only an EXPLICIT label (the env var or the config file) filters. A
  label merely inferred from the hostname is printed and never acted on,
  because it can change underneath you — an OS rename, a lost config
  file — and a label matching nothing would hide every pinned issue on
  every machine at once, while suppressing the very warning that would
  have told you: a queue whose ready count fell to zero is one nothing
  launches into, so nobody would ever run 'act ready' there to see it.
  So act fails open and says so.

READING THE OUTPUT

  Excluded rows are reported on stderr, in both human and --json mode:

    act ready: 7 ready issues are pinned to another machine and were excluded.
      this machine: "mini" (from /Users/you/.config/act/machine)
      see them with: act ready --all-machines

  --json carries a 'machine' object: {label, source, filtered,
  pinned_elsewhere}. It is ALWAYS present, so its absence means the act
  you are talking to predates machine affinity. 'filtered' says whether
  rows were actually excluded; 'pinned_elsewhere' counts rows needing
  another machine either way. Pinned rows carry their own 'machine' key
  and render as '@label' in the human listing.

SURVEYING, AND THE ONE THING NOT TO DO

    act ready --all-machines          # see everything
    act next --peek --all-machines    # what another machine would take

  'act next --all-machines' WITHOUT --peek is refused. 'act next' claims,
  and claiming an issue pinned elsewhere makes it in_progress — which
  removes it from the ready set on EVERY machine, including the one that
  could have done it. Take one deliberately with 'act update <id> --claim'.

TWO-MACHINE WORK

  A ticket needing two machines at once cannot be pinned honestly: no
  single label is true. Split it into one ticket per machine with a
  blocks edge. If it genuinely cannot be split, leave it unpinned and say
  which machines it needs in the description.
`
