package weaken

import (
	"encoding/json"

	"github.com/bketelsen/constellation/pkg/jsonint"
)

// fields returns the fields that a decoded spec has, by their names in JSON. So a field that is
// new in the schema is seen here without a change.
func fields(spec any) (out map[string]any, err error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return out, jsonint.Unmarshal(raw, &out)
}
