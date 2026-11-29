package verify

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domaineval "github.com/SandwichLabs/slaw/domain/gen/eval/go"
	"github.com/SandwichLabs/slaw/internal/semantics"
	"github.com/SandwichLabs/slaw/internal/semantics/proposals"
)

var t0 = time.Date(2026, 10, 29, 15, 30, 12, 0, time.UTC)

func metricDraft(replaces string) proposals.Draft {
	return proposals.Draft{
		Kind: semantics.KindMetric, Name: "net_revenue",
		Definition:  map[string]any{"query": "net_revenue_base", "measure": "sum(amount)"},
		Rationale:   "Refunds are excluded.",
		ReplacesRev: replaces,
	}
}

// proposalState is a proposal as the model's Semantics.Proposal sees it.
func proposalState(p *proposals.Proposal) map[string]any {
	return map[string]any{
		"id": p.ID, "version": p.Version, "kind": string(p.Kind), "name": p.Name,
		"status": p.Status, "proposed_at": p.ProposedAt, "proposed_by": p.ProposedBy,
		"rationale": p.Rationale, "replaces_rev": p.ReplacesRev, "decided_at": p.DecidedAt,
	}
}

// acceptCase is one situation a person may accept in. The target is the
// metric file the proposal writes.
type acceptCase struct {
	replaces  bool   // the proposal was made against an existing file
	target    string // absent, same, changed, as_proposed
	overwrite bool
	pin       string // shown, empty, wrong
}

func (c acceptCase) String() string {
	return fmt.Sprintf("replaces=%v/target=%s/overwrite=%v/pin=%s", c.replaces, c.target, c.overwrite, c.pin)
}

func acceptCases() []acceptCase {
	var out []acceptCase
	for _, replaces := range []bool{false, true} {
		for _, target := range []string{"absent", "same", "changed", "as_proposed"} {
			if !replaces && target == "same" {
				continue // a new proposal has no earlier file to keep
			}
			for _, overwrite := range []bool{false, true} {
				for _, pin := range []string{"shown", "empty", "wrong"} {
					out = append(out, acceptCase{replaces, target, overwrite, pin})
				}
			}
		}
	}
	return out
}

// arrange builds the case in real stores and returns the open proposal.
func arrange(t *testing.T, c acceptCase) (*proposals.Mock, *semantics.Mock, *proposals.Proposal) {
	t.Helper()
	ctx := context.Background()
	props, sem := &proposals.Mock{}, &semantics.Mock{}
	replaces := ""
	if c.replaces {
		orig := &semantics.Metric{Name: "net_revenue", Query: "q", Measure: "sum(a)"}
		require.NoError(t, sem.PutMetric(ctx, orig))
		replaces = orig.Rev
	}
	p, err := proposals.Build(metricDraft(replaces), t0, proposals.ByAgent)
	require.NoError(t, err)
	require.NoError(t, props.Create(ctx, p))
	cur, _ := sem.Metric(ctx, "net_revenue")
	switch c.target {
	case "absent":
		if cur != nil {
			require.NoError(t, sem.DeleteMetric(ctx, "net_revenue"))
		}
	case "changed":
		m := &semantics.Metric{Name: "net_revenue", Query: "q", Measure: "sum(b)"}
		if cur != nil {
			m.Rev = cur.Rev
		}
		require.NoError(t, sem.PutMetric(ctx, m))
	case "as_proposed":
		text, err := p.Render()
		require.NoError(t, err)
		_, err = sem.PutSource(ctx, semantics.KindMetric, "net_revenue", []byte(text), semantics.WithOverwrite())
		require.NoError(t, err)
	}
	return props, sem, p
}

func pinFor(c acceptCase, shown string) string {
	switch c.pin {
	case "empty":
		return ""
	case "wrong":
		return "0123456789abcdef"
	}
	return shown
}

// TestAgrees_AcceptMatchesTheLifecycle runs the real Accept in every case and
// steps the model's Proposal#lifecycle with the facts Show observed. The model
// decides staleness from targetExists, targetRev and replaces_rev on its own;
// it never reads Preview.Stale.
func TestAgrees_AcceptMatchesTheLifecycle(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ctx := context.Background()
	for _, c := range acceptCases() {
		t.Run(c.String(), func(t *testing.T) {
			props, sem, p := arrange(t, c)
			pv, err := proposals.Show(ctx, props, sem, p.ID)
			require.NoError(t, err)

			pin := pinFor(c, pv.ShownRev)
			_, acceptErr := proposals.Accept(ctx, props, sem, p.ID, proposals.AcceptOptions{Overwrite: c.overwrite, ShownRev: pin})
			got, err := props.Get(ctx, p.ID)
			require.NoError(t, err)

			out, err := ev.Step(domaineval.ObjectSemanticsProposal, proposalState(pv.Proposal), "ProposalAccepted", map[string]any{
				"shownRev": pin, "currentPin": pv.ShownRev,
				"targetExists": pv.Exists, "targetRev": pv.CurrentRev,
				"targetReadsAsProposed": pv.Exists && pv.CurrentText == pv.ProposedText,
				"overwrite":             c.overwrite, "decidedAt": "2026-11-01T00:00:00Z",
			}, domaineval.StepOptions{})
			require.NoError(t, err)

			codeAccepted := acceptErr == nil && got.Status == proposals.StatusAccepted
			modelAccepted := out.Outcome == domaineval.OutcomeFired
			assert.Equal(t, modelAccepted, codeAccepted, "model %s, code err %v", out.Outcome, acceptErr)
			assert.Equal(t, out.State["status"], got.Status, "the status after the accept")
		})
	}
}

// TestAgrees_DecidedProposalsStayDecided: the code refuses a second decision
// with ErrNotOpen; the model's Accepted and Rejected are terminal.
func TestAgrees_DecidedProposalsStayDecided(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ctx := context.Background()
	for _, first := range []string{proposals.StatusAccepted, proposals.StatusRejected} {
		for _, second := range []string{"ProposalAccepted", "ProposalRejected"} {
			t.Run(first+"/"+second, func(t *testing.T) {
				props, sem := &proposals.Mock{}, &semantics.Mock{}
				p, err := proposals.Build(metricDraft(""), t0, proposals.ByAgent)
				require.NoError(t, err)
				require.NoError(t, props.Create(ctx, p))
				require.NoError(t, props.Decide(ctx, p.ID, first, p.Rev))
				decided, err := props.Get(ctx, p.ID)
				require.NoError(t, err)

				var codeErr error
				payload := map[string]any{"decidedAt": "2026-11-02T00:00:00Z"}
				if second == "ProposalAccepted" {
					pv, err := proposals.Show(ctx, props, sem, p.ID)
					require.NoError(t, err)
					_, codeErr = proposals.Accept(ctx, props, sem, p.ID, proposals.AcceptOptions{ShownRev: pv.ShownRev})
					payload = map[string]any{
						"shownRev": pv.ShownRev, "currentPin": pv.ShownRev, "targetExists": false, "targetRev": "",
						"targetReadsAsProposed": false, "overwrite": false, "decidedAt": "2026-11-02T00:00:00Z",
					}
				} else {
					codeErr = proposals.Reject(ctx, props, p.ID)
				}
				assert.ErrorIs(t, codeErr, proposals.ErrNotOpen)

				out, err := ev.Step(domaineval.ObjectSemanticsProposal, proposalState(decided), second, payload, domaineval.StepOptions{})
				require.NoError(t, err)
				assert.NotEqual(t, domaineval.OutcomeFired, out.Outcome, "a terminal state takes no event")
			})
		}
	}
}

// TestAgrees_RejectFiresFromOpen: rejecting an open proposal succeeds in both
// and sets decided_at.
func TestAgrees_RejectFiresFromOpen(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ctx := context.Background()
	props := &proposals.Mock{}
	p, err := proposals.Build(metricDraft(""), t0, proposals.ByAgent)
	require.NoError(t, err)
	require.NoError(t, props.Create(ctx, p))
	require.NoError(t, proposals.Reject(ctx, props, p.ID))
	got, err := props.Get(ctx, p.ID)
	require.NoError(t, err)

	out, err := ev.Step(domaineval.ObjectSemanticsProposal, proposalState(p), "ProposalRejected",
		map[string]any{"decidedAt": got.DecidedAt}, domaineval.StepOptions{})
	require.NoError(t, err)
	assert.Equal(t, domaineval.OutcomeFired, out.Outcome)
	assert.Equal(t, got.Status, out.State["status"])
	assert.Equal(t, got.DecidedAt, out.State["decided_at"])
}

// TestAgrees_ValidateMatchesCheckObject puts proposals that differ in one
// modelled field through proposals.Validate and the model's CheckObject. The
// model does not cover the definition document, proposed_at's RFC 3339 shape,
// evidence or hidden runes, so no case varies those.
func TestAgrees_ValidateMatchesCheckObject(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	base, err := proposals.Build(metricDraft(""), t0, proposals.ByAgent)
	require.NoError(t, err)
	cases := map[string]func(p *proposals.Proposal){
		"valid":                     func(*proposals.Proposal) {},
		"accepted with a time":      func(p *proposals.Proposal) { p.Status, p.DecidedAt = proposals.StatusAccepted, "2026-11-01T00:00:00Z" },
		"open with a time":          func(p *proposals.Proposal) { p.DecidedAt = "2026-11-01T00:00:00Z" },
		"rejected without a time":   func(p *proposals.Proposal) { p.Status = proposals.StatusRejected },
		"unknown status":            func(p *proposals.Proposal) { p.Status = "maybe" },
		"version 2":                 func(p *proposals.Proposal) { p.Version = 2 },
		"bad id":                    func(p *proposals.Proposal) { p.ID = "net_revenue" },
		"name not in the id":        func(p *proposals.Proposal) { p.Name = "revenue" },
		"kind not in the id":        func(p *proposals.Proposal) { p.Kind = semantics.KindEntity },
		"proposed by a robot":       func(p *proposals.Proposal) { p.ProposedBy = "robot" },
		"empty rationale":           func(p *proposals.Proposal) { p.Rationale = "" },
		"blank rationale":           func(p *proposals.Proposal) { p.Rationale = "   " },
		"rationale at the cap":      func(p *proposals.Proposal) { p.Rationale = strings.Repeat("é", proposals.MaxRationale) },
		"rationale over the cap":    func(p *proposals.Proposal) { p.Rationale = strings.Repeat("é", proposals.MaxRationale+1) },
		"replaces_rev over the cap": func(p *proposals.Proposal) { p.ReplacesRev = strings.Repeat("a", 129) },
		"proposed by a person":      func(p *proposals.Proposal) { p.ProposedBy = proposals.ByPerson },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := *base
			mutate(&p)
			codeErr := proposals.Validate(&p, "")
			res, err := ev.CheckObject(domaineval.ObjectSemanticsProposal, proposalState(&p))
			require.NoError(t, err)
			assert.Equal(t, codeErr == nil, res.OK, "code: %v; model fields %v rules %v", codeErr, res.Fields, res.Rules)
		})
	}
}
