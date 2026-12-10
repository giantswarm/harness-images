package driver

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/kagent-dev/kagent/go/harness/runtime"
)

func TestRunStopsWhenPrepareFails(t *testing.T) {
	refused := errors.New("refused")
	prepared := 0
	driver := NewProcessDriver(ProcessConfig{Prepare: func() error {
		prepared++
		return refused
	}})

	_, err := driver.Run(t.Context(), runtime.Turn{Prompt: "list agents"}, nil)
	require.ErrorIs(t, err, refused, "omp does not start on files the turn could not write")
	require.Equal(t, 1, prepared)
}

func TestRunDeclinesAURLElicitation(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "omp")
	require.NoError(t, os.WriteFile(executable, []byte(`#!/bin/sh
read -r command
echo '{"type":"response","id":"kagent-1","command":"get_state","success":true,"data":{"sessionId":"session-1"}}'
read -r command
echo '{"type":"response","id":"kagent-2","command":"get_session_stats","success":true,"data":{}}'
read -r command
read -r released < "$RELEASE"
echo '{"type":"prompt_result","id":"kagent-3","status":"completed","sessionSettled":true}'
read -r command
echo '{"type":"response","id":"kagent-4","command":"get_session_stats","success":true,"data":{}}'
cat >/dev/null
`), 0o700))
	release := filepath.Join(directory, "release")
	require.NoError(t, unix.Mkfifo(release, 0o600))
	elicitations := make(chan *Elicitation)
	driver := NewProcessDriver(ProcessConfig{
		Executable: executable, Workspace: directory, SessionDir: directory,
		MaxFrameBytes: 4096, MaxStderrBytes: 4096, InterruptGrace: time.Second,
		Environment:  []string{"PATH=" + os.Getenv("PATH"), "RELEASE=" + release},
		Elicitations: elicitations,
	})
	answered := make(chan string, 1)
	go func() {
		elicitation := NewElicitation(&URLElicitationRequest{ID: "e1", Server: "muster", URL: "https://sign-in.example.com"})
		elicitations <- elicitation
		answered <- elicitation.Wait(t.Context())
		fifo, err := os.OpenFile(release, os.O_WRONLY, 0)
		if err == nil {
			_, _ = fifo.WriteString("go\n")
			_ = fifo.Close()
		}
	}()

	outcome, err := driver.Run(t.Context(), runtime.Turn{Prompt: "list my repos"}, &recordingSink{})
	require.NoError(t, err)
	require.Nil(t, outcome.Pending, "the runtime has no input request to park the turn on")
	require.Equal(t, ElicitationDecline, <-answered)
}
