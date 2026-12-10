package ports_test

import (
	"strings"
	"testing"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
)

func TestNormalizeClient(t *testing.T) {
	cases := map[string]string{
		"claude-code":                   "claude-code",
		"  Claude Code ":                "claude-code",
		"Claude  Code":                  "claude-code",
		"claude_code":                   "claude-code",
		"cursor-vscode":                 "cursor-vscode",
		"codex/1.0":                     "codex/1.0",
		"evil\nname;drop":               "evil-namedrop",
		"✓ Claude":                      "claude",
		"Ünïcode":                       "ncode",
		"--edge--":                      "edge",
		"":                              "",
		strings.Repeat("a", 100):        strings.Repeat("a", 64),
		strings.Repeat("a", 63) + " bc": strings.Repeat("a", 63),
	}
	for in, want := range cases {
		if got := ports.NormalizeClient(in); got != want {
			t.Errorf("NormalizeClient(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCaller_DefaultSourceAndAgentFaces(t *testing.T) {
	if got := (ports.Caller{Face: ports.FaceMCP, Client: "claude-code"}).DefaultSource(); got != "claude-code" {
		t.Errorf("known harness: %q", got)
	}
	if got := (ports.Caller{Face: ports.FaceCLI}).DefaultSource(); got != "cli" {
		t.Errorf("unknown harness falls back to the face: %q", got)
	}
	for face, agent := range map[string]bool{ports.FaceMCP: true, ports.FaceCLI: true, ports.FaceTUI: false, "": false} {
		if got := (ports.Caller{Face: face}).IsAgent(); got != agent {
			t.Errorf("IsAgent(%q) = %v", face, got)
		}
	}
}
