package panels

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/statestore"
	"github.com/AltairaLabs/promptarena/v2/arena/tui/theme"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func TestNewConversationPanel(t *testing.T) {
	panel := NewConversationPanel()

	assert.NotNil(t, panel)
	assert.Equal(t, focusConversationTurns, panel.focus)
	assert.Equal(t, 0, panel.selectedTurnIdx)
	assert.NotNil(t, panel.renderedCache)
	assert.Empty(t, panel.renderedCache)
	assert.False(t, panel.tableReady)
	assert.False(t, panel.detailReady)
}

func TestConversationPanel_SetDimensions(t *testing.T) {
	panel := NewConversationPanel()

	panel.SetDimensions(100, 50)

	assert.Equal(t, 100, panel.width)
	assert.Equal(t, 50, panel.height)
}

func TestConversationPanel_SetData_NilResult(t *testing.T) {
	panel := NewConversationPanel()
	panel.tableReady = true
	panel.detailReady = true
	panel.selectedTurnIdx = 5

	panel.SetData("run-123", "scenario", "provider", nil)

	// Should reset everything
	assert.False(t, panel.tableReady)
	assert.False(t, panel.detailReady)
	assert.Equal(t, 0, panel.selectedTurnIdx)
	assert.Empty(t, panel.lastRunID)
	assert.Nil(t, panel.res)
}

func TestConversationPanel_SetData_ValidResult(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi there"},
		},
		Cost: types.CostInfo{
			InputTokens:  10,
			OutputTokens: 20,
			TotalCost:    0.001,
		},
		Duration: time.Second,
	}

	panel.SetData("run-123", "test-scenario", "test-provider", result)

	assert.True(t, panel.tableReady)
	assert.Equal(t, "run-123", panel.lastRunID)
	assert.Equal(t, "test-scenario", panel.scenario)
	assert.Equal(t, "test-provider", panel.provider)
	assert.Equal(t, result, panel.res)
}

func TestConversationPanel_ColumnsExpandOnResize(t *testing.T) {
	panel := NewConversationPanel()

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi there"},
		},
	}

	// SetData before real dimensions arrive (width 0) — this is the real order:
	// the page hydrates the result, then the owner supplies dimensions on the
	// first render. Columns are computed against the default width here.
	panel.SetData("run-123", "s", "p", result)
	narrowContent := panel.table.Columns()[2].Width

	// Wide dimensions arrive via SetDimensions (called every render).
	panel.SetDimensions(200, 50)
	wideContent := panel.table.Columns()[2].Width

	assert.Greater(t, wideContent, narrowContent,
		"Content column must expand to fill a wider pane after resize")
	// And it fills the turns list: everything left after the #/Role columns and
	// the table's own cell padding. Guards against the over-subtraction that
	// collapsed Content to a couple of characters ("C…").
	lw := panel.listWidth()
	want := lw - conversationColNumWidth - conversationColRoleWidth - conversationContentPadding
	assert.Equal(t, want, wideContent, "Content column should fill the turns-list width")
	assert.Greater(t, wideContent, len("Content"),
		"Content column must be wide enough to show its own header, not truncate to 'C…'")
	// Content should dominate the list — it's the flexible column.
	assert.Greater(t, wideContent, conversationColNumWidth+conversationColRoleWidth,
		"Content should be the widest column in the turns list")
}

func TestConversationPanel_Update_NotReady(t *testing.T) {
	panel := NewConversationPanel()

	// Before any data is set the panel ignores input, including the
	// focus-switch key it would otherwise act on.
	panel.Update(tea.KeyMsg{Type: tea.KeyRight})
	assert.Equal(t, focusConversationTurns, panel.focus)
	panel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	assert.Equal(t, 0, panel.SelectedTurnIdx())
}

func TestConversationPanel_Update_KeyNavigation(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	panel.SetData("run-123", "scenario", "provider", result)

	// Test switching from turns to detail
	assert.Equal(t, focusConversationTurns, panel.focus)

	cmd := panel.Update(tea.KeyMsg{Type: tea.KeyRight})
	assert.Equal(t, focusConversationDetail, panel.focus)
	_ = cmd

	// Test switching back
	cmd = panel.Update(tea.KeyMsg{Type: tea.KeyLeft})
	assert.Equal(t, focusConversationTurns, panel.focus)
	_ = cmd
}

func TestConversationPanel_HandleKeyMsg_RightKey(t *testing.T) {
	panel := NewConversationPanel()
	panel.focus = focusConversationTurns
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)

	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")}
	cmd := panel.handleKeyMsg(msg)

	assert.Equal(t, focusConversationDetail, panel.focus)
	_ = cmd // cmd may be nil, that's OK
}

func TestConversationPanel_HandleKeyMsg_LeftKey(t *testing.T) {
	panel := NewConversationPanel()
	panel.focus = focusConversationDetail
	panel.tableReady = true

	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("h")}
	cmd := panel.handleKeyMsg(msg)

	assert.Equal(t, focusConversationTurns, panel.focus)
	_ = cmd // cmd may be nil, that's OK
}

func TestConversationPanel_View_NilResult(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = nil

	view := panel.View()

	assert.Contains(t, view, "No conversation available")
}

func TestConversationPanel_View_EmptyMessages(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)
	panel.res = &statestore.RunResult{
		Messages: []types.Message{},
	}
	panel.ensureTable("test-run")

	view := panel.View()

	// Should show two-panel layout with waiting message
	assert.Contains(t, view, "Waiting for conversation to start")
	assert.Contains(t, view, "🧭 Conversation")
}

func TestConversationPanel_View_WithMessages(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi there"},
		},
		Cost: types.CostInfo{
			InputTokens:  10,
			OutputTokens: 20,
			TotalCost:    0.001,
		},
		Duration: time.Second,
	}

	panel.SetData("run-123", "test-scenario", "test-provider", result)

	view := panel.View()

	assert.NotEmpty(t, view)
	assert.Contains(t, view, "Conversation")
}

func TestConversationPanel_BuildTitle_NoMetadata(t *testing.T) {
	panel := NewConversationPanel()

	title := panel.buildTitle()

	assert.Contains(t, title, "Conversation")
}

func TestConversationPanel_BuildTitle_WithMetadata(t *testing.T) {
	panel := NewConversationPanel()
	panel.scenario = "test-scenario"
	panel.provider = "test-provider"

	title := panel.buildTitle()

	assert.Contains(t, title, "Conversation")
	assert.Contains(t, title, "test-scenario")
	assert.Contains(t, title, "test-provider")
}

func TestConversationPanel_GetBorderColors(t *testing.T) {
	panel := NewConversationPanel()

	// Test with turns focus
	panel.focus = focusConversationTurns
	tableColor, detailColor := panel.getBorderColors()
	assert.NotEmpty(t, tableColor)
	assert.NotEmpty(t, detailColor)

	// Test with detail focus
	panel.focus = focusConversationDetail
	tableColor2, detailColor2 := panel.getBorderColors()
	assert.NotEmpty(t, tableColor2)
	assert.NotEmpty(t, detailColor2)
}

func TestConversationPanel_CalculateViewportWidth(t *testing.T) {
	panel := NewConversationPanel()

	// The detail viewport gets the panel width minus the (responsive) turns
	// list, gap, and padding, floored at the detail minimum.
	for _, width := range []int{200, 50, 87} {
		t.Run(fmt.Sprintf("width-%d", width), func(t *testing.T) {
			panel.width = width
			want := width - panel.listWidth() - conversationPanelGap - conversationDetailWidthPad
			if want < conversationDetailMinWidth {
				want = conversationDetailMinWidth
			}
			assert.Equal(t, want, panel.calculateViewportWidth())
			assert.GreaterOrEqual(t, panel.calculateViewportWidth(), conversationDetailMinWidth)
		})
	}
}

func TestConversationPanel_UpdateTable(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Message 1"},
			{Role: "assistant", Content: "Message 2"},
			{Role: "user", Content: "Message 3"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	panel.SetData("run-123", "scenario", "provider", result)
	panel.updateTable(result)

	// Table should be updated
	assert.True(t, panel.tableReady)
}

func TestConversationPanel_UpdateTable_NotReady(t *testing.T) {
	panel := NewConversationPanel()
	panel.tableReady = false

	result := &statestore.RunResult{
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
	}

	// Without a table there is nothing to fill: no rows appear.
	panel.updateTable(result)
	assert.Empty(t, panel.table.Rows())
}

func TestConversationPanel_UpdateTable_IndexOutOfBounds(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Message 1"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	panel.SetData("run-123", "scenario", "provider", result)
	panel.selectedTurnIdx = 10 // Out of bounds

	panel.updateTable(result)

	// Should be clamped
	assert.Equal(t, 0, panel.selectedTurnIdx)
}

func TestConversationPanel_UpdateDetail(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{
				Role:    "user",
				Content: "Hello",
			},
		},
		Cost: types.CostInfo{
			InputTokens:  10,
			OutputTokens: 20,
			TotalCost:    0.001,
		},
		Duration: time.Second,
	}

	panel.SetData("run-123", "scenario", "provider", result)

	assert.True(t, panel.detailReady)
}

func TestConversationPanel_UpdateDetail_EmptyMessages(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		Messages: []types.Message{},
	}

	panel.updateDetail(result)

	// Should not panic
	assert.False(t, panel.detailReady)
}

func TestConversationPanel_UpdateDetail_IndexClamping(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Message"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	// Test negative index
	panel.selectedTurnIdx = -5
	panel.updateDetail(result)
	assert.Equal(t, 0, panel.selectedTurnIdx)

	// Test out of bounds index
	panel.selectedTurnIdx = 10
	panel.updateDetail(result)
	assert.Equal(t, 0, panel.selectedTurnIdx)
}

func TestConversationPanel_FormatJSON(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantErr  bool
		contains string
	}{
		{
			name:     "valid json",
			input:    `{"key":"value"}`,
			wantErr:  false,
			contains: "key",
		},
		{
			name:     "invalid json",
			input:    `{invalid}`,
			wantErr:  false,
			contains: "{invalid}",
		},
		{
			name:     "empty string",
			input:    "",
			wantErr:  false,
			contains: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := formatJSON(tt.input)
			assert.Contains(t, result, tt.contains)
		})
	}
}

func TestConversationPanel_RenderMarkdown(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	// Test with empty content
	result := panel.renderMarkdown("")
	assert.Empty(t, result)

	// Test with simple content
	result = panel.renderMarkdown("# Hello\n\nThis is a test")
	assert.NotEmpty(t, result)
}

func TestConversationPanel_RenderMarkdown_Caching(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)
	panel.selectedTurnIdx = 0

	// First render
	content := "# Test Content"
	result1 := panel.renderMarkdown(content)

	// Second render with same index and width should use cache
	result2 := panel.renderMarkdown(content)

	// Results should be the same (cached)
	assert.Equal(t, result1, result2)
}

func TestConversationPanel_RenderMarkdown_CacheInvalidation(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)
	panel.selectedTurnIdx = 0

	// First render
	content := "# Test Content"
	_ = panel.renderMarkdown(content)

	// Change width - should invalidate cache
	panel.SetDimensions(150, 50)
	result := panel.renderMarkdown(content)
	assert.NotEmpty(t, result)
}

func TestConversationPanel_AppendToolCallsMarkdown(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		ToolCalls: []types.MessageToolCall{
			{
				Name: "test_tool",
				Args: []byte(`{"arg1":"value1"}`),
			},
		},
	}

	panel.appendToolCallsMarkdown(&md, msg)

	result := md.String()
	assert.Contains(t, result, "Tool Calls")
	assert.Contains(t, result, "test_tool")
}

func TestConversationPanel_AppendToolCallsMarkdown_Empty(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		ToolCalls: []types.MessageToolCall{},
	}

	panel.appendToolCallsMarkdown(&md, msg)

	result := md.String()
	assert.Empty(t, result)
}

func TestConversationPanel_AppendToolResultMarkdown(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	toolResult := types.NewTextToolResult("", "test_tool", `{"result":"success"}`)
	msg := &types.Message{
		ToolResult: &toolResult,
	}

	panel.appendToolResultMarkdown(&md, msg)

	result := md.String()
	assert.Contains(t, result, "Tool Result")
	assert.Contains(t, result, "test_tool")
}

func TestConversationPanel_AppendToolResultMarkdown_WithError(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		ToolResult: &types.MessageToolResult{
			Name:  "test_tool",
			Error: "something went wrong",
		},
	}

	panel.appendToolResultMarkdown(&md, msg)

	result := md.String()
	assert.Contains(t, result, "Error")
	assert.Contains(t, result, "something went wrong")
}

func TestConversationPanel_AppendToolResultMarkdown_Nil(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		ToolResult: nil,
	}

	panel.appendToolResultMarkdown(&md, msg)

	result := md.String()
	assert.Empty(t, result)
}

func TestConversationPanel_AppendContentMarkdown(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		Content: "Hello, world!",
	}

	panel.appendContentMarkdown(&md, msg)

	result := md.String()
	assert.Contains(t, result, "Message")
	assert.Contains(t, result, "Hello, world!")
}

func TestConversationPanel_AppendContentMarkdown_Empty(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		Content: "",
	}

	panel.appendContentMarkdown(&md, msg)

	result := md.String()
	assert.Empty(t, result)
}

func TestConversationPanel_AppendReasoningMarkdown(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		Role:      "assistant",
		Content:   "the answer",
		Reasoning: &types.ReasoningTrace{Text: "the model's chain of thought"},
	}

	panel.appendReasoningMarkdown(&md, msg)

	result := md.String()
	assert.Contains(t, result, "Reasoning")
	assert.Contains(t, result, "the model's chain of thought")
}

func TestConversationPanel_AppendReasoningMarkdown_None(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	panel.appendReasoningMarkdown(&md, &types.Message{Role: "assistant", Content: "x"})

	assert.Empty(t, md.String())
}

func TestConversationPanel_AppendValidationsMarkdown(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		Validations: []types.ValidationResult{
			{ValidatorType: "test_validator", Passed: true},
			{ValidatorType: "test_validator_2", Passed: false},
		},
	}

	panel.appendValidationsMarkdown(&md, msg)

	result := md.String()
	assert.Contains(t, result, "Validations")
	assert.Contains(t, result, "PASS")
	assert.Contains(t, result, "FAIL")
}

func TestConversationPanel_AppendValidationsMarkdown_Empty(t *testing.T) {
	panel := NewConversationPanel()
	var md strings.Builder

	msg := &types.Message{
		Validations: []types.ValidationResult{},
	}

	panel.appendValidationsMarkdown(&md, msg)

	result := md.String()
	assert.Empty(t, result)
}

func TestConversationPanel_RenderDetailHeader(t *testing.T) {
	panel := NewConversationPanel()

	result := &statestore.RunResult{
		Cost: types.CostInfo{
			InputTokens:  100,
			OutputTokens: 200,
			TotalCost:    0.015,
		},
		Duration: 2 * time.Second,
	}

	msg := &types.Message{
		Role: "assistant",
		CostInfo: &types.CostInfo{
			InputTokens:  100,
			OutputTokens: 200,
			TotalCost:    0.015,
		},
		LatencyMs: 2000,
	}

	header := panel.renderDetailHeader(result, 0, msg)

	assert.Contains(t, header, "Turn 1")
	assert.Contains(t, header, "assistant")
	assert.Contains(t, header, "100")
	assert.Contains(t, header, "200")
}

func TestConversationPanel_BuildDetailLines(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		Cost: types.CostInfo{
			InputTokens:  10,
			OutputTokens: 20,
			TotalCost:    0.001,
		},
		Duration: time.Second,
	}

	msg := &types.Message{
		Role:    "user",
		Content: "Test message",
	}

	lines := panel.buildDetailLines(result, msg)

	assert.NotEmpty(t, lines)
	// Should have at least header
	assert.GreaterOrEqual(t, len(lines), 1)
}

func TestConversationPanel_UpdateTablePanel(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: strings.Repeat("long question line\n\n", 80)},
			{Role: "assistant", Content: "Msg 2"},
		},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)
	panel.detail.SetYOffset(3)
	require.Equal(t, 3, panel.detail.YOffset, "the first turn must be long enough to scroll")

	// Down moves the cursor and the selection to the next turn, and the
	// detail pane starts that turn from the top.
	_ = panel.updateTablePanel(tea.KeyMsg{Type: tea.KeyDown})
	assert.Equal(t, 1, panel.selectedTurnIdx)
	assert.Equal(t, 1, panel.table.Cursor())
	assert.Equal(t, 0, panel.detail.YOffset)
}

func TestConversationPanel_AddScrollIndicators_NotScrollable(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	content := "Short content"

	// Create a detail viewport
	panel.detail.Width = 80
	panel.detail.Height = 20
	panel.detail.SetContent(content)
	panel.detailReady = true

	result := panel.addScrollIndicators(content)

	// Should return content unchanged if not scrollable
	assert.Equal(t, content, result)
}

func TestConversationPanel_Constants(t *testing.T) {
	// Verify constants are defined
	assert.Equal(t, 40, conversationListWidth)
	assert.Equal(t, 1, conversationPanelPadding)
	assert.Equal(t, 1, conversationPanelGap)
	assert.Equal(t, 2, conversationPanelHorizontal)
	assert.Equal(t, 60, conversationSnippetMaxLength)
	assert.Equal(t, 6, conversationDetailWidthPad)
	assert.Equal(t, 40, conversationDetailMinWidth)
	assert.Equal(t, 6, conversationTableHeightPad)
	assert.Equal(t, 6, conversationTableMinHeight)
	assert.Equal(t, 6, conversationDetailMinHeight)
	assert.Equal(t, 4, conversationColNumWidth)
	assert.Equal(t, 10, conversationColRoleWidth)
	assert.Equal(t, 6, conversationContentPadding)
}

func TestConversationPanel_EnsureTable_SameRunID(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	// First call
	panel.SetData("run-123", "scenario", "provider", result)
	assert.True(t, panel.tableReady)

	// Second call with same runID should not recreate table
	panel.ensureTable("run-123")
	assert.True(t, panel.tableReady)
	assert.Equal(t, "run-123", panel.lastRunID)
}

func TestConversationPanel_EnsureTable_DifferentRunID(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	// First run
	result1 := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result1)

	// Different runID should recreate table
	panel.ensureTable("run-456")
	assert.True(t, panel.tableReady)
	assert.Equal(t, "run-456", panel.lastRunID)
}

func TestConversationPanel_BuildTableView(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	panel.SetData("run-123", "scenario", "provider", result)

	view := panel.buildTableView()
	assert.NotEmpty(t, view)
}

func TestConversationPanel_BuildDetailView(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}

	panel.SetData("run-123", "scenario", "provider", result)

	view := panel.buildDetailView()
	assert.NotEmpty(t, view)
}

// TestConversationPanel_UpdateFocusedPanel_RoutesKeysByFocus pins that a
// scroll key moves the turn selection while the turns list is focused, and
// scrolls the detail pane (leaving the selection alone) while it is focused.
func TestConversationPanel_UpdateFocusedPanel_RoutesKeysByFocus(t *testing.T) {
	newPanel := func() *ConversationPanel {
		panel := NewConversationPanel()
		panel.SetDimensions(100, 30)
		panel.SetData("run-123", "scenario", "provider", &statestore.RunResult{
			RunID: "run-123",
			Messages: []types.Message{
				{Role: "user", Content: strings.Repeat("a long question line\n\n", 80)},
				{Role: "assistant", Content: "Hi"},
			},
			Duration: time.Second,
		})
		return panel
	}

	t.Run("turns focus moves the selection", func(t *testing.T) {
		panel := newPanel()
		panel.focus = focusConversationTurns
		_ = panel.updateFocusedPanel(tea.KeyMsg{Type: tea.KeyDown})
		assert.Equal(t, 1, panel.selectedTurnIdx)
		assert.Equal(t, 0, panel.detail.YOffset)
	})

	t.Run("detail focus scrolls the detail pane", func(t *testing.T) {
		panel := newPanel()
		panel.focus = focusConversationDetail
		_ = panel.updateFocusedPanel(tea.KeyMsg{Type: tea.KeyDown})
		assert.Equal(t, 0, panel.selectedTurnIdx)
		assert.Equal(t, 1, panel.detail.YOffset)
	})
}

func TestConversationPanel_HasSystemPrompt_NoResult(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = nil

	result := panel.HasSystemPrompt()

	assert.False(t, result)
}

func TestConversationPanel_HasSystemPrompt_EmptyMessages(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = &statestore.RunResult{
		Messages: []types.Message{},
	}

	result := panel.HasSystemPrompt()

	assert.False(t, result)
}

func TestConversationPanel_HasSystemPrompt_WithSystemPrompt(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = &statestore.RunResult{
		Messages: []types.Message{
			{Role: "system", Content: "You are helpful"},
			{Role: "user", Content: "Hello"},
		},
	}

	result := panel.HasSystemPrompt()

	assert.True(t, result)
}

func TestConversationPanel_HasSystemPrompt_NoSystemPrompt(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = &statestore.RunResult{
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi there"},
		},
	}

	result := panel.HasSystemPrompt()

	assert.False(t, result)
}

func TestConversationPanel_PrependSystemPrompt_NoResult(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = nil

	// With no conversation loaded there is nothing to prepend to; the panel
	// must not invent one.
	panel.PrependSystemPrompt(&types.Message{Role: "system", Content: "Test"})
	assert.Equal(t, 0, panel.MessageCount())
	assert.False(t, panel.HasSystemPrompt())
}

func TestConversationPanel_PrependSystemPrompt(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)
	panel.selectedTurnIdx = 0

	systemMsg := &types.Message{Role: "system", Content: "You are a helpful assistant"}
	panel.PrependSystemPrompt(systemMsg)

	// Verify system message is first
	assert.Equal(t, 2, len(panel.res.Messages))
	assert.Equal(t, "system", panel.res.Messages[0].Role)
	assert.Equal(t, "You are a helpful assistant", panel.res.Messages[0].Content)
	// selectedTurnIdx should be incremented since we prepended
	assert.Equal(t, 1, panel.selectedTurnIdx)
}

func TestConversationPanel_PrependSystemPrompt_NegativeIndex(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)
	panel.selectedTurnIdx = -1 // Negative index

	systemMsg := &types.Message{Role: "system", Content: "You are a helpful assistant"}
	panel.PrependSystemPrompt(systemMsg)

	// updateTable clamps selectedTurnIdx to valid range, so it won't stay -1
	// After prepending, messages are [system, user] so valid indices are 0 or 1
	// The clamping in updateTable will set it to 0
	assert.GreaterOrEqual(t, panel.selectedTurnIdx, 0)
}

func TestConversationPanel_AppendMessage_NoResult(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = nil

	// AppendMessage only extends a loaded conversation; it does not start one.
	panel.AppendMessage(&types.Message{Role: "user", Content: "Test"})
	assert.Equal(t, 0, panel.MessageCount())
	assert.Equal(t, "No conversation available.", panel.View())
}

func TestConversationPanel_AppendMessage(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)

	newMsg := &types.Message{Role: "assistant", Content: "Hi there!"}
	panel.AppendMessage(newMsg)

	// Verify message was appended
	assert.Equal(t, 2, len(panel.res.Messages))
	assert.Equal(t, "assistant", panel.res.Messages[1].Role)
	assert.Equal(t, "Hi there!", panel.res.Messages[1].Content)
}

func TestConversationPanel_AppendMessage_AutoAdvance(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "First"},
			{Role: "assistant", Content: "Second"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)
	// Set cursor to last message
	panel.selectedTurnIdx = 1

	newMsg := &types.Message{Role: "user", Content: "Third"}
	panel.AppendMessage(newMsg)

	// Should auto-advance to new message since we were viewing the previous last
	assert.Equal(t, 2, panel.selectedTurnIdx)
}

func TestConversationPanel_UpdateMessageMetadata_InvalidIndex(t *testing.T) {
	panel := NewConversationPanel()
	panel.res = &statestore.RunResult{
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
		},
	}

	// Out-of-range indexes are ignored rather than clamped onto a real
	// message: the only message keeps its (absent) metadata.
	panel.UpdateMessageMetadata(-1, 100, types.CostInfo{TotalCost: 0.001})
	panel.UpdateMessageMetadata(5, 100, types.CostInfo{TotalCost: 0.001})
	assert.Zero(t, panel.res.Messages[0].LatencyMs)
	assert.Nil(t, panel.res.Messages[0].CostInfo)

	// With no conversation loaded the update is dropped too.
	empty := NewConversationPanel()
	empty.UpdateMessageMetadata(0, 100, types.CostInfo{TotalCost: 0.001})
	assert.Equal(t, 0, empty.MessageCount())
}

func TestConversationPanel_UpdateMessageMetadata(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)
	panel.renderedCache = map[int]string{0: "cached content"}

	result := &statestore.RunResult{
		RunID: "run-123",
		Messages: []types.Message{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi there!"},
		},
		Cost:     types.CostInfo{},
		Duration: time.Second,
	}
	panel.SetData("run-123", "scenario", "provider", result)

	costInfo := types.CostInfo{
		InputTokens:  10,
		OutputTokens: 20,
		TotalCost:    0.001,
	}
	panel.UpdateMessageMetadata(0, 150, costInfo)

	// Verify metadata was updated
	assert.Equal(t, int64(150), panel.res.Messages[0].LatencyMs)
	assert.NotNil(t, panel.res.Messages[0].CostInfo)
	assert.Equal(t, 10, panel.res.Messages[0].CostInfo.InputTokens)
	assert.Equal(t, 0.001, panel.res.Messages[0].CostInfo.TotalCost)
}

// TestConversationPanel_SelectLast verifies that SelectLast moves the selection
// to the last message index and updates the detail pane.
func TestConversationPanel_SelectLast(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(100, 50)

	result := &statestore.RunResult{
		RunID: "run-sel",
		Messages: []types.Message{
			{Role: "user", Content: "First"},
			{Role: "assistant", Content: "Second"},
			{Role: "user", Content: "Third"},
		},
	}
	panel.SetData("run-sel", "scenario", "provider", result)

	// After SetData the cursor is at index 0.
	assert.Equal(t, 0, panel.selectedTurnIdx)

	panel.SelectLast()

	assert.Equal(t, 2, panel.selectedTurnIdx)
	// Detail should now show "Turn 3" (last message).
	assert.True(t, panel.detailReady)
	view := panel.View()
	assert.Contains(t, strings.ReplaceAll(view, "\n", " "), "Turn 3")
}

// TestConversationPanel_SelectLast_NoOp verifies SelectLast is safe when the
// panel has no data or the table is not yet initialized.
func TestConversationPanel_SelectLast_NoOp(t *testing.T) {
	// No data at all — should not panic.
	panel := NewConversationPanel()
	panel.SelectLast()
	assert.Equal(t, 0, panel.selectedTurnIdx)

	// Data set but zero messages — should not panic.
	panel2 := NewConversationPanel()
	panel2.SetDimensions(100, 50)
	panel2.res = &statestore.RunResult{Messages: []types.Message{}}
	panel2.SelectLast()
	assert.Equal(t, 0, panel2.selectedTurnIdx)
}

func TestConversationPanel_SetActive(t *testing.T) {
	c := NewConversationPanel()
	c.focus = focusConversationTurns

	// Default (active): the focused sub-pane gets the strong (focused) border.
	tb, db := c.getBorderColors()
	assert.Equal(t, theme.Colors().BorderStrong, tb)
	assert.Equal(t, theme.Colors().BorderDefault, db)

	// Inactive: both sub-panes render with the default border colour, so an
	// external owner (the chat input box) can hold the visible focus.
	c.SetActive(false)
	tb, db = c.getBorderColors()
	assert.Equal(t, theme.Colors().BorderDefault, tb)
	assert.Equal(t, theme.Colors().BorderDefault, db)

	// Re-activating restores the strong border.
	c.SetActive(true)
	tb, _ = c.getBorderColors()
	assert.Equal(t, theme.Colors().BorderStrong, tb)
}

func TestConversationPanel_LiveReasoning(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(120, 40)
	// A live run has the turn's user message in res, so the populated view (which
	// carries the transient reasoning pane) renders.
	panel.SetData("run", "scenario", "provider", &statestore.RunResult{
		Messages: []types.Message{{Role: "user", Content: "hi"}},
	})

	panel.AppendLiveReasoning("thinking ")
	panel.AppendLiveReasoning("hard")
	assert.Equal(t, "thinking hard", panel.LiveReasoning())
	assert.Contains(t, panel.View(), "thinking hard", "live reasoning shown in the view")

	panel.ClearLiveReasoning()
	assert.Empty(t, panel.LiveReasoning())
	assert.NotContains(t, panel.View(), "thinking hard", "cleared reasoning no longer shown")
}

// TestConversationPanel_LiveReasoning_NilRes covers the edge where a
// ReasoningDelta arrives before any RunResult is set: the streaming 💭 must
// still render rather than being swallowed by the "no conversation" placeholder.
func TestConversationPanel_LiveReasoning_NilRes(t *testing.T) {
	panel := NewConversationPanel()
	panel.SetDimensions(120, 40)

	// No SetData call — c.res is nil.
	assert.Equal(t, "No conversation available.", panel.View())

	panel.AppendLiveReasoning("thinking early")
	assert.Contains(t, panel.View(), "thinking early", "streaming reasoning shown before any RunResult")

	panel.ClearLiveReasoning()
	assert.Equal(t, "No conversation available.", panel.View(), "falls back to placeholder once cleared")
}

// A message's tokens count the whole prompt it was sent, with the share that
// went through the provider's prompt cache.
func TestMessageTokens_CountsCachedPrompt(t *testing.T) {
	cached := &types.CostInfo{InputTokens: 2, CachedTokens: 547, OutputTokens: 53,
		Quantities: map[string]float64{"cache_write_token": 116}}
	assert.Equal(t, "Tokens: 665→53 (718 total); 547 cache read, 116 cache write", messageTokens(cached))

	plain := &types.CostInfo{InputTokens: 144, OutputTokens: 34}
	assert.Equal(t, "Tokens: 144→34 (178 total)", messageTokens(plain))
}
