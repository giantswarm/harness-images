// Package adapter materializes the omp state an Agent's configuration asks for
// and pins the flags that keep a workspace from extending it.
package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kagent-dev/kagent/go/api/bootstrap"
	"github.com/kagent-dev/kagent/go/core/pkg/agentplugins"
	"github.com/kagent-dev/kagent/go/harness/runtime/procutil"
	"github.com/kagent-dev/kagent/go/pkg/toolpath"

	"github.com/giantswarm/harness-images/harnesses/omp/internal/config"
	"github.com/giantswarm/harness-images/harnesses/omp/internal/driver"
)

const (
	// providerName is the omp provider the Agent's model is declared under.
	providerName = "kagent"
	// apiKeyEnv holds the controller's placeholder for an Anthropic
	// ModelConfig's Secret; the egress gateway replaces it on the model host.
	apiKeyEnv = "ANTHROPIC_API_KEY"
	// apiKeyHeader is the header the egress gateway sets on the model host.
	apiKeyHeader = "X-Api-Key"

	maxFrameBytes  = 1 << 20
	maxStderrBytes = 64 << 10
	interruptGrace = 10 * time.Second

	// bootstrapEnv locates the bundle holding the compiled configuration,
	// which names every server and header; omp is given what it needs as
	// files instead.
	bootstrapEnv      = bootstrap.Environment
	agentNamespaceEnv = "KAGENT_AGENT_NAMESPACE"
	agentNameEnv      = "KAGENT_AGENT_NAME"
)

// disabledSources are omp's discovery sources besides its own native one,
// and the local model providers it would otherwise probe. A repository's
// .claude, .codex, .cursor or other configuration reaches omp only through
// them, so none adds a tool, server, rule or provider.
var disabledSources = []string{
	"agent-plugins", "agents", "agents-md", "claude", "claude-md", "claude-plugins", "cline", "codex",
	"cursor", "custom-context", "gemini", "github", "mcp-json", "omp-plugins", "opencode", "skillshare",
	"ssh-config", "ssh-json", "vscode", "windsurf",
	"ollama", "llama.cpp", "lm-studio",
}

// Input contains the parsed configuration and the Actor-owned locations.
type Input struct {
	Config     config.Config
	Executable string
	Workspace  string
	DurableDir string
	// Environment is the process environment omp inherits, the one the
	// configuration's header variables were resolved from.
	Environment []string
}

// New writes omp's files for the configuration and returns the driver.
func New(ctx context.Context, input Input) (*driver.ProcessDriver, error) {
	cfg := input.Config
	cfg.MCPServers = slices.Clone(cfg.MCPServers)
	if !filepath.IsAbs(input.Workspace) || !filepath.IsAbs(input.DurableDir) {
		return nil, fmt.Errorf("workspace and durable directories must be absolute paths")
	}
	paths := newPaths(input.DurableDir)
	for _, directory := range []string{input.Workspace, paths.home, paths.agent, paths.skills, paths.sessions} {
		if err := procutil.EnsurePrivateDir(directory); err != nil {
			return nil, fmt.Errorf("prepare omp directory %q: %w", directory, err)
		}
	}
	materialized, err := materializeSkills(ctx, cfg, paths)
	if err != nil {
		return nil, err
	}
	if materialized != nil {
		if err := addPluginMCPServers(ctx, &cfg, *materialized, paths.pluginData); err != nil {
			return nil, err
		}
	}
	bridged, err := startBridges(ctx, cfg.MCPServers)
	if err != nil {
		return nil, err
	}
	_, hasKey := config.LookupEnvironment(input.Environment)(apiKeyEnv)
	prepare := func() error {
		files := ompFiles{
			paths.overlay: settingsOverlay(),
			paths.models:  modelsFile(cfg.Model, cfg.ModelIDs(), hasKey),
			paths.mcp:     mcpFile(bridged),
		}
		if err := files.write(paths, cfg.Instruction); err != nil {
			return err
		}
		return writeSharedAgents(paths, cfg.SharedAgents)
	}
	if err := prepare(); err != nil {
		return nil, err
	}
	return driver.NewProcessDriver(driver.ProcessConfig{
		Executable: input.Executable, ExpectedVersion: config.PinnedOmpVersion, Args: runArgs(cfg, input.Workspace, paths),
		Workspace: input.Workspace, SessionDir: paths.sessions,
		Environment:   nativeEnvironment(input.Environment, paths, bridgedHeaderVariables(cfg.MCPServers, bridged), cfg.Runtime.GetNamespace(), cfg.Runtime.GetName()),
		MaxFrameBytes: maxFrameBytes, MaxStderrBytes: maxStderrBytes, InterruptGrace: interruptGrace,
		Prepare: prepare,
	}), nil
}

// ompFiles are the configuration files the adapter owns, by path.
type ompFiles map[string]any

// write replaces every file the adapter owns and the instruction.
func (files ompFiles) write(paths paths, instruction string) error {
	for path, contents := range files {
		encoded, err := json.MarshalIndent(contents, "", "  ")
		if err != nil {
			return fmt.Errorf("encode omp file %q: %w", path, err)
		}
		if err := procutil.ReplacePrivateFile(path, append(encoded, '\n')); err != nil {
			return fmt.Errorf("materialize omp file %q: %w", path, err)
		}
	}
	if err := procutil.ReplacePrivateFile(paths.instruction, []byte(instruction)); err != nil {
		return fmt.Errorf("materialize omp instruction: %w", err)
	}
	return nil
}

// paths are omp's locations under the durable directory: its home (logs,
// native modules, run state), its agent directory (configuration, skills and
// user task agents) and the session directory a resumed turn reads its
// conversation from. omp reads user task agents from the agents directory of
// its agent directory, the one PI_CODING_AGENT_DIR names.
type paths struct {
	home, agent, skills, agents, sessions, overlay, models, mcp, instruction string
	// packages holds this start's fetched sources; pluginData the plugins'
	// mutable data root, which LoadMCP requires.
	packages, pluginData string
}

func newPaths(durableDir string) paths {
	root := filepath.Join(durableDir, "omp")
	agent := filepath.Join(root, "agent")
	home := filepath.Join(root, "home")
	return paths{
		home: home, agent: agent, skills: filepath.Join(agent, "skills"),
		agents:   filepath.Join(agent, "agents"),
		sessions: filepath.Join(root, "sessions"), overlay: filepath.Join(agent, "overlay.yml"),
		models: filepath.Join(agent, "models.yml"), mcp: filepath.Join(agent, "mcp.json"),
		instruction: filepath.Join(agent, "instruction.md"),
		packages:    filepath.Join(root, "packages"), pluginData: filepath.Join(root, "plugin-data"),
	}
}

// runArgs are the flags of every omp run. --no-extensions keeps ambient
// extensions, hooks and plugins out and --no-rules a workspace's rules; the
// overlay covers what has no flag. The instruction is passed as a file so its
// text is never read as a path.
func runArgs(cfg config.Config, workspace string, paths paths) []string {
	args := []string{
		"--cwd", workspace, "--config", paths.overlay, "--model", providerName + "/" + cfg.Model.ID,
		"--no-extensions", "--no-rules", "--no-title", "--approval-mode", "yolo",
	}
	if strings.TrimSpace(cfg.Instruction) != "" {
		args = append(args, "--append-system-prompt", paths.instruction)
	}
	return args
}

type settings struct {
	DisabledProviders []string        `json:"disabledProviders"`
	EnabledProviders  []string        `json:"enabledProviders"`
	MCP               mcpSettings     `json:"mcp"`
	Skills            skillSettings   `json:"skills"`
	Startup           startupSettings `json:"startup"`
	Dev               devSettings     `json:"dev"`
	Tools             toolSettings    `json:"tools"`
}

type mcpSettings struct {
	EnableProjectConfig bool `json:"enableProjectConfig"`
	// StartupTimeoutMs is how long omp waits for its servers' tools before
	// the first prompt. Each turn is a new process, so a server that answers
	// later than omp's default window would be missing from the turn.
	StartupTimeoutMs int `json:"startupTimeoutMs"`
}

type skillSettings struct {
	EnablePiUser        bool `json:"enablePiUser"`
	EnablePiProject     bool `json:"enablePiProject"`
	EnableAgentsUser    bool `json:"enableAgentsUser"`
	EnableAgentsProject bool `json:"enableAgentsProject"`
	EnableClaudeUser    bool `json:"enableClaudeUser"`
	EnableClaudeProject bool `json:"enableClaudeProject"`
	EnableCodexUser     bool `json:"enableCodexUser"`
}

type startupSettings struct {
	CheckUpdate bool `json:"checkUpdate"`
}

type devSettings struct {
	AutoQA bool `json:"autoqa"`
}

type toolSettings struct {
	ApprovalMode string `json:"approvalMode"`
	// Xdev mounts MCP tools as xd:// devices the model drives through write;
	// off, each is a tool of its own, and its calls stream under its name.
	Xdev bool `json:"xdev"`
}

// settingsOverlay is the --config overlay, the highest configuration layer
// after flags: it replaces the arrays and booleans a workspace's
// .omp/config.yml could set. omp reads YAML, of which JSON is a subset.
func settingsOverlay() settings {
	return settings{
		DisabledProviders: disabledSources, EnabledProviders: []string{},
		MCP:     mcpSettings{EnableProjectConfig: false, StartupTimeoutMs: 30000},
		Skills:  skillSettings{EnablePiUser: true},
		Startup: startupSettings{CheckUpdate: false},
		Dev:     devSettings{AutoQA: false},
		Tools:   toolSettings{ApprovalMode: "yolo", Xdev: false},
	}
}

type modelsFileContents struct {
	Providers map[string]provider `json:"providers"`
}

type provider struct {
	BaseURL string            `json:"baseUrl"`
	API     string            `json:"api"`
	Auth    string            `json:"auth"`
	Headers map[string]string `json:"headers,omitempty"`
	Models  []model           `json:"models"`
}

type model struct {
	ID        string `json:"id"`
	MaxTokens int    `json:"maxTokens,omitempty"`
}

// modelsFile declares the Agent's models, the root's and its Shared agents',
// as omp's only custom provider; every Shared agent has the root's endpoint
// and headers.
// omp's own key handling sends a custom endpoint's key as a bearer token,
// while the egress gateway replaces the x-api-key header of an Anthropic
// ModelConfig, so the provider has no key of its own (auth none sends no
// Authorization) and the key travels as that header. omp resolves a header
// value naming a variable to the variable's value: the placeholder.
// Omitted model metadata (window, cost) comes from omp's catalog by ID.
func modelsFile(m config.Model, ids []string, hasKey bool) modelsFileContents {
	headers := maps.Clone(m.Headers)
	if hasKey {
		if headers == nil {
			headers = map[string]string{}
		}
		maps.DeleteFunc(headers, func(name, _ string) bool { return strings.EqualFold(name, apiKeyHeader) })
		headers[apiKeyHeader] = apiKeyEnv
	}
	models := make([]model, 0, len(ids))
	for _, id := range ids {
		models = append(models, model{ID: id, MaxTokens: m.MaxTokens})
	}
	return modelsFileContents{Providers: map[string]provider{providerName: {
		BaseURL: m.BaseURL, API: "anthropic-messages", Auth: "none", Headers: headers, Models: models,
	}}}
}

type mcpFileContents struct {
	MCPServers map[string]mcpServer `json:"mcpServers"`
}

type mcpServer struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	// Timeout is omp's per-request timeout in milliseconds; 0 turns it off.
	Timeout int64 `json:"timeout"`
}

// mcpFile lists the Agent's servers in omp's agent-directory mcp.json, the
// only MCP configuration the overlay leaves enabled, each at its bridge,
// which holds its headers and its timeout. omp's own timeout is off: the
// bridge bounds each call with the binding's timeout.
func mcpFile(bridged map[string]string) mcpFileContents {
	result := mcpFileContents{MCPServers: make(map[string]mcpServer, len(bridged))}
	for name, url := range bridged {
		result.MCPServers[name] = mcpServer{Type: "http", URL: url}
	}
	return result
}

// materializeSkills writes the Agent's standalone skills and the skills it
// selects from Agent Plugins to omp's user skills directory, removing those a
// previous revision wrote, and returns the materialization, nil without
// selections. Every start fetches its sources afresh: the materialiser reuses
// a package directory by position whatever its source. A Claude-format plugin
// is refused: omp would load it only through its claude-plugins provider,
// which also reads a workspace's plugin registry and runs no hooks.json hook.
func materializeSkills(ctx context.Context, cfg config.Config, paths paths) (*agentplugins.Materialization, error) {
	if err := os.RemoveAll(paths.skills); err != nil {
		return nil, fmt.Errorf("reset omp skills: %w", err)
	}
	if err := os.RemoveAll(paths.packages); err != nil {
		return nil, fmt.Errorf("reset omp plugin packages: %w", err)
	}
	if err := procutil.EnsurePrivateDir(paths.skills); err != nil {
		return nil, fmt.Errorf("prepare omp skills: %w", err)
	}
	if cfg.Skills == nil {
		return nil, nil
	}
	materialized, err := agentplugins.Materialize(ctx, *cfg.Skills, agentplugins.Paths{
		Packages: paths.packages, Skills: paths.skills,
	})
	if err != nil {
		return nil, fmt.Errorf("materialize omp skills: %w", err)
	}
	if len(materialized.ClaudeFormatPluginRoots()) > 0 {
		return nil, fmt.Errorf("plugin is Claude-format; only the Agent Plugins format (plugin.json at the plugin root) is supported here")
	}
	return &materialized, nil
}

// addPluginMCPServers adds the Streamable HTTP servers of the selected
// plugins' mcp.json to the servers the bridge fronts, with the headers the
// package declares. omp runs a Shared agent in the root's process, so a
// Shared agent's plugin servers are the root's too.
func addPluginMCPServers(ctx context.Context, cfg *config.Config, materialized agentplugins.Materialization, dataRoot string) error {
	servers, err := agentplugins.LoadMCP(ctx, materialized, dataRoot)
	if err != nil {
		return fmt.Errorf("load plugin MCP servers: %w", err)
	}
	switch {
	case len(servers.SSE) > 0:
		return fmt.Errorf("a plugin's SSE MCP servers are not supported by the omp Harness; use Streamable HTTP")
	case len(servers.Stdio) > 0:
		return fmt.Errorf("a plugin's stdio MCP servers are not supported by the omp Harness")
	}
	for _, server := range servers.StreamableHTTP {
		if err := cfg.AddMCPServer(config.MCPServer{URL: server.URL, Headers: maps.Clone(server.Headers)}); err != nil {
			return fmt.Errorf("plugin MCP server: %w", err)
		}
	}
	return nil
}

// agentFrontmatter is the header of an omp task agent file. omp parses it as
// YAML, of which JSON is a subset. Without tools the agent has omp's default
// built-in tools. A Shared agent runs in the root's process: it is given
// every MCP tool of the root, and the root sees the skills it autoloads.
type agentFrontmatter struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Model          []string `json:"model"`
	AutoloadSkills []string `json:"autoloadSkills,omitempty"`
}

// writeSharedAgents writes each Shared agent as a user task agent the root
// reaches through its task tool, and removes every other agent file there.
// Its skills are installed with the root's; the Agent Plugins format requires
// a skill's frontmatter name to be its directory's, the name omp autoloads.
func writeSharedAgents(paths paths, agents []config.SharedAgent) error {
	if err := os.RemoveAll(paths.agents); err != nil {
		return fmt.Errorf("reset omp agents: %w", err)
	}
	if err := procutil.EnsurePrivateDir(paths.agents); err != nil {
		return fmt.Errorf("prepare omp agents: %w", err)
	}
	for _, agent := range agents {
		header, err := json.Marshal(agentFrontmatter{
			Name: agent.Name, Description: agent.Description,
			Model: []string{providerName + "/" + agent.ModelID}, AutoloadSkills: agent.Skills,
		})
		if err != nil {
			return fmt.Errorf("encode omp agent %q: %w", agent.Name, err)
		}
		contents := "---\n" + string(header) + "\n---\n\n" + agent.Instruction + "\n"
		if err := procutil.ReplacePrivateFile(filepath.Join(paths.agents, agent.Name+".md"), []byte(contents)); err != nil {
			return fmt.Errorf("materialize omp agent %q: %w", agent.Name, err)
		}
	}
	return nil
}

// bridgedHeaderVariables are the header variables of the bridged servers: their
// bridge sends those headers, so omp and the shell commands it runs never
// read the placeholders and cannot reach a server's unselected tools with them.
func bridgedHeaderVariables(servers []config.MCPServer, bridged map[string]string) []string {
	var variables []string
	for _, server := range servers {
		if _, ok := bridged[server.Name]; ok {
			variables = append(variables, server.HeaderVariables...)
		}
	}
	return variables
}

// nativeEnvironment points omp's home and agent directory into the durable
// directory (omp writes logs, native modules and run state under its home)
// and leaves out the bootstrap descriptor and the variables withheld.
// PI_CONFIG_DIR and PI_PROFILE would move the agent directory under the home
// away from the one the adapter writes. KAGENT_AGENT_NAMESPACE and
// KAGENT_AGENT_NAME name the Agent to the tools omp runs, such as a git hook
// that records which agent made a commit.
func nativeEnvironment(environment []string, paths paths, withheld []string, agentNamespace, agentName string) []string {
	environment = toolpath.Extend(environment)
	for _, name := range append([]string{bootstrapEnv, "PI_CONFIG_DIR", "PI_PROFILE", agentNamespaceEnv, agentNameEnv}, withheld...) {
		environment = unsetEnvironment(environment, name)
	}
	if agentName != "" {
		environment = append(environment, agentNameEnv+"="+agentName)
		if agentNamespace != "" {
			environment = append(environment, agentNamespaceEnv+"="+agentNamespace)
		}
	}
	environment = setEnvironment(environment, "HOME", paths.home)
	return setEnvironment(environment, "PI_CODING_AGENT_DIR", paths.agent)
}

func setEnvironment(environment []string, name, value string) []string {
	return append(unsetEnvironment(environment, name), name+"="+value)
}

func unsetEnvironment(environment []string, name string) []string {
	prefix := name + "="
	return slices.DeleteFunc(slices.Clone(environment), func(item string) bool { return strings.HasPrefix(item, prefix) })
}
