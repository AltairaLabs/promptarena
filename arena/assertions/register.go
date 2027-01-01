package assertions

// Arena's own eval types register themselves with PromptKit's default eval
// registry, so every package that uses assertions can run them.
import (
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/calleroutput"    // the guardrail_reply_held and guardrail_message_spoken evals
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/canary"          // the canary eval
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/clientstate"     // the client_state eval
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionteam" // the composition_team_* and composition_tool_calls evals
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionwait" // the composition_waiting and composition_step_error evals
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/memorystate"     // the memory_contains eval
	_ "github.com/AltairaLabs/promptarena/v2/arena/assertions/refusal"         // the refusal eval
)
