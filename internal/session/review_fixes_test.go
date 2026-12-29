package session

import (
	"bytes"
	"testing"

	"github.com/panjie/mods/internal/proto"
	"github.com/stretchr/testify/require"
)

func TestFindAndCompletionsDoNotTreatTitleAsGlobPattern(t *testing.T) {
	db := testDB(t)
	idB := "b123456789abcdef0123456789abcdef01234567"
	idA := "a123456789abcdef0123456789abcdef01234567"
	require.NoError(t, db.Save(idB, "unrelated session", "openai", "gpt-4o"))
	require.NoError(t, db.Save(idA, "[bug]", "openai", "gpt-4o"))

	// "[bug]" must match only the literal title, never hex IDs starting with 'b'.
	found, err := db.Find("[bug]")
	require.NoError(t, err)
	require.Equal(t, idA, found.ID)

	// "????" must not match arbitrary 40-char hex IDs.
	_, err = db.Find("????")
	require.ErrorIs(t, err, ErrNoMatches)

	// Completions for "[bug" must return only "[bug]".
	comps, err := db.Completions("[bug")
	require.NoError(t, err)
	require.Len(t, comps, 1)
	require.Contains(t, comps[0], "[bug]")
}

func TestExternalizedSessionBlobsRoundTripAndCleanup(t *testing.T) {
	db := testDB(t)
	id := NewID()
	payload := bytes.Repeat([]byte{0x42, 0x99, 0x10, 0x7f}, 4096) // 16 KiB > 4 KiB threshold
	msgs := []proto.Message{{
		Role:    proto.RoleUser,
		Content: "inspect",
		Media:   []proto.MediaAttachment{{Kind: "image", MimeType: "image/png", Source: "shot.png", Data: payload}},
	}}

	require.NoError(t, db.SaveSession(id, "media turn", "openai", "gpt-4o", msgs, nil))

	var blobCount int
	require.NoError(t, db.db.Get(&blobCount, `SELECT count(*) FROM session_blobs`))
	require.Equal(t, 1, blobCount)

	var storedGob []byte
	require.NoError(t, db.db.Get(&storedGob, `SELECT messages FROM session_messages WHERE session_id = ?`, id))
	require.Less(t, len(storedGob), len(payload), "session_messages should store compact blob reference, not raw 16 KiB payload")

	var loaded []proto.Message
	require.NoError(t, db.ReadMessages(id, &loaded))
	require.Equal(t, msgs, loaded)

	require.NoError(t, db.Delete(id))
	require.NoError(t, db.db.Get(&blobCount, `SELECT count(*) FROM session_blobs`))
	require.Equal(t, 0, blobCount, "deleting the last referencing session must clean up orphaned blobs")
}
