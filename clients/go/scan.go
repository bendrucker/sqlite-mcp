package sqlitemcp

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Scan decodes each row into a T, matching columns to T's JSON field names
// the way encoding/json does. Columns with no matching field are ignored.
func Scan[T any](r *Result) ([]T, error) {
	out := make([]T, 0, len(r.Rows))
	for i, row := range r.Rows {
		if len(row) != len(r.Columns) {
			return nil, fmt.Errorf("row %d has %d values for %d columns", i, len(row), len(r.Columns))
		}
		m := make(map[string]any, len(row))
		for j, col := range r.Columns {
			m[col] = row[j]
		}
		b, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		var v T
		dec := json.NewDecoder(bytes.NewReader(b))
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("row %d: %w", i, err)
		}
		out = append(out, v)
	}
	return out, nil
}
