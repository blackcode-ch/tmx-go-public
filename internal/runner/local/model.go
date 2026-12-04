package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	Calls   []call `json:"tool_calls,omitempty"`
	CallID  string `json:"tool_call_id,omitempty"`
}

type function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type call struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ModelSample records server timings independently of client-side request latency.
type ModelSample struct {
	Started               time.Time     `json:"started"`
	Wall                  time.Duration `json:"wall_ns"`
	PromptMS              *float64      `json:"prompt_ms,omitempty"`
	GenerateMS            *float64      `json:"predicted_ms,omitempty"`
	PromptTokens          *int          `json:"prompt_tokens,omitempty"`
	EvaluatedPromptTokens *int          `json:"evaluated_prompt_tokens,omitempty"`
	CacheTokens           *int          `json:"cache_n,omitempty"`
	CompletionTokens      *int          `json:"completion_tokens,omitempty"`
	ReasoningTokens       int           `json:"reasoning_tokens,omitempty"`
	FinalReply            bool          `json:"final_reply"`
	InputBytes            int           `json:"-"`
}

type adapter struct {
	url, model    string
	client        *http.Client
	tools         []Tool
	maxTokens     int
	observe       func(ModelSample)
	ollamaTimings bool
}

func (a adapter) complete(ctx context.Context, messages []message) (reply message, resultErr error) {
	start := time.Now()
	sample := ModelSample{Started: start}
	defer func() {
		if a.observe != nil {
			sample.Wall = time.Since(start)
			sample.FinalReply = resultErr == nil && len(reply.Calls) == 0
			a.observe(sample)
		}
	}()
	var finish string
	if a.ollamaTimings {
		reply, finish, resultErr = a.completeOllama(ctx, messages, &sample)
	} else {
		reply, finish, resultErr = a.completeOpenAI(ctx, messages, &sample)
	}
	if resultErr != nil {
		return reply, resultErr
	}
	if finish == "length" {
		// Leave confirmed tools in history, but discard calls from this cut-off reply.
		reply.Calls = nil
		return reply, incompleteReply("the answer was truncated")
	}
	if len(reply.Calls) == 0 {
		if parsed, ok, err := textCall(reply.Content); err != nil {
			return reply, err
		} else if ok {
			reply.Content = ""
			reply.Calls = []call{parsed}
		}
	}
	if len(reply.Calls) == 0 {
		if strings.TrimSpace(reply.Content) == "" {
			return reply, incompleteReply("the answer was empty")
		}
	}
	return reply, nil
}

func (a adapter) completeOpenAI(ctx context.Context, messages []message, sample *ModelSample) (message, string, error) {
	tools := make([]map[string]any, 0, len(a.tools))
	for _, tool := range a.tools {
		tools = append(tools, map[string]any{"type": "function", "function": tool})
	}
	body, err := json.Marshal(map[string]any{"model": a.model, "messages": messages, "tools": tools, "stream": false, "max_tokens": a.maxTokens})
	if err != nil {
		return message{}, "", err
	}
	sample.InputBytes = len(body)
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(a.url, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return message{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return message{}, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return message{}, "", fmt.Errorf("model returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Usage struct {
			PromptTokens     *int `json:"prompt_tokens"`
			CompletionTokens *int `json:"completion_tokens"`
			Details          struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
		Timings struct {
			PromptTokens *int     `json:"prompt_n"`
			CacheTokens  *int     `json:"cache_n"`
			PromptMS     *float64 `json:"prompt_ms"`
			GenerateMS   *float64 `json:"predicted_ms"`
		} `json:"timings"`

		Choices []struct {
			Message      message
			FinishReason string `json:"finish_reason"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result); err != nil {
		return message{}, "", err
	}
	sample.PromptMS, sample.GenerateMS = result.Timings.PromptMS, result.Timings.GenerateMS
	sample.PromptTokens = result.Usage.PromptTokens
	sample.EvaluatedPromptTokens, sample.CacheTokens = result.Timings.PromptTokens, result.Timings.CacheTokens
	sample.CompletionTokens = result.Usage.CompletionTokens
	sample.ReasoningTokens = result.Usage.Details.ReasoningTokens
	if len(result.Choices) == 0 {
		return message{Role: "assistant"}, "", incompleteReply("the answer was empty")
	}
	if result.Choices[0].Message.Role != "assistant" {
		return message{}, "", fmt.Errorf("missing assistant choice")
	}
	return result.Choices[0].Message, result.Choices[0].FinishReason, nil
}

type malformedCall struct{ reason string }
type incompleteReply string

var toolObjectKey = regexp.MustCompile(`(?:^|[{,])\s*["']?(?:tool|name|function|arguments|args|parameters)["']?\s*:`)

func (e incompleteReply) Error() string { return string(e) }

func (e malformedCall) Error() string { return "your tool call was malformed: " + e.reason }

func textCall(content string) (call, bool, error) {
	if parsed, ok, err := xmlTextCall(content); ok || err != nil {
		return parsed, ok, err
	}
	var parsed call
	found := false
	fenced := false
	for offset := 0; offset < len(content); {
		start := strings.IndexByte(content[offset:], '{')
		if start < 0 {
			break
		}
		start += offset
		if strings.Count(content[offset:start], "```")%2 != 0 {
			fenced = !fenced
		}
		end := objectEnd(content, start)
		if end < 0 {
			return call{}, false, malformedCall{"unfinished JSON object"}
		}
		offset = end
		object := content[start:end]
		if !fenced && !toolObjectKey.MatchString(object) {
			continue
		}
		var envelope struct {
			Tool      string                     `json:"tool"`
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
			Args      map[string]json.RawMessage `json:"args"`
		}
		if err := json.Unmarshal([]byte(object), &envelope); err != nil {
			return call{}, false, malformedCall{"expected valid JSON with an arguments object"}
		}
		if envelope.Tool != "" && envelope.Name != "" || envelope.Arguments != nil && envelope.Args != nil {
			return call{}, false, malformedCall{"ambiguous tool name or arguments"}
		}
		if envelope.Tool == "" {
			envelope.Tool = envelope.Name
		}
		if envelope.Arguments == nil {
			envelope.Arguments = envelope.Args
		}
		if envelope.Tool == "" || envelope.Arguments == nil {
			return call{}, false, malformedCall{"expected a tool name and an arguments object"}
		}
		args, _ := json.Marshal(envelope.Arguments)
		if found {
			return call{}, false, malformedCall{"send only one text tool call per reply"}
		}
		parsed = call{Type: "function", Function: function{Name: envelope.Tool, Arguments: string(args)}}
		found = true
	}
	if !found && (strings.Contains(content, "```json") || strings.Contains(content, "<tool_call>") || strings.Contains(content, "<start_function_call>")) {
		return call{}, false, malformedCall{"expected a JSON tool call"}
	}
	return parsed, found, nil
}

// objectEnd finds the end of a JSON object through nested objects and quoted braces.
func objectEnd(s string, start int) int {
	depth := 0
	quoted := false
	for i := start; i < len(s); i++ {
		if quoted {
			switch s[i] {
			case '\\':
				i++
			case '"':
				quoted = false
			}
			continue
		}
		switch s[i] {
		case '"':
			quoted = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}
