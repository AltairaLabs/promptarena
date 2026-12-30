package arenaconfig

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
)

// ClientAnsweredByPersona is the answered_by value that has the self-play
// persona answer a client tool.
const ClientAnsweredByPersona = "persona"

// Prefixes of the strings in returns and sets that name a value.
const (
	ClientStatePrefix = "state."
	ClientArgsPrefix  = "args."
)

// clientToolMode is the mode of a tool that runs on the user's side.
const clientToolMode = "client"

// ClientConfig simulates the user's side of a conversation, such as a browser
// or a phone: its state, and how it answers the client-mode tools the agent
// calls. Each run has its own.
type ClientConfig struct {
	// Use names an entry of the config's clients, an MCP server that is this
	// scenario's client. Without it, the client is built in: just the state
	// and tools below.
	Use string `json:"use,omitempty" yaml:"use,omitempty"`
	// State is what the client holds when the conversation starts, such as
	// the user's location or the page they are on. Tools and turns change it,
	// and client_state assertions check it.
	State map[string]any `json:"state,omitempty" yaml:"state,omitempty"`
	// Tools says how each client-mode tool is answered, by tool name. A
	// client-mode tool not listed is answered by the server use names, when it
	// has a tool of that name, and returns its mock result otherwise.
	Tools map[string]ClientToolConfig `json:"tools,omitempty" yaml:"tools,omitempty"`
}

// ClientToolConfig is how the client answers one tool.
type ClientToolConfig struct {
	// Returns is the tool's result. A string starting "state." or "args."
	// names a value in the client's state or the call's arguments, as a
	// dotted path; anything else is returned as written. Objects and lists
	// may hold such strings.
	Returns any `json:"returns,omitempty" yaml:"returns,omitempty"`
	// Sets changes the client's state, by top-level key, before returns is
	// read. Values are written as in returns.
	Sets map[string]any `json:"sets,omitempty" yaml:"sets,omitempty"`
	// AnsweredBy has a person answer instead: "persona" is the self-play
	// persona playing the user in the turn the tool is called in.
	AnsweredBy string `json:"answered_by,omitempty" yaml:"answered_by,omitempty" jsonschema:"enum=persona"`
}

// ClientState is a set of client state values, by top-level key.
type ClientState map[string]any

// UnmarshalYAML reads the values with dates kept as written.
func (s *ClientState) UnmarshalYAML(node *yaml.Node) error {
	datesAsText(node)
	return node.Decode((*map[string]any)(s))
}

// UnmarshalYAML reads the block with dates kept as written.
func (c *ClientConfig) UnmarshalYAML(node *yaml.Node) error {
	datesAsText(node)
	type plain ClientConfig
	return node.Decode((*plain)(c))
}

// datesAsText has YAML read an unquoted date as the text it is, not as a time,
// which would reach the agent in another format.
func datesAsText(node *yaml.Node) {
	const timestamp, text = "!!timestamp", "!!str"
	if node.Kind == yaml.ScalarNode && node.ShortTag() == timestamp {
		node.Tag = text
	}
	for _, child := range node.Content {
		datesAsText(child)
	}
}

// MapStrings returns a copy of the block with fn applied to every string in
// its state, returns and sets. It is nil for a nil block.
func (c *ClientConfig) MapStrings(fn func(string) string) *ClientConfig {
	if c == nil {
		return nil
	}
	out := *c
	out.State = mapTemplateMap(c.State, fn)
	if c.Tools != nil {
		out.Tools = make(map[string]ClientToolConfig, len(c.Tools))
	}
	for name, tool := range c.Tools {
		tool.Returns = mapTemplateValue(tool.Returns, fn)
		tool.Sets = mapTemplateMap(tool.Sets, fn)
		out.Tools[name] = tool
	}
	return &out
}

// MapStrings returns a copy with fn applied to every string in the values.
func (s ClientState) MapStrings(fn func(string) string) ClientState {
	return mapTemplateMap(s, fn)
}

// ValidateClients checks every scenario's client block and its turns'
// client_state. Loading a config does it; the engine does it again for one
// built or changed in Go.
func (c *Config) ValidateClients() error {
	if err := c.checkClients(); err != nil {
		return err
	}
	modes := c.toolModes()
	for _, name := range sortedKeys(c.LoadedScenarios) {
		s := c.LoadedScenarios[name]
		if s == nil {
			continue
		}
		if err := c.validateClient(s, modes); err != nil {
			return fmt.Errorf("scenario %s: %w", name, err)
		}
	}
	return nil
}

// checkClients checks the config's clients: MCP servers as mcp_servers are,
// each run by one session.
func (c *Config) checkClients() error {
	if len(c.Clients) == 0 {
		return nil
	}
	const session = "session"
	seen := map[string]bool{}
	servers := slices.Clone(c.Clients)
	for i := range servers {
		s := &servers[i]
		if s.Scope != "" && s.Scope != session {
			return fmt.Errorf("clients: %s: scope %s: each run has its own client, so only %s is possible",
				s.Name, s.Scope, session)
		}
		if s.Source != "" {
			s.Scope = session
		}
		if seen[s.Name] {
			return fmt.Errorf("clients: %s is listed twice", s.Name)
		}
		seen[s.Name] = true
		if hasEvalMount(s.SourceArgs["mounts"]) {
			return fmt.Errorf("clients: %s: a mount with when: eval is for mcp_servers; "+
				"the agent can't see a client's files, so mount it from the start", s.Name)
		}
	}
	spec := config.RuntimeConfigSpec{MCPServers: servers}
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("invalid clients: %w", err)
	}
	return nil
}

func hasEvalMount(raw any) bool {
	const when, eval = "when", "eval"
	switch mounts := raw.(type) {
	case []any:
		return slices.ContainsFunc(mounts, func(m any) bool {
			mount, _ := m.(map[string]any)
			return mount[when] == eval
		})
	case []map[string]any:
		return slices.ContainsFunc(mounts, func(m map[string]any) bool { return m[when] == eval })
	}
	return false
}

// FindClient returns the config's client named name, nil when there is none.
func (c *Config) FindClient(name string) *config.MCPServerConfig {
	for i := range c.Clients {
		if c.Clients[i].Name == name {
			return &c.Clients[i]
		}
	}
	return nil
}

func (c *Config) validateClient(s *Scenario, modes map[string]string) error {
	if s.Client == nil {
		for i := range s.Turns {
			if s.Turns[i].ClientState != nil {
				return fmt.Errorf("turns[%d].client_state needs a client block in the scenario", i)
			}
		}
		return checksWithoutClient(s)
	}
	if err := validateClientFits(s); err != nil {
		return err
	}
	if s.Client.Use != "" && c.FindClient(s.Client.Use) == nil {
		return fmt.Errorf("client.use: no client named %q in the config's clients", s.Client.Use)
	}
	known := clientStateKeys(s)
	for _, tool := range sortedKeys(s.Client.Tools) {
		tc := s.Client.Tools[tool]
		if modes[tool] != clientToolMode {
			return fmt.Errorf("client.tools.%s: not a client tool (a tool with mode: client)", tool)
		}
		if s.Client.Use != "" && (tc.Returns != nil || tc.Sets != nil) {
			return fmt.Errorf("client.tools.%s: returns and sets are for the built-in client; "+
				"with use, %s answers", tool, s.Client.Use)
		}
		if err := validateClientTool(&tc, known); err != nil {
			return fmt.Errorf("client.tools.%s: %w", tool, err)
		}
		if tc.AnsweredBy != "" && !c.hasSelfPlayTurn(s) {
			return fmt.Errorf("client.tools.%s: answered_by: persona needs a self-play turn; "+
				"in a scripted scenario, use returns", tool)
		}
	}
	return nil
}

// clientStateCheck is the eval type that reads the client's state.
const clientStateCheck = "client_state"

// checksWithoutClient rejects a client_state check in a scenario with no
// client: it could never be made, so every run would be inconclusive.
func checksWithoutClient(s *Scenario) error {
	find := func(where string, checks []AssertionConfig) error {
		for i := range checks {
			if checks[i].Type == clientStateCheck {
				return fmt.Errorf("%s[%d]: client_state needs a client block in the scenario", where, i)
			}
		}
		return nil
	}
	if err := find("conversation_assertions", s.ConversationAssertions); err != nil {
		return err
	}
	for i := range s.Turns {
		if err := find(fmt.Sprintf("turns[%d].assertions", i), s.Turns[i].Assertions); err != nil {
			return err
		}
		if o := s.Turns[i].Objective; o != nil {
			if err := find(fmt.Sprintf("turns[%d].objective.success", i), o.Success); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateClientFits rejects what a client can't follow: voice runs, which run
// tools outside the turn pipeline, and objectives that replay part of a
// conversation, which would leave the client's state behind.
func validateClientFits(s *Scenario) error {
	if s.Duplex != nil {
		return fmt.Errorf("client can't be used with duplex")
	}
	for i := range s.Turns {
		o := s.Turns[i].Objective
		if o == nil {
			continue
		}
		if o.Search != nil {
			return fmt.Errorf("turns[%d]: client can't be used with objective.search", i)
		}
		if o.Rewind != nil {
			return fmt.Errorf("turns[%d]: client can't be used with objective.rewind", i)
		}
	}
	return nil
}

func validateClientTool(tc *ClientToolConfig, known map[string]bool) error {
	switch {
	case tc.AnsweredBy != "" && tc.AnsweredBy != ClientAnsweredByPersona:
		return fmt.Errorf("answered_by: unknown value %q (want %s)", tc.AnsweredBy, ClientAnsweredByPersona)
	case tc.AnsweredBy != "" && (tc.Returns != nil || tc.Sets != nil):
		return fmt.Errorf("answered_by can't be combined with returns or sets")
	case tc.AnsweredBy == "" && tc.Returns == nil && len(tc.Sets) == 0:
		return fmt.Errorf("needs returns, sets or answered_by")
	}
	if err := checkClientRefs(tc.Returns, known); err != nil {
		return err
	}
	for _, key := range sortedKeys(tc.Sets) {
		if err := checkClientRefs(tc.Sets[key], known); err != nil {
			return err
		}
	}
	return nil
}

// checkClientRefs rejects a "state." path whose first key nothing sets.
func checkClientRefs(v any, known map[string]bool) error {
	switch v := v.(type) {
	case string:
		path, ok := strings.CutPrefix(v, ClientStatePrefix)
		if key, _, _ := strings.Cut(path, "."); ok && !known[key] {
			return fmt.Errorf("%s: no such state (declare it in client.state)", v)
		}
	case map[string]any:
		for _, key := range sortedKeys(v) {
			if err := checkClientRefs(v[key], known); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := checkClientRefs(item, known); err != nil {
				return err
			}
		}
	}
	return nil
}

// clientStateKeys are the top-level state keys the scenario ever sets.
func clientStateKeys(s *Scenario) map[string]bool {
	known := map[string]bool{}
	for key := range s.Client.State {
		known[key] = true
	}
	for _, tc := range s.Client.Tools {
		for key := range tc.Sets {
			known[key] = true
		}
	}
	for i := range s.Turns {
		for key := range s.Turns[i].ClientState {
			known[key] = true
		}
	}
	return known
}

func (c *Config) hasSelfPlayTurn(s *Scenario) bool {
	for i := range s.Turns {
		if s.Turns[i].Persona != "" {
			return true
		}
		if c.SelfPlay == nil {
			continue
		}
		for _, r := range c.SelfPlay.Roles {
			if r.ID == s.Turns[i].Role {
				return true
			}
		}
	}
	return false
}

// toolModes returns each loaded tool's mode, by tool name.
func (c *Config) toolModes() map[string]string {
	modes := map[string]string{}
	for _, t := range c.LoadedTools {
		var doc struct {
			Name     string `yaml:"name"`
			Mode     string `yaml:"mode"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				Name string `yaml:"name"`
				Mode string `yaml:"mode"`
			} `yaml:"spec"`
		}
		if yaml.Unmarshal(t.Data, &doc) != nil {
			continue // a tool that does not parse is reported when it is registered
		}
		switch {
		case doc.Spec.Name != "":
			modes[doc.Spec.Name] = doc.Spec.Mode
		case doc.Metadata.Name != "":
			modes[doc.Metadata.Name] = doc.Spec.Mode
		case doc.Name != "":
			modes[doc.Name] = doc.Mode
		}
	}
	return modes
}
