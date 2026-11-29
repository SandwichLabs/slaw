package verify

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domaineval "github.com/SandwichLabs/slaw/domain/gen/eval/go"
	"github.com/SandwichLabs/slaw/internal/engine"
	"github.com/SandwichLabs/slaw/internal/queries"
	"github.com/SandwichLabs/slaw/internal/semantics"
	"github.com/SandwichLabs/slaw/internal/watches"
	"github.com/SandwichLabs/slaw/internal/workspace"
)

// watchDoc is a watch file built from parts, so one case is both the YAML
// the code decodes and the state the model checks. Empty means absent.
type watchDoc struct {
	query, metric, rows, above, below, desc string
	outside                                 []string
	hasOutside                              bool
}

func (d watchDoc) yaml() string {
	var b strings.Builder
	if d.desc != "" {
		fmt.Fprintf(&b, "description: %q\n", d.desc)
	}
	b.WriteString("question:")
	q := []string{}
	if d.query != "" {
		q = append(q, "query: "+d.query)
	}
	if d.metric != "" {
		q = append(q, "metric: "+d.metric)
	}
	fmt.Fprintf(&b, " {%s}\nwhen:", strings.Join(q, ", "))
	w := []string{}
	if d.rows != "" {
		w = append(w, "rows: "+d.rows)
	}
	if d.above != "" {
		w = append(w, "above: "+d.above)
	}
	if d.below != "" {
		w = append(w, "below: "+d.below)
	}
	if d.hasOutside {
		w = append(w, "outside: ["+strings.Join(d.outside, ", ")+"]")
	}
	fmt.Fprintf(&b, " {%s}\n", strings.Join(w, ", "))
	return b.String()
}

func (d watchDoc) state() map[string]any {
	s := map[string]any{"name": "w"}
	for k, v := range map[string]string{"query": d.query, "metric": d.metric, "rows": d.rows, "above": d.above, "below": d.below, "description": d.desc} {
		if v != "" {
			s[k] = v
		}
	}
	if d.hasOutside {
		out := make([]any, len(d.outside))
		for i, v := range d.outside {
			out[i] = v
		}
		s["outside"] = out
	}
	return s
}

// TestAgrees_WatchFileMatchesTheModel decodes each watch with the real
// watches.Decode and checks the same parts against the model's Watch.
func TestAgrees_WatchFileMatchesTheModel(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	cases := map[string]watchDoc{
		"metric, rows any":           {metric: "revenue", rows: "any"},
		"query, rows none":           {query: "stuck", rows: "none"},
		"query with a dash":          {query: "stuck-orders", rows: "any"},
		"both questions":             {query: "stuck", metric: "revenue", rows: "any"},
		"no question":                {rows: "any"},
		"metric with a dash":         {metric: "net-revenue", rows: "any"},
		"metric in capitals":         {metric: "Revenue", rows: "any"},
		"above and below":            {metric: "revenue", above: "1", below: "2"},
		"no condition":               {metric: "revenue"},
		"above":                      {metric: "revenue", above: "1000"},
		"negative decimal below":     {metric: "revenue", below: "-0.5"},
		"outside a range":            {metric: "revenue", hasOutside: true, outside: []string{"10", "90"}},
		"outside equal ends":         {metric: "revenue", hasOutside: true, outside: []string{"5", "5"}},
		"outside reversed":           {metric: "revenue", hasOutside: true, outside: []string{"90", "10"}},
		"outside three numbers":      {metric: "revenue", hasOutside: true, outside: []string{"1", "2", "3"}},
		"outside one number":         {metric: "revenue", hasOutside: true, outside: []string{"1"}},
		"empty outside and rows":     {metric: "revenue", rows: "any", hasOutside: true},
		"empty outside alone":        {metric: "revenue", hasOutside: true},
		"rows and above":             {metric: "revenue", rows: "any", above: "1"},
		"description at the cap":     {metric: "revenue", rows: "any", desc: strings.Repeat("é", watches.MaxDescription)},
		"description over the cap":   {metric: "revenue", rows: "any", desc: strings.Repeat("é", watches.MaxDescription+1)},
		"description on two lines":   {metric: "revenue", rows: "any", desc: "one\ntwo"},
		"outside exact decimal ends": {metric: "revenue", hasOutside: true, outside: []string{"0.1", "0.10000000000000001"}},
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			_, codeErr := watches.Decode("w", []byte(d.yaml()))
			res, err := ev.CheckObject("Watches.Watch", d.state())
			require.NoError(t, err)
			assert.Equal(t, codeErr == nil, res.OK, "yaml:\n%s\ncode: %v\nmodel fields %v rules %v", d.yaml(), codeErr, res.Fields, res.Rules)
		})
	}
}

// scriptedRunner answers every run with one result set: the database a
// check would read, scripted.
type scriptedRunner struct{ rs *engine.ResultSet }

func (s scriptedRunner) RunReadOnlySQLIn(context.Context, string, string, map[string]any, int) (*engine.ResultSet, bool, error) {
	return s.rs, false, nil
}

func (scriptedRunner) VetReadOnlySQLIn(context.Context, string, string, map[string]any) error {
	return nil
}

func openWatchWorkspace(t *testing.T) workspace.Workspace {
	t.Helper()
	t.Setenv("SLAW_CONFIG_DIR", t.TempDir())
	res, err := workspace.Init(filepath.Join(t.TempDir(), "acme"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Workspace.Close() })
	ws, err := workspace.Open(res.Workspace.Root(),
		workspace.WithUserConfig(workspace.UserConfig{Version: workspace.ConfigVersion}), workspace.WithConfigDir(t.TempDir()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })
	ctx := context.Background()
	require.NoError(t, ws.AddConnection(workspace.ScopeShared, workspace.ConnectionDef{Name: "warehouse", Type: "duckdb", Path: "data/warehouse.duckdb"}))
	require.NoError(t, ws.Queries().Create(ctx, &queries.Query{ID: "base", Title: "Base", SQL: "SELECT region, amount FROM sales", Connection: "warehouse"}))
	m, err := semantics.DecodeMetric("revenue", []byte("version: 1\nname: revenue\nquery: base\nmeasure: sum(amount)\n"))
	require.NoError(t, err)
	require.NoError(t, ws.Semantics().PutMetric(ctx, m))
	return ws
}

// result is one scripted answer and how the model reads it.
type result struct {
	name       string
	rs         *engine.ResultSet
	valueState string
	value      string
}

func one(col, typ string, v any) *engine.ResultSet {
	return &engine.ResultSet{Columns: []engine.Column{{Name: col, Type: typ}}, Rows: [][]any{{v}}}
}

func rowsN(n int) *engine.ResultSet {
	rs := &engine.ResultSet{Columns: []engine.Column{{Name: "id", Type: "INTEGER"}, {Name: "who", Type: "VARCHAR"}}}
	for i := 0; i < n; i++ {
		rs.Rows = append(rs.Rows, []any{int64(i), fmt.Sprintf("person %d", i)})
	}
	return rs
}

func thresholdResults() []result {
	out := []result{
		{"null", one("v", "BIGINT", nil), "is_null", ""},
		{"text", one("v", "VARCHAR", "abc"), "not_number", ""},
		{"NaN", one("v", "DOUBLE", math.NaN()), "not_number", ""},
		{"no rows", &engine.ResultSet{Columns: []engine.Column{{Name: "v", Type: "BIGINT"}}}, "number", ""},
		{"two rows", &engine.ResultSet{Columns: []engine.Column{{Name: "v", Type: "BIGINT"}}, Rows: [][]any{{int64(1)}, {int64(2)}}}, "number", "1"},
		{"two columns, none named value", &engine.ResultSet{Columns: []engine.Column{{Name: "a", Type: "BIGINT"}, {Name: "b", Type: "BIGINT"}}, Rows: [][]any{{int64(1), int64(2)}}}, "no_value_column", ""},
		{"two columns, one named value", &engine.ResultSet{Columns: []engine.Column{{Name: "a", Type: "BIGINT"}, {Name: "Value", Type: "BIGINT"}}, Rows: [][]any{{int64(1), int64(95)}}}, "number", "95"},
		{"decimal text", one("v", "DECIMAL(12,2)", "1000.01"), "number", "1000.01"},
		// docs/reference/watches.md says a text column is an error. The code
		// checks the type only when the column has one (thresholdValue: t != ""),
		// so text in an untyped column is read as a number. Pinned here as the
		// code's behaviour; see domain/README.md, Findings.
		{"untyped text holding a number", one("v", "", "5"), "number", "5"},
	}
	for _, n := range []int64{-1, 0, 5, 9, 10, 11, 50, 89, 90, 91, 999, 1000, 1001} {
		out = append(out, result{fmt.Sprintf("value %d", n), one("v", "BIGINT", n), "number", fmt.Sprint(n)})
	}
	return out
}

// TestAgrees_CheckOutcomeMatchesTheModel runs the real workspace.CheckWatches
// over every condition and scripted result and asks the model's WatchCheck
// whether the status the code reported is the one the model derives.
func TestAgrees_CheckOutcomeMatchesTheModel(t *testing.T) {
	ev, err := domaineval.New()
	require.NoError(t, err)
	ws := openWatchWorkspace(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	type cond struct {
		name, yaml string
		state      map[string]any
	}
	thresholds := []cond{
		{"above 1000", "above: 1000", map[string]any{"above": "1000"}},
		{"below 0", "below: 0", map[string]any{"below": "0"}},
		{"outside 10 to 90", "outside: [10, 90]", map[string]any{"low": "10", "high": "90"}},
	}
	rowConds := []cond{
		{"rows any", "rows: any", map[string]any{"rows": "any"}},
		{"rows none", "rows: none", map[string]any{"rows": "none"}},
	}
	type run struct {
		c cond
		r result
	}
	var runs []run
	for _, c := range thresholds {
		for _, r := range thresholdResults() {
			runs = append(runs, run{c, r})
		}
	}
	for _, c := range rowConds {
		for _, n := range []int{0, 1, 3, 1001} {
			runs = append(runs, run{c, result{fmt.Sprintf("%d rows", n), rowsN(n), "not_read", ""}})
		}
	}
	for i, x := range runs {
		t.Run(x.c.name+"/"+x.r.name, func(t *testing.T) {
			name := fmt.Sprintf("w_%d", i)
			_, err := ws.Watches().PutSource(ctx, name, []byte("question: {metric: revenue}\nwhen: {"+x.c.yaml+"}\n"))
			require.NoError(t, err)
			res, err := workspace.CheckWatches(ctx, ws, []string{name}, scriptedRunner{x.r.rs}, now)
			require.NoError(t, err)
			require.Len(t, res, 1)

			state := map[string]any{"rowCount": len(x.r.rs.Rows), "valueState": x.r.valueState, "status": string(res[0].Status)}
			for k, v := range x.c.state {
				state[k] = v
			}
			if x.r.value != "" {
				state["value"] = x.r.value
			}
			mres, err := ev.CheckObject("Watches.WatchCheck", state)
			require.NoError(t, err)
			assert.True(t, mres.OK, "code said %s (%s); model rules %v fields %v", res[0].Status, res[0].Reason, mres.Rules, mres.Fields)
		})
	}
}
