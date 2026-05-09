package audio

import (
	"bytes"
	"math"
	"testing"
)

func TestUlawRoundTrip(t *testing.T) {
	// Encode known PCM values, decode, expect close-enough match.
	pcm := []int16{0, 1000, -1000, 16000, -16000, 32000, -32000}
	encoded := PcmToUlaw(pcm)
	decoded := UlawToPcm(encoded)
	if len(decoded) != len(pcm) {
		t.Fatalf("len mismatch: got %d want %d", len(decoded), len(pcm))
	}
	for i := range pcm {
		// μ-law is lossy at small magnitudes; tolerate ~1% of full scale.
		diff := math.Abs(float64(decoded[i]) - float64(pcm[i]))
		if diff > 350 {
			t.Errorf("sample %d: diff %v too large (got %d, want %d)",
				i, diff, decoded[i], pcm[i])
		}
	}
}

func TestResample8to16(t *testing.T) {
	in := []int16{0, 100, 200, 300}
	out := Resample(in, 8000, 16000)
	if len(out) != 8 {
		t.Fatalf("got %d samples, want 8", len(out))
	}
}

func TestResample24to8(t *testing.T) {
	in := make([]int16, 24)
	for i := range in {
		in[i] = int16(i * 100)
	}
	out := Resample(in, 24000, 8000)
	if len(out) != 8 {
		t.Fatalf("got %d samples, want 8", len(out))
	}
}

func TestResampleSameRate(t *testing.T) {
	in := []int16{1, 2, 3, 4}
	out := Resample(in, 16000, 16000)
	if !bytes.Equal(int16ToBytes(in), int16ToBytes(out)) {
		t.Fatalf("same-rate resample changed data")
	}
}

func int16ToBytes(s []int16) []byte {
	b := make([]byte, len(s)*2)
	for i, v := range s {
		b[2*i] = byte(v)
		b[2*i+1] = byte(v >> 8)
	}
	return b
}
