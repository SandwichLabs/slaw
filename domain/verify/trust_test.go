package verify

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domaineval "github.com/SandwichLabs/slaw/domain/gen/eval/go"
	"github.com/SandwichLabs/slaw/internal/dotenv"
	"github.com/SandwichLabs/slaw/internal/trustfile"
)

// trustOp is one decision a person makes; for an allow, hash is the content
// as read when the allow runs and shown the hash they were shown (views).
type trustOp struct {
	kind, hash, shown string
}

func (o trustOp) String() string {
	if o.kind == "allow" {
		return fmt.Sprintf("allow(%q,shown=%q)", o.hash, o.shown)
	}
	return o.kind
}

func (o trustOp) event() domaineval.SimEvent {
	switch o.kind {
	case "allow":
		return domaineval.SimEvent{Name: "ContentAllowed", Payload: map[string]any{"hash": o.hash, "shown": o.shown}}
	case "deny":
		return domaineval.SimEvent{Name: "ContentDenied"}
	}
	return domaineval.SimEvent{Name: "DecisionRevoked"}
}

// sequences returns every sequence of ops of length 0..n.
func sequences(ops []trustOp, n int) [][]trustOp {
	out := [][]trustOp{{}}
	prev := [][]trustOp{{}}
	for i := 0; i < n; i++ {
		var next [][]trustOp
		for _, s := range prev {
			for _, o := range ops {
				next = append(next, append(append([]trustOp{}, s...), o))
			}
		}
		out = append(out, next...)
		prev = next
	}
	return out
}

func seqName(s []trustOp) string {
	if len(s) == 0 {
		return "none"
	}
	parts := make([]string, len(s))
	for i, o := range s {
		parts[i] = o.String()
	}
	return strings.Join(parts, ",")
}

// storedEntry is the code's stored decision for path, in the model's terms.
func storedEntry(list []trustfile.Entry, path string) (decision, sha string) {
	for _, e := range list {
		if e.Path == path {
			if e.Decision == "deny" {
				return "denied", ""
			}
			return "allowed", e.SHA256
		}
	}
	return "undecided", ""
}

// agreeTrust simulates the model over seq and compares the stored decision,
// then asks the model's TrustReading whether each reported state follows the
// decision table.
func agreeTrust(t *testing.T, ev *domaineval.Evaluator, subject string, seq []trustOp, list []trustfile.Entry, state func(hash string) string) {
	t.Helper()
	events := make([]domaineval.SimEvent, len(seq))
	for i, o := range seq {
		events[i] = o.event()
	}
	sim, err := ev.Simulate(domaineval.SimInput{
		Object: "Trust.TrustDecision",
		State:  map[string]any{"path": "/w/x", "subject": subject, "decision": "undecided", "sha256": ""},
		Events: events,
	})
	require.NoError(t, err)
	codeDecision, codeSHA := storedEntry(list, "/w/x")
	assert.Equal(t, sim.State["decision"], codeDecision, "the stored decision")
	assert.Equal(t, sim.State["sha256"], codeSHA, "the stored hash")

	for _, hash := range []string{"", "h1", "h2"} {
		reported := state(hash)
		res, err := ev.CheckObject("Trust.TrustReading", map[string]any{
			"decision": sim.State["decision"], "sha256": sim.State["sha256"], "hash": hash, "reported": reported,
		})
		require.NoError(t, err)
		assert.True(t, res.OK, "hash %q: code reported %q, model rules %v fields %v", hash, reported, res.Rules, res.Fields)
	}
}

// TestAgrees_DotEnvDecisions drives the real dotenv.Decisions through every
// sequence of up to three decisions, each allow over every (current, shown)
// pair: a .env's allow, like a view's, needs the hash the person was shown
// (workspace.AllowDotEnv reads the file inside Decisions.AllowIf).
func TestAgrees_DotEnvDecisions(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ops := []trustOp{{kind: "deny"}, {kind: "revoke"}}
	for _, cur := range []string{"", "h1", "h2"} {
		for _, shown := range []string{"", "h1", "h2"} {
			ops = append(ops, trustOp{"allow", cur, shown})
		}
	}
	for _, seq := range sequences(ops, 3) {
		t.Run(seqName(seq), func(t *testing.T) {
			d := dotenv.NewDecisions("") // memory only
			for _, o := range seq {
				switch o.kind {
				case "allow":
					// A stale, empty or missing hash is refused; the model's guard blocks it.
					_ = d.AllowIf("/w/x", o.shown, func() (string, error) { return o.hash, nil })
				case "deny":
					require.NoError(t, d.Deny("/w/x"))
				default:
					require.NoError(t, d.Revoke("/w/x"))
				}
			}
			agreeTrust(t, ev, "dotenv", seq, listOf(d), func(h string) string { return string(d.State("/w/x", h)) })
		})
	}
}

// listOf reads a dotenv store's entries through its State: a deny reports
// denied for any hash; an allow reports allowed for exactly its hash.
func listOf(d *dotenv.Decisions) []trustfile.Entry {
	for _, h := range []string{"h1", "h2"} {
		switch d.State("/w/x", h) {
		case dotenv.StateDenied:
			return []trustfile.Entry{{Path: "/w/x", Decision: "deny"}}
		case dotenv.StateAllowed:
			return []trustfile.Entry{{Path: "/w/x", Decision: "allow", SHA256: h}}
		}
	}
	return nil
}

// TestAgrees_ViewDecisions drives trustfile.AllowIfNote, the step
// workspace.AllowArtifactViewCtx takes for a script view or HTML page, with
// every (shown, current) pair, plus deny and revoke, up to two decisions.
// The view's reported state is the store's State for the current hash, and
// none when there is no usable view (ArtifactViewStateCtx: st.Hash == "").
func TestAgrees_ViewDecisions(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ops := []trustOp{{kind: "deny"}, {kind: "revoke"}}
	for _, cur := range []string{"", "h1", "h2"} {
		for _, shown := range []string{"", "h1", "h2"} {
			ops = append(ops, trustOp{"allow", cur, shown})
		}
	}
	for _, seq := range sequences(ops, 2) {
		t.Run(seqName(seq), func(t *testing.T) {
			d := trustfile.New("")
			for _, o := range seq {
				switch o.kind {
				case "allow":
					cur := o.hash
					_ = d.AllowIfNote("/w/x", o.shown, func() (string, string, error) {
						if cur == "" {
							return "", "", fmt.Errorf("this artifact has no custom view to decide on")
						}
						return cur, "", nil
					})
				case "deny":
					require.NoError(t, d.Deny("/w/x"))
				default:
					require.NoError(t, d.Revoke("/w/x"))
				}
			}
			agreeTrust(t, ev, "view", seq, d.List(), func(h string) string {
				if h == "" {
					return "none"
				}
				return string(d.State("/w/x", h))
			})
		})
	}
}

// TestAgrees_AllowViewFlow runs trustfile.AllowIfNote, the step
// workspace.AllowArtifactViewCtx takes, for every shown and current hash, and
// the model's AllowView flow with the same payload: the flow is done exactly
// when the allow is saved, and takes its "changed since shown" failure path
// otherwise.
func TestAgrees_AllowViewFlow(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	for _, cur := range []string{"", "h1", "h2"} {
		for _, shown := range []string{"", "h1", "h2"} {
			t.Run(fmt.Sprintf("current=%q/shown=%q", cur, shown), func(t *testing.T) {
				d := trustfile.New("")
				codeErr := d.AllowIfNote("/w/x", shown, func() (string, string, error) {
					if cur == "" {
						return "", "", fmt.Errorf("this artifact has no custom view to decide on")
					}
					return cur, "", nil
				})
				run, err := ev.RunFlow(domaineval.FlowInput{
					Flow:     "Trust.AllowView",
					Objects:  map[string]any{"decision": map[string]any{"path": "/w/x"}},
					Payloads: map[string]any{"AllowShownView": map[string]any{"hash": cur, "shown": shown}},
				})
				require.NoError(t, err)
				assert.Equal(t, codeErr == nil, run.Status == "done", "flow %s, code %v", run.Status, codeErr)
				if codeErr != nil {
					assert.Equal(t, "failed", run.Status, "a refused allow takes the failure path, never stuck")
				}
				require.Len(t, run.Final, 1)
				decision, sha := storedEntry(d.List(), "/w/x")
				assert.Equal(t, decision, run.Final[0].State["decision"])
				assert.Equal(t, sha, run.Final[0].State["sha256"])
			})
		}
	}
}
