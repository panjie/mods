package app

import (
	"context"
	"fmt"

	"github.com/panjie/mods/internal/mcpclient"
)

// ReviewChoice identifies an explicit server-provided answer. Neither ordinary
// approval nor full control is an answer to an MCP form.
func ReviewChoice(index int) ReviewDecision {
	return ReviewFullControl + 1 + ReviewDecision(index)
}

func (r *toolReviewer) mcpConsent(callID string, redact func(string) string) mcpclient.ConsentFunc {
	return func(ctx context.Context, req mcpclient.ConsentRequest) (int, error) {
		if !r.canReviewInteractively() {
			return -1, nil
		}
		display := func(value string) string {
			if redact != nil {
				value = redact(value)
			}
			return reviewLiteral(redactRemoteURLsForDisplay(value))
		}
		name := req.Server + "_" + req.Tool
		rows := []interactionRow{
			{Label: "Server", Value: display(req.Server)},
			{Label: "Tool", Value: display(req.Tool)},
			{Label: "Request", Value: display(req.Message)},
		}
		if req.Field != "" {
			rows = append(rows, interactionRow{Label: "Field", Value: display(req.Field)})
		}
		if req.Title != "" || req.Description != "" {
			rows = append(rows, interactionRow{Label: "Details", Value: display(req.Title + " " + req.Description)})
		}
		choices := make([]string, len(req.Choices))
		for i, label := range req.Choices {
			choices[i] = display(label)
			if choices[i] != label { // Never submit a value hidden by redaction.
				return -1, nil
			}
		}
		const headline = "MCP server requests your decision"
		if r.externalReview != nil {
			decision, err := r.externalReview(ctx, ReviewRequest{
				ID: callID, Tool: name, Headline: headline, Rows: rows, Choices: choices,
			})
			if err != nil || decision < ReviewChoice(0) || decision >= ReviewChoice(len(choices)) {
				return -1, err
			}
			return int(decision - ReviewChoice(0)), nil
		}
		ch, done := r.snapshotSession()
		if ch == nil {
			return -1, nil
		}
		for i, label := range choices {
			rows = append(rows, interactionRow{Label: fmt.Sprintf("Option %d", i+1), Value: label})
		}
		item := toolReviewItem{
			name: name, consent: ctx, choices: len(choices), resp: make(chan reviewResponse, 1),
			presentation: reviewPresentation{paged: true, tone: interactionToneWarning, headline: headline + " · Select a number, then Enter", rows: rows},
		}
		select {
		case ch <- item:
		case <-done:
			return -1, context.Canceled
		case <-ctx.Done():
			return -1, ctx.Err()
		}
		select {
		case response := <-item.resp:
			return response.choice - 1, ctx.Err()
		case <-done:
			return -1, context.Canceled
		case <-ctx.Done():
			return -1, ctx.Err()
		}
	}
}
