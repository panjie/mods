package ui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type TodoItem struct {
	Content string
	Status  string
}

// RenderTodoDock bounds both dimensions. On short terminals a window of
// steps follows the active item, with counts indicating hidden steps.
func RenderTodoDock(styles InteractionStyles, width, height int, items []TodoItem, offsets ...int) string {
	if len(items) == 0 || height <= styles.Panel.GetVerticalFrameSize()+1 {
		return ""
	}
	innerWidth := InteractionPanelInnerWidth(styles, width)
	completed, _ := todoCounts(items)
	rows := height - styles.Panel.GetVerticalFrameSize() - 1
	var progress InteractionProgress
	if completed > 0 && (len(items) < rows || rows >= 6) {
		progress = InteractionProgress{Current: completed, Total: len(items)}
		rows--
	}
	start, end := 0, len(items)
	if len(items) > rows {
		visible := max(1, rows-2)
		focus := 0
		for i, item := range items {
			if item.Status == "in_progress" {
				focus = i
				break
			}
			if item.Status == "completed" {
				focus = min(i+1, len(items)-1)
			}
		}
		start = max(0, min(focus-visible/2, len(items)-visible))
		if len(offsets) > 0 {
			start = max(0, min(offsets[0], len(items)-visible))
		}
		end = min(len(items), start+visible)
	}
	body := make([]string, 0, rows)
	if start > 0 {
		body = append(body, styles.Subtle.Render(fmt.Sprintf("↑ %d earlier steps", start)))
	}
	for i := start; i < end; i++ {
		item := items[i]
		item.Content = strings.Join(strings.Fields(item.Content), " ")
		body = append(body, ansi.Truncate(todoItemLine(styles, i+1, item), innerWidth, "…"))
	}
	if end < len(items) {
		body = append(body, styles.Subtle.Render(fmt.Sprintf("↓ %d more steps", len(items)-end)))
	}
	if len(body) > rows {
		body = body[:rows]
	}
	return RenderInteractionPanel(styles, width, InteractionPanel{
		Title:    "Plan",
		Meta:     fmt.Sprintf("%d/%d", completed, len(items)),
		Tone:     InteractionToneInfo,
		Progress: progress,
		Body:     body,
	})
}

func TodoItemsFromArgs(data []byte) []TodoItem {
	if len(data) == 0 {
		return nil
	}
	var args struct {
		Todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(data, &args); err != nil {
		return nil
	}
	items := make([]TodoItem, 0, len(args.Todos))
	for _, todo := range args.Todos {
		items = append(items, TodoItem{Content: strings.TrimSpace(todo.Content), Status: todo.Status})
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

func TodoSummary(data []byte) string {
	items := TodoItemsFromArgs(data)
	if len(items) == 0 {
		return ""
	}
	completed, inProgress := todoCounts(items)
	var counts []string
	if completed > 0 {
		counts = append(counts, fmt.Sprintf("%d completed", completed))
	}
	if inProgress > 0 {
		counts = append(counts, fmt.Sprintf("%d in progress", inProgress))
	}
	if len(counts) == 0 {
		return fmt.Sprintf("%d items", len(items))
	}
	return fmt.Sprintf("%d items · %s", len(items), strings.Join(counts, ", "))
}

func todoCounts(items []TodoItem) (completed, inProgress int) {
	for _, item := range items {
		switch item.Status {
		case "completed":
			completed++
		case "in_progress":
			inProgress++
		}
	}
	return completed, inProgress
}

// TodoFooterLine renders the persistent one-line plan progress aligned to the
// unified two-space runtime margin:
//   - "  ▸ Plan 1/3 · current step" while work is in progress
//   - "  ○ Plan 1/3 · next step" when steps are pending
//   - "  ✓ Plan 3/3 done" once every step is completed
func TodoFooterLine(styles Styles, items []TodoItem, width int) string {
	if len(items) == 0 {
		return ""
	}
	i := styles.Interaction
	completed, _ := todoCounts(items)
	progress := fmt.Sprintf("%d/%d", completed, len(items))

	doneGlyph, activeGlyph, pendingGlyph := todoStatusGlyphs(i.NerdGlyphs)
	icon := i.Success.Render(doneGlyph)
	step := ""
	allDone := true
	for idx := range items {
		if items[idx].Status == "in_progress" {
			icon = i.Info.Bold(true).Render(activeGlyph)
			step = OneLinePreview(items[idx].Content)
			allDone = false
			break
		}
	}
	if allDone && completed < len(items) {
		allDone = false
		icon = i.Subtle.Render(pendingGlyph)
		for idx := range items {
			if items[idx].Status == "pending" {
				step = OneLinePreview(items[idx].Content)
				break
			}
		}
	}

	var line string
	if allDone {
		line = "  " + icon + " " + i.Muted.Render("Plan") + " " + i.Subtle.Render(progress+" done")
	} else {
		line = "  " + icon + " " + i.Title.Render("Plan") + " " + i.Muted.Render(progress)
		if step != "" {
			line += i.Subtle.Render(" · ") + i.Body.Render(step)
		}
	}
	if width > 0 {
		line = ansi.Truncate(line, width, "…")
	}
	return line
}

func todoStatusGlyphs(nerd bool) (done, active, pending string) {
	if nerd {
		return NerdMark, NerdPlay, NerdCircle
	}
	return "✓", "▸", "○"
}

func todoItemLine(styles InteractionStyles, index int, item TodoItem) string {
	num := fmt.Sprintf("%d.", index)
	doneGlyph, activeGlyph, pendingGlyph := todoStatusGlyphs(styles.NerdGlyphs)
	switch item.Status {
	case "completed":
		return styles.Subtle.Render(num) + " " + styles.Success.Render(doneGlyph) + " " + styles.Subtle.Render(item.Content)
	case "in_progress":
		return styles.Info.Render(num) + " " + styles.Info.Bold(true).Render(activeGlyph) + " " + styles.Title.Render(item.Content)
	default:
		return styles.Subtle.Render(num) + " " + styles.Subtle.Render(pendingGlyph) + " " + styles.Body.Render(item.Content)
	}
}
