package local

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
)

var xmlFunction = regexp.MustCompile(`^<function=([A-Za-z_][A-Za-z0-9_-]*)>`)
var xmlParameter = regexp.MustCompile(`^<parameter=([A-Za-z_][A-Za-z0-9_-]*)>`)

// xmlTextCall accepts one llama-server fallback tool envelope. Arguments are
// strings, just like the typed schemas sent by the native harness.
func xmlTextCall(content string) (call, bool, error) {
	_, body, found := strings.Cut(content, "<tool_call>")
	if !found {
		if strings.Contains(content, "<tool_call") || strings.Contains(content, "<function=") {
			return call{}, false, malformedCall{"expected a complete XML tool envelope"}
		}
		return call{}, false, nil
	}
	body, tail, closed := strings.Cut(body, "</tool_call>")
	if !closed || strings.Contains(body, "<tool_call>") || strings.Contains(tail, "<tool_call>") {
		return call{}, false, malformedCall{"expected one complete XML tool call"}
	}
	body = strings.TrimSpace(body)
	functionTag := xmlFunction.FindStringSubmatch(body)
	if functionTag == nil || !strings.HasSuffix(body, "</function>") {
		return call{}, false, malformedCall{"expected a named XML function"}
	}
	args := make(map[string]string)
	body = strings.TrimSpace(strings.TrimSuffix(body[len(functionTag[0]):], "</function>"))
	for body != "" {
		parameter := xmlParameter.FindStringSubmatch(body)
		if parameter == nil {
			return call{}, false, malformedCall{"expected a named XML parameter"}
		}
		value, rest, closed := strings.Cut(body[len(parameter[0]):], "</parameter>")
		_, duplicate := args[parameter[1]]
		if !closed || duplicate || strings.Contains(value, "<parameter=") {
			return call{}, false, malformedCall{"expected complete, unique XML parameters"}
		}
		args[parameter[1]] = html.UnescapeString(value)
		body = strings.TrimSpace(rest)
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return call{}, false, err
	}
	return call{Type: "function", Function: function{Name: functionTag[1], Arguments: string(encoded)}}, true, nil
}
