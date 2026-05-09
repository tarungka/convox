// Package audio handles PCM/μ-law transcode and sample-rate conversion.
package audio

// PcmToUlaw encodes 16-bit linear PCM samples to 8-bit μ-law per ITU-T G.711.
func PcmToUlaw(pcm []int16) []byte {
	out := make([]byte, len(pcm))
	for i, s := range pcm {
		out[i] = linearToUlaw(s)
	}
	return out
}

// UlawToPcm decodes 8-bit μ-law to 16-bit linear PCM.
func UlawToPcm(u []byte) []int16 {
	out := make([]int16, len(u))
	for i, b := range u {
		out[i] = ulawToLinear(b)
	}
	return out
}

const ulawBias = 0x84
const ulawClip = 32635

func linearToUlaw(s int16) byte {
	sign := byte(0)
	if s < 0 {
		s = -s
		sign = 0x80
	}
	if s > ulawClip {
		s = ulawClip
	}
	s += ulawBias
	exp := byte(7)
	for mask := int16(0x4000); s&mask == 0 && exp > 0; mask >>= 1 {
		exp--
	}
	mantissa := byte((s >> (exp + 3)) & 0x0F)
	return ^(sign | (exp << 4) | mantissa)
}

func ulawToLinear(u byte) int16 {
	u = ^u
	sign := u & 0x80
	exp := (u >> 4) & 0x07
	mantissa := u & 0x0F
	sample := int16(((int32(mantissa)<<3)+ulawBias)<<exp - ulawBias)
	if sign != 0 {
		return -sample
	}
	return sample
}

// Resample changes the sample rate of mono int16 PCM via linear interpolation.
// Adequate for voice; not audiophile quality.
func Resample(in []int16, fromHz, toHz uint32) []int16 {
	if fromHz == toHz || len(in) == 0 {
		out := make([]int16, len(in))
		copy(out, in)
		return out
	}
	ratio := float64(toHz) / float64(fromHz)
	outLen := int(float64(len(in)) * ratio)
	out := make([]int16, outLen)
	for i := 0; i < outLen; i++ {
		srcF := float64(i) / ratio
		srcI := int(srcF)
		frac := srcF - float64(srcI)
		s0 := int32(in[srcI])
		s1 := s0
		if srcI+1 < len(in) {
			s1 = int32(in[srcI+1])
		}
		out[i] = int16(float64(s0)*(1-frac) + float64(s1)*frac)
	}
	return out
}
