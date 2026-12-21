package reqlog

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
)

func TestRenderPatchStoresOnlyChangedMessages(test *testing.T) {
	core, _ := fixture(test)
	if err := core.Record(txt("private-history-marker"), nil); err != nil {
		test.Fatal(err)
	}
	history := core.Context()
	original, err := session.BuildRequest(history)
	if err != nil {
		test.Fatal(err)
	}
	base := original
	base.Messages = []session.Message{original.Messages[3], {Role: "user", Content: txt("masked")}, original.Messages[0]}
	final := base
	final.Messages = append(slices.Clone(base.Messages), session.Message{Role: "user", Content: txt("suffix")})
	record, err := BuildRendered("rendered", history, nil, original, base, final)
	if err != nil || record.Render == nil || record.Render.Prefix != 3 || !slices.Equal(record.Render.Sources, []int{4, 0, 1, 0}) {
		test.Fatalf("record=%+v err=%v", record, err)
	}
	encoded, err := json.Marshal(record.Render)
	if err != nil || strings.Contains(string(encoded), "private-history-marker") || len(record.Render.Changed) != 2 {
		test.Fatalf("patch=%s err=%v", encoded, err)
	}
	rebuilt, err := Rebuild(record, history)
	if err != nil || !sameJSON(rebuilt, final) || record.Composition.Parts["inject:transform"] == 0 {
		test.Fatalf("rebuilt=%+v err=%v composition=%+v", rebuilt, err, record.Composition)
	}
	for name, corrupt := range map[string]func(*RenderPatch){
		"source":    func(patch *RenderPatch) { patch.Sources[0] = 200 },
		"payload":   func(patch *RenderPatch) { patch.Changed[1].Content = txt("changed") },
		"missing":   func(patch *RenderPatch) { patch.Changed = patch.Changed[:1] },
		"redundant": func(patch *RenderPatch) { patch.Changed = append(patch.Changed, session.Message{}) },
		"prefix":    func(patch *RenderPatch) { patch.Prefix = -1 },
		"history":   func(patch *RenderPatch) { patch.HistoryHash = "different" },
	} {
		test.Run(name, func(test *testing.T) {
			var modified RenderPatch
			if err := json.Unmarshal(encoded, &modified); err != nil {
				test.Fatal(err)
			}
			corrupt(&modified)
			copyRecord := *record
			copyRecord.Render = &modified
			if _, err := Rebuild(&copyRecord, history); !errors.Is(err, ErrMismatch) {
				test.Fatalf("应拒绝损坏的渲染记录，实际 %v", err)
			}
		})
	}
}

func TestRenderPatchUnchangedAndEmpty(test *testing.T) {
	_, history := fixture(test)
	original, err := session.BuildRequest(history)
	if err != nil {
		test.Fatal(err)
	}
	for _, messages := range [][]session.Message{slices.Clone(original.Messages), nil, {}} {
		base := original
		base.Messages = messages
		record, err := BuildRendered("request", history, nil, original, base, base)
		if err != nil || (record.Render == nil) != (len(messages) != 0) {
			test.Fatalf("messages=%v record=%+v err=%v", messages, record, err)
		}
		rebuilt, err := Rebuild(record, history)
		if err != nil || !sameJSON(rebuilt, base) {
			test.Fatalf("rebuilt=%+v err=%v", rebuilt, err)
		}
	}
}
