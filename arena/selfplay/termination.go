package selfplay

import (
	"errors"
	"fmt"
	"strings"
)

// CompletionMarker is the token the self-play LLM emits to signal the conversation is complete.
const CompletionMarker = "[CONVERSATION_COMPLETE]"

// ErrConversationComplete is returned when the self-play LLM signals the conversation is done.
var ErrConversationComplete = errors.New("conversation complete")

// ErrEndedWithoutMessage is the ErrConversationComplete of a persona that had
// nothing more to say: no message was sent, so there was no exchange.
var ErrEndedWithoutMessage = fmt.Errorf("%w: the persona had nothing more to say", ErrConversationComplete)

// CompletionInstruction is appended to the persona system prompt when natural
// termination is enabled. It speaks from the persona's side: after the history
// role swap the agent under test reaches the persona as "user", so wording
// such as "the user's question has been answered" cast the persona as the
// one answering, and it replied in the agent's role.
const CompletionInstruction = `

When you have what you came for — you got the help you wanted or your
goal is met — or continuing would be repetitive, end your message with
the exact marker: [CONVERSATION_COMPLETE]
Only use this marker after the minimum number of turns has been
reached. Do not use it prematurely.`

// DetectAndStripCompletion checks whether content contains the completion marker.
// Returns the cleaned content (marker removed) and whether the marker was detected.
func DetectAndStripCompletion(content string) (string, bool) {
	if !strings.Contains(content, CompletionMarker) {
		return content, false
	}
	cleaned := strings.ReplaceAll(content, CompletionMarker, "")
	cleaned = strings.TrimSpace(cleaned)
	return cleaned, true
}
