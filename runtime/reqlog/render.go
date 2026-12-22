package reqlog

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/Sevyn17/tenon/runtime/session"
)

type RenderPatch struct {
	HistoryHash string            `json:"history_hash"`
	Prefix      int               `json:"prefix"`
	Sources     []int             `json:"sources"`
	Changed     []session.Message `json:"changed,omitempty"`
}

func sameMessage(left, right session.Message) bool {
	if left.Role != right.Role || left.ToolCallID != right.ToolCallID || left.IsError != right.IsError ||
		len(left.Content) != len(right.Content) || (left.Content == nil) != (right.Content == nil) {
		return false
	}
	if left.ToolCalls != nil || right.ToolCalls != nil || len(left.Reasoning) != 0 || len(right.Reasoning) != 0 {
		return sameJSON(left, right)
	}
	for index, part := range left.Content {
		other := right.Content[index]
		if part.Kind != other.Kind || part.Text != other.Text {
			return false
		}
		if part.Media != nil || other.Media != nil || part.Data != nil || other.Data != nil || part.Raw != nil || other.Raw != nil {
			return sameJSON(left, right)
		}
	}
	return true
}

func renderDiff(history, rendered, final []session.Message) (*RenderPatch, error) {
	if len(rendered) == len(final) && len(history) == len(final) && (history == nil) == (final == nil) {
		unchanged := true
		for index := range history {
			if !sameMessage(history[index], final[index]) {
				unchanged = false
				break
			}
		}
		if unchanged {
			return nil, nil
		}
	}
	hash, err := session.RequestHash(session.Request{Messages: history})
	if err != nil {
		return nil, err
	}
	patch := &RenderPatch{HistoryHash: hash, Prefix: len(rendered)}
	if final == nil {
		return patch, nil
	}
	patch.Sources = make([]int, len(final))
	var positions map[[sha256.Size]byte]int
	for index, message := range final {
		if index < len(history) && sameMessage(history[index], message) {
			patch.Sources[index] = index + 1
			continue
		}
		if positions == nil {
			positions = make(map[[sha256.Size]byte]int, len(history))
			for source, original := range history {
				encoded, err := json.Marshal(original)
				if err != nil {
					return nil, err
				}
				positions[sha256.Sum256(encoded)] = source + 1
			}
		}
		encoded, err := json.Marshal(message)
		if err != nil {
			return nil, err
		}
		if source, found := positions[sha256.Sum256(encoded)]; found {
			patch.Sources[index] = source
		} else {
			patch.Changed = append(patch.Changed, message)
		}
	}
	return patch, nil
}

func (patch *RenderPatch) apply(history []session.Message) ([]session.Message, error) {
	hash, err := session.RequestHash(session.Request{Messages: history})
	if err != nil || hash != patch.HistoryHash || patch.Prefix < 0 || patch.Prefix > len(patch.Sources) {
		return nil, fmt.Errorf("%w: 渲染历史或边界不匹配", ErrMismatch)
	}
	var messages []session.Message
	if patch.Sources != nil {
		messages = make([]session.Message, len(patch.Sources))
	}
	changed := 0
	for index, source := range patch.Sources {
		switch {
		case source > 0 && source <= len(history):
			messages[index] = history[source-1]
		case source == 0 && changed < len(patch.Changed):
			messages[index] = patch.Changed[changed]
			changed++
		default:
			return nil, fmt.Errorf("%w: 渲染引用 %d 无效", ErrMismatch, index)
		}
	}
	if changed != len(patch.Changed) {
		return nil, fmt.Errorf("%w: 渲染条目数不符", ErrMismatch)
	}
	return messages, nil
}
