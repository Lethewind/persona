package mcp

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

func usageFilterFields() map[string]any {
	return map[string]any{
		"model":    map[string]any{"type": "string", "minLength": 1, "description": "Exact model name, omitted for all models"},
		"machine":  map[string]any{"type": "string", "minLength": 1, "description": "Exact computer name, omitted for all computers"},
		"launcher": map[string]any{"type": "string", "description": "Exact launcher, empty for terminal only, omitted for all launchers"},
	}
}

func changeTool() Tool {
	fields := usageFilterFields()
	fields["dim"] = enumProp("Group changes by this dimension", usage.ChangeDimensions())
	fields["metric"] = enumProp("Rank by the change in total tokens (default), input, output, cache writes, cache reads or request count", usage.ChangeMetrics())
	fields["days"] = map[string]any{"type": "integer", "minimum": 1, "maximum": usage.MaxChangeDays, "default": usage.DefaultChangeDays, "description": "Number of complete calendar dates per period"}
	fields["end_date"] = map[string]any{"type": "string", "format": "date", "description": "Last date of the recent period, inclusive. Use YYYY-MM-DD before today in the reporting time zone. Defaults to yesterday."}
	fields["n"] = map[string]any{"type": "integer", "minimum": 1, "maximum": usage.MaxChangeLimit, "default": usage.DefaultChangeLimit, "description": "Maximum contributors on each side. If the limit splits a tie, omitted_ties on that side counts additional groups with the same metric_delta as its last row."}
	return Tool{
		Name: "usage_changes", Read: true,
		About:  "Explain changes in recorded usage over two adjacent equal periods of complete days. Use days=1 and end_date to compare a past day with the day before it. Rank increases and decreases separately. Recorded days count dates with matching data and cannot establish sync completeness.",
		Schema: object(fields, "dim"),
	}
}

func (s *server) changes(args json.RawMessage) (any, error) {
	var q struct {
		usage.ChangeQuery
		EndDate *string `json:"end_date"`
	}
	q.ChangeQuery = usage.ChangeQuery{Days: usage.DefaultChangeDays, Metric: "tokens", N: usage.DefaultChangeLimit}
	if err := json.Unmarshal(args, &q); err != nil {
		return nil, errors.New("invalid usage change arguments")
	}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	now := s.now()
	if q.EndDate != nil {
		end, err := reportingDate(*q.EndDate, s.loc)
		if err != nil {
			return nil, err
		}
		q.Through = end
		if err := q.ValidateEnd(now, s.loc); err != nil {
			return nil, err
		}
	}
	var report usage.ChangeReport
	var comparisonErr error
	err := s.st.View(func(st *store.State) error {
		report, comparisonErr = usage.Compare(st, now, s.loc, q.ChangeQuery)
		return nil
	})
	if err != nil {
		// Store errors can include the data directory and file contents.
		return nil, errUsageUnavailable
	}
	if comparisonErr != nil {
		return nil, comparisonErr
	}
	return report, nil
}
