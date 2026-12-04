package model

import "strings"

const (
	BonsaiProvider      = "bonsai"
	PrismProvider       = "prism"
	BonsaiBaseURL       = "http://127.0.0.1:11449/v1"
	BonsaiContextWindow = 32768
)

func BonsaiModelName(qualified string) (string, bool) {
	provider, name, ok := strings.Cut(qualified, "/")
	// Stock and Prism are separate experiment arms behind the same private
	// llama-server forward. The server's alias goes on the wire unchanged.
	return name, ok && (provider == BonsaiProvider || provider == PrismProvider) && strings.TrimSpace(name) != ""
}
