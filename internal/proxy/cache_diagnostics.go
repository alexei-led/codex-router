package proxy

import (
	"crypto/sha256"
	"encoding/json"
	"sync"
	"sync/atomic"

	"github.com/alexei-led/codex-router/internal/responses"
)

const (
	cacheShapeBytes   = 8 << 20
	cacheShapeItems   = 512
	cacheShapeEntries = 64
)

var cacheFields = [...]string{
	"instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning",
	"service_tier", "text", "truncation", "previous_response_id", "prompt_cache_key", "prompt_cache_retention",
}

type cacheItem struct {
	digest [sha256.Size]byte
	kind   string
}

type cacheShape struct {
	sequence uint64
	model    string
	settings [len(cacheFields)][sha256.Size]byte
	items    []cacheItem
	total    int
}

type cacheKey struct{ account, thread, model string }

type cacheDiagnostics struct {
	sequence atomic.Uint64
	mu       sync.Mutex
	last     map[cacheKey]*cacheShape
}

// cacheShapeFor extracts comparison evidence only for opted-in requests.
// Neither raw JSON nor its digests leave this process.
func cacheShapeFor(sequence uint64, body []byte) *cacheShape {
	if sequence == 0 || len(body) > cacheShapeBytes {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return nil
	}
	shape := &cacheShape{sequence: sequence}
	if json.Unmarshal(fields["model"], &shape.model) != nil || shape.model == "" || len(shape.model) > 128 {
		return nil
	}
	for i, field := range cacheFields {
		if value, ok := fields[field]; ok {
			shape.settings[i] = sha256.Sum256(value)
		}
	}
	var input []json.RawMessage
	if json.Unmarshal(fields["input"], &input) != nil {
		return nil
	}
	shape.total = len(input)
	shape.items = make([]cacheItem, min(len(input), cacheShapeItems))
	for i := range shape.items {
		var item struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(input[i], &item)
		shape.items[i] = cacheItem{digest: sha256.Sum256(input[i]), kind: cacheItemKind(item.Type)}
	}
	return shape
}

func cacheItemKind(kind string) string {
	switch kind {
	case responses.TypeMessage, responses.TypeFunctionCall, responses.TypeFunctionCallOutput,
		responses.TypeCustomToolCall, responses.TypeCustomToolCallOutput, responses.TypeReasoning,
		responses.TypeLocalShellCall:
		return kind
	default:
		return "other"
	}
}

func (t *cacheDiagnostics) swap(key cacheKey, shape *cacheShape) (*cacheShape, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = make(map[cacheKey]*cacheShape)
	}
	old := t.last[key]
	if old != nil && old.sequence >= shape.sequence {
		return nil, false
	}
	if old == nil && len(t.last) == cacheShapeEntries {
		var oldest cacheKey
		var sequence uint64
		for k, v := range t.last {
			if sequence == 0 || v.sequence < sequence {
				oldest, sequence = k, v.sequence
			}
		}
		if sequence > shape.sequence {
			return nil, false
		}
		delete(t.last, oldest)
	}
	t.last[key] = shape
	return old, true
}

func cacheDifference(old, shape *cacheShape) (field, kind string, prefix int) {
	if old == nil {
		return "first_sample", "", 0
	}
	for prefix < min(len(old.items), len(shape.items)) && old.items[prefix].digest == shape.items[prefix].digest {
		prefix++
	}
	for i, name := range cacheFields {
		if old.settings[i] != shape.settings[i] {
			return name, "", prefix
		}
	}
	switch {
	case prefix < len(shape.items):
		return "input", shape.items[prefix].kind, prefix
	case prefix < len(old.items) || old.total != shape.total:
		return "input_length", "", prefix
	case shape.total > len(shape.items):
		return "prefix_only", "", prefix
	default:
		return "unchanged", "", prefix
	}
}

func (s *Server) recordCacheShape(meta responses.Meta, shape *cacheShape, served string, u responses.Usage) {
	if shape == nil || u.InputTokens <= 0 || served != shape.model {
		return
	}
	thread := meta.ThreadID
	if thread == "" {
		thread = meta.SessionID
	}
	if thread == "" {
		return
	}
	old, ok := s.cache.swap(cacheKey{meta.Account, thread, shape.model}, shape)
	if !ok {
		return
	}
	field, kind, prefix := cacheDifference(old, shape)
	s.log.Debug("cache-shape", "first_changed_field", field, "input_item_type", kind,
		"common_prefix_items", prefix, "compared_items", len(shape.items), "input_items", shape.total,
		"input_tokens", u.InputTokens, "cached_input_tokens", u.CachedInputTokens)
}
