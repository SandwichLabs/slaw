package verify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domaineval "github.com/SandwichLabs/slaw/domain/gen/eval/go"
	"github.com/SandwichLabs/slaw/internal/agents"
	"github.com/SandwichLabs/slaw/internal/receipts"
	"github.com/SandwichLabs/slaw/internal/workspace"
)

func checkOK(t *testing.T, ev *domaineval.Evaluator, object string, state map[string]any) {
	t.Helper()
	res, err := ev.CheckObject(object, state)
	require.NoError(t, err)
	assert.True(t, res.OK, "state %v: rules %v fields %v", state, res.Rules, res.Fields)
}

// TestAgrees_EffectivePolicy runs workspace.EffectivePolicy over every
// combination of committed and local settings, unknown tiers included.
func TestAgrees_EffectivePolicy(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	tiers := []string{"", "read-only", "read-write", "full", "admin"}
	asks := map[string]*bool{"unset": nil, "on": boolPtr(true), "off": boolPtr(false)}
	for _, cs := range tiers {
		for _, ls := range tiers {
			for ca, cv := range asks {
				for la, lv := range asks {
					t.Run(fmt.Sprintf("ceiling=%q,%s/local=%q,%s", cs, ca, ls, la), func(t *testing.T) {
						p := workspace.EffectivePolicy(workspace.Ceiling{Sandbox: cs, AskBeforeWrites: cv}, workspace.LocalAgent{Sandbox: ls, AskBeforeWrites: lv})
						checkOK(t, ev, "Agent.PolicyResolution", map[string]any{
							"ceilingSandbox": cs, "ceilingAsk": ca, "localSandbox": ls, "localAsk": la,
							"sandbox": p.Sandbox, "ask": p.AskBeforeWrites,
						})
					})
				}
			}
		}
	}
}

func boolPtr(b bool) *bool { return &b }

// TestAgrees_TierAllowsEveryTool asks agents.TierAllows about every real tool
// in every tier, and an unknown one.
func TestAgrees_TierAllowsEveryTool(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	for _, td := range agents.ListTools() {
		for _, tier := range []agents.SandboxMode{agents.ModeReadOnly, agents.ModeReadWrite, agents.ModeFull, "admin"} {
			t.Run(td.Name+"/"+string(tier), func(t *testing.T) {
				checkOK(t, ev, "Agent.ToolTier", map[string]any{
					"tool": td.Name, "category": td.Category, "tier": string(tier), "allowed": agents.TierAllows(td, tier),
				})
			})
		}
	}
}

// approvalEnd is how one Wait is ended.
type approvalEnd struct {
	name      string
	interrupt string // the AgentWrite interruption this ending is; "" for the approval
	event     domaineval.SimEvent
	end       func(q *agents.ApprovalQueue, cancelParent context.CancelFunc)
	ctx       func() (context.Context, context.CancelFunc)
}

func approvalEnds() []approvalEnd {
	bg := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	return []approvalEnd{
		{"approved", "", domaineval.SimEvent{Name: "ApprovalGranted"},
			func(q *agents.ApprovalQueue, _ context.CancelFunc) { q.Resolve("a1", true) }, bg},
		{"declined", "The person declines", domaineval.SimEvent{Name: "ApprovalDeclined"},
			func(q *agents.ApprovalQueue, _ context.CancelFunc) { q.Resolve("a1", false) }, bg},
		{"cancel all", "The turn is stopped or the workspace closes", domaineval.SimEvent{Name: "ApprovalCancelled"},
			func(q *agents.ApprovalQueue, _ context.CancelFunc) { q.CancelAll() }, bg},
		{"turn cancelled", "The turn is stopped or the workspace closes", domaineval.SimEvent{Name: "ApprovalCancelled"},
			func(_ *agents.ApprovalQueue, cancel context.CancelFunc) { cancel() }, bg},
		{"deadline", "No answer in time", domaineval.SimEvent{Name: "ApprovalTimedOut"},
			func(*agents.ApprovalQueue, context.CancelFunc) {},
			func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 20*time.Millisecond)
			}},
	}
}

func statusOf(err error) string {
	switch {
	case err == nil:
		return "approved"
	case errors.Is(err, agents.ErrApprovalDeclined):
		return "declined"
	case errors.Is(err, agents.ErrApprovalExpired):
		return "expired"
	case errors.Is(err, agents.ErrApprovalCancelled):
		return "cancelled"
	}
	return "unknown: " + err.Error()
}

// TestAgrees_ApprovalLifecycle ends a real ApprovalQueue.Wait every way, then
// tries every way again: the code's Resolve finds nothing and the outcome
// stands; the model's terminal state takes no event.
func TestAgrees_ApprovalLifecycle(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	for _, first := range approvalEnds() {
		for _, second := range approvalEnds() {
			t.Run(first.name+"/then/"+second.name, func(t *testing.T) {
				q := agents.NewApprovalQueue()
				ctx, cancel := first.ctx()
				defer cancel()
				announced := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					done <- q.Wait(ctx, agents.ApprovalRequest{ID: "a1"}, func(agents.ApprovalRequest) { close(announced) })
				}()
				<-announced
				first.end(q, cancel)
				got := statusOf(<-done)
				lateResolve := q.Resolve("a1", true)

				sim, err := ev.Simulate(domaineval.SimInput{
					Object: "Agent.Approval",
					State:  map[string]any{"id": "a1", "status": "pending"},
					Events: []domaineval.SimEvent{first.event, second.event},
				})
				require.NoError(t, err)
				assert.Equal(t, sim.State["status"], got, "the outcome")
				require.Len(t, sim.Steps, 2)
				assert.NotEqual(t, domaineval.OutcomeFired, sim.Steps[1].Outcome, "a finished approval takes nothing more")
				assert.False(t, lateResolve, "Resolve after the end finds no waiter")
			})
		}
	}
}

// TestAgrees_RetentionClamp runs receipts.Policy.Clamp on values around every
// floor, ceiling and default.
func TestAgrees_RetentionClamp(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ages := []int64{-5, 0, 1, 23, 24, 25, 720, 8759, 8760, 8761, 100000}
	counts := []int{-1, 0, 1, 99, 100, 101, 20000, 199999, 200000, 200001}
	sizes := []int64{-1, 0, 10, 1<<20 - 1, 1 << 20, 64 << 20, 1 << 30, 1<<30 + 1, 1 << 40}
	for i := 0; i < len(ages)*len(counts); i++ {
		age, count, size := ages[i%len(ages)], counts[i/len(ages)], sizes[i%len(sizes)]
		t.Run(fmt.Sprintf("%dh/%d/%d", age, count, size), func(t *testing.T) {
			p := receipts.Policy{MaxAge: time.Duration(age) * time.Hour, MaxCount: count, MaxBytes: size}.Clamp()
			checkOK(t, ev, "Agent.RetentionPolicy", map[string]any{
				"maxAgeHours": age, "maxCount": count, "maxBytes": size,
				"outAgeHours": int64(p.MaxAge / time.Hour), "outCount": p.MaxCount, "outBytes": p.MaxBytes,
			})
		})
	}
}

// TestAgrees_ParamsKept runs receipts.Policy.ApplyParams on values short,
// at the cap and past it, in one-, two-, three- and four-byte characters.
func TestAgrees_ParamsKept(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	values := map[string]string{
		"empty": "", "short": "abc", "at the cap": strings.Repeat("a", 256), "one past": strings.Repeat("a", 257),
		"two-byte": strings.Repeat("é", 200), "three-byte offset": "a" + strings.Repeat("€", 100),
		"three-byte offset 2": "aa" + strings.Repeat("€", 100), "four-byte": strings.Repeat("😀", 80),
	}
	for name, v := range values {
		for _, keep := range []bool{true, false} {
			for _, in := range []receipts.ParamValue{{Value: v}, {Value: v, Truncated: true}, {Withheld: true}} {
				t.Run(fmt.Sprintf("%s/keep=%v/withheld=%v/truncated=%v", name, keep, in.Withheld, in.Truncated), func(t *testing.T) {
					r := &receipts.Receipt{Params: map[string]receipts.ParamValue{"p": in}}
					receipts.Policy{KeepParams: keep}.ApplyParams(r)
					out := r.Params["p"]
					assert.Equal(t, !keep, r.ParamsWithheld)
					checkOK(t, ev, "Agent.ParamKept", map[string]any{
						"keepParams": keep, "inWithheld": in.Withheld, "inTruncated": in.Truncated, "valueBytes": len(in.Value),
						"outBytes": len(out.Value), "outTruncated": out.Truncated, "outWithheld": out.Withheld,
					})
				})
			}
		}
	}
}

// TestAgrees_Mintable runs receipts.Facts.Mintable on every statement kind.
func TestAgrees_Mintable(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	for _, stmt := range []receipts.StmtKind{receipts.StmtSelect, receipts.StmtExplain, receipts.StmtOther, ""} {
		for _, executed := range []string{"", "SELECT 1"} {
			name := string(stmt)
			if name == "" {
				name = "unknown"
			}
			t.Run(name+"/"+executed, func(t *testing.T) {
				f := receipts.Facts{Executed: executed, Stmt: stmt}
				checkOK(t, ev, "Agent.Mint", map[string]any{"executed": executed != "", "stmt": name, "mintable": f.Mintable()})
			})
		}
	}
}

// TestAgrees_AgentWriteFlow ends a real ApprovalQueue.Wait every way and runs
// the model's AgentWrite flow the same way: only an approval completes the
// flow (the write runs); every other ending is its interruption, and the
// approval ends in the same state.
func TestAgrees_AgentWriteFlow(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	for _, x := range approvalEnds() {
		t.Run(x.name, func(t *testing.T) {
			q := agents.NewApprovalQueue()
			ctx, cancel := x.ctx()
			defer cancel()
			announced := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- q.Wait(ctx, agents.ApprovalRequest{ID: "a1"}, func(agents.ApprovalRequest) { close(announced) })
			}()
			<-announced
			x.end(q, cancel)
			codeErr := <-done

			in := domaineval.FlowInput{Flow: "Agent.AgentWrite", Objects: map[string]any{"approval": map[string]any{"id": "a1"}}}
			if x.interrupt != "" {
				in.Interrupt = &domaineval.FlowInterrupt{When: x.interrupt, At: "AwaitApproval"}
			}
			run, err := ev.RunFlow(in)
			require.NoError(t, err)
			assert.Equal(t, codeErr == nil, run.Status == "done", "the write runs only when approved (flow %s, code %v)", run.Status, codeErr)
			require.Len(t, run.Final, 1)
			assert.Equal(t, statusOf(codeErr), run.Final[0].State["status"], "the approval's end state")
		})
	}
}
