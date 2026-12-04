package local

import (
	"encoding/json"
	"testing"
)

func TestXMLTextToolCall(t *testing.T) {
	got, ok, err := textCall("I'll read that. <tool_call><function=read><parameter=path>audit/a&amp;b.md</parameter></function></tool_call>")
	var args map[string]string
	if !ok || err != nil || got.Function.Name != "read" ||
		json.Unmarshal([]byte(got.Function.Arguments), &args) != nil || args["path"] != "audit/a&b.md" {
		t.Fatalf("call=%+v ok=%v err=%v args=%v", got, ok, err, args)
	}
	for _, malformed := range []string{
		"I'll call <tool_call",
		"<tool_call><function=read><parameter=path>x",
		"<tool_call><function=read><parameter=path>x</parameter><parameter=path>y</parameter></function></tool_call>",
		"<tool_call><function=read></function></tool_call><tool_call><function=list></function></tool_call>",
	} {
		if _, _, err := textCall(malformed); err == nil {
			t.Fatalf("accepted malformed input: %q", malformed)
		}
	}
}
