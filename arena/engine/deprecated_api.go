package engine

import "github.com/AltairaLabs/PromptKit/runtime/v2/prompt"

// deprecatedPack is the type of ConversationRequest.CallPack, a field kept
// only for API compatibility with v2.10. Nothing reads it. This file is the
// pack guard's one allowance in this package: it names the type and no more.
type deprecatedPack = prompt.Pack
