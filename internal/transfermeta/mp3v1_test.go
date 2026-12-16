package transfermeta

import (
	"bytes"
	"io"
	"testing"
)

// Valid silent MPEG-1 Layer III frames with different bitrates and padding.
func TestID3v1Import(t *testing.T) {
	frame := func(index byte, length int, padded bool) []byte {
		b := make([]byte, length)
		copy(b, []byte{0xff, 0xfb, index << 4, 0xc0})
		if padded {
			b[2] |= 2
		}
		return b
	}
	samples := append(frame(9, 417, false), frame(10, 523, true)...)
	tag := make([]byte, 128)
	copy(tag, "TAGprivate title")
	input := append(bytes.Clone(samples), tag...)
	p, err := Prepare("tone.mp3", bytes.NewReader(input), -1)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	got, err := io.ReadAll(p.Body)
	if err != nil || p.Unclean || !bytes.Equal(got, samples) {
		t.Fatalf("output %d bytes, unclean=%v, err=%v", len(got), p.Unclean, err)
	}
	clean, err := SanitizeBytes("clean.mp3", got)
	if err != nil || !bytes.Equal(clean, samples) {
		t.Fatal("a second import changed or rejected the cleaned MP3", err)
	}
	for _, bad := range [][]byte{input[:len(input)-1], append(bytes.Clone(samples[:len(samples)-1]), tag...), append(append(bytes.Clone(samples), []byte("APETAGEX")...), tag...), append([]byte("not MPEG"), tag...)} {
		if _, err := SanitizeBytes("bad.mp3", bad); err == nil {
			t.Fatal("accepted unverified audio or trailer")
		}
	}
}
