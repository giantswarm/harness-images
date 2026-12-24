package driver

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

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
