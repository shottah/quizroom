package chat

import (
	"encoding/json"
	"errors"
	"strings"

	"quizroom/internal/format"
)

// ErrFormat means Claude's output had no valid structured reply.
var ErrFormat = errors.New("Claude's reply didn't match the format, so nothing was added. Press Retry.")

// ClaudeError carries the message Claude itself reported, such as a usage limit.
type ClaudeError struct{ Message string }

func (e ClaudeError) Error() string { return "Claude reported an error: " + e.Message }

// ParseStructured reads `claude -p --output-format json` output: the
// structured reply as a T, and the cost (non-zero only when an API key is in
// use).
func ParseStructured[T any](stdout string) (T, float64, error) {
	var zero T
	var out struct {
		IsError          bool             `json:"is_error"`
		Result           string           `json:"result"`
		StructuredOutput *json.RawMessage `json:"structured_output"`
		TotalCostUSD     float64          `json:"total_cost_usd"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &out); err != nil {
		return zero, 0, ErrFormat
	}
	if out.IsError {
		msg := strings.TrimSpace(out.Result)
		if msg == "" {
			return zero, out.TotalCostUSD, ErrFormat
		}
		return zero, out.TotalCostUSD, ClaudeError{Message: msg}
	}
	if out.StructuredOutput == nil {
		return zero, out.TotalCostUSD, ErrFormat
	}
	var r T
	if err := json.Unmarshal(*out.StructuredOutput, &r); err != nil {
		return zero, out.TotalCostUSD, ErrFormat
	}
	return r, out.TotalCostUSD, nil
}

// CallStats reads the CLI's JSON: web searches, permission denials and turns;
// zero when absent. Searches are the sum of modelUsage[*].webSearchRequests,
// where the CLI reports them, or usage.server_tool_use.web_search_requests when
// there is no modelUsage. They are only logged, so a field that doesn't parse
// reads as zero too.
func CallStats(stdout string) (searches, denials, turns int) {
	var out struct {
		NumTurns          int               `json:"num_turns"`
		PermissionDenials []json.RawMessage `json:"permission_denials"`
		ModelUsage        map[string]struct {
			WebSearchRequests int `json:"webSearchRequests"`
		} `json:"modelUsage"`
		Usage struct {
			ServerToolUse struct {
				WebSearchRequests int `json:"web_search_requests"`
			} `json:"server_tool_use"`
		} `json:"usage"`
	}
	_ = json.Unmarshal([]byte(stdout), &out)
	searches = out.Usage.ServerToolUse.WebSearchRequests
	if len(out.ModelUsage) > 0 {
		searches = 0
		for _, m := range out.ModelUsage {
			searches += m.WebSearchRequests
		}
	}
	return searches, len(out.PermissionDenials), out.NumTurns
}

// ParseOutput reads a chat reply: ParseStructured for a format.Reply.
func ParseOutput(stdout string) (format.Reply, float64, error) {
	return ParseStructured[format.Reply](stdout)
}
