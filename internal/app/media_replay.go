package app

import (
	"fmt"
	"strings"

	"github.com/panjie/mods/internal/proto"
)

// foldHistoricalToolMedia strips raw media bytes from earlier-turn tool results
// in the model view while preserving the normalized original messages by their
// 0-based non-system history index so Messages() and compaction keep the full
// saved transcript intact. User-attached media from earlier turns is preserved.
func foldHistoricalToolMedia(saved []proto.Message) ([]proto.Message, map[int]proto.Message, int) {
	var view []proto.Message
	var folded map[int]proto.Message
	foldedAttachments := 0
	historyIndex := 0
	for _, msg := range saved {
		if msg.Role == proto.RoleSystem {
			continue
		}
		if msg.Role == proto.RoleTool && len(msg.Attachments()) > 0 {
			if folded == nil {
				folded = map[int]proto.Message{}
			}
			orig := proto.NormalizeMedia(cloneCompletionMessages([]proto.Message{msg}))[0]
			folded[historyIndex] = orig
			foldedAttachments += len(orig.Media)
			msg = foldToolMediaMessage(orig)
		}
		view = append(view, msg)
		historyIndex++
	}
	return view, folded, foldedAttachments
}

func foldToolMediaMessage(msg proto.Message) proto.Message {
	atts := msg.Attachments()
	out := cloneCompletionMessages([]proto.Message{msg})[0]
	out.Media = nil
	out.Images = nil
	if len(atts) == 0 {
		return out
	}
	refs := make([]string, 0, len(atts))
	for _, a := range atts {
		kind := a.Kind
		if kind == "" {
			kind = "media"
		}
		if a.Source != "" {
			refs = append(refs, fmt.Sprintf("%s %q", kind, a.Source))
		} else {
			refs = append(refs, kind)
		}
	}
	note := fmt.Sprintf("[Earlier turn tool media omitted from replay (%s); inspect again via tool if needed]", strings.Join(refs, ", "))
	if out.Content != "" {
		out.Content += "\n"
	}
	out.Content += note
	return out
}

func restoreFoldedToolMedia(messages []proto.Message, folded map[int]proto.Message) []proto.Message {
	if len(folded) == 0 {
		return messages
	}
	historyIndex := 0
	for i := range messages {
		if messages[i].Role == proto.RoleSystem {
			continue
		}
		if orig, ok := folded[historyIndex]; ok {
			messages[i] = cloneCompletionMessages([]proto.Message{orig})[0]
		}
		historyIndex++
	}
	return messages
}
