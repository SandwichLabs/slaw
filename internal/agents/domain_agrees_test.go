package agents

// Agreement tests against the DomainForge model in domain/ (domain/README.md).
// They live in this package because the gates they check are unexported:
// checkSQLClass, writeGates and the get_receipt handler. Each puts the code's
// answer into the model's object and asks the generated evaluator whether the
// model's rule holds.

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domaineval "github.com/SandwichLabs/slaw/domain/gen/eval/go"
	"github.com/SandwichLabs/slaw/internal/receipts"
)

func modelAgrees(t *testing.T, ev *domaineval.Evaluator, object string, state map[string]any) {
	t.Helper()
	res, err := ev.CheckObject(object, state)
	require.NoError(t, err)
	assert.True(t, res.OK, "state %v: rules %v fields %v", state, res.Rules, res.Fields)
	for _, r := range res.Rules {
		assert.Equal(t, domaineval.ResultPass, r.Result, "rule %s on %v", r.ID, state) // unchecked would leave OK true
	}
}

func TestDomainAgrees_SQLTier(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	classes := map[sqlClass]string{sqlClassRead: "read", sqlClassWrite: "write", sqlClassDDL: "ddl", sqlClassOther: "other"}
	for class, name := range classes {
		for _, tier := range []SandboxMode{ModeReadOnly, ModeReadWrite, ModeFull, "admin"} {
			for _, secrets := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/secrets=%v", name, tier, secrets), func(t *testing.T) {
					reason := ""
					if secrets {
						reason = secretsDeniedMsg
					}
					err := (&SandboxConfig{Mode: tier}).checkSQLClass(class, reason)
					modelAgrees(t, ev, "Agent.SqlTier", map[string]any{
						"class": name, "tier": string(tier), "secretsDenied": secrets, "allowed": err == nil,
					})
				})
			}
		}
	}
}

// TestDomainAgrees_WriteGate checks writeGates for one target. With Ask
// before changes off and no exemption, the model's "asked" is exactly the
// target being returned as non-local; the approval condition itself is
// inline in Handle and runQuery (len(nonLocal) > 0 forces it).
func TestDomainAgrees_WriteGate(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	for _, system := range []bool{false, true} {
		for _, readOnly := range []bool{false, true} {
			for _, local := range []bool{false, true} {
				t.Run(fmt.Sprintf("system=%v/readOnly=%v/local=%v", system, readOnly, local), func(t *testing.T) {
					nonLocal, err := writeGates([]sqlTarget{{Catalog: "db", System: system, ReadOnly: readOnly, Local: local}})
					outcome := "runs"
					switch {
					case err != nil:
						outcome = "refused"
					case len(nonLocal) > 0:
						outcome = "asked"
					}
					modelAgrees(t, ev, "Agent.WriteGate", map[string]any{
						"system": system, "readOnly": readOnly, "local": local,
						"askBeforeChanges": false, "exempt": false, "outcome": outcome,
					})
				})
			}
		}
	}
}

// TestDomainAgrees_GetReceipt mints an agent receipt in one session and a
// person's receipt, then calls the real get_receipt from every session with
// every kind of id.
func TestDomainAgrees_GetReceipt(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	fx := newPolicyFixture(t, ModeReadOnly)
	recordTo(fx.h)
	mine := receipts.WithAgentSession(context.Background(), "conv-1")
	agentID := receiptID(t, fx.callCtx(mine, "run_query", map[string]any{"sql": "SELECT 1 AS a"}))
	require.NotEmpty(t, agentID)
	rs, _, err := fx.h.RunReadOnlySQLIn(context.Background(), "", "SELECT 2 AS b", nil, 10)
	require.NoError(t, err)
	personID := rs.ReceiptID
	require.NotEmpty(t, personID)

	type id struct {
		id, actor, session string
		valid, found       bool
	}
	ids := map[string]id{
		"agent's":   {agentID, "agent", "conv-1", true, true},
		"person's":  {personID, "person", "", true, true},
		"missing":   {"r_0123456789abcdef0123", "none", "", true, false},
		"malformed": {"../../key", "none", "", false, false},
		"empty":     {"", "none", "", false, false},
	}
	for idName, x := range ids {
		for _, session := range []string{"", "conv-1", "conv-2"} {
			t.Run(fmt.Sprintf("%s/session=%q", idName, session), func(t *testing.T) {
				ctx := context.Background()
				if session != "" {
					ctx = receipts.WithAgentSession(ctx, session)
				}
				resp := getReceipt(fx, ctx, x.id)
				modelAgrees(t, ev, "Agent.ReceiptRead", map[string]any{
					"session": session, "idValid": x.valid, "found": x.found, "actor": x.actor,
					"receiptSession": x.session, "returned": resp.Error == nil,
				})
				if resp.Error != nil {
					assert.Equal(t, noSuchReceipt, resp.Error.Message, "every refusal reads as a missing id")
				}
			})
		}
	}
}
