package session

import (
	"errors"
	"fmt"

	"github.com/bketelsen/constellation/pkg/jsonint"
)

// ResultTool is the tool that hands over the result of a session with a ResultSchema.
const ResultTool = "submit_result"

// parseResultSchema reads Config.ResultSchema, nil for none.
func parseResultSchema(text string) (map[string]any, error) {
	if text == "" {
		return nil, nil
	}
	var schema map[string]any
	if err := jsonint.Unmarshal([]byte(text), &schema); err != nil {
		return nil, fmt.Errorf("the result schema: %w", err)
	}
	if schema == nil { // the text was null
		return nil, errors.New("the result schema is no object")
	}
	return schema, nil
}
