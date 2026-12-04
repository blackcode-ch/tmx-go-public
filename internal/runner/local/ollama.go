package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type ollamaCall struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaMessage struct {
	Role     string       `json:"role"`
	Content  string       `json:"content"`
	Calls    []ollamaCall `json:"tool_calls,omitempty"`
	ToolName string       `json:"tool_name,omitempty"`
}

// Ollama's OpenAI adapter reports token counts but omits its native timing fields.
func (a adapter) completeOllama(ctx context.Context, history []message, sample *ModelSample) (message, string, error) {
	messages := make([]ollamaMessage, 0, len(history))
	callNames := make(map[string]string)
	for _, item := range history {
		converted := ollamaMessage{Role: item.Role, Content: item.Content, ToolName: callNames[item.CallID]}
		for _, c := range item.Calls {
			var convertedCall ollamaCall
			convertedCall.Function.Name = c.Function.Name
			convertedCall.Function.Arguments = json.RawMessage(c.Function.Arguments)
			converted.Calls = append(converted.Calls, convertedCall)
			callNames[c.ID] = c.Function.Name
		}
		messages = append(messages, converted)
	}
	tools := make([]map[string]any, 0, len(a.tools))
	for _, tool := range a.tools {
		tools = append(tools, map[string]any{"type": "function", "function": tool})
	}
	body, err := json.Marshal(map[string]any{
		"model": a.model, "messages": messages, "tools": tools, "stream": false,
		"options": map[string]int{"num_predict": a.maxTokens},
	})
	if err != nil {
		return message{}, "", err
	}
	sample.InputBytes = len(body)
	endpoint := strings.TrimSuffix(strings.TrimRight(a.url, "/"), "/v1") + "/api/chat"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return message{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := a.client.Do(req)
	if err != nil {
		return message{}, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return message{}, "", fmt.Errorf("Ollama returned HTTP %d", response.StatusCode)
	}
	var result struct {
		Message          ollamaMessage `json:"message"`
		DoneReason       string        `json:"done_reason"`
		PromptNS         *int64        `json:"prompt_eval_duration"`
		PromptTokens     *int          `json:"prompt_eval_count"`
		GenerateNS       *int64        `json:"eval_duration"`
		CompletionTokens *int          `json:"eval_count"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(&result); err != nil {
		return message{}, "", err
	}
	if result.PromptNS != nil {
		ms := float64(*result.PromptNS) / float64(time.Millisecond)
		sample.PromptMS = &ms
	}
	if result.GenerateNS != nil {
		ms := float64(*result.GenerateNS) / float64(time.Millisecond)
		sample.GenerateMS = &ms
	}
	sample.CompletionTokens = result.CompletionTokens
	sample.EvaluatedPromptTokens = result.PromptTokens
	if result.Message.Role != "assistant" {
		return message{}, "", fmt.Errorf("missing Ollama assistant message")
	}
	reply := message{Role: "assistant", Content: result.Message.Content}
	for _, c := range result.Message.Calls {
		reply.Calls = append(reply.Calls, call{Type: "function", Function: function{Name: c.Function.Name, Arguments: string(c.Function.Arguments)}})
	}
	return reply, result.DoneReason, nil
}
