package responses

import (
	"bytes"
	"encoding/json"
)

const eventCompleted = "response.completed"

// UsageFromSSE reads one SSE event, either the whole event block
// ("event: …\ndata: {…}") or just its data payload. For response.completed it
// returns the usage, the served model and true; for any other event, false.
func UsageFromSSE(event []byte) (Usage, string, bool) {
	// Most events are output items; skip decoding them.
	if !bytes.Contains(event, []byte(eventCompleted)) {
		return Usage{}, "", false
	}
	var ev struct {
		Type     string `json:"type"`
		Response struct {
			Model       string `json:"model"`
			ServiceTier string `json:"service_tier"`
			Usage       struct {
				InputTokens        int `json:"input_tokens"`
				InputTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
				OutputTokens int `json:"output_tokens"`
				TotalTokens  int `json:"total_tokens"`
			} `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(sseData(event), &ev) != nil || ev.Type != eventCompleted {
		return Usage{}, "", false
	}
	u := ev.Response.Usage
	return Usage{
		InputTokens:       u.InputTokens,
		CachedInputTokens: u.InputTokensDetails.CachedTokens,
		OutputTokens:      u.OutputTokens,
		TotalTokens:       u.TotalTokens,
		ServiceTier:       knownServiceTier(ev.Response.ServiceTier),
	}, ev.Response.Model, true
}

// FailedEvent reports an explicit provider error in a 2xx stream.
func FailedEvent(event []byte) bool {
	if !bytes.Contains(event, []byte(`"response.failed"`)) && !bytes.Contains(event, []byte(`"error"`)) {
		return false
	}
	var ev struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(sseData(event), &ev) == nil && (ev.Type == "response.failed" || ev.Type == "error")
}

// sseData joins the data: lines of an event, or returns the input unchanged
// when it has none.
func sseData(event []byte) []byte {
	var lines [][]byte
	for line := range bytes.Lines(event) {
		line = bytes.TrimRight(line, "\r\n")
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			lines = append(lines, bytes.TrimPrefix(v, []byte(" ")))
		}
	}
	if len(lines) == 0 {
		return event
	}
	return bytes.Join(lines, []byte("\n"))
}
