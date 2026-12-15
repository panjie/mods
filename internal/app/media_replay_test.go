package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	audioutil "github.com/panjie/mods/internal/audio"
	imageutil "github.com/panjie/mods/internal/image"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/session"
	"github.com/panjie/mods/internal/testutil/mediafixture"
	"github.com/stretchr/testify/require"
)

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	return buf.Bytes()
}

func makeToolImageBatch(t *testing.T, startIndex, count int, pngBytes []byte) (proto.Message, proto.Message) {
	t.Helper()
	callID := fmt.Sprintf("read_%d", startIndex)
	var paths []string
	var lines []string
	media := make([]proto.MediaAttachment, 0, count)
	for i := 0; i < count; i++ {
		src := fmt.Sprintf("photos/img-%02d.png", startIndex+i)
		paths = append(paths, src)
		lines = append(lines, fmt.Sprintf("%q: attached image %d", src, i+1))
		media = append(media, proto.MediaAttachment{
			Kind:     "image",
			Data:     append([]byte(nil), pngBytes...),
			MimeType: "image/png",
			Source:   src,
		})
	}
	args, err := json.Marshal(map[string]any{"paths": paths})
	require.NoError(t, err)
	assistant := proto.Message{
		Role: proto.RoleAssistant,
		ToolCalls: []proto.ToolCall{{
			ID:       callID,
			Function: proto.Function{Name: "fs_read_images", Arguments: args},
		}},
	}
	tool := proto.Message{
		Role:    proto.RoleTool,
		Content: strings.Join(lines, "\n"),
		Media:   media,
		ToolCalls: []proto.ToolCall{{
			ID:       callID,
			Function: proto.Function{Name: "fs_read_images", Arguments: args},
		}},
	}
	return assistant, tool
}

func TestContinueSessionFoldsEarlierToolMediaAndPreservesTranscript(t *testing.T) {
	pngBytes := testPNGBytes(t)
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bodies = append(bodies, body)
		writeContractResponse(w, "chat", false, "", "")
	}))
	defer server.Close()

	workDir := t.TempDir()
	db, err := session.Open(filepath.Join(t.TempDir(), "mods.db"))
	require.NoError(t, err)
	defer db.Close()

	// Build an earlier turn that filled the entire 64-image budget via fs_read_images.
	history := []proto.Message{{Role: proto.RoleUser, Content: "Find flower photos."}}
	for batch := 0; batch < imageutil.MaxImageCount/4; batch++ {
		assistant, tool := makeToolImageBatch(t, batch*4, 4, pngBytes)
		history = append(history, assistant, tool)
	}
	history = append(history, proto.Message{Role: proto.RoleAssistant, Content: "Checked 64 images."})

	sessionID := session.NewID()
	require.NoError(t, db.SaveSession(sessionID, "flower search", "openai", "fixture", history, nil))

	cfg := defaultConfig()
	cfg.WorkingDir = workDir
	cfg.SkillsDirs = []string{filepath.Join(workDir, "skills")}
	cfg.NoInstructions = true
	cfg.BuiltinTools.Filesystem = FilesystemAlways
	cfg.API, cfg.Model = "openai", "fixture"
	cfg.APIs = []API{{Name: "openai", APIKey: "test", BaseURL: server.URL, Models: map[string]Model{"fixture": {Endpoint: "chat-completions"}}}}
	cfg.SessionReadFromID = sessionID
	cfg.Media = []proto.MediaAttachment{{
		Kind:     "image",
		Data:     pngBytes,
		MimeType: "image/png",
		Source:   "clipboard.png",
	}}

	m, err := New(context.Background(), &cfg, db)
	require.NoError(t, err)
	defer m.quit()

	// Continuing with a 65th image (clipboard/user attachment) must succeed because
	// the 64 earlier tool-result images are folded into path references on replay.
	req, err := m.buildRequestSession("This doesn't look like a flower.")
	require.NoError(t, err)
	defer req.runner.close()
	require.Equal(t, "contract-done", drainContractStream(t, req.stream))
	m.messages = req.stream.Messages()

	// Provider request should contain only the 1 new user image, plus text references
	// to earlier tool images rather than re-uploading all 64 historical tool images.
	require.Len(t, bodies, 1)
	encoded, err := json.Marshal(bodies[0])
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(encoded), `"type":"image_url"`))
	require.Contains(t, string(encoded), "Earlier turn tool media omitted from replay")
	require.Contains(t, string(encoded), `image \"photos/img-00.png\"`)
	require.Contains(t, string(encoded), `image \"photos/img-63.png\"`)

	// Current turn tool registry budget must not count the 64 folded tool images.
	newImgPath := filepath.Join(workDir, "fresh.png")
	require.NoError(t, os.WriteFile(newImgPath, pngBytes, 0o600))
	readArgs, _ := json.Marshal(map[string]any{"paths": []string{newImgPath}})
	res, err := m.toolResultCaller(req.cleanup, &cfg)(proto.ToolCallRequest{
		ID: "read_fresh", Index: 1, Total: 1, Name: "fs_read_images", Arguments: readArgs,
	})
	require.NoError(t, err, res.Text)
	require.Len(t, res.Media, 1)

	// Saved transcript restored by Messages() must preserve all 64 original tool images
	// and original tool content without leaking omitted-media notes into mods.db.
	savedTurn := conversationalMessages(m.Messages())
	require.Len(t, savedTurn, len(history)+2)
	require.Equal(t, history, savedTurn[:len(history)])
	require.Len(t, savedTurn[len(history)].Media, 1)
	require.Equal(t, "clipboard.png", savedTurn[len(history)].Media[0].Source)

	// Persisting and continuing a second time must not lose images or duplicate notes.
	require.NoError(t, db.SaveSession(sessionID, "flower search", "openai", "fixture", m.Messages(), nil))
	cfg2 := cfg.Clone()
	cfg2.Media = nil
	m2, err := New(context.Background(), &cfg2, db)
	require.NoError(t, err)
	defer m2.quit()
	require.NoError(t, m2.setupStreamContext("Second follow-up"))

	foldedToolCount := 0
	for _, msg := range m2.messages {
		if msg.Role == proto.RoleTool {
			require.Empty(t, msg.Attachments())
			require.Equal(t, 1, strings.Count(msg.Content, "Earlier turn tool media omitted from replay"))
			foldedToolCount++
		}
	}
	require.Equal(t, imageutil.MaxImageCount/4, foldedToolCount)

	// Earlier user-attached media (clipboard.png from turn 2) must still be preserved in the model view.
	userImageCount := 0
	for _, msg := range m2.messages {
		if msg.Role == proto.RoleUser {
			for _, a := range msg.Attachments() {
				if a.Source == "clipboard.png" {
					userImageCount++
				}
			}
		}
	}
	require.Equal(t, 1, userImageCount)

	restored2 := conversationalMessages(m2.Messages())
	require.Equal(t, history, restored2[:len(history)])
}

func TestRetryKeepsEarlierToolMediaFoldedAndCurrentTurnToolMediaLive(t *testing.T) {
	pngBytes := testPNGBytes(t)
	db, err := session.Open(filepath.Join(t.TempDir(), "mods.db"))
	require.NoError(t, err)
	defer db.Close()

	assistantEarlier, toolEarlier := makeToolImageBatch(t, 0, 1, pngBytes)
	history := []proto.Message{
		{Role: proto.RoleUser, Content: "Earlier turn."},
		assistantEarlier,
		toolEarlier,
		{Role: proto.RoleAssistant, Content: "Earlier answer."},
	}
	sessionID := session.NewID()
	require.NoError(t, db.SaveSession(sessionID, "retry", "openai", "fixture", history, nil))

	cfg := defaultConfig()
	cfg.WorkingDir = t.TempDir()
	cfg.SkillsDirs = []string{filepath.Join(cfg.WorkingDir, "skills")}
	cfg.NoInstructions = true
	cfg.SessionReadFromID = sessionID

	m, err := New(context.Background(), &cfg, db)
	require.NoError(t, err)
	defer m.quit()

	require.NoError(t, m.setupStreamContext("Inspect current turn image."))

	// Append a completed tool batch produced in the current turn before retrying.
	assistantCurr, toolCurr := makeToolImageBatch(t, 99, 1, pngBytes)
	m.messages = append(m.messages, assistantCurr, toolCurr)
	m.saveCompletionCheckpoint(m.messages)

	m.retries = 1
	require.NoError(t, m.setupCompletionContext("Inspect current turn image."))

	var toolsInView []proto.Message
	for _, msg := range m.messages {
		if msg.Role == proto.RoleTool {
			toolsInView = append(toolsInView, msg)
		}
	}
	require.Len(t, toolsInView, 2)
	require.Empty(t, toolsInView[0].Attachments(), "earlier-turn tool media stays folded across retry")
	require.Contains(t, toolsInView[0].Content, "Earlier turn tool media omitted from replay")
	require.Len(t, toolsInView[1].Attachments(), 1, "current-turn tool media stays live across retry")
	require.Equal(t, "photos/img-99.png", toolsInView[1].Attachments()[0].Source)

	// Full transcript restores the earlier-turn tool image and retains the current-turn one.
	var toolsInTranscript []proto.Message
	for _, msg := range m.Messages() {
		if msg.Role == proto.RoleTool {
			toolsInTranscript = append(toolsInTranscript, msg)
		}
	}
	require.Len(t, toolsInTranscript, 2)
	require.Equal(t, toolEarlier, toolsInTranscript[0])
	require.Equal(t, toolCurr, toolsInTranscript[1])
}

func TestCompactionWithFoldedToolMediaPreservesDigestAndRetainedFold(t *testing.T) {
	pngBytes := testPNGBytes(t)
	requests := make(chan map[string]any, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- body
		writeContractResponse(w, "chat", false, "", "")
	}))
	defer server.Close()

	db, err := session.Open(filepath.Join(t.TempDir(), "mods.db"))
	require.NoError(t, err)
	defer db.Close()

	// Turn 1 (will be compacted): contains a legacy tool image.
	a1, t1 := makeToolImageBatch(t, 0, 1, pngBytes)
	t1.Images = []proto.Image{{Data: t1.Media[0].Data, MimeType: t1.Media[0].MimeType, Source: t1.Media[0].Source}}
	t1.Media = nil

	// Turn 2 (retained by keepTurns=2): contains 64 tool images.
	history := []proto.Message{
		{Role: proto.RoleUser, Content: "Turn 1 inspect."},
		a1,
		t1,
		{Role: proto.RoleAssistant, Content: "Turn 1 done."},
		{Role: proto.RoleUser, Content: "Turn 2 scan 64 images."},
	}
	for batch := 0; batch < imageutil.MaxImageCount/4; batch++ {
		a2, t2 := makeToolImageBatch(t, 10+batch*4, 4, pngBytes)
		history = append(history, a2, t2)
	}
	history = append(history, proto.Message{Role: proto.RoleAssistant, Content: "Turn 2 done."})

	sessionID := session.NewID()
	cached := session.NewContextSummary(history[:4], "Turn 1 inspected photos/img-00.png.")
	require.NoError(t, db.SaveSession(sessionID, "compact-media", "openai", "fixture", history, nil, cached))

	cfg := defaultConfig()
	cfg.WorkingDir = t.TempDir()
	cfg.SkillsDirs = []string{filepath.Join(cfg.WorkingDir, "skills")}
	cfg.NoInstructions = true
	cfg.Compact = true
	cfg.API, cfg.Model = "openai", "fixture"
	cfg.APIs = []API{{Name: "openai", APIKey: "test", BaseURL: server.URL, Models: map[string]Model{"fixture": {Endpoint: "chat-completions"}}}}
	cfg.SessionReadFromID = sessionID
	cfg.Media = []proto.MediaAttachment{{
		Kind:     "image",
		Data:     pngBytes,
		MimeType: "image/png",
		Source:   "turn3-clipboard.png",
	}}

	m, err := New(context.Background(), &cfg, db)
	require.NoError(t, err)
	defer m.quit()

	req, err := m.buildRequestSession("Turn 3 follow-up with clipboard image.")
	require.NoError(t, err)
	defer req.runner.close()
	require.Equal(t, "contract-done", drainContractStream(t, req.stream))
	m.messages = req.stream.Messages()

	// Cached summary must be reused without invoking a summarization request,
	// meaning only 1 provider request (the main turn) was sent.
	require.Len(t, requests, 1)
	body := <-requests
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	require.Contains(t, string(encoded), "Turn 1 inspected photos/img-00.png.")
	require.Equal(t, 1, strings.Count(string(encoded), `"type":"image_url"`))

	// Compacted prefix stores the original unmutated Turn 1 tool image.
	require.Len(t, m.compactedPrefix, 4)
	require.Len(t, m.compactedPrefix[2].Media, 1)
	require.NotContains(t, m.compactedPrefix[2].Content, "Earlier turn tool media omitted")

	// Restored full transcript matches normalized original history + turn 3, and
	// ContextSummary still matches it.
	full := conversationalMessages(m.Messages())
	normalizedHistory := proto.NormalizeMedia(history)
	require.Equal(t, normalizedHistory, full[:len(normalizedHistory)])
	require.True(t, m.ContextSummary().Matches(m.Messages()))

	// Also verify uncached summarization uses original tool content and media_references_only.
	uncachedID := session.NewID()
	require.NoError(t, db.SaveSession(uncachedID, "compact-uncached", "openai", "fixture", history, nil))
	cfgUncached := cfg.Clone()
	cfgUncached.SessionReadFromID = uncachedID
	mUncached, err := New(context.Background(), &cfgUncached, db)
	require.NoError(t, err)
	defer mUncached.quit()
	reqUncached, err := mUncached.buildRequestSession("Turn 3 uncached compaction.")
	require.NoError(t, err)
	defer reqUncached.runner.close()
	require.Equal(t, "contract-done", drainContractStream(t, reqUncached.stream))
	summaryReq := <-requests
	<-requests // main turn request
	summaryJSON, err := json.Marshal(summaryReq)
	require.NoError(t, err)
	require.Contains(t, string(summaryJSON), "media_references_only")
	require.Contains(t, string(summaryJSON), "image: photos/img-00.png")
	require.NotContains(t, string(summaryJSON), "Earlier turn tool media omitted")
	require.True(t, mUncached.ContextSummary().Matches(mUncached.Messages()))
}

func TestContinueWithFoldedToolMediaAllowsNonToolMediaAdapter(t *testing.T) {
	audioAtt, err := audioutil.Parse(mediafixture.WAV(1))
	require.NoError(t, err)
	audioAtt.Source = "clip.wav"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeContractResponse(w, "google", false, "", "")
	}))
	defer server.Close()

	db, err := session.Open(filepath.Join(t.TempDir(), "mods.db"))
	require.NoError(t, err)
	defer db.Close()

	history := []proto.Message{
		{Role: proto.RoleUser, Content: "Listen to clip.wav."},
		{Role: proto.RoleAssistant, ToolCalls: []proto.ToolCall{{ID: "call_1", Function: proto.Function{Name: "fs_read_media", Arguments: []byte(`{"paths":["clip.wav"]}`)}}}},
		{Role: proto.RoleTool, Content: `"clip.wav": attached audio 1`, Media: []proto.MediaAttachment{audioAtt}, ToolCalls: []proto.ToolCall{{ID: "call_1", Function: proto.Function{Name: "fs_read_media", Arguments: []byte(`{"paths":["clip.wav"]}`)}}}},
		{Role: proto.RoleAssistant, Content: "Heard the clip."},
	}
	sessionID := session.NewID()
	require.NoError(t, db.SaveSession(sessionID, "audio-to-google", "qwen", "qwen-omni", history, nil))

	cfg := defaultConfig()
	cfg.WorkingDir = t.TempDir()
	cfg.SkillsDirs = []string{filepath.Join(cfg.WorkingDir, "skills")}
	cfg.NoInstructions = true
	cfg.API, cfg.Model = "google", "fixture"
	cfg.APIs = []API{{Name: "google", APIKey: "test", BaseURL: server.URL, Models: map[string]Model{"fixture": {}}}}
	cfg.SessionReadFromID = sessionID

	m, err := New(context.Background(), &cfg, db)
	require.NoError(t, err)
	defer m.quit()

	// Switching to Google (which does not support audio or tool media) succeeds on a
	// follow-up turn because earlier-turn tool media was folded into a text reference.
	req, err := m.buildRequestSession("Summarize what you heard.")
	require.NoError(t, err)
	defer req.runner.close()
	require.Equal(t, "contract-done", drainContractStream(t, req.stream))
	m.messages = req.stream.Messages()

	full := conversationalMessages(m.Messages())
	require.Equal(t, history, full[:len(history)])
}
