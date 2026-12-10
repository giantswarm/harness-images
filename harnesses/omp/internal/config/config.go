// Package config reads the ADK configuration Kagent compiles for a BYO Harness
// and narrows it to what the omp adapter implements. A field the
// adapter cannot honour is refused with the reason rather than dropped, so an
// Agent never runs with less than its definition asks for.
package config

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	runtimeconfig "github.com/kagent-dev/kagent/go/adk/pkg/config"
	"github.com/kagent-dev/kagent/go/api/agentplugin"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

const (
	// PinnedOmpVersion is the omp release the image installs; the adapter
	// refuses any other binary, so a protocol change arrives only with a
	// reviewed bump. Renovate moves it with the Dockerfile's OMP_VERSION.
	PinnedOmpVersion = "18.22.2"
)

// Config is the part of the compiled Agent the omp adapter runs.
type Config struct {
	// Runtime is the process configuration the controller compiles for every
	// runtime: control plane, log level, request limit and telemetry. It is
	// never nil.
	Runtime     *configv1.ADKRuntimeConfig
	Model       Model
	Instruction string
	// MCPServers are the Agent's Streamable HTTP servers in compiled order,
	// each under a stable name omp shows the model as the tool prefix.
	MCPServers []MCPServer
	// Skills are the root's selections and every Shared agent's, in one
	// selection: omp loads all of them from one directory.
	Skills *agentplugin.Resources
	// SharedAgents are the Agent's Shared subagent bindings, which omp runs
	// through its task tool in the root's process.
	SharedAgents []SharedAgent
}

// SharedAgent is a Shared subagent binding as an omp task agent. It runs on
// the root's provider, so only its model ID is its own.
type SharedAgent struct {
	Name        string
	Description string
	Instruction string
	ModelID     string
	// Skills are the names of the skills it selects, all of them in
	// Config.Skills.
	Skills []string
}

// ModelIDs are the root's model and every other model a Shared agent runs,
// each once, the root's first.
func (c Config) ModelIDs() []string {
	ids := []string{c.Model.ID}
	for _, agent := range c.SharedAgents {
		if !slices.Contains(ids, agent.ModelID) {
			ids = append(ids, agent.ModelID)
		}
	}
	return ids
}

// Model is an Anthropic Messages endpoint. The API key never appears here: omp
// reads it from the process environment, where the controller has put the
// placeholder the egress gateway replaces with the Secret.
type Model struct {
	ID        string
	BaseURL   string
	Headers   map[string]string
	MaxTokens int
}

// MCPServer is one Streamable HTTP server. Header values are final: a
// Secret-backed header already holds the placeholder the egress gateway
// replaces on the server's origin.
type MCPServer struct {
	Name    string
	URL     string
	Headers map[string]string
	// HeaderVariables are the environment variables the headers resolved
	// from; the bridge holds their values, so omp's environment need not.
	HeaderVariables []string
	Tools           []string
	// Timeout bounds one call to the server; zero leaves it unbounded.
	Timeout time.Duration
}

// DefaultAnthropicBaseURL is the endpoint of a ModelConfig without baseUrl.
const DefaultAnthropicBaseURL = "https://api.anthropic.com"

const envTokenPrefix, envTokenSuffix = "__KAGENT_ENV[", "]__"

var serverNameInvalid = regexp.MustCompile(`[^a-z0-9_]+`)

// sharedAgentName is a binding name omp's agent directory can hold as
// <name>.md and its task tool can address.
var sharedAgentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// reservedAgentNames are the names omp gives its own sessions and bundled task
// agents. omp ignores an agent file named main or sub, and a user agent of a
// bundled agent's name replaces it, the default task agent included.
var reservedAgentNames = []string{"main", "sub", "task", "sonic", "scout", "reviewer", "security-reviewer", "seance"}

// Parse decodes the configuration document of the bootstrap bundle. lookupEnv
// resolves the __KAGENT_ENV[NAME]__ tokens the compiler writes for
// Secret-backed headers.
func Parse(raw []byte, lookupEnv func(string) (string, bool)) (Config, error) {
	var document configv1.ADKConfig
	if err := runtimeconfig.Unmarshal(raw, &document); err != nil {
		return Config{}, fmt.Errorf("decode agent configuration: %w", err)
	}
	agent := document.GetAgent()
	if agent == nil {
		return Config{}, fmt.Errorf("the agent configuration has no agent")
	}
	if err := refuseUnsupported(agent); err != nil {
		return Config{}, err
	}
	model, err := parseModel(agent.GetModel(), lookupEnv)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Runtime: runtimeconfig.ProcessConfig(&document), Model: model, Instruction: agent.GetInstruction()}
	skills := &skillSet{}
	if _, err := skills.add(agent.GetAgentPlugins()); err != nil {
		return Config{}, err
	}
	for _, child := range agent.GetSubAgents() {
		shared, err := parseSharedAgent(model, child, skills, lookupEnv)
		if err != nil {
			return Config{}, err
		}
		cfg.SharedAgents = append(cfg.SharedAgents, shared)
	}
	if !skills.empty() {
		cfg.Skills = &skills.resources
	}
	used := map[string]int{}
	for index, tool := range agent.GetHttpTools() {
		server, err := parseMCPServer(index, tool, lookupEnv)
		if err != nil {
			return Config{}, err
		}
		server.Name = uniqueServerName(server.URL, used)
		cfg.MCPServers = append(cfg.MCPServers, server)
	}
	return cfg, nil
}

func refuseUnsupported(agent *configv1.ADKAgentConfig) error {
	switch {
	case len(agent.GetSseTools()) > 0:
		return fmt.Errorf("SSE MCP servers are not supported by the omp Harness; use Streamable HTTP")
	case len(agent.GetStdioTools()) > 0:
		return fmt.Errorf("stdio MCP servers are not supported by the omp Harness")
	case len(agent.GetRemoteAgents()) > 0:
		return fmt.Errorf("remote agent bindings are not supported by the omp Harness")
	case agent.GetMemory() != nil:
		return fmt.Errorf("memory is not supported by the omp Harness")
	case agent.GetOutput() != nil:
		return fmt.Errorf("structured output is not supported by the omp Harness")
	}
	return nil
}

// parseSharedAgent narrows a Shared binding to what omp's task agents carry: a
// prompt, a model of the root's provider and skills.
func parseSharedAgent(root Model, child *configv1.ADKAgentConfig, skills *skillSet, lookupEnv func(string) (string, bool)) (SharedAgent, error) {
	if child == nil {
		return SharedAgent{}, fmt.Errorf("a Shared agent binding has no configuration")
	}
	name := child.GetName()
	switch {
	case !sharedAgentName.MatchString(name):
		return SharedAgent{}, fmt.Errorf("shared agent %q: the omp Harness needs a binding name of letters, digits, '.', '_' and '-' that starts with a letter or digit", name)
	case slices.Contains(reservedAgentNames, strings.ToLower(name)):
		return SharedAgent{}, fmt.Errorf("shared agent %q: the name is one omp reserves for its own sessions or bundled agents", name)
	case strings.TrimSpace(child.GetDescription()) == "":
		return SharedAgent{}, fmt.Errorf("shared agent %q has no description", name)
	case len(child.GetHttpTools()) > 0 || len(child.GetSseTools()) > 0 || len(child.GetStdioTools()) > 0:
		// omp hands a task agent proxies of every MCP tool its parent has;
		// the tools allowlist of an agent file selects built-in tools only.
		return SharedAgent{}, fmt.Errorf("shared agent %q: MCP tools of a Shared agent are not supported by the omp Harness, whose subagents see every MCP tool of the root", name)
	case len(child.GetSubAgents()) > 0 || len(child.GetRemoteAgents()) > 0:
		return SharedAgent{}, fmt.Errorf("shared agent %q: nested agent bindings are not supported by the omp Harness", name)
	case child.GetMemory() != nil:
		return SharedAgent{}, fmt.Errorf("shared agent %q: memory is not supported by the omp Harness", name)
	case child.GetOutput() != nil:
		return SharedAgent{}, fmt.Errorf("shared agent %q: structured output is not supported by the omp Harness", name)
	}
	model, err := parseModel(child.GetModel(), lookupEnv)
	if err != nil {
		return SharedAgent{}, fmt.Errorf("shared agent %q: %w", name, err)
	}
	if model.BaseURL != root.BaseURL || model.MaxTokens != root.MaxTokens || !maps.Equal(model.Headers, root.Headers) {
		return SharedAgent{}, fmt.Errorf("shared agent %q must use the root agent's provider and authentication configuration", name)
	}
	selected, err := skills.add(child.GetAgentPlugins())
	if err != nil {
		return SharedAgent{}, fmt.Errorf("shared agent %q: %w", name, err)
	}
	return SharedAgent{
		Name: name, Description: child.GetDescription(), Instruction: child.GetInstruction(), ModelID: model.ID, Skills: selected,
	}, nil
}

// skillSet joins the Agent Plugins selections of the root and its Shared
// agents. A skill selected twice from the same source is installed once; the
// same name from two sources is refused, as one directory holds every skill.
type skillSet struct {
	resources agentplugin.Resources
	origins   map[string]skillOrigin
}

type skillOrigin struct {
	plugin bool
	source agentplugin.Source
}

func (s *skillSet) empty() bool {
	return len(s.resources.Skills) == 0 && len(s.resources.Plugins) == 0
}

// add joins one agent's selections and returns the names it selects.
func (s *skillSet) add(plugins *configv1.ADKAgentPlugins) ([]string, error) {
	if plugins == nil {
		return nil, nil
	}
	resources := runtimeconfig.PluginResources(plugins)
	var names []string
	selects := func(name string, origin skillOrigin) (bool, error) {
		if slices.Contains(names, name) {
			return false, fmt.Errorf("duplicate skill name %q", name)
		}
		names = append(names, name)
		return s.claim(name, origin)
	}
	for _, skill := range resources.Skills {
		added, err := selects(skill.Name, skillOrigin{source: skill.Source})
		if err != nil {
			return nil, err
		}
		if added {
			s.resources.Skills = append(s.resources.Skills, skill)
		}
	}
	for _, bundle := range resources.Plugins {
		index := slices.IndexFunc(s.resources.Plugins, func(existing agentplugin.Bundle) bool {
			return reflect.DeepEqual(existing.Source, bundle.Source)
		})
		if index < 0 {
			s.resources.Plugins = append(s.resources.Plugins, agentplugin.Bundle{Source: bundle.Source})
			index = len(s.resources.Plugins) - 1
		}
		for _, name := range bundle.Skills {
			added, err := selects(name, skillOrigin{plugin: true, source: bundle.Source})
			if err != nil {
				return nil, err
			}
			if added {
				s.resources.Plugins[index].Skills = append(s.resources.Plugins[index].Skills, name)
			}
		}
	}
	return names, nil
}

func (s *skillSet) claim(name string, origin skillOrigin) (bool, error) {
	existing, ok := s.origins[name]
	if !ok {
		if s.origins == nil {
			s.origins = map[string]skillOrigin{}
		}
		s.origins[name] = origin
		return true, nil
	}
	if !reflect.DeepEqual(existing, origin) {
		return false, fmt.Errorf("skill %q is selected from two sources; the omp Harness installs every skill of the Agent and its Shared agents in one directory", name)
	}
	return false, nil
}

func parseModel(model *configv1.ADKModelConfig, lookupEnv func(string) (string, bool)) (Model, error) {
	anthropic := model.GetAnthropic()
	if anthropic == nil {
		return Model{}, fmt.Errorf("the omp Harness needs an Anthropic ModelConfig, got %q", cmp.Or(runtimeconfig.ModelType(model), "none"))
	}
	switch {
	case strings.TrimSpace(model.GetModel()) == "":
		return Model{}, fmt.Errorf("the Anthropic ModelConfig names no model")
	case model.GetApiKeyPassthrough():
		return Model{}, fmt.Errorf("API key passthrough is not supported by the omp Harness")
	case model.GetTlsInsecureSkipVerify(), model.GetTlsCaCertPath() != "", model.GetTlsDisableSystemCas():
		return Model{}, fmt.Errorf("custom model TLS is not supported by the omp Harness")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(anthropic.GetBaseUrl()), "/")
	if baseURL == "" {
		baseURL = DefaultAnthropicBaseURL
	}
	if err := requireHTTPURL("model base URL", baseURL); err != nil {
		return Model{}, err
	}
	headers, _, err := expandHeaders(model.GetHeaders(), lookupEnv)
	if err != nil {
		return Model{}, fmt.Errorf("model headers: %w", err)
	}
	return Model{ID: model.GetModel(), BaseURL: baseURL, Headers: headers, MaxTokens: int(anthropic.GetMaxTokens())}, nil
}

func parseMCPServer(index int, tool *configv1.ADKHTTPMCPServerConfig, lookupEnv func(string) (string, bool)) (MCPServer, error) {
	params := tool.GetParams()
	switch {
	case tool.GetRequireApproval():
		return MCPServer{}, fmt.Errorf("MCP server %d: tool approval is not supported by the omp Harness", index)
	case tool.GetTokenPassthrough():
		return MCPServer{}, fmt.Errorf("MCP server %d: token passthrough is not supported by the omp Harness", index)
	case params.GetTlsInsecureSkipVerify(), params.GetTlsCaCertPath() != "", params.GetTlsDisableSystemCas():
		return MCPServer{}, fmt.Errorf("MCP server %d: custom TLS is not supported by the omp Harness", index)
	}
	if err := requireHTTPURL(fmt.Sprintf("MCP server %d URL", index), params.GetUrl()); err != nil {
		return MCPServer{}, err
	}
	headers, variables, err := expandHeaders(params.GetHeaders(), lookupEnv)
	if err != nil {
		return MCPServer{}, fmt.Errorf("MCP server %d headers: %w", index, err)
	}
	return MCPServer{
		URL: params.GetUrl(), Headers: headers, HeaderVariables: variables, Tools: tool.GetTools(),
		Timeout: params.GetTimeout().AsDuration(),
	}, nil
}

// expandHeaders resolves the compiler's __KAGENT_ENV[NAME]__ tokens and
// returns the variables it read, sorted. Kagent sets a Secret-backed variable
// to the egress gateway's placeholder, so the resolved value is the
// placeholder, never the Secret.
func expandHeaders(headers map[string]string, lookupEnv func(string) (string, bool)) (map[string]string, []string, error) {
	if len(headers) == 0 {
		return nil, nil, nil
	}
	result := make(map[string]string, len(headers))
	var variables []string
	for name, value := range headers {
		if strings.HasPrefix(value, envTokenPrefix) && strings.HasSuffix(value, envTokenSuffix) {
			variable := strings.TrimSuffix(strings.TrimPrefix(value, envTokenPrefix), envTokenSuffix)
			resolved, ok := lookupEnv(variable)
			if !ok {
				return nil, nil, fmt.Errorf("header %q: environment variable %s is not set", name, variable)
			}
			value = resolved
			variables = append(variables, variable)
		}
		result[name] = value
	}
	slices.Sort(variables)
	return result, slices.Compact(variables), nil
}

func requireHTTPURL(what, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be an absolute HTTP(S) URL", what)
	}
	return nil
}

// uniqueServerName names a server after the first label of its host, so a
// muster server's tools read mcp__muster_* to the model. The ADK configuration
// carries no server name; a second server on the same label gets a suffix.
// The name is already in the form omp's tool names use, so the adapter can
// spell them.
func uniqueServerName(rawURL string, used map[string]int) string {
	name := serverLabel(rawURL)
	used[name]++
	if count := used[name]; count > 1 {
		return fmt.Sprintf("%s_%d", name, count)
	}
	return name
}

func serverLabel(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		label, _, _ := strings.Cut(u.Hostname(), ".")
		if label = strings.Trim(serverNameInvalid.ReplaceAllString(strings.ToLower(label), "_"), "_"); label != "" {
			return label
		}
	}
	return "mcp"
}

// AddMCPServer appends a server the compiled Agent does not list, such as one
// of a selected plugin's mcp.json, under a name no other server holds: the
// name is the server's path on the bridge.
func (c *Config) AddMCPServer(server MCPServer) error {
	if err := requireHTTPURL("MCP server URL", server.URL); err != nil {
		return err
	}
	base := serverLabel(server.URL)
	name := base
	for suffix := 2; slices.ContainsFunc(c.MCPServers, func(existing MCPServer) bool { return existing.Name == name }); suffix++ {
		name = fmt.Sprintf("%s_%d", base, suffix)
	}
	server.Name = name
	c.MCPServers = append(c.MCPServers, server)
	return nil
}

// LookupEnvironment resolves a variable of environment as the process
// environment would: the last entry of a name wins.
func LookupEnvironment(environment []string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		prefix := name + "="
		for _, item := range slices.Backward(environment) {
			if value, ok := strings.CutPrefix(item, prefix); ok {
				return value, true
			}
		}
		return "", false
	}
}
