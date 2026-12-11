package adapter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kagent-dev/kagent/go/pkg/logging"

	"github.com/giantswarm/harness-images/harnesses/omp/internal/config"
)

// serverRequestTimeout bounds the bridge's own requests to the server: the
// initialize request and the list requests.
const serverRequestTimeout = 30 * time.Second

// startBridges serves every server on loopback and returns the URL omp
// reaches each one at. The bridge is omp's MCP client towards the server: it
// calls the server with the binding's headers (a Secret-backed header, and
// the Authorization of a server that takes the Actor's JWT, stay the
// placeholder the egress gateway replaces) and serves omp only the tools the
// binding selects.
func startBridges(ctx context.Context, servers []config.MCPServer) (map[string]string, error) {
	mux := http.NewServeMux()
	urls := map[string]string{}
	var bridges []*mcpBridge
	for _, server := range servers {
		bridge := newMCPBridge(ctx, server)
		bridges = append(bridges, bridge)
		path := "/" + server.Name
		mux.Handle(path, mcp.NewStreamableHTTPHandler(bridge.serverFor, nil))
		urls[server.Name] = path
	}
	if len(urls) == 0 {
		return urls, nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the MCP bridge: %w", err)
	}
	for name, path := range urls {
		urls[name] = "http://" + listener.Addr().String() + path
	}
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.FromContext(ctx).ErrorContext(ctx, "mcp bridge stopped", "error", err)
		}
	}()
	// The bridges live as long as the adapter's context: the process.
	go func() {
		<-ctx.Done()
		_ = httpServer.Close()
		for _, bridge := range bridges {
			bridge.close()
		}
	}()
	return urls, nil
}

// mcpBridge holds one connection to its server, opened when omp first
// connects and opened again when the server has closed it, and serves omp the
// server's tools, resources, resource templates and prompts as the server
// lists them.
type mcpBridge struct {
	ctx      context.Context
	upstream config.MCPServer
	client   *mcp.Client
	http     *http.Client

	mu      sync.Mutex
	session *mcp.ClientSession
	server  *mcp.Server

	// served is what the server is serving, by kind, so a list change
	// removes what the upstream server no longer lists.
	syncMu sync.Mutex
	served map[string]map[string]bool
}

func newMCPBridge(ctx context.Context, upstream config.MCPServer) *mcpBridge {
	b := &mcpBridge{
		ctx: ctx, upstream: upstream,
		http: &http.Client{Transport: headerTransport{
			headers: upstream.Headers, base: http.DefaultTransport,
		}},
		served: map[string]map[string]bool{},
	}
	// The client declares no elicitation: no person can be asked during a
	// turn, and a client that declares a mode must present its requests to
	// the user, so the server may not send any.
	b.client = mcp.NewClient(&mcp.Implementation{Name: "kagent-omp", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler:     func(context.Context, *mcp.ToolListChangedRequest) { b.resync() },
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) { b.resync() },
		PromptListChangedHandler:   func(context.Context, *mcp.PromptListChangedRequest) { b.resync() },
	})
	return b
}

// serverFor answers omp's sessions with what the server lists. Without a
// connection there is no server: omp reports the server unavailable and the
// next turn tries again.
func (b *mcpBridge) serverFor(*http.Request) *mcp.Server {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.server != nil {
		return b.server
	}
	session, err := b.connectLocked()
	if err != nil {
		logging.FromContext(b.ctx).ErrorContext(b.ctx, "mcp bridge cannot reach its server", "server", b.upstream.Name, "error", err)
		return nil
	}
	initialized := session.InitializeResult()
	server := mcp.NewServer(serverInfo(initialized, b.upstream.Name), &mcp.ServerOptions{
		Capabilities: mirroredCapabilities(initialized),
		Instructions: initialized.Instructions,
	})
	if err := b.sync(session, server); err != nil {
		logging.FromContext(b.ctx).ErrorContext(b.ctx, "mcp bridge cannot list its server", "server", b.upstream.Name, "error", err)
		return nil
	}
	b.server = server
	return server
}

// serverInfo is the server's own implementation name and version, so omp
// sees the server it reaches through the bridge.
func serverInfo(initialized *mcp.InitializeResult, name string) *mcp.Implementation {
	if initialized.ServerInfo != nil && initialized.ServerInfo.Name != "" {
		return initialized.ServerInfo
	}
	return &mcp.Implementation{Name: name, Version: "1"}
}

// mirroredCapabilities are the capabilities omp is served: tools always, and
// resources and prompts when the upstream server has them, each announcing
// its list changes, which the bridge relays.
func mirroredCapabilities(initialized *mcp.InitializeResult) *mcp.ServerCapabilities {
	capabilities := &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}}
	if initialized == nil || initialized.Capabilities == nil {
		return capabilities
	}
	if initialized.Capabilities.Resources != nil {
		capabilities.Resources = &mcp.ResourceCapabilities{ListChanged: true}
	}
	if initialized.Capabilities.Prompts != nil {
		capabilities.Prompts = &mcp.PromptCapabilities{ListChanged: true}
	}
	return capabilities
}

// resync serves what the server lists after it announced a list change.
func (b *mcpBridge) resync() {
	b.mu.Lock()
	session, server := b.session, b.server
	b.mu.Unlock()
	if session == nil || server == nil {
		return
	}
	if err := b.sync(session, server); err != nil {
		logging.FromContext(b.ctx).ErrorContext(b.ctx, "mcp bridge cannot list its server after a change", "server", b.upstream.Name, "error", err)
	}
}

const (
	servedTools     = "tools"
	servedResources = "resources"
	servedTemplates = "templates"
	servedPrompts   = "prompts"
)

// sync serves the server's selected tools (all of them when the binding
// selects none), its resources, resource templates and prompts, and stops
// serving what it no longer lists.
func (b *mcpBridge) sync(session *mcp.ClientSession, server *mcp.Server) error {
	b.syncMu.Lock()
	defer b.syncMu.Unlock()
	ctx, cancel := context.WithTimeout(b.ctx, serverRequestTimeout)
	defer cancel()
	selected := make(map[string]bool, len(b.upstream.Tools))
	for _, tool := range b.upstream.Tools {
		selected[tool] = true
	}
	tools := map[string]bool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list tools: %w", err)
		}
		if len(selected) == 0 || selected[tool.Name] {
			server.AddTool(tool, b.call)
			tools[tool.Name] = true
		}
	}
	b.prune(servedTools, tools, server.RemoveTools)
	capabilities := session.InitializeResult().Capabilities
	if capabilities != nil && capabilities.Resources != nil {
		resources := map[string]bool{}
		for resource, err := range session.Resources(ctx, nil) {
			if err != nil {
				return fmt.Errorf("list resources: %w", err)
			}
			server.AddResource(resource, b.readResource)
			resources[resource.URI] = true
		}
		b.prune(servedResources, resources, server.RemoveResources)
		templates := map[string]bool{}
		for template, err := range session.ResourceTemplates(ctx, nil) {
			if err != nil {
				return fmt.Errorf("list resource templates: %w", err)
			}
			server.AddResourceTemplate(template, b.readResource)
			templates[template.URITemplate] = true
		}
		b.prune(servedTemplates, templates, server.RemoveResourceTemplates)
	}
	if capabilities != nil && capabilities.Prompts != nil {
		prompts := map[string]bool{}
		for prompt, err := range session.Prompts(ctx, nil) {
			if err != nil {
				return fmt.Errorf("list prompts: %w", err)
			}
			server.AddPrompt(prompt, b.getPrompt)
			prompts[prompt.Name] = true
		}
		b.prune(servedPrompts, prompts, server.RemovePrompts)
	}
	return nil
}

// prune removes what was served of kind and is no longer listed, and records
// what is listed now.
func (b *mcpBridge) prune(kind string, listed map[string]bool, remove func(...string)) {
	var gone []string
	for name := range b.served[kind] {
		if !listed[name] {
			gone = append(gone, name)
		}
	}
	if len(gone) > 0 {
		remove(gone...)
	}
	b.served[kind] = listed
}

// call forwards one call of a served tool, bounded by the binding's timeout.
func (b *mcpBridge) call(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if b.upstream.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.upstream.Timeout)
		defer cancel()
	}
	return forward(b, func(session *mcp.ClientSession) (*mcp.CallToolResult, error) {
		return session.CallTool(ctx, &mcp.CallToolParams{Name: request.Params.Name, Arguments: request.Params.Arguments})
	})
}

func (b *mcpBridge) readResource(ctx context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	return forward(b, func(session *mcp.ClientSession) (*mcp.ReadResourceResult, error) {
		return session.ReadResource(ctx, &mcp.ReadResourceParams{URI: request.Params.URI})
	})
}

func (b *mcpBridge) getPrompt(ctx context.Context, request *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	return forward(b, func(session *mcp.ClientSession) (*mcp.GetPromptResult, error) {
		return session.GetPrompt(ctx, &mcp.GetPromptParams{Name: request.Params.Name, Arguments: request.Params.Arguments})
	})
}

// forward sends one request on the server's session. When the server has
// ended the session (HTTP 404 on its Mcp-Session-Id) or the connection is
// closed, the bridge initializes a new session and sends the request once
// more, as the Streamable HTTP transport requires of a client.
func forward[R any](b *mcpBridge, send func(*mcp.ClientSession) (R, error)) (R, error) {
	session, err := b.connection()
	if err != nil {
		var zero R
		return zero, err
	}
	result, err := send(session)
	if errors.Is(err, mcp.ErrSessionMissing) || errors.Is(err, mcp.ErrConnectionClosed) {
		if session, err = b.reconnect(session); err != nil {
			var zero R
			return zero, err
		}
		result, err = send(session)
	}
	return result, err
}

func (b *mcpBridge) connection() (*mcp.ClientSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != nil {
		return b.session, nil
	}
	return b.connectLocked()
}

// reconnect replaces a closed connection unless another call already has.
func (b *mcpBridge) reconnect(closed *mcp.ClientSession) (*mcp.ClientSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != closed {
		return b.session, nil
	}
	b.session = nil
	return b.connectLocked()
}

func (b *mcpBridge) connectLocked() (*mcp.ClientSession, error) {
	if b.session != nil {
		return b.session, nil
	}
	ctx, cancel := context.WithTimeout(b.ctx, serverRequestTimeout)
	defer cancel()
	session, err := b.client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: b.upstream.URL, HTTPClient: b.http}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to MCP server %q: %w", b.upstream.Name, err)
	}
	b.session = session
	return session, nil
}

func (b *mcpBridge) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != nil {
		_ = b.session.Close()
		b.session = nil
	}
}

// headerTransport sets a binding's headers on every request to its server.
type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	for name, value := range t.headers {
		request.Header.Set(name, value)
	}
	return t.base.RoundTrip(request)
}
