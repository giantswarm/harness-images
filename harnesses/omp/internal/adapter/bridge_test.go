package adapter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/harness-images/harnesses/omp/internal/config"
)

// upstream serves server over Streamable HTTP, as the binding's MCP server.
// Only a stateless server speaks MCP 2026-07-28, as muster does; a stateful
// one negotiates 2025-11-25 and can send notifications.
func upstream(t *testing.T, server *mcp.Server, stateless bool) string {
	t.Helper()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: stateless})
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return httpServer.URL
}

// bridgeTo starts the bridge of one server and returns omp's session on it.
func bridgeTo(t *testing.T, server config.MCPServer) *mcp.ClientSession {
	t.Helper()
	urls, err := startBridges(t.Context(), []config.MCPServer{server})
	require.NoError(t, err)
	omp := mcp.NewClient(&mcp.Implementation{Name: "omp"}, nil)
	session, err := omp.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: urls[server.Name]}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func text(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	require.NotEmpty(t, result.Content)
	content, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return content.Text
}

func answer(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func names[T any](t *testing.T, items func(context.Context) func(func(T, error) bool), name func(T) string) []string {
	t.Helper()
	var out []string
	for item, err := range items(t.Context()) {
		require.NoError(t, err)
		out = append(out, name(item))
	}
	slices.Sort(out)
	return out
}

func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	return names(t, func(ctx context.Context) func(func(*mcp.Tool, error) bool) { return session.Tools(ctx, nil) },
		func(tool *mcp.Tool) string { return tool.Name })
}

func TestBridgeServesTheServersToolsResourcesAndPrompts(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "muster"}, nil)
	for _, name := range []string{"call_tool", "list_tools"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return answer(name + " ran"), nil
		})
	}
	server.AddResource(&mcp.Resource{URI: "muster://status", Name: "status"}, func(_ context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: request.Params.URI, Text: "ok"}}}, nil
	})
	server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "muster://server/{name}", Name: "server"}, func(_ context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: request.Params.URI, Text: "a server"}}}, nil
	})
	server.AddPrompt(&mcp.Prompt{Name: "triage"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "triage it"}}}}, nil
	})
	session := bridgeTo(t, config.MCPServer{Name: "muster", URL: upstream(t, server, true)})

	assert.Equal(t, []string{"call_tool", "list_tools"}, toolNames(t, session), "a binding that selects no tool gets every tool")
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_tools"})
	require.NoError(t, err)
	assert.Equal(t, "list_tools ran", text(t, result))

	read, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "muster://status"})
	require.NoError(t, err)
	assert.Equal(t, "ok", read.Contents[0].Text)
	read, err = session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "muster://server/github"})
	require.NoError(t, err)
	assert.Equal(t, "a server", read.Contents[0].Text, "a resource template's reads reach the server")
	prompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "triage"})
	require.NoError(t, err)
	assert.Equal(t, "triage it", prompt.Messages[0].Content.(*mcp.TextContent).Text)
}

func TestBridgeServesOnlyTheSelectedToolsAndFollowsListChanges(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "muster"}, nil)
	add := func(name string) {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return answer(name), nil
		})
	}
	add("list")
	add("delete")
	session := bridgeTo(t, config.MCPServer{Name: "muster", URL: upstream(t, server, false), Tools: []string{"list", "get"}})
	assert.Equal(t, []string{"list"}, toolNames(t, session))

	add("get")
	require.Eventually(t, func() bool { return slices.Equal(toolNames(t, session), []string{"get", "list"}) }, 5*time.Second, 50*time.Millisecond,
		"a selected tool the server lists later is served")
	server.RemoveTools("list")
	require.Eventually(t, func() bool { return slices.Equal(toolNames(t, session), []string{"get"}) }, 5*time.Second, 50*time.Millisecond,
		"a tool the server no longer lists is not served")
}

func TestBridgeDeclaresNoElicitation(t *testing.T) {
	declared := make(chan *mcp.ClientCapabilities, 1)
	server := mcp.NewServer(&mcp.Implementation{Name: "muster"}, &mcp.ServerOptions{
		InitializedHandler: func(_ context.Context, request *mcp.InitializedRequest) {
			declared <- request.Session.InitializeParams().Capabilities
		},
	})
	server.AddTool(&mcp.Tool{Name: "list_repos", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return answer("repos"), nil
	})
	session := bridgeTo(t, config.MCPServer{Name: "muster", URL: upstream(t, server, false)})
	assert.Equal(t, []string{"list_repos"}, toolNames(t, session))

	capabilities := <-declared
	require.NotNil(t, capabilities)
	assert.Nil(t, capabilities.Elicitation, "no person can answer an elicitation, so the server may send none")
}

func TestBridgeServesTheServersInstructionsAndInfo(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "muster", Version: "5.73.0"}, &mcp.ServerOptions{Instructions: "Call filter_tools first."})
	server.AddTool(&mcp.Tool{Name: "filter_tools", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return answer("tools"), nil
	})
	session := bridgeTo(t, config.MCPServer{Name: "muster", URL: upstream(t, server, false)})

	initialized := session.InitializeResult()
	assert.Equal(t, "Call filter_tools first.", initialized.Instructions)
	assert.Equal(t, &mcp.Implementation{Name: "muster", Version: "5.73.0"}, initialized.ServerInfo)
}

// TestBridgeStartsANewSessionWhenTheServerEndedIt restarts the server between
// two calls: the server answers the old Mcp-Session-Id with 404, and the
// bridge initializes a new session and sends the request again.
func TestBridgeStartsANewSessionWhenTheServerEndedIt(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "muster"}, nil)
	server.AddTool(&mcp.Tool{Name: "list_repos", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return answer("repos"), nil
	})
	server.AddResource(&mcp.Resource{URI: "muster://status", Name: "status"}, func(_ context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: request.Params.URI, Text: "ok"}}}, nil
	})
	newHandler := func() http.Handler {
		return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	}
	var handler atomic.Pointer[http.Handler]
	first := newHandler()
	handler.Store(&first)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*handler.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	session := bridgeTo(t, config.MCPServer{Name: "muster", URL: httpServer.URL})

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_repos"})
	require.NoError(t, err)
	assert.Equal(t, "repos", text(t, result))

	restarted := newHandler()
	handler.Store(&restarted)
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_repos"})
	require.NoError(t, err, "the call after the server ended the session runs on a new one")
	assert.Equal(t, "repos", text(t, result))

	restarted = newHandler()
	handler.Store(&restarted)
	read, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "muster://status"})
	require.NoError(t, err, "a resource read recovers the session too")
	assert.Equal(t, "ok", read.Contents[0].Text)
}
