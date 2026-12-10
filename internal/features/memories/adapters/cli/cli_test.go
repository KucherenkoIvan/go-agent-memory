package cli

import (
	"testing"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
)

// Shell-outs name their harness through the environment. make test run
// inside Claude Code inherits CLAUDECODE=1, so every case sets both.
func TestCLICaller_NamesTheHarnessFromEnv(t *testing.T) {
	cases := []struct{ name, recallClient, claudeCode, want string }{
		{"explicit wins", "Cursor Agent", "1", "cursor-agent"},
		{"claude code detected", "", "1", "claude-code"},
		{"unknown", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RECALL_CLIENT", tc.recallClient)
			t.Setenv("CLAUDECODE", tc.claudeCode)
			if got := cliCaller(); got.Face != ports.FaceCLI || got.Client != tc.want {
				t.Fatalf("cliCaller() = %+v, want client %q", got, tc.want)
			}
		})
	}
}
