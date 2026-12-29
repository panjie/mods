package cli

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/panjie/mods/internal/acp"
	cfgpkg "github.com/panjie/mods/internal/config"
	"github.com/panjie/mods/internal/proto"
	"github.com/stretchr/testify/require"
)

func TestACPCancelWhileQueuedUnblocksImmediately(t *testing.T) {
	h := newACPHarness(t, acpTestConfig(t), testDB(t))
	h.request(acp.MethodInitialize, acp.InitializeRequest{ProtocolVersion: 1})

	respA := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: t.TempDir()})
	var sessA acp.NewSessionResponse
	require.NoError(t, json.Unmarshal(respA.Result, &sessA))

	respB := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: t.TempDir()})
	var sessB acp.NewSessionResponse
	require.NoError(t, json.Unmarshal(respB.Result, &sessB))

	inA := make(chan struct{})
	releaseA := make(chan struct{})
	stubACPTurn(t, func(ctx context.Context, _ *acpAgent, s *acpSession, _ cfgpkg.TurnInput) (acp.PromptResponse, error) {
		if s.id == sessA.SessionID {
			close(inA)
			select {
			case <-releaseA:
			case <-ctx.Done():
				return acp.PromptResponse{StopReason: acp.StopCancelled}, nil
			}
		}
		return acp.PromptResponse{StopReason: acp.StopEndTurn}, nil
	})

	idA := h.send(acp.MethodSessionPrompt, acp.PromptRequest{
		SessionID: sessA.SessionID,
		Prompt:    []acp.ContentBlock{acp.TextBlock("hold turn slot")},
	})
	<-inA

	// Queue prompt B behind active prompt A, then cancel B before A releases.
	idB := h.send(acp.MethodSessionPrompt, acp.PromptRequest{
		SessionID: sessB.SessionID,
		Prompt:    []acp.ContentBlock{acp.TextBlock("queued prompt")},
	})
	require.Eventually(t, func() bool {
		s, ok := h.agent.session(sessB.SessionID)
		if !ok {
			return false
		}
		s.cancelMu.Lock()
		defer s.cancelMu.Unlock()
		return s.cancel != nil
	}, 2*time.Second, 5*time.Millisecond)

	h.notify(acp.MethodSessionCancel, acp.CancelNotification{SessionID: sessB.SessionID})

	resB := h.waitResponse(idB)
	require.Nil(t, resB.Error)
	var promptB acp.PromptResponse
	require.NoError(t, json.Unmarshal(resB.Result, &promptB))
	require.Equal(t, acp.StopCancelled, promptB.StopReason)

	close(releaseA)
	resA := h.waitResponse(idA)
	require.Nil(t, resA.Error)
}

func TestReadableMessageContentShowsAudioAndVideoAttachments(t *testing.T) {
	got := readableMessageContent(proto.Message{
		Role: proto.RoleUser,
		Media: []proto.MediaAttachment{
			{Kind: "audio", MimeType: "audio/wav", Source: "clip.wav", Data: []byte{1, 2, 3}},
			{Kind: "video", MimeType: "video/mp4", Source: "demo.mp4", Data: []byte{4, 5, 6, 7}},
		},
	})
	require.NotEqual(t, "(empty message)", got)
	require.Contains(t, got, "audio (1):")
	require.Contains(t, got, "clip.wav")
	require.Contains(t, got, "video (1):")
	require.Contains(t, got, "demo.mp4")
}
