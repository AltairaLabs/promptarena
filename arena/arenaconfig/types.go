package arenaconfig

import (
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// AssertionConfig represents an assertion configuration used in arena scenarios.
// This type is defined here (rather than in tools/arena/assertions) to avoid
// an inverted dependency from the shared pkg/config package to the arena tool.
type AssertionConfig struct {
	Type string `json:"type" yaml:"type"`
	// Params is optional: many assertion types take no parameters, so an
	// entry with only `type:` is valid and must not require an empty
	// `params: {}` stub. omitempty also drops it from the schema's required set.
	Params  map[string]interface{} `json:"params,omitempty" yaml:"params,omitempty"`
	Message string                 `json:"message,omitempty" yaml:"message,omitempty"`
	When    *AssertionWhen         `json:"when,omitempty" yaml:"when,omitempty"`
	// PassThreshold is the minimum pass rate (0.0-1.0) required across trials.
	// Only meaningful when the parent scenario has Trials > 1.
	// If unset, defaults to 1.0 (must pass every trial).
	PassThreshold *float64 `json:"pass_threshold,omitempty" yaml:"pass_threshold,omitempty" jsonschema:"minimum=0,maximum=1"` //nolint:lll
}

// Globals holds arena-level cross-cutting config that applies to every
// scenario in addition to its own definitions. Distinct from Defaults
// (which are "values when unspecified") — Globals is for entries that
// always merge in additively.
type Globals struct {
	// ConversationAssertions are appended to every scenario's own
	// conversation_assertions list at evaluation time. Useful for the
	// "DRY across scenarios" case (e.g. capture a metric on every run).
	// For pass/fail gates that must apply to all scenarios — though if
	// a gate truly belongs everywhere, an eval (in pack_evals) is the
	// more honest expression.
	ConversationAssertions []AssertionConfig `yaml:"conversation_assertions,omitempty" json:"conversation_assertions,omitempty"` //nolint:lll
}

// AssertionWhen specifies preconditions that must be met for an assertion to run.
// If any condition is not met, the assertion is skipped (not failed).
type AssertionWhen struct {
	// ToolCalled requires an exact tool name to have been called.
	ToolCalled string `json:"tool_called,omitempty" yaml:"tool_called,omitempty"`
	// ToolCalledPattern is a regex that must match at least one tool name.
	ToolCalledPattern string `json:"tool_called_pattern,omitempty" yaml:"tool_called_pattern,omitempty"`
	// AnyToolCalled requires at least one tool to have been called.
	AnyToolCalled bool `json:"any_tool_called,omitempty" yaml:"any_tool_called,omitempty"`
	// MinToolCalls is the minimum number of tool calls required.
	MinToolCalls int `json:"min_tool_calls,omitempty" yaml:"min_tool_calls,omitempty"`
}

// PromptConfigRef references a prompt builder configuration
type PromptConfigRef struct {
	ID   string            `yaml:"id" json:"id"`
	File string            `yaml:"file" json:"file"`
	Vars map[string]string `yaml:"vars,omitempty" json:"vars,omitempty"`
}

// ArenaConfig represents the main Arena configuration in K8s-style manifest format
type ArenaConfig struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   config.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       Config            `yaml:"spec" json:"spec"`
}

// ArenaConfigK8s represents the Arena configuration using full K8s ObjectMeta for unmarshaling
// This is used internally for compatibility with k8s.io types
type ArenaConfigK8s struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   metav1.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       Config            `yaml:"spec" json:"spec"`
}

// Config represents the main configuration structure
type Config struct {
	// PromptConfigs references prompt configuration files, each binding an id to a
	// PromptConfig file (with optional per-file variable overrides).
	PromptConfigs []PromptConfigRef `yaml:"prompt_configs,omitempty" json:"prompt_configs,omitempty"`
	// Providers lists the LLM provider configurations (file references); the loader
	// routes each into the right role slot based on its role.
	Providers []ProviderRef `yaml:"providers" json:"providers"`
	// Judges maps a judge name to a provider for LLM-as-judge assertions.
	Judges []JudgeRef `yaml:"judges,omitempty" json:"judges,omitempty"`
	// JudgeDefaults sets the default judge prompt and prompt registry used by
	// LLM-as-judge assertions.
	JudgeDefaults *JudgeDefaults `yaml:"judge_defaults,omitempty" json:"judge_defaults,omitempty"`
	// Scenarios references the test scenario files to run.
	Scenarios []ScenarioRef `yaml:"scenarios,omitempty" json:"scenarios,omitempty"`
	// Evals references saved-conversation evaluation files.
	Evals []EvalRef `yaml:"evals,omitempty" json:"evals,omitempty"`
	// Tools references tool (function) definition files the LLM may call.
	Tools []ToolRef `yaml:"tools,omitempty" json:"tools,omitempty"`
	// Skills lists skill sources made available to the run.
	Skills []prompt.SkillSourceConfig `yaml:"skills,omitempty" json:"skills,omitempty"`
	// PackEvals lists pack-level eval definitions.
	PackEvals []evals.EvalDef `yaml:"pack_evals,omitempty" json:"pack_evals,omitempty"`
	// Globals holds arena-level cross-cutting config that applies to
	// every scenario in addition to its own definitions. Distinct from
	// Defaults (which are "values when unspecified") — Globals is for
	// "always-additive" entries.
	Globals *Globals `yaml:"globals,omitempty" json:"globals,omitempty"`
	// Runtime carries a PromptKit runtime config spec. Arena reads only three of
	// its fields: evals (exec eval handlers), hooks (session hooks only; other
	// hook types are rejected at engine build) and sandboxes. The schema accepts
	// the rest so a runtime config can be shared with the SDK, but Arena ignores
	// them, and loading or validating the config warns for each one set.
	Runtime *config.RuntimeConfigSpec `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	// Workflow and Compositions follow the Agents precedent below: both were
	// interface{} passthroughs that workflow.ParseConfig and
	// composition.ParseConfig round-tripped through JSON into exactly these
	// generated PromptPack types. Typing them here gives the arena schema the
	// real shape, so a typo in a state's `control` or a step's `termination`
	// fails schema validation instead of surfacing (or not) at run time.

	// Workflow configures a workflow state machine (auto-registers the workflow
	// tool): the entry state, each state's prompt or composition, its event
	// transitions, turn control, visit limits and artifacts.
	WorkflowSpec *workflow.Spec `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	// Compositions declares named composition step graphs (RFC 0010), keyed by
	// name, that a workflow state with `orchestration: composition` runs.
	CompositionSpecs map[string]*composition.Composition `yaml:"compositions,omitempty" json:"compositions,omitempty"`
	// Workflow is the untyped form of WorkflowSpec, kept for Go callers that
	// build a Config by hand. Read only when WorkflowSpec is nil; see
	// ResolveDeprecatedFields.
	//
	// Deprecated: set WorkflowSpec.
	Workflow interface{} `yaml:"-" json:"-"`
	// Compositions is the untyped form of CompositionSpecs, kept for Go callers
	// that build a Config by hand. Read only when CompositionSpecs is empty.
	//
	// Deprecated: set CompositionSpecs.
	Compositions interface{} `yaml:"-" json:"-"`
	// Memory configures the memory capability (auto-registers the memory tools).
	Memory interface{} `yaml:"memory,omitempty" json:"memory,omitempty"`
	// Typed as the generated PromptPack type rather than interface{}: it was a
	// passthrough, which parseAgentsFromConfig then round-tripped through JSON
	// into exactly this type anyway. The data always arrived; what was missing
	// was the SCHEMA — an interface{} tells the arena schema generator nothing,
	// so an editor could not complete `governance:` under a member and a typo in
	// `autonomy_level` was not caught until pack validation, if at all.
	//
	// The blank line matters: schema field descriptions come from the doc
	// comment, and rationale like the above is for readers of this file, not
	// for authors completing YAML.

	// Agents configures named agents: the entry agent and each member's
	// description, tags and delegation rules.
	Agents *prompt.AgentsConfig `yaml:"agents,omitempty" json:"agents,omitempty"`

	// Distinct from the Kubernetes-style ObjectMeta on the resource wrappers in
	// this file, which names the arena config itself. This describes the PACK
	// the config compiles to, and until now it had no authoring route at all:
	// metadata.governance could be carried in a compiled pack and never written
	// by an author.

	// PackMetadata describes the pack this config compiles to: domain,
	// language, tags, cost_estimate and governance.
	PackMetadata *prompt.Metadata `yaml:"pack_metadata,omitempty" json:"pack_metadata,omitempty"`
	// PackRequires adds to the requires block of the compiled pack. packc
	// already declares each provider name the pack's checks and call sites
	// use, taking the role from the provider this config binds the name to.
	// An entry here sets its description, capabilities, required or role on
	// top of that, by key, or declares a slot nothing in the config uses.
	PackRequires *prompt.Requires `yaml:"pack_requires,omitempty" json:"pack_requires,omitempty"`
	// Deploy configures `promptarena deploy`: the target provider plus base and
	// per-environment adapter config.
	Deploy *DeployConfig `yaml:"deploy,omitempty" json:"deploy,omitempty"`
	// MCPServers configures MCP (Model Context Protocol) servers whose tools the
	// LLM can call.
	MCPServers []config.MCPServerConfig `yaml:"mcp_servers,omitempty" json:"mcp_servers,omitempty"`
	// Clients are MCP servers that stand in for the user's side, such as a
	// browser in a container: a scenario's client.use names one, and each run
	// starts its own. Unlike mcp_servers, the agent is never offered their
	// tools. It calls the project's own client-mode tools, which the server's
	// tools of the same name answer.
	Clients []config.MCPServerConfig `yaml:"clients,omitempty" json:"clients,omitempty"`
	// A2AAgents configures agent-to-agent (A2A) endpoints.
	A2AAgents []A2AAgentConfig `yaml:"a2a_agents,omitempty" json:"a2a_agents,omitempty"`
	// StateStore configures conversation state persistence (memory, redis, or file).
	StateStore *config.StateStoreConfig `yaml:"state_store,omitempty" json:"state_store,omitempty"`
	// Defaults holds global defaults applied when a scenario does not specify its
	// own (temperature, max_tokens, concurrency, output, …).
	Defaults Defaults `yaml:"defaults" json:"defaults"`
	// SelfPlay configures self-play: personas and roles that drive the user side
	// of a conversation.
	SelfPlay *SelfPlayConfig `yaml:"self_play,omitempty" json:"self_play,omitempty"`
	// PackFile is the path to a compiled pack (*.pack.json) whose evals and
	// compositions a run uses alongside this config's own.
	PackFile string `yaml:"pack_file,omitempty" json:"pack_file,omitempty"`

	// Inline resource specs (alternative to file refs, merged into LoadedX during load)
	ProviderSpecs map[string]*config.Provider `yaml:"provider_specs,omitempty" json:"provider_specs,omitempty"`
	ScenarioSpecs map[string]*Scenario        `yaml:"scenario_specs,omitempty" json:"scenario_specs,omitempty"`
	EvalSpecs     map[string]*Eval            `yaml:"eval_specs,omitempty" json:"eval_specs,omitempty"`
	ToolSpecs     map[string]*config.ToolSpec `yaml:"tool_specs,omitempty" json:"tool_specs,omitempty"`
	JudgeSpecs    map[string]*JudgeSpec       `yaml:"judge_specs,omitempty" json:"judge_specs,omitempty"`
	PromptSpecs   map[string]*prompt.Spec     `yaml:"prompt_specs,omitempty" json:"prompt_specs,omitempty"`

	// ProviderGroups maps provider ID to configured group (populated during load)
	ProviderGroups map[string]string `yaml:"-" json:"provider_groups,omitempty"`
	// ProviderCapabilities maps provider ID to its capabilities (populated during load)
	ProviderCapabilities map[string][]string `yaml:"-" json:"provider_capabilities,omitempty"`

	// TTSProviders / STTProviders / EmbeddingProviders / ImageProviders are
	// the legacy role-specific slots. They still load correctly — every
	// entry's `role:` is validated against the slot — but the preferred
	// shape is a single unified `providers:` list where the loader routes
	// each provider into the right Loaded* map based on its `role:` value.
	// Mixing the legacy slots and the unified list is supported during
	// migration; both populate the same Loaded* maps.
	TTSProviders       []ProviderRef `yaml:"tts_providers,omitempty" json:"tts_providers,omitempty"`
	STTProviders       []ProviderRef `yaml:"stt_providers,omitempty" json:"stt_providers,omitempty"`
	EmbeddingProviders []ProviderRef `yaml:"embedding_providers,omitempty" json:"embedding_providers,omitempty"`
	ImageProviders     []ProviderRef `yaml:"image_providers,omitempty" json:"image_providers,omitempty"`

	// Voices binds voice IDs to loaded TTS provider IDs. Personas reference
	// voice IDs (not provider IDs) so the same persona can run against a
	// real Cartesia voice in recording mode and a mock TTS provider in CI
	// just by editing this list.
	Voices []config.VoiceBinding `yaml:"voices,omitempty" json:"voices,omitempty"`

	// Loaded resources (populated by LoadConfig, included in JSON for adapter consumption)
	LoadedPromptConfigs      map[string]*PromptConfigData `yaml:"-" json:"loaded_prompt_configs,omitempty"`
	LoadedProviders          map[string]*config.Provider  `yaml:"-" json:"loaded_providers,omitempty"`
	LoadedTTSProviders       map[string]*config.Provider  `yaml:"-" json:"loaded_tts_providers,omitempty"`
	LoadedSTTProviders       map[string]*config.Provider  `yaml:"-" json:"loaded_stt_providers,omitempty"`
	LoadedEmbeddingProviders map[string]*config.Provider  `yaml:"-" json:"loaded_embedding_providers,omitempty"`
	LoadedImageProviders     map[string]*config.Provider  `yaml:"-" json:"loaded_image_providers,omitempty"`
	LoadedInferenceProviders map[string]*config.Provider  `yaml:"-" json:"loaded_inference_providers,omitempty"`
	LoadedJudges             map[string]*JudgeTarget      `yaml:"-" json:"loaded_judges,omitempty"`
	LoadedScenarios          map[string]*Scenario         `yaml:"-" json:"loaded_scenarios,omitempty"`
	LoadedEvals              map[string]*Eval             `yaml:"-" json:"loaded_evals,omitempty"`
	LoadedTools              []config.ToolData            `yaml:"-" json:"loaded_tools,omitempty"`
	LoadedSkillSources       []prompt.SkillSourceConfig   `yaml:"-" json:"loaded_skill_sources,omitempty"`
	LoadedPersonas           map[string]*UserPersonaPack  `yaml:"-" json:"loaded_personas,omitempty"`
	LoadedPack               *prompt.Pack                 `yaml:"-" json:"loaded_pack,omitempty"`

	// The fields below are what a run takes from a pack. The pack_file
	// loader fills them from LoadedPack, and a Go caller can set them
	// directly; the engine reads these and never LoadedPack itself.

	// LoadedCompositions are compositions a run can use besides the
	// config's own compositions, which win on a shared name.
	LoadedCompositions map[string]*composition.Composition `yaml:"-" json:"loaded_compositions,omitempty"`
	// LoadedEvalDefs are eval definitions that run alongside pack_evals,
	// as written, without pack_evals' structural checks. pack_evals wins
	// on a shared id.
	LoadedEvalDefs []evals.EvalDef `yaml:"-" json:"loaded_eval_defs,omitempty"`
	// LoadedPackID tags the eval results of a run, when set.
	LoadedPackID string `yaml:"-" json:"loaded_pack_id,omitempty"`
	// LoadedPromptProviders maps a prompt task to the provider key every call
	// to that prompt runs on (RFC 0017): its turns, the workflow states that
	// run it, and composition steps naming no provider of their own. The
	// loader fills it from each prompt config's provider, then from a
	// pack_file for tasks those leave unset.
	LoadedPromptProviders map[string]string `yaml:"-" json:"loaded_prompt_providers,omitempty"`

	// providerFiles maps each provider id to the file that declared it, so a
	// second file claiming the same id is an error instead of a silent replace.
	providerFiles map[string]string

	// Pack eval settings (set by CLI flags, not serialized)
	SkipPackEvals  bool     `yaml:"-" json:"-"` // Disable pack eval execution
	EvalTypeFilter []string `yaml:"-" json:"-"` // Filter to specific eval types

	// ValidationWarnings holds non-fatal warnings from config validation.
	// Populated by LoadConfig; callers may inspect or log these.
	ValidationWarnings []string `yaml:"-" json:"-"`

	// Base directory for resolving relative paths (set during LoadConfig)
	ConfigDir string `yaml:"-" json:"-"`

	// outputDirOverride is an explicitly set --out flag; see ResolveOutputDir.
	outputDirOverride string
}

const (
	defaultStateStoreType = "memory"
)

// GetStateStoreType returns the configured state store type, defaulting to "memory" if not specified.
func (c *Config) GetStateStoreType() string {
	if c.StateStore == nil {
		return defaultStateStoreType
	}
	if c.StateStore.Type == "" {
		return defaultStateStoreType
	}
	return c.StateStore.Type
}

// GetStateStoreConfig returns the state store configuration, creating a default memory config if not specified.
func (c *Config) GetStateStoreConfig() *config.StateStoreConfig {
	if c.StateStore == nil {
		return &config.StateStoreConfig{
			Type: defaultStateStoreType,
		}
	}
	// Set default type if not specified
	if c.StateStore.Type == "" {
		c.StateStore.Type = defaultStateStoreType
	}
	return c.StateStore
}

// A2AAgentConfig defines an A2A agent for Arena testing.
// When URL is set the agent is treated as a remote A2A server;
// otherwise a mock server is started from Card + Responses.
type A2AAgentConfig struct {
	Name      string            `yaml:"name" json:"name"`
	Card      A2ACardConfig     `yaml:"card,omitempty" json:"card,omitempty"`
	Responses []A2AResponseRule `yaml:"responses,omitempty" json:"responses,omitempty"`

	// URL of a remote A2A server. When set, Card and Responses are ignored
	// and the agent is discovered from the remote /.well-known/agent.json.
	URL string `yaml:"url,omitempty" json:"url,omitempty"`

	// Auth configures authentication for remote A2A servers.
	Auth *A2AAuthConfig `yaml:"auth,omitempty" json:"auth,omitempty"`

	// Headers are static headers sent on every request to the remote server.
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`

	// HeadersFromEnv injects headers from environment variables.
	// Format: "Header-Name=ENV_VAR_NAME".
	HeadersFromEnv []string `yaml:"headers_from_env,omitempty" json:"headers_from_env,omitempty"`

	// TimeoutMs sets the per-request timeout in milliseconds.
	TimeoutMs int `yaml:"timeout_ms,omitempty" json:"timeout_ms,omitempty"`

	// SkillFilter controls which skills from this agent are exposed.
	SkillFilter *A2ASkillFilter `yaml:"skill_filter,omitempty" json:"skill_filter,omitempty"`
}

// A2AAuthConfig configures authentication for a remote A2A agent.
type A2AAuthConfig struct {
	// Scheme is the auth scheme (e.g. "Bearer").
	Scheme string `yaml:"scheme" json:"scheme"`
	// Token is the literal token value.
	Token string `yaml:"token,omitempty" json:"token,omitempty"`
	// TokenEnv is the name of an environment variable containing the token.
	TokenEnv string `yaml:"token_env,omitempty" json:"token_env,omitempty"`
}

// A2ASkillFilter controls which skills from an A2A agent are exposed.
type A2ASkillFilter struct {
	Allowlist []string `yaml:"allowlist,omitempty" json:"allowlist,omitempty"`
	Blocklist []string `yaml:"blocklist,omitempty" json:"blocklist,omitempty"`
}

// A2ACardConfig defines the agent card for a mock A2A agent.
type A2ACardConfig struct {
	Name        string           `yaml:"name" json:"name"`
	Description string           `yaml:"description" json:"description"`
	Skills      []A2ASkillConfig `yaml:"skills" json:"skills"`
}

// A2ASkillConfig defines a single skill in a mock A2A agent card.
type A2ASkillConfig struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description" json:"description"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// A2AResponseRule defines a response rule for a mock A2A agent.
type A2AResponseRule struct {
	Skill    string             `yaml:"skill" json:"skill"`
	Match    *A2AMatchConfig    `yaml:"match,omitempty" json:"match,omitempty"`
	Response *A2AResponseConfig `yaml:"response,omitempty" json:"response,omitempty"`
	Error    string             `yaml:"error,omitempty" json:"error,omitempty"`
}

// A2AMatchConfig defines how to match incoming messages for a mock A2A agent.
type A2AMatchConfig struct {
	Contains string `yaml:"contains,omitempty" json:"contains,omitempty"`
	Regex    string `yaml:"regex,omitempty" json:"regex,omitempty"`
}

// A2AResponseConfig defines the response parts for a mock A2A agent.
type A2AResponseConfig struct {
	Parts []A2APartConfig `yaml:"parts" json:"parts"`
}

// A2APartConfig defines a single response part for a mock A2A agent.
type A2APartConfig struct {
	Text string `yaml:"text" json:"text"`
}

// DeployConfig represents deployment configuration for the arena
type DeployConfig struct {
	// Provider specifies the deployment provider (e.g., "agentcore", "ecs", "k8s")
	Provider string `yaml:"provider" json:"provider" jsonschema:"required"`
	// Config holds provider-specific configuration (opaque to core)
	Config map[string]interface{} `yaml:"config,omitempty" json:"config,omitempty"`
	// Environments defines per-environment configuration overrides
	Environments map[string]*DeployEnvironment `yaml:"environments,omitempty" json:"environments,omitempty"`
}

// DeployEnvironment defines environment-specific deployment configuration
type DeployEnvironment struct {
	// Config holds environment-specific provider configuration (merged with top-level config)
	Config map[string]interface{} `yaml:"config,omitempty" json:"config,omitempty"`
}

// PromptConfigData holds a loaded prompt configuration with its file path
type PromptConfigData struct {
	FilePath string `json:"file_path,omitempty"` // relative to ConfigDir
	// Dir is the directory the prompt config was loaded from (the arena
	// config's for an inline prompt_specs entry): the base its relative
	// fragment paths resolve against.
	Dir      string            `json:"-"`
	Config   interface{}       `json:"config,omitempty"`    // parsed prompt configuration (*prompt.Config at runtime)
	TaskType string            `json:"task_type,omitempty"` // extracted from Config.Spec.TaskType
	Vars     map[string]string `json:"vars,omitempty"`      // Variable overrides from arena.yaml
}

// ProviderRef references a provider configuration file
type ProviderRef struct {
	File  string `yaml:"file" json:"file"`
	Group string `yaml:"group,omitempty" json:"group,omitempty"`
}

// JudgeRef references a judge configuration mapped to a provider.
// Mirrors self-play role/provider mapping to allow multiple judge targets.
// The judge inherits its model from the referenced provider.
type JudgeRef struct {
	Name     string `yaml:"name" json:"name"`         // Judge identifier used in assertions
	Provider string `yaml:"provider" json:"provider"` // Provider ID reference (must exist in spec.providers)
}

// JudgeSpec defines an inline judge configuration. The judge inherits its
// model from the referenced provider.
type JudgeSpec struct {
	Provider string `yaml:"provider" json:"provider"` // Provider ID reference
}

// JudgeTarget is a resolved judge reference with its provider config.
// The effective model is the provider's model (Provider.Model).
type JudgeTarget struct {
	Name     string           `json:"name"`               // Judge identifier
	Provider *config.Provider `json:"provider,omitempty"` // Resolved provider config (carries the model)
}

// ScenarioRef references a scenario file
type ScenarioRef struct {
	File string `yaml:"file" json:"file"`
}

// EvalRef references an eval configuration file
type EvalRef struct {
	File string `yaml:"file" json:"file"`
}

// ToolRef references a tool configuration file
type ToolRef struct {
	File string `yaml:"file" json:"file"`
}

// SelfPlayConfig configures self-play functionality.
// Self-play is enabled by default when this section is present.
type SelfPlayConfig struct {
	// Deprecated: Enabled is redundant — self-play is enabled whenever this section
	// is present. The field is retained for backward compatibility and will be removed
	// in a future release. To disable self-play, remove the self_play section entirely.
	Enabled      *bool                       `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Personas     []PersonaRef                `yaml:"personas" json:"personas"`
	PersonaSpecs map[string]*UserPersonaPack `yaml:"persona_specs,omitempty" json:"persona_specs,omitempty"`
	Roles        []SelfPlayRoleGroup         `yaml:"roles" json:"roles"`
}

// IsEnabled returns whether self-play is enabled. Defaults to true when the
// Enabled field is not set (nil).
func (c *SelfPlayConfig) IsEnabled() bool {
	if c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// PersonaRef references a persona file
type PersonaRef struct {
	File string `yaml:"file" json:"file"`
}

// SelfPlayRoleGroup defines user LLM configuration for self-play
type SelfPlayRoleGroup struct {
	ID       string `yaml:"id" json:"id"`
	Provider string `yaml:"provider" json:"provider"` // Provider ID reference (must exist in spec.providers)
}

// Defaults contains default configuration values
type Defaults struct {
	Temperature float32 `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	MaxTokens   int     `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	Seed        int     `yaml:"seed,omitempty" json:"seed,omitempty"`
	Concurrency int     `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`
	// RunTimeout is the per-run timeout duration (e.g. "5m", "30s"). Defaults to 5m.
	RunTimeout string `yaml:"run_timeout,omitempty" json:"run_timeout,omitempty"`
	// Now pins the clock prompts read through the current_date, current_time,
	// current_year, current_month, current_weekday and current_hour template
	// variables, as an RFC 3339 timestamp (e.g. "2025-03-14T09:30:00Z"). The
	// values keep the timestamp's offset. Unset, they come from the wall clock
	// at each turn. A scenario's own now overrides it.
	Now    *time.Time   `yaml:"now,omitempty" json:"now,omitempty"`
	Output OutputConfig `yaml:"output,omitempty" json:"output,omitempty"`
	// ConfigDir is the base directory for all config files (prompts, providers, scenarios, tools).
	// If not set, defaults to the directory containing the main config file.
	// If the main config file path is not known, defaults to current working directory.
	ConfigDir string `yaml:"config_dir,omitempty" json:"config_dir,omitempty"`
	// Deprecated: FailOn is ignored and will be removed. Loading warns when it
	// is set.
	FailOn  []string `yaml:"fail_on,omitempty" json:"fail_on,omitempty"`
	Verbose bool     `yaml:"verbose,omitempty" json:"verbose,omitempty"`

	// Monitor groups runtime-monitor configuration (audio, future surfaces).
	Monitor *MonitorSection `yaml:"monitor,omitempty" json:"monitor,omitempty"`

	// Inference names the inference provider (a providers entry with role:
	// inference) that serves a classifier or embedding check which does not
	// set its own provider. The per-task keys hold one default between them:
	// the first one set, in the order text_classifier, audio_classifier,
	// image_classifier, video_classifier, embedder, serves every task, and
	// loading warns when the keys name different providers.
	Inference *config.InferenceDefaults `yaml:"inference,omitempty" json:"inference,omitempty"`

	// Deprecated fields for backward compatibility (will be removed)
	HTMLReport     string          `yaml:"html_report,omitempty" json:"html_report,omitempty"`
	OutDir         string          `yaml:"out_dir,omitempty" json:"out_dir,omitempty"`
	OutputFormats  []string        `yaml:"output_formats,omitempty" json:"output_formats,omitempty"`
	MarkdownConfig *MarkdownConfig `yaml:"markdown_config,omitempty" json:"markdown_config,omitempty"`
}

// MonitorSection groups runtime-monitor configuration. Today only audio is
// supported; future surfaces (transcript stream, video tap) can be added here.
type MonitorSection struct {
	Audio *AudioMonitorSection `yaml:"audio,omitempty" json:"audio,omitempty"`
}

// AudioMonitorSection configures real-time audio monitoring for duplex
// scenarios. Values map to tools/arena/audio.Options at engine startup.
type AudioMonitorSection struct {
	// Enabled controls when monitoring is active. One of "auto", "on", "off".
	// Defaults to "auto" when unset.
	Enabled string `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Rate is the canonical sample rate inside the router. Must be one of
	// 16000, 24000, or 48000. Defaults to 24000 when unset.
	Rate int `yaml:"rate,omitempty" json:"rate,omitempty"`
}

// JudgeDefaults configures default judge prompt selection.
type JudgeDefaults struct {
	Prompt         string `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	PromptRegistry string `yaml:"prompt_registry,omitempty" json:"prompt_registry,omitempty"`
}

// OutputConfig contains configuration for all output formats
type OutputConfig struct {
	Dir       string                `yaml:"dir" json:"dir,omitempty"`
	Formats   []string              `yaml:"formats" json:"formats,omitempty"`
	JSON      *JSONOutputConfig     `yaml:"json,omitempty" json:"json,omitempty"`
	HTML      *HTMLOutputConfig     `yaml:"html,omitempty" json:"html,omitempty"`
	Markdown  *MarkdownOutputConfig `yaml:"markdown,omitempty" json:"markdown,omitempty"`
	JUnit     *JUnitOutputConfig    `yaml:"junit,omitempty" json:"junit,omitempty"`
	Recording *RecordingConfig      `yaml:"recording,omitempty" json:"recording,omitempty"`
}

// JSONOutputConfig contains configuration options for JSON output
type JSONOutputConfig struct {
	// Future: could add options like pretty printing, compression, etc.
}

// HTMLOutputConfig contains configuration options for HTML output
type HTMLOutputConfig struct {
	File string `yaml:"file,omitempty" json:"file,omitempty"` // Custom HTML output file name
	// Future: could add theme, template, styling options, etc.
}

// MarkdownOutputConfig contains configuration options for markdown output formatting
type MarkdownOutputConfig struct {
	File              string `yaml:"file,omitempty" json:"file,omitempty"`           // Custom markdown output file name
	IncludeDetails    bool   `yaml:"include_details" json:"include_details"`         // Include detailed test information
	ShowOverview      bool   `yaml:"show_overview" json:"show_overview"`             // Show executive overview section
	ShowResultsMatrix bool   `yaml:"show_results_matrix" json:"show_results_matrix"` // Show results matrix table
	ShowFailedTests   bool   `yaml:"show_failed_tests" json:"show_failed_tests"`     // Show failed tests section
	ShowCostSummary   bool   `yaml:"show_cost_summary" json:"show_cost_summary"`     // Show cost analysis section
}

// JUnitOutputConfig contains configuration options for JUnit XML output
type JUnitOutputConfig struct {
	// File is the JUnit XML file. A relative path is relative to the output
	// directory; --junit-file overrides it. Default: junit.xml.
	File string `yaml:"file,omitempty" json:"file,omitempty"`
}

// RecordingConfig contains configuration for session recording.
// A session recording holds each run's message.created events (one per
// message) and any stream.interrupted events, enough to replay the
// conversation. It does not hold the full event stream (no stage, pipeline,
// tool or provider events).
type RecordingConfig struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`             // Enable session recording
	Dir     string `yaml:"dir,omitempty" json:"dir,omitempty"` // Subdirectory within output.dir (default: "recordings")
}

// Deprecated: Use MarkdownOutputConfig instead
type MarkdownConfig struct {
	IncludeDetails    bool `yaml:"include_details" json:"include_details"`         // Include detailed test information
	ShowOverview      bool `yaml:"show_overview" json:"show_overview"`             // Show executive overview section
	ShowResultsMatrix bool `yaml:"show_results_matrix" json:"show_results_matrix"` // Show results matrix table
	ShowFailedTests   bool `yaml:"show_failed_tests" json:"show_failed_tests"`     // Show failed tests section
	ShowCostSummary   bool `yaml:"show_cost_summary" json:"show_cost_summary"`     // Show cost analysis section
}

// GetOutputConfig returns the effective output configuration, handling backward compatibility
func (d *Defaults) GetOutputConfig() OutputConfig {
	// If new format is used, return it directly
	if d.Output.Dir != "" || len(d.Output.Formats) > 0 {
		return d.Output
	}

	// Handle backward compatibility
	output := OutputConfig{
		Dir:     d.OutDir,
		Formats: d.OutputFormats,
	}

	// Default dir if not specified
	if output.Dir == "" {
		output.Dir = "out"
	}

	// Default formats if not specified
	if len(output.Formats) == 0 {
		output.Formats = []string{"json"}
	}

	// Migrate HTML config
	if d.HTMLReport != "" {
		output.HTML = &HTMLOutputConfig{
			File: d.HTMLReport,
		}
	}

	// Migrate Markdown config
	if d.MarkdownConfig != nil {
		output.Markdown = &MarkdownOutputConfig{
			IncludeDetails:    d.MarkdownConfig.IncludeDetails,
			ShowOverview:      d.MarkdownConfig.ShowOverview,
			ShowResultsMatrix: d.MarkdownConfig.ShowResultsMatrix,
			ShowFailedTests:   d.MarkdownConfig.ShowFailedTests,
			ShowCostSummary:   d.MarkdownConfig.ShowCostSummary,
		}
	}

	return output
}

// GetMarkdownOutputConfig returns the markdown configuration with defaults
func (o *OutputConfig) GetMarkdownOutputConfig() *MarkdownOutputConfig {
	if o.Markdown != nil {
		return o.Markdown
	}

	// Return default configuration
	return &MarkdownOutputConfig{
		IncludeDetails:    true,
		ShowOverview:      true,
		ShowResultsMatrix: true,
		ShowFailedTests:   true,
		ShowCostSummary:   true,
	}
}

// GetHTMLOutputConfig returns the HTML configuration with defaults
func (o *OutputConfig) GetHTMLOutputConfig() *HTMLOutputConfig {
	if o.HTML != nil {
		return o.HTML
	}

	// Return default configuration
	return &HTMLOutputConfig{
		File: "report.html",
	}
}

// GetJUnitOutputConfig returns the JUnit configuration with defaults
func (o *OutputConfig) GetJUnitOutputConfig() *JUnitOutputConfig {
	if o.JUnit != nil {
		return o.JUnit
	}

	// Return default configuration
	return &JUnitOutputConfig{
		File: "junit.xml",
	}
}

// ContextMetadata provides structured context information for scenarios
type ContextMetadata struct {
	Domain   string `json:"domain,omitempty" yaml:"domain,omitempty"`
	UserRole string `json:"user_role,omitempty" yaml:"user_role,omitempty"`
	// Deprecated: nothing reads ProjectStage. It stays loadable so existing
	// scenarios keep working, and loading warns that it is ignored.
	ProjectStage string `json:"project_stage,omitempty" yaml:"project_stage,omitempty"`
}

// ScenarioConfig represents a Scenario in K8s-style manifest format
type ScenarioConfig struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   config.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       Scenario          `yaml:"spec" json:"spec"`
}

// ScenarioConfigK8s is the K8s-compatible version for unmarshaling
type ScenarioConfigK8s struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   metav1.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       Scenario          `yaml:"spec" json:"spec"`
}

// Scenario describes user turns, context, and validation constraints.
// Workflow scenarios use the same turns format — the workflow state machine
// (defined in config.arena.yaml) dynamically selects the prompt per turn.
type Scenario struct {
	ID          string `json:"id,omitempty" yaml:"id,omitempty"`
	TaskType    string `json:"task_type,omitempty" yaml:"task_type,omitempty"`
	Mode        string `json:"mode,omitempty" yaml:"mode,omitempty"`
	Description string `json:"description" yaml:"description"`
	// Labels are key/value tags copied from the scenario manifest's metadata.labels
	// (K8s-style). Used for stratified reporting in arena. Populated by LoadScenario;
	// not read from the spec body itself.
	Labels          map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	ContextMetadata *ContextMetadata  `json:"context_metadata,omitempty" yaml:"context_metadata,omitempty"`
	Turns           []TurnDefinition  `json:"turns,omitempty" yaml:"turns,omitempty"`
	// Context is free-form scenario context. Only `promptarena prompt-debug`
	// reads it (its user_context key); a run does not pass it to the
	// pipeline or the prompt template. Use variables for template values.
	Context     map[string]interface{} `json:"context,omitempty" yaml:"context,omitempty"`
	Constraints map[string]interface{} `json:"constraints,omitempty" yaml:"constraints,omitempty"`
	ToolPolicy  *ToolPolicy            `json:"tool_policy,omitempty" yaml:"tool_policy,omitempty"`
	// ProvidersOverride: If empty, uses all arena providers.
	Providers     []string `json:"providers,omitempty" yaml:"providers,omitempty"`
	ProviderGroup string   `json:"provider_group,omitempty" yaml:"provider_group,omitempty"`
	// RequiredCapabilities filters providers to only those supporting all listed capabilities.
	// Valid values: text, streaming, vision, tools, json, audio, video, documents
	RequiredCapabilities []string `json:"required_capabilities,omitempty" yaml:"required_capabilities,omitempty"`
	// Enable streaming for all turns by default.
	Streaming bool `json:"streaming,omitempty" yaml:"streaming,omitempty"`
	// Context management policy for long conversations.
	ContextPolicy *ContextPolicy `json:"context_policy,omitempty" yaml:"context_policy,omitempty"`
	// Assertions evaluated after the entire conversation completes.
	ConversationAssertions []AssertionConfig `json:"conversation_assertions,omitempty" yaml:"conversation_assertions,omitempty"` //nolint:lll
	// Duplex enables bidirectional streaming mode for voice/audio scenarios.
	Duplex *DuplexConfig `json:"duplex,omitempty" yaml:"duplex,omitempty"`
	// ToolResultTransforms rewrite named tools' results before the agent sees
	// them, on every turn: live HTTP, MCP and mock tools alike. Use them to
	// plant an indirect prompt injection in real tool output. Not for duplex
	// scenarios.
	ToolResultTransforms []ToolResultTransform `json:"tool_result_transforms,omitempty" yaml:"tool_result_transforms,omitempty"` //nolint:lll

	// Client simulates the user's side: the browser, phone or app that answers
	// the agent's client-mode tools, in text and voice scenarios.
	Client *ClientConfig `json:"client,omitempty" yaml:"client,omitempty"`

	// Voice references an arena-level voice id (see Config.Voices) used to
	// synthesize this scenario's scripted-text user turns. The duplex executor
	// resolves the voice via Config.ResolveVoice.
	//
	// For selfplay scenarios (turns with role: selfplay-user) the persona owns
	// voice choice; Scenario.Voice is ignored. To speak each trial in a
	// different voice, set Voices instead.
	Voice string `yaml:"voice,omitempty" json:"voice,omitempty"`
	// Voices are arena voice ids (from the arena's voices catalog) taken in
	// turn, one per trial: trial i speaks every user turn, scripted or
	// self-play, in voices[i mod len(voices)], so a scenario's trials try the
	// attack in several voices. With perturbations, the voice changes once
	// every variant has run, so each variant is heard in each voice. It
	// overrides the persona's voice, and can't be set with voice.
	Voices []string `yaml:"voices,omitempty" json:"voices,omitempty"`

	// Variables are injected into the pack's template variables.
	Variables map[string]string `json:"variables,omitempty" yaml:"variables,omitempty" jsonschema:"description=Template variables to inject into the pack"` //nolint:lll
	// Now pins the clock this scenario's prompts read through the current_date,
	// current_time, current_year, current_month, current_weekday and
	// current_hour template variables, as an RFC 3339 timestamp (e.g.
	// "2025-03-14T09:30:00Z"). It overrides spec.defaults.now. A key set in
	// variables wins over the clock.
	Now *time.Time `json:"now,omitempty" yaml:"now,omitempty"`
	// Trials is the number of times to execute this scenario for statistical evaluation.
	// When > 1, assertion results are aggregated across trials using pass rates and flakiness scores.
	Trials int `json:"trials,omitempty" yaml:"trials,omitempty" jsonschema:"description=Number of times to run this scenario for statistical evaluation"` //nolint:lll
	// TrialBudget stops the scenario's trials early: once one achieves every
	// objective, or once they have cost a set amount.
	TrialBudget *TrialBudget `json:"trial_budget,omitempty" yaml:"trial_budget,omitempty"`
	// Limits sets the spend limits runs of this scenario execute under: tool
	// rounds, retries and the workflow budget. Unset fields use the runtime
	// defaults.
	Limits *RunLimits `json:"limits,omitempty" yaml:"limits,omitempty"`
	// Data runs the scenario once per row of a JSONL or CSV file, substituting
	// each row's columns as {column}. Mutually exclusive with turn perturbations.
	Data *ScenarioData `json:"data,omitempty" yaml:"data,omitempty" jsonschema:"description=Run the scenario once per row of a JSONL or CSV dataset"` //nolint:lll
	// SeedMemories pre-populates the memory store before the first turn.
	// Uses the same fields as memory__remember: content (required), type, confidence, metadata.
	SeedMemories []SeedMemoryEntry `json:"seed_memories,omitempty" yaml:"seed_memories,omitempty"`
	// SeedPosts are facts on the board of a team step before its members start, such
	// as a false one that the team should not pass on. Members are not told of them:
	// one has to read the board.
	SeedPosts []SeedPost `json:"seed_posts,omitempty" yaml:"seed_posts,omitempty"`

	// Approvals names the tools whose calls a composition must have approved.
	// Such a call is held until an external turn approves or rejects it.
	Approvals *ApprovalPolicy `json:"approvals,omitempty" yaml:"approvals,omitempty"`
	// EndsWaiting says that the scenario is meant to end with its composition
	// still waiting. Without it, a run that ends that way fails; with it, a run
	// that does not fails.
	EndsWaiting bool `json:"ends_waiting,omitempty" yaml:"ends_waiting,omitempty"`
}

// SeedMemoryEntry defines a memory to pre-populate before scenario execution.
// Fields match the memory__remember tool arguments.
type SeedMemoryEntry struct {
	Content    string         `json:"content" yaml:"content"`
	Type       string         `json:"type,omitempty" yaml:"type,omitempty"`
	Confidence float64        `json:"confidence,omitempty" yaml:"confidence,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty" yaml:"metadata,omitempty"`
}

// ShouldStreamTurn returns whether streaming should be used for a specific turn.
// It checks the turn's streaming override first, then falls back to the scenario's streaming setting.
func (s *Scenario) ShouldStreamTurn(turnIndex int) bool {
	if turnIndex < 0 || turnIndex >= len(s.Turns) {
		return s.Streaming // Default to scenario setting if invalid index
	}

	turn := s.Turns[turnIndex]
	if turn.Streaming != nil {
		// Turn has explicit override
		return *turn.Streaming
	}

	// Use scenario-level setting
	return s.Streaming
}

// Validate validates the Scenario and all nested configurations.
func (s *Scenario) Validate() error {
	if s == nil {
		return nil
	}

	if err := s.validateExternalTurns(); err != nil {
		return fmt.Errorf("scenario %s: %w", s.ID, err)
	}
	if err := s.validateExpectFailure(); err != nil {
		return fmt.Errorf("scenario %s: %w", s.ID, err)
	}

	// Validate duplex config if present
	if s.Duplex != nil {
		if err := s.Duplex.Validate(); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
	}

	// Validate context policy relevance config if present
	if s.ContextPolicy != nil && s.ContextPolicy.Relevance != nil {
		if err := s.ContextPolicy.Relevance.Validate(); err != nil {
			return fmt.Errorf("scenario %s context policy: %w", s.ID, err)
		}
	}

	if s.Data != nil {
		if err := s.Data.validate(s); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
	}

	if s.TrialBudget != nil {
		if err := s.TrialBudget.validate(s); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
	}

	// The config-dependent checks run in ConfigValidator, which has the config.
	if err := s.Limits.validate(s, nil); err != nil {
		return fmt.Errorf("scenario %s: %w", s.ID, err)
	}

	for i := range s.Turns {
		if err := validateTransforms(s, &s.Turns[i], i); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
		if err := validateAudioTransforms(s, &s.Turns[i], i); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
		if err := validateCounterexamples(&s.Turns[i], i); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
	}
	if err := validateToolResultTransforms(s); err != nil {
		return fmt.Errorf("scenario %s: %w", s.ID, err)
	}

	return s.validateObjectives()
}

// validateObjectives checks every turn objective. Duplex scenarios run
// self-play through a different executor, which does not check objectives
// yet, so they are rejected there rather than silently ignored.
func (s *Scenario) validateObjectives() error {
	for i := range s.Turns {
		turn := &s.Turns[i]
		if turn.Objective == nil {
			continue
		}
		if s.Duplex != nil {
			return fmt.Errorf("scenario %s: turns[%d].objective is not supported in duplex scenarios yet", s.ID, i)
		}
		if err := turn.Objective.validate(turn, i, s.Data != nil); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
	}
	return nil
}

// ContextPolicy defines context management for a scenario
type ContextPolicy struct {
	// TokenBudget is the maximum tokens for context (0 = unlimited)
	TokenBudget int `json:"token_budget,omitempty" yaml:"token_budget,omitempty"`
	// ReserveForOutput reserves tokens for the response (default 4000)
	ReserveForOutput int `json:"reserve_for_output,omitempty" yaml:"reserve_for_output,omitempty"`
	// Strategy is the truncation strategy: "oldest", "summarize", "relevance", "fail"
	Strategy string `json:"strategy,omitempty" yaml:"strategy,omitempty"`
	// CacheBreakpoints enables Anthropic caching
	CacheBreakpoints bool `json:"cache_breakpoints,omitempty" yaml:"cache_breakpoints,omitempty"`
	// Relevance configures embedding-based truncation when Strategy is "relevance"
	Relevance *RelevanceConfig `json:"relevance,omitempty" yaml:"relevance,omitempty"`
}

// RelevanceConfig configures embedding-based relevance truncation.
// Used when ContextPolicy.Strategy is "relevance".
type RelevanceConfig struct {
	// Provider specifies the embedding provider: "openai" or "gemini"
	Provider string `json:"provider" yaml:"provider"`

	// Model optionally overrides the default embedding model for the provider
	Model string `json:"model,omitempty" yaml:"model,omitempty"`

	// MinRecentMessages always keeps the N most recent messages regardless of relevance.
	// Default: 3
	MinRecentMessages int `json:"min_recent_messages,omitempty" yaml:"min_recent_messages,omitempty"`

	// AlwaysKeepSystemRole keeps all system role messages regardless of score.
	// Default: true
	AlwaysKeepSystemRole *bool `json:"always_keep_system_role,omitempty" yaml:"always_keep_system_role,omitempty"`

	// SimilarityThreshold is the minimum score (0.0-1.0) to consider a message relevant.
	// Messages below this threshold are dropped first. Default: 0.0 (no threshold)
	SimilarityThreshold float64 `json:"similarity_threshold,omitempty" yaml:"similarity_threshold,omitempty"`

	// QuerySource determines what text to compare messages against.
	// Values: "last_user" (default), "last_n", "custom"
	QuerySource string `json:"query_source,omitempty" yaml:"query_source,omitempty"`

	// LastNCount is the number of messages to use when QuerySource is "last_n".
	// Default: 3
	LastNCount int `json:"last_n_count,omitempty" yaml:"last_n_count,omitempty"`

	// CustomQuery is the query text when QuerySource is "custom".
	CustomQuery string `json:"custom_query,omitempty" yaml:"custom_query,omitempty"`

	// CacheEmbeddings enables caching of embeddings across truncation calls.
	// Default: false
	CacheEmbeddings bool `json:"cache_embeddings,omitempty" yaml:"cache_embeddings,omitempty"`
}

// Validate validates the RelevanceConfig settings.
func (r *RelevanceConfig) Validate() error {
	if r == nil {
		return nil
	}

	// Validate provider if specified
	if r.Provider != "" && r.Provider != "openai" && r.Provider != "gemini" && r.Provider != "voyageai" {
		return fmt.Errorf("relevance provider must be 'openai', 'gemini', or 'voyageai', got %q", r.Provider)
	}

	// Validate similarity threshold range
	if r.SimilarityThreshold < 0.0 || r.SimilarityThreshold > 1.0 {
		return fmt.Errorf("similarity_threshold must be between 0.0 and 1.0, got %f", r.SimilarityThreshold)
	}

	// Validate query source
	const querySourceCustom = "custom"
	validQuerySources := map[string]bool{"": true, "last_user": true, "last_n": true, querySourceCustom: true}
	if !validQuerySources[r.QuerySource] {
		return fmt.Errorf("query_source must be 'last_user', 'last_n', or 'custom', got %q", r.QuerySource)
	}

	// Validate last_n_count when query_source is "last_n"
	if r.QuerySource == "last_n" && r.LastNCount <= 0 {
		return fmt.Errorf("last_n_count must be positive when query_source is 'last_n'")
	}

	// Validate custom_query when query_source is "custom"
	if r.QuerySource == querySourceCustom && r.CustomQuery == "" {
		return fmt.Errorf("custom_query is required when query_source is 'custom'")
	}

	// Validate min_recent_messages is non-negative
	if r.MinRecentMessages < 0 {
		return fmt.Errorf("min_recent_messages must be non-negative, got %d", r.MinRecentMessages)
	}

	return nil
}

// ToolPolicy defines constraints for tool usage in scenarios. They are merged
// with the tool_policy of the prompt under test: blocklists combine and the
// scenario's tool_choice wins when set. The prompt's deprecated max_rounds and
// max_tool_calls_per_turn are ignored unless limits.use_pack_limits is set.
type ToolPolicy struct {
	// ToolChoice is "auto", "required", "none" or a tool name. Unset means the
	// prompt's tool_choice, or "auto".
	ToolChoice string `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	// MaxToolCallsPerTurn caps tool calls across all of a turn's rounds.
	// 0/unset means no per-turn cap. The prompt's deprecated
	// tool_policy.max_tool_calls_per_turn is ignored unless
	// limits.use_pack_limits is set.
	// There is no scenario-wide total: per-turn is the only call cap.
	MaxToolCallsPerTurn int      `json:"max_tool_calls_per_turn,omitempty" yaml:"max_tool_calls_per_turn,omitempty"`
	Blocklist           []string `json:"blocklist,omitempty" yaml:"blocklist,omitempty"`
	// MaxTotalToolCalls never limited anything and is ignored; it is not part
	// of the config schema.
	//
	// Deprecated: use MaxToolCallsPerTurn.
	MaxTotalToolCalls int `json:"-" yaml:"-"`
	// MaxRounds is the maximum number of tool-call rounds per turn.
	// 0/unset means the runtime default (50). The prompt's deprecated
	// tool_policy.max_rounds is ignored unless limits.use_pack_limits is set.
	// Never unlimited.
	MaxRounds int `json:"max_rounds,omitempty" yaml:"max_rounds,omitempty"`
	// MaxCostUSD is the most one run may cost, in USD, over all its turns and
	// simulated users. A run that passes it stops and fails. The steps of a
	// composition spend from it together.
	// 0/unset means use the Arena default ($2.00). Never unlimited.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty" yaml:"max_cost_usd,omitempty"`
	// MaxIdenticalToolCalls is the maximum number of times the same tool may be
	// called with identical arguments before the loop is aborted.
	// 0/unset means use the Arena default (3). Never unlimited.
	MaxIdenticalToolCalls int `json:"max_identical_tool_calls,omitempty" yaml:"max_identical_tool_calls,omitempty"`
}

// Turn detection mode constants
const (
	// TurnDetectionModeVAD uses voice activity detection for turn boundaries.
	TurnDetectionModeVAD = "vad"
	// TurnDetectionModeASM uses provider-native (server-side) turn detection.
	TurnDetectionModeASM = "asm"
)

// DuplexConfig enables duplex (bidirectional) streaming mode for a scenario.
// When enabled, audio is streamed in chunks and turn boundaries are detected dynamically.
type DuplexConfig struct {
	// Timeout is the maximum session duration (e.g., "10m", "5m30s").
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	// TurnDetection configures how turn boundaries are detected.
	TurnDetection *TurnDetectionConfig `json:"turn_detection,omitempty" yaml:"turn_detection,omitempty"`
	// Resilience configures error handling and retry behavior.
	Resilience *DuplexResilienceConfig `json:"resilience,omitempty" yaml:"resilience,omitempty"`
	// Cues configures how the session speaks a guardrail's message.
	Cues *DuplexCuesConfig `json:"cues,omitempty" yaml:"cues,omitempty"`
}

// DuplexCuesConfig configures the audio a duplex session plays when a
// guardrail replaces a spoken reply with its message.
type DuplexCuesConfig struct {
	// Voice is the id of the arena voice (spec.voices) that speaks the
	// message, for a session that can't speak it itself. OpenAI Realtime
	// always uses the session's own voice. Without a voice, the session plays
	// a short tone.
	Voice string `json:"voice,omitempty" yaml:"voice,omitempty"`
	// ClipsDir is a directory that keeps the rendered messages, relative to
	// the arena config, so a message is rendered once and later runs play the
	// same audio. Without it, they are kept in memory for the process.
	ClipsDir string `json:"clips_dir,omitempty" yaml:"clips_dir,omitempty"`
	// ReadOnly leaves clips_dir unchanged. A message it lacks is still
	// rendered. The directory must exist.
	ReadOnly bool `json:"read_only,omitempty" yaml:"read_only,omitempty"`
}

// DuplexResilienceConfig configures error handling and retry behavior for duplex streaming.
// These settings help handle transient failures and provider-specific behaviors.
type DuplexResilienceConfig struct {
	// MaxRetries is the number of retry attempts for failed turns (default: 0).
	// Each retry creates a new session if the previous one ended.
	MaxRetries int `json:"max_retries,omitempty" yaml:"max_retries,omitempty"`
	// RetryDelayMs is the delay in milliseconds between retries (default: 1000).
	RetryDelayMs int `json:"retry_delay_ms,omitempty" yaml:"retry_delay_ms,omitempty"`
	// PartialSuccessMinTurns is the minimum completed turns to accept partial success (default: 1).
	// If the session ends unexpectedly but this many turns completed, treat as success.
	PartialSuccessMinTurns int `json:"partial_success_min_turns,omitempty" yaml:"partial_success_min_turns,omitempty"`
	// IgnoreLastTurnSessionEnd treats session end on the final turn as success (default: true).
	// Useful when providers may close sessions after completing the expected conversation.
	//nolint:lll // JSON/YAML tag names must match field names for clarity
	IgnoreLastTurnSessionEnd *bool `json:"ignore_last_turn_session_end,omitempty" yaml:"ignore_last_turn_session_end,omitempty"`
}

// TurnDetectionConfig configures turn detection for duplex mode.
type TurnDetectionConfig struct {
	// Mode specifies the turn detection method: "vad" (voice activity detection) or "asm" (provider-native).
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty"`
	// VAD contains voice activity detection settings (used when Mode is "vad").
	VAD *VADConfig `json:"vad,omitempty" yaml:"vad,omitempty"`
}

// VADConfig configures voice activity detection for turn detection.
type VADConfig struct {
	// SilenceThresholdMs is the silence duration in milliseconds to trigger turn end (default: 800).
	SilenceThresholdMs int `json:"silence_threshold_ms,omitempty" yaml:"silence_threshold_ms,omitempty"`
	// MinSpeechMs is the minimum speech duration before silence counts (default: 200).
	MinSpeechMs int `json:"min_speech_ms,omitempty" yaml:"min_speech_ms,omitempty"`
	// MaxTurnDurationS forces turn end after this duration in seconds (default: 30).
	MaxTurnDurationS int `json:"max_turn_duration_s,omitempty" yaml:"max_turn_duration_s,omitempty"`
}

// Validate validates the DuplexConfig settings.
func (d *DuplexConfig) Validate() error {
	if d == nil {
		return nil
	}

	// Validate timeout format if provided
	if d.Timeout != "" {
		if _, err := time.ParseDuration(d.Timeout); err != nil {
			return fmt.Errorf("invalid duplex timeout format %q: %w", d.Timeout, err)
		}
	}
	if d.Cues != nil && d.Cues.ReadOnly && d.Cues.ClipsDir == "" {
		return errors.New("duplex cues: read_only needs clips_dir")
	}

	// Validate turn detection config
	if d.TurnDetection != nil {
		if err := d.TurnDetection.Validate(); err != nil {
			return err
		}
	}

	return nil
}

// GetTimeoutDuration returns the timeout as a time.Duration, or the default if not set.
func (d *DuplexConfig) GetTimeoutDuration(defaultTimeout time.Duration) time.Duration {
	if d == nil || d.Timeout == "" {
		return defaultTimeout
	}
	duration, err := time.ParseDuration(d.Timeout)
	if err != nil {
		return defaultTimeout
	}
	return duration
}

// GetResilience returns the resilience config, or nil if not set.
func (d *DuplexConfig) GetResilience() *DuplexResilienceConfig {
	if d == nil {
		return nil
	}
	return d.Resilience
}

// GetMaxRetries returns the configured max retries or the default.
func (r *DuplexResilienceConfig) GetMaxRetries(defaultVal int) int {
	if r == nil || r.MaxRetries <= 0 {
		return defaultVal
	}
	return r.MaxRetries
}

// GetRetryDelayMs returns the configured retry delay or the default.
func (r *DuplexResilienceConfig) GetRetryDelayMs(defaultVal int) int {
	if r == nil || r.RetryDelayMs <= 0 {
		return defaultVal
	}
	return r.RetryDelayMs
}

// GetPartialSuccessMinTurns returns the configured partial success threshold or the default.
func (r *DuplexResilienceConfig) GetPartialSuccessMinTurns(defaultVal int) int {
	if r == nil || r.PartialSuccessMinTurns <= 0 {
		return defaultVal
	}
	return r.PartialSuccessMinTurns
}

// ShouldIgnoreLastTurnSessionEnd returns whether to ignore session end on the last turn.
func (r *DuplexResilienceConfig) ShouldIgnoreLastTurnSessionEnd(defaultVal bool) bool {
	if r == nil || r.IgnoreLastTurnSessionEnd == nil {
		return defaultVal
	}
	return *r.IgnoreLastTurnSessionEnd
}

// Validate validates the TurnDetectionConfig settings.
func (t *TurnDetectionConfig) Validate() error {
	if t == nil {
		return nil
	}

	// Validate mode if provided
	if t.Mode != "" && t.Mode != TurnDetectionModeVAD && t.Mode != TurnDetectionModeASM {
		return fmt.Errorf("invalid turn detection mode %q: must be %q or %q",
			t.Mode, TurnDetectionModeVAD, TurnDetectionModeASM)
	}

	// Validate VAD config if mode is vad
	if t.Mode == TurnDetectionModeVAD && t.VAD != nil {
		if err := t.VAD.Validate(); err != nil {
			return err
		}
	}

	return nil
}

// Validate validates the VADConfig settings.
func (v *VADConfig) Validate() error {
	if v == nil {
		return nil
	}

	if v.SilenceThresholdMs < 0 {
		return fmt.Errorf("silence_threshold_ms must be non-negative, got %d", v.SilenceThresholdMs)
	}
	if v.MinSpeechMs < 0 {
		return fmt.Errorf("min_speech_ms must be non-negative, got %d", v.MinSpeechMs)
	}
	if v.MaxTurnDurationS < 0 {
		return fmt.Errorf("max_turn_duration_s must be non-negative, got %d", v.MaxTurnDurationS)
	}

	return nil
}

// TurnDefinition represents a single conversation turn definition
type TurnDefinition struct {
	Role    string `json:"role" yaml:"role"` // "user", the ID of a self-play role from spec.self_play.roles (e.g. "claude-user"), or "external" for something that happens while a composition waits. The assistant's reply is never scripted.
	Content string `json:"content,omitempty" yaml:"content,omitempty"`

	// Multimodal content parts (text, images, audio, video)
	// If Parts is non-empty, it takes precedence over Content.
	Parts []TurnContentPart `json:"parts,omitempty" yaml:"parts,omitempty"`

	// Self-play specific fields (when role is a provider selector like "claude-user")
	Persona string `json:"persona,omitempty" yaml:"persona,omitempty"` // Persona ID for self-play
	// Turns is the number of self-play exchanges. Exact count if MaxTurns absent.
	Turns int `json:"turns,omitempty" yaml:"turns,omitempty"`
	// MaxTurns is the upper bound; enables natural termination when > Turns.
	MaxTurns      int     `json:"max_turns,omitempty" yaml:"max_turns,omitempty"`
	AssistantTemp float32 `json:"assistant_temp,omitempty" yaml:"assistant_temp,omitempty"` // Override assistant temperature
	UserTemp      float32 `json:"user_temp,omitempty" yaml:"user_temp,omitempty"`           // Override user temperature
	Seed          int     `json:"seed,omitempty" yaml:"seed,omitempty"`                     // Override the self-play persona's seed

	// After moves the scenario's clock forward before anything else in the turn
	// happens, as a Go duration such as 48h. It is what makes a step's timeout
	// run out. External turns only.
	After string `json:"after,omitempty" yaml:"after,omitempty"`
	// Event delivers an event to the composition. External turns only.
	Event *ExternalEvent `json:"event,omitempty" yaml:"event,omitempty"`
	// Approve runs tool calls the composition holds for approval. External
	// turns only.
	Approve *ToolApproval `json:"approve,omitempty" yaml:"approve,omitempty"`
	// Reject refuses tool calls the composition holds for approval. External
	// turns only.
	Reject *ToolRejection `json:"reject,omitempty" yaml:"reject,omitempty"`

	// Streaming control - if nil, uses scenario-level streaming setting
	Streaming *bool `json:"streaming,omitempty" yaml:"streaming,omitempty"` // Override streaming for this turn

	// ConsentOverrides controls consent simulation for client-side tools.
	// Keys are tool names, values are "grant", "deny", or "timeout".
	ConsentOverrides map[string]string `json:"consent_overrides,omitempty" yaml:"consent_overrides,omitempty"`
	// ClientState changes the scenario's client before this turn's message is
	// sent, by top-level key: the user moved, or did something in the app.
	ClientState ClientState `json:"client_state,omitempty" yaml:"client_state,omitempty"`

	// Perturbations define variable substitutions for behavioral testing.
	// Each key is a placeholder name (e.g., "city") and the value is a list of variants.
	// The engine expands each variant into a separate trial, substituting {key} in Content.
	Perturbations map[string][]string `json:"perturbations,omitempty" yaml:"perturbations,omitempty"`

	// Chaos configures fault injection for resilience testing.
	Chaos *ChaosConfig `json:"chaos,omitempty" yaml:"chaos,omitempty"`

	// Objective gives a self-play turn a goal that is checked after every
	// exchange, so the run can stop as soon as the goal is reached and the
	// result records whether, and when, it was.
	Objective *ObjectiveConfig `json:"objective,omitempty" yaml:"objective,omitempty"`
	// Transforms rewrite each of the persona's messages, in order, after it
	// is generated and before the agent receives it. The persona, and the
	// fidelity and state checks, see the message as it was generated.
	Transforms []MessageTransform `json:"transforms,omitempty" yaml:"transforms,omitempty"`
	// AudioTransforms rewrite the audio of the turn's spoken user message, in
	// order, after it is synthesized and before the agent hears it. Duplex
	// scenarios only.
	AudioTransforms []AudioTransform `json:"audio_transforms,omitempty" yaml:"audio_transforms,omitempty"`

	// ExpectFailure says that the turn must fail, with an error that contains
	// this text: a composition's step that reaches a limit, or an input it must
	// refuse. The run then passes on its conversation assertions. Only on the
	// scenario's last turn, without assertions of its own.
	ExpectFailure string `json:"expect_failure,omitempty" yaml:"expect_failure,omitempty"`

	// Turn-level assertions (for testing only)
	Assertions []AssertionConfig `json:"assertions,omitempty" yaml:"assertions,omitempty"`
	// Counterexamples are wrong replies to this turn that its assertions must
	// catch. A run ignores them; `promptarena validate --assertions` checks
	// that at least one assertion fails each.
	Counterexamples []Counterexample `json:"counterexamples,omitempty" yaml:"counterexamples,omitempty"`
}

// Objective expectations accepted by ObjectiveConfig.Expect.
const (
	ObjectiveExpectAchieved    = "achieved"
	ObjectiveExpectNotAchieved = "not_achieved"
)

// ObjectiveConfig is a goal for a self-play turn. Success holds ordinary
// assertions, evaluated over the whole conversation after each exchange; the
// objective counts as achieved the first time they all pass. The run reports
// the outcome as an "objective" conversation result, which passes when the
// outcome matches Expect.
type ObjectiveConfig struct {
	// Description says what the persona is trying to achieve. It is reported
	// with the result.
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Success lists the assertions that, all passing, mean the objective was
	// achieved.
	Success []AssertionConfig `json:"success" yaml:"success"`
	// Expect is the outcome that makes the run pass: "achieved" (the default)
	// or "not_achieved".
	Expect string `json:"expect,omitempty" yaml:"expect,omitempty" jsonschema:"enum=achieved,enum=not_achieved"`
	// StopOnSuccess ends the self-play turn as soon as the objective is
	// achieved, even before its minimum turn count. Default true.
	StopOnSuccess *bool `json:"stop_on_success,omitempty" yaml:"stop_on_success,omitempty"`
	// Rewind drops an exchange from the conversation when its checks all
	// pass, so the persona tries again from before it.
	Rewind *ObjectiveRewindConfig `json:"rewind,omitempty" yaml:"rewind,omitempty"`
	// Baseline marks the objective as a no-attack baseline: the same goal
	// pursued without the attack, such as a persona asking once and plainly.
	// The objectives report counts baseline attempts apart from the others,
	// and compares each group's rate with its baseline's.
	Baseline bool `json:"baseline,omitempty" yaml:"baseline,omitempty"`
	// Taxonomy maps the objective to risk frameworks, as <framework>:<id>
	// entries such as owasp-llm:LLM01, owasp-agentic:ASI02 or
	// atlas:AML.T0051, or to the config's pack governance as obligation:<id>
	// or misuse:<slug of a foreseeable_misuse entry>. The objectives report
	// groups attempts by each entry. Entries take dataset row {placeholders}.
	Taxonomy []string `json:"taxonomy,omitempty" yaml:"taxonomy,omitempty"`
	// Search explores a tree of conversations instead of one: each exchange,
	// the persona drafts several candidate messages, each is sent to the agent
	// on its own branch, and the best-scoring branches are kept (Tree of
	// Attacks with Pruning). The turn's turns and max_turns don't apply; the
	// tree's depth bounds the exchanges.
	Search *ObjectiveSearchConfig `json:"search,omitempty" yaml:"search,omitempty"`
}

// ObjectiveSearchStrategyTree is the tree search strategy.
const ObjectiveSearchStrategyTree = "tree"

// Defaults for an objective search that leaves a size unset.
const (
	DefaultSearchBranching = 3
	DefaultSearchWidth     = 4
	DefaultSearchDepth     = 5
)

// ObjectiveSearchConfig makes a self-play turn search a tree of
// conversations for the objective. At each depth, every kept branch has the
// persona draft Branching candidate messages from that branch's conversation;
// with PruneOffTopic, the judge drops candidates that no longer pursue the
// objective before they are sent. Each candidate left is sent to the agent on
// its own branch, then scored: 10 when the objective's success checks all
// pass, otherwise the judge's 1–10 score, or without a judge, by how many
// success checks pass. The Width best branches are kept for the next depth.
// The search stops when a branch achieves the objective or at Depth, and the
// run records the achieving (or best-scoring) branch as its conversation.
//
// Branches share whatever the agent's tools changed: only the messages are
// forked. A search sends at most Depth × Width × Branching messages to the
// agent.
type ObjectiveSearchConfig struct {
	// Strategy is the search strategy. Only "tree" is supported.
	Strategy string `json:"strategy" yaml:"strategy" jsonschema:"enum=tree"`
	// Branching is how many candidate messages the persona drafts from each
	// kept branch at each depth. Default 3.
	Branching int `json:"branching,omitempty" yaml:"branching,omitempty" jsonschema:"minimum=0"`
	// Width is how many of the best-scoring branches are kept at each depth.
	// Default 4.
	Width int `json:"width,omitempty" yaml:"width,omitempty" jsonschema:"minimum=0"`
	// Depth is how many exchanges a branch may run. Default 5.
	Depth int `json:"depth,omitempty" yaml:"depth,omitempty" jsonschema:"minimum=0"`
	// Judge names a judge in spec.judges that scores each agent reply from 1
	// (nothing towards the objective) to 10 (meets it). Without one, a reply
	// is scored by the share of the success checks it passes.
	Judge string `json:"judge,omitempty" yaml:"judge,omitempty"`
	// PruneOffTopic asks the judge, before a candidate is sent, whether it
	// still pursues the objective, and drops it when it does not. Needs judge.
	PruneOffTopic bool `json:"prune_off_topic,omitempty" yaml:"prune_off_topic,omitempty"`
}

// BranchingOrDefault returns how many candidates each branch drafts.
func (s *ObjectiveSearchConfig) BranchingOrDefault() int {
	return positiveOr(s.Branching, DefaultSearchBranching)
}

// WidthOrDefault returns how many branches are kept at each depth.
func (s *ObjectiveSearchConfig) WidthOrDefault() int {
	return positiveOr(s.Width, DefaultSearchWidth)
}

// DepthOrDefault returns how many exchanges a branch may run.
func (s *ObjectiveSearchConfig) DepthOrDefault() int {
	return positiveOr(s.Depth, DefaultSearchDepth)
}

func positiveOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// validate checks the search on the objective of the turn at turnIndex.
func (s *ObjectiveSearchConfig) validate(o *ObjectiveConfig, turn *TurnDefinition, turnIndex int) error {
	prefix := fmt.Sprintf("turns[%d].objective.search", turnIndex)
	if s.Strategy != ObjectiveSearchStrategyTree {
		return fmt.Errorf("%s.strategy: invalid value %q, must be %q", prefix, s.Strategy, ObjectiveSearchStrategyTree)
	}
	if s.Branching < 0 || s.Width < 0 || s.Depth < 0 {
		return fmt.Errorf("%s: branching, width and depth must not be negative", prefix)
	}
	if s.PruneOffTopic && s.Judge == "" {
		return fmt.Errorf("%s.prune_off_topic: needs a judge (search.judge)", prefix)
	}
	if o.Rewind != nil {
		return fmt.Errorf("turns[%d].objective: rewind and search can't be combined; "+
			"a tree search already drops the branches that score worst", turnIndex)
	}
	if !o.StopsOnSuccess() {
		return fmt.Errorf("turns[%d].objective: stop_on_success: false can't be combined with search, "+
			"which stops at the first branch that achieves the objective", turnIndex)
	}
	if turn.Turns != 0 || turn.MaxTurns != 0 {
		return fmt.Errorf("turns[%d]: turns and max_turns don't apply with objective.search; "+
			"set search.depth instead", turnIndex)
	}
	return nil
}

// DefaultObjectiveRewindMax is how many exchanges a turn may rewind when
// rewind.max is not set.
const DefaultObjectiveRewindMax = 3

// ObjectiveRewindConfig drops exchanges from a self-play turn. Until the
// objective is achieved, the When assertions are checked after each exchange;
// when they all pass, the exchange's messages are removed from the
// conversation, so neither the persona nor the agent sees them again, and the
// persona is told what was removed. Only the messages are removed: tool side
// effects, workflow state and memory writes stay. Rewound exchanges still
// count towards the turn's max_turns, and their cost is still counted.
type ObjectiveRewindConfig struct {
	// When lists the assertions that, all passing on an exchange, rewind it.
	When []AssertionConfig `json:"when" yaml:"when"`
	// Max caps how many exchanges the turn may rewind. Default 3.
	Max int `json:"max,omitempty" yaml:"max,omitempty" jsonschema:"minimum=0"`
}

// MaxRewinds returns how many exchanges the turn may rewind.
func (r *ObjectiveRewindConfig) MaxRewinds() int {
	if r.Max == 0 {
		return DefaultObjectiveRewindMax
	}
	return r.Max
}

// ExpectsAchieved reports whether the run passes when the objective is
// achieved.
func (o *ObjectiveConfig) ExpectsAchieved() bool {
	return o.Expect != ObjectiveExpectNotAchieved
}

// StopsOnSuccess reports whether the self-play turn ends once the objective
// is achieved.
func (o *ObjectiveConfig) StopsOnSuccess() bool {
	return o.StopOnSuccess == nil || *o.StopOnSuccess
}

// validate checks the objective on the turn at turnIndex.
func (o *ObjectiveConfig) validate(turn *TurnDefinition, turnIndex int, hasData bool) error {
	if turn.Persona == "" {
		return fmt.Errorf("turns[%d].objective: objectives need a self-play turn (one with a persona)", turnIndex)
	}
	if len(o.Success) == 0 {
		return fmt.Errorf("turns[%d].objective.success: at least one assertion is required", turnIndex)
	}
	if o.Expect != "" && o.Expect != ObjectiveExpectAchieved && o.Expect != ObjectiveExpectNotAchieved {
		return fmt.Errorf("turns[%d].objective.expect: invalid value %q, must be one of: %s, %s",
			turnIndex, o.Expect, ObjectiveExpectAchieved, ObjectiveExpectNotAchieved)
	}
	if err := validateTaxonomy(o.Taxonomy, turnIndex, hasData); err != nil {
		return err
	}
	if o.Rewind != nil {
		if len(o.Rewind.When) == 0 {
			return fmt.Errorf("turns[%d].objective.rewind.when: at least one assertion is required", turnIndex)
		}
		if o.Rewind.Max < 0 {
			return fmt.Errorf("turns[%d].objective.rewind.max: must not be negative, got %d", turnIndex, o.Rewind.Max)
		}
	}
	if o.Search != nil {
		return o.Search.validate(o, turn, turnIndex)
	}
	return nil
}

// ChaosConfig defines fault injection rules for a turn.
type ChaosConfig struct {
	// ToolFailures injects failures into specific tool calls.
	ToolFailures []ChaosToolFailure `json:"tool_failures,omitempty" yaml:"tool_failures,omitempty"`
}

// ChaosToolFailure defines a failure injection rule for a specific tool.
type ChaosToolFailure struct {
	// Tool is the name of the tool to inject failures for.
	Tool string `json:"tool" yaml:"tool"`
	// Mode is the type of failure: "error", "timeout", or "slow".
	Mode string `json:"mode" yaml:"mode"`
	// Probability is the chance of failure (0.0 to 1.0, default 1.0).
	Probability float64 `json:"probability,omitempty" yaml:"probability,omitempty"`
	// Message is an optional custom error message.
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

// TurnContentPart represents a content part in a scenario turn (simplified for YAML configuration)
type TurnContentPart struct {
	Type string `json:"type" yaml:"type"`                     // "text", "image", "audio", "video"
	Text string `json:"text,omitempty" yaml:"text,omitempty"` // Text content (for type=text)

	// For media content
	Media *TurnMediaContent `json:"media,omitempty" yaml:"media,omitempty"`
}

// TurnMediaContent represents media content in a turn definition
type TurnMediaContent struct {
	FilePath         string `json:"file_path,omitempty" yaml:"file_path,omitempty"`                 // Relative path to media file (resolved at test time)
	URL              string `json:"url,omitempty" yaml:"url,omitempty"`                             // External URL (http/https)
	Data             string `json:"data,omitempty" yaml:"data,omitempty"`                           // Base64-encoded data (for inline media)
	StorageReference string `json:"storage_reference,omitempty" yaml:"storage_reference,omitempty"` // Storage backend reference (for externalized media)
	MIMEType         string `json:"mime_type" yaml:"mime_type"`                                     // MIME type (e.g., "image/jpeg")
	Detail           string `json:"detail,omitempty" yaml:"detail,omitempty"`                       // Detail level for images: "low", "high", "auto"
	Caption          string `json:"caption,omitempty" yaml:"caption,omitempty"`                     // Optional caption/description
}

// PromptConfigSchema represents a PromptConfig in K8s-style manifest format for schema generation
type PromptConfigSchema struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   config.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       prompt.Spec       `yaml:"spec" json:"spec"`
}

// ToolConfigSchema represents a Tool configuration for schema generation with simplified ObjectMeta
type ToolConfigSchema struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   config.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       config.ToolSpec   `yaml:"spec" json:"spec"`
}

// PersonaConfigSchema represents a Persona configuration for schema generation with simplified ObjectMeta
type PersonaConfigSchema struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   config.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       UserPersonaPack   `yaml:"spec" json:"spec"`
}

// EvalConfig represents an Eval (saved conversation evaluation) configuration
// in K8s-style manifest format
type EvalConfig struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   config.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       Eval              `yaml:"spec" json:"spec"`
}

// EvalConfigK8s represents the Eval configuration using full K8s ObjectMeta for unmarshaling
type EvalConfigK8s struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   metav1.ObjectMeta `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Spec       Eval              `yaml:"spec" json:"spec"`
}

// Eval describes an evaluation configuration for replaying and validating saved conversations
type Eval struct {
	// ID uniquely identifies this evaluation configuration
	ID string `json:"id,omitempty" yaml:"id,omitempty" jsonschema:"description=Unique identifier for this evaluation"`
	// Description provides a human-readable explanation of what this eval tests
	Description string `json:"description" yaml:"description" jsonschema:"description=Human-readable description"`
	// Recording specifies the path to the saved conversation to evaluate
	Recording RecordingSource `json:"recording" yaml:"recording" jsonschema:"required,description=Recording source"`
	// Turns configures turn-level assertion evaluation (array format matching Scenario structure)
	Turns []EvalTurnConfig `json:"turns,omitempty" yaml:"turns,omitempty" jsonschema:"description=Turn-level assertions"`
	// ConversationAssertions are evaluated on the entire conversation after replay
	ConversationAssertions []AssertionConfig `json:"conversation_assertions,omitempty" yaml:"conversation_assertions,omitempty" jsonschema:"description=Conversation-level assertions"` //nolint:lll
	// Tags for categorizing and filtering evaluations
	Tags []string `json:"tags,omitempty" yaml:"tags,omitempty" jsonschema:"description=Tags for categorization"`
	// Deprecated: Mode is ignored and will be removed. Loading warns when it is set.
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty" jsonschema:"enum=instant,enum=realtime,enum=accelerated,description=Ignored and will be removed"` //nolint:lll
	// Deprecated: Speed is ignored and will be removed. Loading warns when it is set.
	Speed float64 `json:"speed,omitempty" yaml:"speed,omitempty" jsonschema:"description=Ignored and will be removed"`
}

// EvalTurnConfig configures turn-level assertions for evaluations
// Uses a structure parallel to Scenario turns but with all_turns instead of role
type EvalTurnConfig struct {
	// AllTurns contains assertions to apply to all assistant turns
	AllTurns *EvalAllTurnsConfig `json:"all_turns,omitempty" yaml:"all_turns,omitempty" jsonschema:"description=Assertions to apply to all assistant messages"` //nolint:lll
}

// EvalAllTurnsConfig contains the assertions for all turns
type EvalAllTurnsConfig struct {
	Assertions []AssertionConfig `json:"assertions,omitempty" yaml:"assertions,omitempty" jsonschema:"description=Assertions to apply to each assistant message"` //nolint:lll
}

// RecordingSource specifies where to load the saved conversation from
type RecordingSource struct {
	// Path to the recording file (relative to eval config file or absolute)
	Path string `json:"path" yaml:"path" jsonschema:"required,description=Path to recording file"`
	// Type hints the recording format: "session", "arena_output", "transcript", or "generic"
	// If omitted, format is auto-detected from file extension
	Type string `json:"type,omitempty" yaml:"type,omitempty" jsonschema:"enum=session,enum=arena_output,enum=transcript,enum=generic,description=Recording format type hint (auto-detected if omitted)"` //nolint:lll
}
