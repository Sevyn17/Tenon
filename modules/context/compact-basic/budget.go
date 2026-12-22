package compactbasic

import (
	"encoding/json"
	"fmt"

	"github.com/Sevyn17/tenon/runtime/session"
)

type modelBudget struct {
	window    int
	available int
	threshold int
}

func (compactor *Compactor) budget(window, output int, requested *uint64) modelBudget {
	if window <= 0 {
		return modelBudget{}
	}
	if requested != nil && *requested > 0 {
		output = int(min(*requested, uint64(window)))
	}
	available := max(0, window-max(0, output))
	reserve := compactor.headroom()
	if reserve >= available {
		reserve = available / 5
	}
	return modelBudget{window, available, min(window*8/10, available-reserve)}
}

func (compactor *Compactor) modelBudget(alias string, requested *uint64) modelBudget {
	if compactor.hub == nil {
		return compactor.budget(compactor.Window, compactor.MaxOutput, requested)
	}
	catalog := compactor.hub.Catalog()
	plan, err := catalog.Resolve(alias)
	if err != nil {
		return modelBudget{}
	}
	var result modelBudget
	for _, step := range plan {
		model, _, err := catalog.Lookup(step.Model)
		if err != nil || model.ContextWindow <= 0 {
			continue
		}
		budget := compactor.budget(model.ContextWindow, model.MaxOutput, requested)
		if result.window == 0 {
			result = budget
		} else {
			result.window = min(result.window, budget.window)
			result.available = min(result.available, budget.available)
			result.threshold = min(result.threshold, budget.threshold)
		}
	}
	return result
}

func (compactor *Compactor) activeModel(config *session.Config) string {
	if config != nil && config.Model != "" {
		return config.Model
	}
	return compactor.defaultModel
}

func mediaReserve(message session.Message) int {
	reserve := 0
	for _, part := range message.Content {
		if part.Media != nil {
			reserve += 1024
		}
	}
	return reserve
}

func summaryShell(req session.Request) session.Request {
	req.Messages = req.Messages[len(req.Messages)-1:]
	return req
}

type skippedRange struct {
	start int
	count int
}

func fitSummary(req session.Request, limit int, priorSummary bool) (session.Request, skippedRange) {
	shell := summaryShell(req)
	history := req.Messages[:len(req.Messages)-1]
	budget := limit - Estimate(shell) - 128
	if budget <= 0 {
		return session.Request{}, skippedRange{}
	}
	cost := func(message session.Message) int {
		body, err := json.Marshal(message)
		if err != nil {
			return limit + 1
		}
		return (len(body)+3)/4 + mediaReserve(message)
	}
	head, spent, remaining := 0, 0, budget
	for index, message := range history {
		spent += cost(message)
		if spent > budget/4 && (index != 0 || message.Role != "user" || (!priorSummary && spent > budget/2)) {
			break
		}
		if len(message.ToolCalls) == 0 && (index+1 == len(history) || history[index+1].Role != "tool") {
			head = index + 1
			remaining = budget - spent
		}
	}
	tail := len(history)
	for index := len(history) - 1; index > head; index-- {
		remaining -= cost(history[index])
		if remaining < 0 {
			break
		}
		if history[index].Role == "user" {
			tail = index
		}
	}
	if tail == len(history) || (priorSummary && head == 0) {
		return session.Request{}, skippedRange{}
	}
	omitted := tail - head
	note := fmt.Sprintf("以下历史为节选，当前位置略去 %d 条消息。仅总结可见内容，不推断缺失的决定或进展。", omitted)
	messages := make([]session.Message, 0, head+len(history)-tail+2)
	messages = append(messages, history[:head]...)
	messages = append(messages, session.Message{Role: "user", Content: session.Content{session.NewTextPart(note)}})
	messages = append(messages, history[tail:]...)
	req.Messages = append(messages, shell.Messages[0])
	if Estimate(req) > limit {
		return session.Request{}, skippedRange{}
	}
	return req, skippedRange{start: head, count: omitted}
}

type recallIndex struct {
	First uint32   `json:"first"`
	Last  uint32   `json:"last"`
	Turns []uint32 `json:"turns,omitempty"`
}

func indexOmissions(history session.Context, previous *session.Entry, skipped skippedRange) recallIndex {
	var index recallIndex
	start, position := history.Base, 0
	if previous != nil {
		if raw := previous.Meta["summary_recall"]; raw != nil {
			data, _ := json.Marshal(raw)
			_ = json.Unmarshal(data, &index)
		}
		start = previous.Item.Compaction.Upto
		if len(previous.Item.Compaction.Summary) > 0 {
			position++
		}
	}
	if skipped.count == 0 {
		return index
	}
	for offset, entry := range history.Items {
		if position >= skipped.start+skipped.count {
			break
		}
		if history.Base+offset < start || entry.Item.Kind == session.KindUnknown || entry.Item.Kind == session.KindCompaction {
			continue
		}
		position++
		if position <= skipped.start || entry.Turn == 0 {
			continue
		}
		if index.First == 0 {
			index.First = entry.Turn
		}
		index.Last = entry.Turn
		if entry.Item.Kind != session.KindUser || (len(index.Turns) > 0 && index.Turns[len(index.Turns)-1] == entry.Turn) {
			continue
		}
		if source, _ := entry.Meta[session.MetaSource].(string); source != "" && source != "user" {
			continue
		}
		index.Turns = append(index.Turns, entry.Turn)
		if len(index.Turns) > 16 {
			index.Turns = index.Turns[1:]
		}
	}
	return index
}
