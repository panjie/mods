package audio

import (
	"encoding/binary"
	"testing"

	"github.com/panjie/mods/internal/testutil/mediafixture"
	"github.com/stretchr/testify/require"
)

func TestWAVExtensibleAndMP3TrailingTags(t *testing.T) {
	t.Run("WAVE_FORMAT_EXTENSIBLE PCM WAV parses", func(t *testing.T) {
		pcm := make([]byte, 32000) // 1s @ 16kHz 16-bit mono
		fmtChunk := make([]byte, 40)
		binary.LittleEndian.PutUint16(fmtChunk[0:2], 0xFFFE)
		binary.LittleEndian.PutUint16(fmtChunk[2:4], 1)
		binary.LittleEndian.PutUint32(fmtChunk[4:8], 16000)
		binary.LittleEndian.PutUint32(fmtChunk[8:12], 32000)
		binary.LittleEndian.PutUint16(fmtChunk[12:14], 2)
		binary.LittleEndian.PutUint16(fmtChunk[14:16], 16)
		binary.LittleEndian.PutUint16(fmtChunk[16:18], 22)
		binary.LittleEndian.PutUint16(fmtChunk[18:20], 16)
		copy(fmtChunk[24:40], ksDataFormatSubtypePCM)

		total := 4 + 8 + len(fmtChunk) + 8 + len(pcm)
		buf := make([]byte, 8+total)
		copy(buf[0:4], "RIFF")
		binary.LittleEndian.PutUint32(buf[4:8], uint32(total))
		copy(buf[8:12], "WAVE")
		copy(buf[12:16], "fmt ")
		binary.LittleEndian.PutUint32(buf[16:20], uint32(len(fmtChunk)))
		copy(buf[20:20+len(fmtChunk)], fmtChunk)
		off := 20 + len(fmtChunk)
		copy(buf[off:off+4], "data")
		binary.LittleEndian.PutUint32(buf[off+4:off+8], uint32(len(pcm)))
		copy(buf[off+8:], pcm)

		att, err := Parse(buf)
		require.NoError(t, err)
		require.EqualValues(t, 1000, att.Audio.DurationMillis)
		require.Equal(t, 16000, att.Audio.SampleRate)
	})

	t.Run("MP3 with APEv2 and ID3v1 tags and trailing zero padding parses", func(t *testing.T) {
		mp3 := append([]byte(nil), mediafixture.MP3Frames()...)
		mp3 = append(mp3, 0, 0, 0) // trailing zero padding
		apeFooter := make([]byte, 32)
		copy(apeFooter[0:8], "APETAGEX")
		binary.LittleEndian.PutUint32(apeFooter[8:12], 2000)
		binary.LittleEndian.PutUint32(apeFooter[12:16], 32) // footer only
		mp3 = append(mp3, apeFooter...)
		id3v1 := make([]byte, 128)
		copy(id3v1[0:3], "TAG")
		mp3 = append(mp3, id3v1...)

		att, err := Parse(mp3)
		require.NoError(t, err)
		require.Equal(t, "mp3", att.Audio.Container)
		require.EqualValues(t, 79, att.Audio.DurationMillis)
	})
}
