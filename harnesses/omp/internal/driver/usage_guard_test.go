package driver

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/harness/runtime"
)

// TestOmpTurnReportsItsUsageAsAModelCall guards the turn usage the platform
// records from an omp turn: the session's spend between two snapshots
// reaches the sink as one usage-only model call.
func TestOmpTurnReportsItsUsageAsAModelCall(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "omp")
	require.NoError(t, os.WriteFile(executable, []byte(`#!/bin/sh
read -r command
echo '{"type":"response","id":"kagent-1","command":"get_state","success":true,"data":{"sessionId":"session-1"}}'
read -r command
echo '{"type":"response","id":"kagent-2","command":"get_session_stats","success":true,"data":{"tokens":{"input":10,"output":5}}}'
read -r command
echo '{"type":"prompt_result","id":"kagent-3","status":"completed","sessionSettled":true}'
read -r command
echo '{"type":"response","id":"kagent-4","command":"get_session_stats","success":true,"data":{"tokens":{"input":130,"output":45,"cacheRead":20}}}'
cat >/dev/null
`), 0o700))
	driver := NewProcessDriver(ProcessConfig{
		Executable: executable, Workspace: directory, SessionDir: directory,
		MaxFrameBytes: 4096, MaxStderrBytes: 4096, InterruptGrace: time.Second,
		Environment: []string{"PATH=" + os.Getenv("PATH")},
	})
	sink := &recordingSink{}

	outcome, err := driver.Run(t.Context(), runtime.Turn{Prompt: "work"}, sink)
	require.NoError(t, err)
	require.Nil(t, outcome.Failure)
	require.Equal(t, []runtime.ModelCall{{
		Provider: "anthropic", InputTokens: 140, CacheReadTokens: 20, OutputTokens: 40, UsageOnly: true,
	}}, sink.models)
}
