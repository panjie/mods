package ui

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func todoArgs() []byte {
	return []byte(`{"todos":[
		{"content":"measure startup time","status":"completed"},
		{"content":"analyze init.el","status":"in_progress"},
		{"content":"apply lazy-loading","status":"pending"}
	]}`)
}

func TestTodoItemsFromArgs(t *testing.T) {
	require.Nil(t, TodoItemsFromArgs(nil))
	require.Nil(t, TodoItemsFromArgs([]byte(`not json`)))
	require.Nil(t, TodoItemsFromArgs([]byte(`{"todos":[]}`)))
	require.Nil(t, TodoItemsFromArgs([]byte(`{}`)))
}

func TestTodoSummary(t *testing.T) {
	require.Equal(t, "3 items · 1 completed, 1 in progress", TodoSummary(todoArgs()))
	require.Equal(t, "2 items · 2 completed", TodoSummary([]byte(`{"todos":[
		{"content":"a","status":"completed"},
		{"content":"b","status":"completed"}
	]}`)))
	require.Empty(t, TodoSummary([]byte(`nope`)))
}

func TestTodoToolSurfaces(t *testing.T) {
	require.Equal(t, "update plan", ToolOperationLabel("todo_write", todoArgs(), 80))
	status := ToolResultStatus("todo_write", todoArgs(), nil, 80)
	require.Contains(t, status, "✓ plan 3 items · 1 completed, 1 in progress")
}

func TestTodoFooterLine(t *testing.T) {
	styles := MakeStyles(true)

	t.Run("empty items render nothing", func(t *testing.T) {
		require.Empty(t, TodoFooterLine(styles, nil, 80))
	})

	t.Run("in-progress plan shows current step", func(t *testing.T) {
		line := TodoFooterLine(styles, TodoItemsFromArgs(todoArgs()), 80)
		stripped := ansi.Strip(line)
		require.Equal(t, "  ▸ Plan 1/3 · analyze init.el", stripped)
	})

	t.Run("no in-progress falls back to first pending", func(t *testing.T) {
		items := []TodoItem{
			{Content: "first", Status: "completed"},
			{Content: "second", Status: "pending"},
			{Content: "third", Status: "pending"},
		}
		stripped := ansi.Strip(TodoFooterLine(styles, items, 80))
		require.Equal(t, "  ○ Plan 1/3 · second", stripped)
	})

	t.Run("all completed reports done", func(t *testing.T) {
		items := []TodoItem{
			{Content: "first", Status: "completed"},
			{Content: "second", Status: "completed"},
			{Content: "third", Status: "completed"},
		}
		stripped := ansi.Strip(TodoFooterLine(styles, items, 80))
		require.Equal(t, "  ✓ Plan 3/3 done", stripped)
	})

	t.Run("long step truncates to width", func(t *testing.T) {
		long := strings.Repeat("very long step ", 10)
		items := []TodoItem{{Content: long, Status: "in_progress"}}
		line := TodoFooterLine(styles, items, 40)
		require.LessOrEqual(t, ansi.StringWidth(ansi.Strip(line)), 40)
	})
}

func TestTodoDockBoundsAndActiveStep(t *testing.T) {
	styles := MakeStyles(true).Interaction
	items := make([]TodoItem, 20)
	for i := range items {
		items[i] = TodoItem{Content: fmt.Sprintf("任务 %d %s", i+1, strings.Repeat("long 中文 ", 12)), Status: "pending"}
	}
	items[15].Status = "in_progress"
	for _, height := range []int{4, 6, 10, 24} {
		panel := RenderTodoDock(styles, 33, height, items)
		require.LessOrEqual(t, lipgloss.Height(panel), height)
		require.LessOrEqual(t, lipgloss.Width(panel), 33)
		if height >= 10 {
			require.Contains(t, ansi.Strip(panel), "16. ▸ 任务 16")
		}
		if height == 10 {
			require.Contains(t, ansi.Strip(panel), "earlier steps")
		}
	}
}

func TestTodoPanelNerdGlyphs(t *testing.T) {
	styles := MakeStyles(true)
	styles.Interaction.NerdGlyphs = true

	items := []TodoItem{
		{Content: "first", Status: "completed"},
		{Content: "second", Status: "in_progress"},
		{Content: "third", Status: "pending"},
	}
	require.Equal(t, "  "+NerdPlay+" Plan 1/3 · second", ansi.Strip(TodoFooterLine(styles, items, 80)))

	items[1].Status = "pending"
	require.Equal(t, "  "+NerdCircle+" Plan 1/3 · second", ansi.Strip(TodoFooterLine(styles, items, 80)))

	items[1].Status = "completed"
	items[2].Status = "completed"
	require.Equal(t, "  "+NerdMark+" Plan 3/3 done", ansi.Strip(TodoFooterLine(styles, items, 80)))

	dockItems := []TodoItem{
		{Content: "done step", Status: "completed"},
		{Content: "active step", Status: "in_progress"},
		{Content: "todo step", Status: "pending"},
	}
	dock := ansi.Strip(RenderTodoDock(styles.Interaction, 60, 10, dockItems))
	require.Contains(t, dock, "1. "+NerdMark+" done step")
	require.Contains(t, dock, "2. "+NerdPlay+" active step")
	require.Contains(t, dock, "3. "+NerdCircle+" todo step")
}
