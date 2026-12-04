package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const maxFile = 128 << 10
const receiptReplyTool = "write_receipt_reply"

type Effect func(ctx context.Context, seat, key, name string, args json.RawMessage) (string, error)

type toolSpec struct {
	name, description string
	fields            []string
}

var toolSpecs = []toolSpec{
	{"read", "Read a project file", []string{"path"}},
	{"list", "List a project directory. Use . for the root", []string{"path"}},
	{"grep", "Find lines containing a literal string in a project file", []string{"path", "query"}},
	{"edit", "Replace exactly one occurrence in a project file", []string{"path", "old", "text"}},
	{"write", "Write a project file", []string{"path", "text"}},
	{"write_receipt", "Write a project receipt", []string{"path", "text"}},
	{receiptReplyTool, "Write a project receipt, then reply to its incoming message with the path", []string{"path", "text", "message_id"}},
	{"shell", "Run a fixed read-only diagnostic. Supported command: system_info", []string{"command"}},
	{"mail_send", "Send an internal tmx message", []string{"to", "body"}},
	{"mail_reply", "Reply to an internal tmx message", []string{"message_id", "body"}},
	{"memory_teach", "Save a short fact to this seat's memory. Supply an RFC3339 expiry", []string{"text", "expires_at"}},
	{"memory_recall", "Recall current evidence from this seat's memory. Empty query lists recent evidence", []string{"query"}},
	{"memory_revoke", "Revoke a saved fact by ID", []string{"id"}},
	{"thread_add", "Add a result to the seat's Matrix thread", []string{"text"}},
	{"ctx_list", "List numbered entries from this seat's prior context. Pass 0 to start", []string{"after"}},
	{contextOrderTool, "Rebuild prior context from a JSON array of {index,action,summary}. Actions: keep, summarise, drop", []string{"order"}},
}

func definitions(hasEffect, readOnly, hasMemory, receiptReply bool) []Tool {
	var tools []Tool
	for _, spec := range toolSpecs {
		if spec.name == receiptReplyTool && (!receiptReply || !hasEffect || readOnly) {
			continue
		}
		if !hasEffect && external(spec.name) {
			continue
		}
		if strings.HasPrefix(spec.name, "memory_") && (!hasMemory || readOnly && spec.name != "memory_recall") {
			continue
		}
		if readOnly && (spec.name == "edit" || spec.name == "write" || spec.name == "write_receipt") {
			continue
		}
		properties := map[string]any{}
		for _, key := range spec.fields {
			properties[key] = map[string]string{"type": "string"}
		}
		tools = append(tools, Tool{spec.name, spec.description, map[string]any{
			"type": "object", "properties": properties, "required": spec.fields, "additionalProperties": false,
		}})
	}
	return tools
}

func external(name string) bool {
	return name == "mail_send" || name == "mail_reply" || name == "thread_add"
}

func readFile(root *os.Root, path string) (string, error) {
	info, err := root.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFile {
		return "", fmt.Errorf("expected regular file of at most %d bytes", maxFile)
	}
	f, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return readBounded(f)
}

func runTool(ctx context.Context, p *process, admit record, c call, view *contextView, intent *message, save func(message) error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	advertised := false
	for _, tool := range p.model.tools {
		if tool.Name == c.Function.Name {
			advertised = true
			break
		}
	}
	if !advertised {
		return "", fmt.Errorf("tool %q unavailable", c.Function.Name)
	}
	var raw map[string]json.RawMessage
	if c.Type != "function" || json.Unmarshal([]byte(c.Function.Arguments), &raw) != nil || raw == nil {
		return "", fmt.Errorf("invalid tool arguments")
	}
	var selected *toolSpec
	for i := range toolSpecs {
		if toolSpecs[i].name == c.Function.Name {
			selected = &toolSpecs[i]
			break
		}
	}
	if selected == nil || len(raw) != len(selected.fields) {
		return "", fmt.Errorf("unknown tool or incorrect arguments")
	}
	args := make(map[string]string, len(raw))
	for _, key := range selected.fields {
		value := raw[key]
		var text string
		if len(value) == 0 || value[0] != '"' || json.Unmarshal(value, &text) != nil {
			return "", fmt.Errorf("argument %s must be a string", key)
		}
		args[key] = text
	}
	if external(selected.name) {
		if p.effect == nil {
			return "", fmt.Errorf("seat has no messaging adapter")
		}
		return p.effect(ctx, p.journal.seat, c.ID, selected.name, json.RawMessage(c.Function.Arguments))
	}
	if strings.HasPrefix(selected.name, "memory_") {
		return p.runMemory(ctx, admit, selected.name, args)
	}
	path := args["path"]
	switch selected.name {
	case "ctx_list":
		return view.list(args["after"])
	case contextOrderTool:
		return view.workOrder(c.ID, args["order"], intent, save)
	case "shell":
		return systemInfo(ctx, args["command"])
	case "read":
		return readFile(p.root, path)
	case "list":
		info, err := p.root.Stat(path)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("expected a directory")
		}
		dir, err := p.root.Open(path)
		if err != nil {
			return "", err
		}
		defer dir.Close()
		entries, err := dir.ReadDir(257)
		if err != nil && err != io.EOF {
			return "", err
		}
		var result strings.Builder
		for _, entry := range entries[:min(256, len(entries))] {
			fmt.Fprintln(&result, entry.Name())
		}
		if len(entries) > 256 {
			fmt.Fprintln(&result, "Directory listing truncated at 256 entries")
		}
		return result.String(), nil
	case "grep":
		content, err := readFile(p.root, path)
		if err != nil {
			return "", err
		}
		var result strings.Builder
		for i, line := range strings.Split(content, "\n") {
			if strings.Contains(line, args["query"]) {
				if result.Len()+len(line)+32 > maxFile {
					break
				}
				fmt.Fprintf(&result, "%d: %s\n", i+1, line)
			}
		}
		return result.String(), nil
	default:
		if p.writablePath != nil && !p.writablePath(path) {
			return "", fmt.Errorf("path is read-only: %s", path)
		}
		if selected.name != receiptReplyTool {
			return writeEffect(p.root, c.ID, path, args, selected.name == "edit", intent, save)
		}
		if !slices.Contains(admit.Mail, args["message_id"]) {
			return "", fmt.Errorf("message_id must be an incoming message for this turn")
		}
		written, err := writeEffect(p.root, c.ID, path, args, false, intent, save)
		if err != nil {
			return "", err
		}
		reply, _ := json.Marshal(map[string]string{"message_id": args["message_id"], "body": written})
		replyID, err := p.effect(ctx, p.journal.seat, c.ID, "mail_reply", reply)
		if err != nil {
			return "", fmt.Errorf("receipt %q written; reply failed: %w", written, err)
		}
		return written + "\nReply ID: " + replyID, nil
	}
}
