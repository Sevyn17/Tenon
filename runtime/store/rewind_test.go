package store

import (
	"encoding/json"
	"math"
	"testing"
)

func TestRewindTarget(test *testing.T) {
	for _, value := range []any{2, int64(2), uint32(2), float64(2), json.Number("2")} {
		if target, ok := RewindTarget(map[string]any{"to": value}); !ok || target != 2 {
			test.Errorf("expected 2 for %T, got %d, %t", value, target, ok)
		}
	}
	if target, ok := RewindTarget(json.RawMessage(`{"to":0}`)); !ok || target != 0 {
		test.Fatal("zero must be an explicit valid target")
	}
	if target, ok := RewindTarget(json.RawMessage(`{"from":4,"to":2,"extra":{"to":0}}`)); !ok || target != 2 {
		test.Fatal("only the top-level rewind target is authoritative")
	}
	for _, value := range []any{nil, true, "2", -1, -0.1, 0.5, math.NaN(), math.Inf(1), float64(1 << 53),
		json.Number("1.5"), json.Number("01"), json.Number("+2"), json.Number("9223372036854775808")} {
		if _, ok := RewindTarget(map[string]any{"to": value}); ok {
			test.Errorf("accepted invalid target %T(%v)", value, value)
		}
	}
	for _, data := range []string{`{}`, `{"to":"0"}`, `{"to":null}`, `{"to":0.1}`, `{"to":}`, `{"to":9,"to":0}`,
		`{"to":1}{"to":0}`, `{"to":0`, `{"to":1,"\u0074o":0}`, `{"to":0,}`} {
		if _, ok := RewindTarget(json.RawMessage(data)); ok {
			test.Errorf("accepted malformed rewind: %s", data)
		}
	}
}
