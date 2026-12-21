package selfplay

import (
	"strings"
	"testing"
)

func TestDetectAndStripCompletion(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantText string
		wantDet  bool
	}{
		{
			name:     "marker at end",
			input:    "Thanks for the help! [CONVERSATION_COMPLETE]",
			wantText: "Thanks for the help!",
			wantDet:  true,
		},
		{
			name:     "marker in middle",
			input:    "All done [CONVERSATION_COMPLETE] goodbye",
			wantText: "All done  goodbye",
			wantDet:  true,
		},
		{
			name:     "no marker",
			input:    "Just a normal message.",
			wantText: "Just a normal message.",
			wantDet:  false,
		},
		{
			name:     "marker with surrounding whitespace",
			input:    "  [CONVERSATION_COMPLETE]  ",
			wantText: "",
			wantDet:  true,
		},
		{
			name:     "empty string",
			input:    "",
			wantText: "",
			wantDet:  false,
		},
		{
			name:     "marker only",
			input:    "[CONVERSATION_COMPLETE]",
			wantText: "",
			wantDet:  true,
		},
		{
			name:     "multiple markers",
			input:    "[CONVERSATION_COMPLETE] text [CONVERSATION_COMPLETE]",
			wantText: "text",
			wantDet:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, detected := DetectAndStripCompletion(tt.input)
			if detected != tt.wantDet {
				t.Errorf("detected = %v, want %v", detected, tt.wantDet)
			}
			if got != tt.wantText {
				t.Errorf("cleaned = %q, want %q", got, tt.wantText)
			}
		})
	}
}

// The persona is the user. After the history role swap the agent under test
// reaches it as "user", so an instruction that speaks of "the user" or of
// answering "the user's question" tells the persona it is the one answering,
// and the persona switched into the agent's role. The instruction speaks from
// the persona's side and still names the marker.
func TestCompletionInstruction_SpeaksFromThePersonasSide(t *testing.T) {
	lower := strings.ToLower(CompletionInstruction)
	for _, agentSide := range []string{"user", "answered"} {
		if strings.Contains(lower, agentSide) {
			t.Errorf("CompletionInstruction mentions %q, which casts the persona as the agent:\n%s",
				agentSide, CompletionInstruction)
		}
	}
	if !strings.Contains(CompletionInstruction, CompletionMarker) {
		t.Errorf("CompletionInstruction must name the marker %q:\n%s", CompletionMarker, CompletionInstruction)
	}
}
