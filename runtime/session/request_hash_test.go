package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestRequestHashMatchesStoredJSON(test *testing.T) {
	for _, size := range []int{-1, 0, 1, 15, 16, 17, 32, 33, 513} {
		test.Run(fmt.Sprint(size), func(test *testing.T) {
			request := Request{
				Model:  `model,"Messages":[]`,
				System: []SystemBlock{{Text: `prefix,"Messages":[]`}},
				Tools:  []ToolSpec{{Name: "read", Schema: json.RawMessage(`{"type":"object","Messages":[]}`)}},
				Params: Params{Extra: []Param{{Name: "mode", Value: "<mode>"}}},
			}
			if size >= 0 {
				request.Messages = make([]Message, size)
			}
			for index := range request.Messages {
				message := Message{Role: "user", Content: Content{NewTextPart(fmt.Sprintf("中文%d\n\t\x00\u2028<>&\\\"", index))}}
				switch index % 3 {
				case 1:
					message.Role = "assistant"
					message.Reasoning = []ReasoningBlock{{Opaque: map[string]any{"data": "a", "Messages": []string{}}}}
					message.ToolCalls = []ToolCall{{ID: "id", Name: "read", Args: json.RawMessage(`{ "Messages": [], "param": "&" }`)}}
				case 2:
					message.Role, message.IsError, message.ToolCallID = "tool", true, "id"
				}
				request.Messages[index] = message
			}
			body, err := json.Marshal(request)
			if err != nil {
				test.Fatal(err)
			}
			digest := sha256.Sum256(body)
			got, err := RequestHash(request)
			if err != nil || got != hex.EncodeToString(digest[:]) {
				test.Fatalf("哈希与完整请求不一致 %q, %v", got, err)
			}
		})
	}
}

func TestRequestHashRejectsInvalidPart(test *testing.T) {
	request := Request{Messages: make([]Message, 51)}
	request.Messages[50].ToolCalls = []ToolCall{{Args: json.RawMessage(`{`)}}
	if hash, err := RequestHash(request); err == nil || hash != "" {
		test.Fatal("末批消息不能编码时不应返回部分哈希")
	}
	request.Messages[50] = Message{}
	request.Tools = []ToolSpec{{Schema: json.RawMessage(`{`)}}
	if hash, err := RequestHash(request); err == nil || hash != "" {
		test.Fatal("工具定义不能编码时不应返回部分哈希")
	}
}

func BenchmarkRequestHashLongHistory(bench *testing.B) {
	text := strings.Repeat("x", 16<<10)
	request := Request{Messages: make([]Message, 256)}
	for index := range request.Messages {
		request.Messages[index] = Message{Role: "user", Content: Content{NewTextPart(text)}}
	}
	for _, strategy := range []string{"json", "stream"} {
		bench.Run(strategy, func(bench *testing.B) {
			bench.SetBytes(int64(len(text) * len(request.Messages)))
			bench.ReportAllocs()
			for bench.Loop() {
				if strategy == "json" {
					body, err := json.Marshal(request)
					if err != nil {
						bench.Fatal(err)
					}
					digest := sha256.Sum256(body)
					_ = hex.EncodeToString(digest[:])
				} else if _, err := RequestHash(request); err != nil {
					bench.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRequestHashLargeToolResult(bench *testing.B) {
	result := Content{NewTextPart(strings.Repeat("x", 8<<20))}
	for _, count := range []int{16, 17} {
		bench.Run(fmt.Sprint(count), func(bench *testing.B) {
			request := Request{Messages: make([]Message, count)}
			request.Messages[count-1] = Message{Role: "tool", ToolCallID: "read", Content: result}
			bench.ReportAllocs()
			for bench.Loop() {
				if _, err := RequestHash(request); err != nil {
					bench.Fatal(err)
				}
			}
		})
	}
}
