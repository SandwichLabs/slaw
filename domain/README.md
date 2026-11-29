# `domain/`: the DomainForge model of Slaw

This folder is a [DomainForge](https://github.com/SandwichLabs/domainforge) project: Slaw's
lifecycles and business rules written down as a model you can check, with every element linked
to the code it describes (`sources:` paths are relative to the repository root, `sources.base: ..`).
The model is a claim about the code. The **agreement tests** check that claim against the real
functions, in the normal `go test ./...`.

| Context | What it models | Agreement tests |
|---|---|---|
| `Semantics` | a proposal's lifecycle (open → accepted or rejected), the accept pin and the stale decision table for an entity, metric or join, a proposal file's fields; flow `DecideProposal` | `verify/proposals_test.go`: real `proposals.Accept`, `Reject`, `Validate` |
| `Trust` | allow, deny and revoke of a `.env`, script view or HTML page, and the reported state (`none`, `undecided`, `allowed`, `changed`, `denied`); flow `AllowView` | `verify/trust_test.go`: real `dotenv.Decisions` and `trustfile.AllowIfNote` |
| `Watches` | a watch file (one question, one condition), a check's outcome, the `slaw watch check` exit code | `verify/watches_test.go`: real `watches.Decode` and `workspace.CheckWatches` with a scripted runner |
| `Agent` | tiers and the only-tighten rule, tool and statement gates, the write gate, the approval lifecycle, receipt retention, params, minting and `get_receipt`; flow `AgentWrite` | `verify/agent_test.go` (exported functions) and `internal/agents/domain_agrees_test.go` (the unexported `checkSQLClass`, `writeGates` and `get_receipt`) |

## Layout

```
domainforge.yaml        project settings: targets (tla, eval go-only strict, docs; no openapi/jsonschema)
glossary.yaml           terms;  requirements.yaml  REQ-nnn, each citing docs/reference/
contexts/<ctx>/         the model: context.yaml, objects/*.yaml (fields, machines, rules), flows/*.yaml
gen/eval/go/            the generated evaluator, package domaineval (committed: the tests import it)
gen/tla/                TLA+ modules and configs, checked by `domainforge gen check`
gen/docs/               Markdown docs with diagrams, one page per context
verify/                 agreement tests (package verify)
```

`gen/` is generated: never edit it by hand. It is committed so that CI and a fresh clone build and
test without the domainforge binary.

## Commands

| Task | Needs | Does |
|---|---|---|
| `task domain:verify` | Go | the agreement tests (`task test` runs them too) |
| `task domain:check` | domainforge | `validate` (structure plus every rule case), `rule test`, `gen run --check` (gen/ is current), `gen check` (TLA+) |
| `task domain:gen` | domainforge | `validate`, `gen all`, then the agreement tests |

DomainForge has no releases yet. Build it from source (`git clone` SandwichLabs/domainforge, then
`task install` there) and check `domainforge version`. This model was last generated with commit
`cf0d8be`; `gen/eval/bundle.json` records the version. Its own docs: `docs/tutorials/04-existing-codebase.md`
(this setup), `docs/project-behaviour.md` (machines, rules, flows), `docs/eval.md` (the Go API).

## Working with it

The model moves with the code.

- **Changing behaviour on purpose:** change the model first (edit `contexts/…` or `domainforge apply
  -f doc.yaml`), run `task domain:gen`, see the agreement test fail against the old code, then change
  the code until it passes.
- **An agreement test fails after a code change:** the code and the model disagree. Decide which is
  right and fix that one. Never weaken a test or bend the model to make it pass.
- **A new lifecycle or rule set:** "done" includes its model and an agreement test. Model a machine
  only where the code has a real status that moves. An outcome that is computed (a watch check) is a
  rule over a value object.
- **Every new agreement test gets a mutation check:** break one guard or rule in the model,
  regenerate, and confirm the test fails, then restore it. A mutation that also breaks one of the
  model's own rule cases blocks `gen all` (the model has an error), so drop that case in the mutated
  copy, or the test runs against the old bundle and passes for the wrong reason.

Lessons from writing this model:

- Quote YAML values that YAML reads as something else (`null`, `~`, `yes`, `on`, a `ref:` with a
  colon). An unquoted `null` in an enum is silently written as `""` (domainforge#127).
- DomainForge refuses YAML aliases of mappings, so write repeated transitions out.
- A rule whose `&&` parts share no fields is better written as separate rules: one rule over many
  integers can pass the TLA checker's state cap (domainforge#128).
- A choice the person makes is an interruption or an event of its own, not a failure path: a
  failure path is taken only when a step is blocked (a guard fails).
- Rule IDs are global to the project (in use: `R-001`, `R-002`, `R-010`, `R-020`–`R-024`, `R-030`–`R-040`).
- `gen/eval/go/bundle.go` is not gofmt-clean (its constant blocks are unaligned; domainforge#129).
  CI is unaffected: golangci-lint skips generated files and CI runs no plain `gofmt -l`. Do not
  format it by hand, since `gen run --check` would then report it as edited.

## What the checks prove

**The model's own checks.** `validate`, `rule test` and `gen check` prove the model is
consistent: every rule case passes, no lifecycle has a dead end or a trap, and every state, step
and flow ending can be reached. `gen check` passes 73 checks over 19 modules. The lifecycle and
flow modules are trustworthy. Four rules modules are **optimistic** (`Agent_PolicyResolution`,
`Semantics_Proposal`, `Watches_WatchCheck`, `Watches_Watch`): their expressions hold unknowns
(string functions, optional fields), so a satisfiable witness may be one the model never reaches.
Read them as "not contradicted", not "proved". These checks found one model error:
`AgentWrite`'s first draft had a decline as a failure path that no run could take. A decline is
the person's choice, not a blocked step, so it is now an interruption.

**What the agreement tests prove about Slaw's code.** They prove it only for the cases they list:
1,102 cases in 19 test functions. Each test lists every combination the model tells apart. Every
assertion requires each rule to evaluate to `pass`, so a rule that cannot read a renamed field
fails instead of coming back `unchecked`.

**Mutation checks.** One model mutation was run for each of these, and each made its test fail:

- the accept guard (overwrite), `R-001`, `R-002` and the reject effect;
- the `.env` allow guard, the view allow guard and `R-010` (both decision suites);
- `R-020`, `R-021`, `R-022` and `R-023`;
- `R-030`, `R-031`, `R-032`, `R-033`, `R-035`, `R-036`, `R-037`, `R-038`, `R-039`, `R-040`, the
  write gate, and the approval guards;
- both new flows (`AllowView`, `AgentWrite`).

`TestAgrees_DecidedProposalsStayDecided` was not mutated: breaking it needs a transition out of a
terminal state.

**Narrower than the names suggest:**

- **Views and pages:** the tests drive `trustfile.AllowIfNote`, the step
  `workspace.AllowArtifactViewCtx` takes, not the workspace method itself. The `none` state for a
  view with no usable hash is supplied by the test, following `ArtifactViewStateCtx`, not read
  from it.
- **Approvals:** the queue is ended five real ways. The second event in each pair is checked
  against the model only (the code's late `Resolve` must return false).
- **Proposals:** only entity, metric and join targets are exercised. A glossary proposal (stale by
  its own term) and `AcceptMany` (stops at the first refusal) are not covered.
- **`get_receipt`:** the receipts are minted for real, but the test states each receipt's actor
  and session rather than reading them from the stored receipt.

**Not modelled, so not checked:**

- a proposal's definition document, `proposed_at`'s RFC 3339 shape, evidence and hidden runes;
- a watch's `params`;
- the SQL classifier itself (the model takes the class as given);
- the approval condition inline in `Handler.Handle` and `runQuery` (checked only through
  `writeGates` with Ask before changes off);
- the `watch check` exit code (`R-024` holds its rule cases, but `cmd.watchExit` is unexported and
  has no agreement test).

## Findings

Disagreements found while building the model, and what was done.

| # | Where | Finding | Status |
|---|---|---|---|
| 1 | model | The first model let a blank rationale (`"   "`) through; `proposals.checkText` requires `strings.TrimSpace(v) != ""`. Caught by `TestAgrees_ValidateMatchesCheckObject`. | Fixed in the model (`pattern: '\S'`). |
| 2 | model | `valueState: [… null …]` became an empty enum value (domainforge#127). | Fixed in the model (`is_null`); reported upstream. |
| 3 | model | `AgentWrite`'s decline failure path could never be taken (`gen check`: `Reachable_failed` unreached). | Fixed: two events (`ApprovalGranted`, `ApprovalDeclined`), and the decline is an interruption. |
| 4 | docs vs code | `docs/reference/artifacts.md` and `workspaces.md` say a deny holds "until revoked". In code an allow also replaces a deny (`trustfile.Decisions.Allow`, `AllowIfNote`; tested in `TestDecisions_DenyHoldsAcrossContent`). The model and `verify/trust_test.go` follow the code. | Open: the doc wording. |
| 5 | docs vs code, latent | `docs/reference/watches.md` says a text column is an error for a threshold. `thresholdValue` checks the type only when the column has one (`t != ""`), so text holding a number in an untyped column is read as the number. The engine always sets `Type` from DuckDB's `DatabaseTypeName()` (`internal/engine/scan.go`), so no real run reaches this today; only a runner that returns untyped columns would. Pinned in `verify/watches_test.go` ("untyped text holding a number"). | Open, low: decide whether the check should refuse an untyped column. |
| 6 | design note | A view's allow needs the hash the person was shown (`AllowIfNote`, `ErrViewChanged`). A `.env` allow takes no shown hash: `AllowDotEnv` allows whatever the file holds when Allow runs, which may differ from the names the prompt showed. The model records the asymmetry (`subject == 'dotenv'` in the allow guard). | Open: intended or not. |

The readers also reported these, and they were not checked here:

- an interrupted watch whose run had already returned can keep `ok` or `alert` with `Interrupted`
  set, where `watches.md` says it is reported as an error;
- the headless-approval text in `agent-policy.md` omits the slaw.yaml clause and the MCP restart
  note;
- `agent-policy.md`'s validated-first list omits `write_watch` and `propose_definition`.

## CI

CI needs nothing new today. `go test ./...` runs the agreement tests against the committed
`gen/eval/go`, and golangci-lint passes over the generated code with no exclusions.

**The generated files carry the domainforge version.** `gen/eval/bundle.json` records the
version that generated it (`task install` stamps it from `git describe`). A different domainforge
build makes `gen run --check`, and so `task domain:check`, report `gen/` as stale even when the
model is unchanged. After upgrading domainforge, run `task domain:gen` and commit `gen/` on its own,
so the diff shows only the stamp plus any real change in output (domainforge#130). A CI job must produce exactly the version
string recorded in the committed `gen/eval/bundle.json`. That string comes from ldflags, so a plain
`go install …@tag` may stamp a different one than `task install` does: check `domainforge version`
in the job against the bundle before trusting a stale result.

What CI cannot run yet is `task domain:check`, because DomainForge's repository is private and has
no releases. Once it is public, add a job like this to `.github/workflows/ci.yml` (pin the
action and the version as the other jobs do):

```yaml
  domain:
    runs-on: ubuntu-22.04
    steps:
      - uses: actions/checkout@<sha>
      - uses: actions/setup-go@<sha>
        with: {go-version-file: go.mod}
      - name: Install domainforge
        run: go install github.com/SandwichLabs/domainforge/cmd/domainforge@<the version in gen/eval/bundle.json>
        env: {CGO_ENABLED: "0"}
      - uses: arduino/setup-task@<sha>
      - run: task domain:check
```

Until then, a private-repo variant needs a token that can read SandwichLabs/domainforge (for
example a fine-grained token in a repository secret, used through `GOPRIVATE` and a git
`url.insteadOf` rewrite), and the same steps. Run `task domain:check` locally before pushing a
model change.
