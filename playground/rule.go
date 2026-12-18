package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

type ruleRequest struct {
	Expr   string `json:"expr"`
	For    string `json:"for"`
	Step   string `json:"step"`
	Series []struct {
		Labels map[string]string `json:"labels"`
		Values []*float64        `json:"values"`
	} `json:"series"`
}

type alert struct {
	Labels labels.Labels `json:"labels"`
	Firing []int64       `json:"firing_ms"`
}

func (r ruleRequest) run() (any, error) {
	if len(r.Expr) > 1024 {
		return nil, errors.New("expr exceeds 1024 bytes")
	}
	step, err := model.ParseDuration(r.Step)
	if err != nil || step < model.Duration(time.Second) || step > model.Duration(time.Hour) {
		return nil, errors.New("step must be a duration from 1s to 1h")
	}
	if r.For == "" {
		r.For = "0s"
	}
	hold, err := model.ParseDuration(r.For)
	if err != nil || hold < 0 {
		return nil, errors.New("for must be a nonnegative duration")
	}
	if len(r.Series) < 1 || len(r.Series) > 32 {
		return nil, errors.New("supply 1 to 32 series")
	}
	count := len(r.Series[0].Values)
	if count < 1 || count > 240 {
		return nil, errors.New("supply 1 to 240 values per series")
	}
	interval := time.Duration(step)
	var data []storage.Series
	for i, s := range r.Series {
		for k, v := range s.Labels {
			if v == "" {
				delete(s.Labels, k)
			}
		}
		ls := labels.FromMap(s.Labels)
		if !ls.IsValid(model.LegacyValidation) || !model.LegacyValidation.IsValidMetricName(s.Labels["__name__"]) || len(s.Labels) > 32 {
			return nil, fmt.Errorf("series[%d].labels: require __name__ and at most 32 valid labels", i)
		}
		if len(s.Values) != count {
			return nil, fmt.Errorf("series[%d].values: expected %d samples", i, count)
		}
		chunk := chunkenc.NewXORChunk()
		app, err := chunk.Appender()
		if err != nil {
			return nil, err
		}
		for j, v := range s.Values {
			if v == nil {
				return nil, fmt.Errorf("series[%d].values[%d]: expected a number", i, j)
			}
			app.Append(0, int64(j)*interval.Milliseconds(), *v)
		}
		data = append(data, &storage.SeriesEntry{Lset: ls, SampleIteratorFn: chunk.Iterator})
	}
	slices.SortFunc(data, func(a, b storage.Series) int { return labels.Compare(a.Labels(), b.Labels()) })
	for i := 1; i < len(data); i++ {
		if labels.Equal(data[i-1].Labels(), data[i].Labels()) {
			return nil, errors.New("duplicate series labels")
		}
	}

	ctx := context.Background()
	engine := promql.NewEngine(promql.EngineOpts{
		MaxSamples:           50000,
		Timeout:              time.Second,
		EnableAtModifier:     true,
		EnableNegativeOffset: true,
	})
	defer engine.Close()
	end := time.Duration(count-1) * interval
	store := &storage.MockQueryable{MockQuerier: &storage.MockQuerier{SelectMockFunction: func(_ bool, _ *storage.SelectHints, matchers ...*labels.Matcher) storage.SeriesSet {
		set := &seriesSet{SeriesSet: storage.EmptySeriesSet()}
	nextSeries:
		for _, s := range data {
			for _, m := range matchers {
				if !m.Matches(s.Labels().Get(m.Name)) {
					continue nextSeries
				}
			}
			set.rows = append(set.rows, s)
		}
		return set
	}}}
	query, err := engine.NewRangeQuery(ctx, store, nil, r.Expr, time.Unix(0, 0), time.Unix(0, int64(end)), interval)
	if err != nil {
		return nil, fmt.Errorf("expr: %w", err)
	}
	defer query.Close()
	expr := query.Statement().(*parser.EvalStmt).Expr
	if expr.Type() != parser.ValueTypeVector {
		return nil, errors.New("expr must return an instant vector")
	}
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		switch n := node.(type) {
		case *parser.SubqueryExpr:
			err = errors.New("subqueries are disabled, use a range selector")
		case *parser.Call:
			if n.Func.Name == "label_join" || n.Func.Name == "label_replace" {
				err = errors.New("label rewriting is disabled")
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	matrix, err := query.Exec(ctx).Matrix()
	if err != nil {
		return nil, fmt.Errorf("expr: %w", err)
	}
	if len(matrix) > 128 {
		return nil, errors.New("expr returns more than 128 series, aggregate or filter the results")
	}
	alerts := []alert{}
	seen := map[string]bool{}
	for _, row := range matrix {
		ls := row.Metric.DropMetricName()
		if seen[ls.String()] {
			return nil, errors.New("expr produces duplicate alert labels after removing metric name")
		}
		seen[ls.String()] = true
		a := alert{Labels: ls, Firing: []int64{}}
		var start int64
		for i, p := range row.Floats {
			if i == 0 || p.T-row.Floats[i-1].T != interval.Milliseconds() {
				start = p.T
			}
			if p.T-start >= time.Duration(hold).Milliseconds() {
				a.Firing = append(a.Firing, p.T)
			}
		}
		alerts = append(alerts, a)
	}
	return map[string][]alert{"alerts": alerts}, nil
}

type seriesSet struct {
	storage.SeriesSet
	rows    []storage.Series
	current storage.Series
}

func (s *seriesSet) Next() bool {
	if len(s.rows) == 0 {
		return false
	}
	s.current, s.rows = s.rows[0], s.rows[1:]
	return true
}
func (s *seriesSet) At() storage.Series { return s.current }
