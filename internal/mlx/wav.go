package mlx

import (
	"encoding/binary"
	"math"
)

// readWAV converts WAV with 16-bit PCM samples to what the worker takes, without
// FFmpeg. ok is false for anything else. It stops a little after maxSeconds, so
// that the worker can still tell that the audio is too long.
func readWAV(data []byte, maxSeconds int) (wav []byte, ok bool) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, false
	}
	channels, rate := 0, 0
	for rest := data[12:]; len(rest) >= 8; {
		name, size := string(rest[:4]), int64(binary.LittleEndian.Uint32(rest[4:]))
		rest = rest[8:]
		// Streamed files have a placeholder for the length of their samples.
		body := rest[:min(size, int64(len(rest)))]
		switch name {
		case "fmt ":
			if len(body) < 16 {
				return nil, false
			}
			format := binary.LittleEndian.Uint16(body)
			if format == 0xFFFE && len(body) >= 26 { // extensible: the real format comes later
				format = binary.LittleEndian.Uint16(body[24:])
			}
			channels, rate = int(binary.LittleEndian.Uint16(body[2:])), int(binary.LittleEndian.Uint32(body[4:]))
			if format != 1 || binary.LittleEndian.Uint16(body[14:]) != 16 ||
				channels < 1 || channels > 8 || rate < 4000 || rate > 192000 {
				return nil, false
			}
		case "data":
			if channels == 0 {
				return nil, false
			}
			if size == 0 {
				body = rest
			}
			return encodeWAV(resample(mono(body, channels, rate, maxSeconds), rate)), true
		}
		if size += size % 2; size > int64(len(rest)) {
			break
		}
		rest = rest[size:]
	}
	return nil, false
}

func mono(body []byte, channels, rate, maxSeconds int) []float64 {
	frame := 2 * channels
	count := int(min(int64(len(body)/frame), (int64(maxSeconds)+1)*int64(rate)))
	samples := make([]float64, count)
	for i := range samples {
		sum := 0
		for c := 0; c < channels; c++ {
			sum += int(int16(binary.LittleEndian.Uint16(body[i*frame+2*c:])))
		}
		samples[i] = float64(sum) / float64(channels)
	}
	return samples
}

// resample uses a windowed sinc, which also removes what the new rate cannot hold.
func resample(samples []float64, rate int) []float64 {
	if rate == sampleRate {
		return samples
	}
	step := float64(rate) / sampleRate
	cutoff := math.Min(1, 1/step) * 0.95
	reach := 16 / cutoff
	output := make([]float64, int(float64(len(samples))/step))
	for n := range output {
		center := float64(n) * step
		first, last := max(0, int(math.Ceil(center-reach))), min(len(samples)-1, int(center+reach))
		sum, weights := 0.0, 0.0
		for i := first; i <= last; i++ {
			x := float64(i) - center
			weight := 0.5 + 0.5*math.Cos(math.Pi*x/reach)
			if x != 0 {
				weight *= math.Sin(math.Pi*cutoff*x) / (math.Pi * cutoff * x)
			}
			sum += samples[i] * weight
			weights += weight
		}
		output[n] = sum / weights
	}
	return output
}

func encodeWAV(samples []float64) []byte {
	size := uint32(2 * len(samples))
	wav := make([]byte, 0, 44+size)
	wav = append(wav, "RIFF"...)
	wav = binary.LittleEndian.AppendUint32(wav, 36+size)
	wav = append(wav, "WAVEfmt "...)
	wav = binary.LittleEndian.AppendUint32(wav, 16)
	wav = binary.LittleEndian.AppendUint16(wav, 1)
	wav = binary.LittleEndian.AppendUint16(wav, 1)
	wav = binary.LittleEndian.AppendUint32(wav, sampleRate)
	wav = binary.LittleEndian.AppendUint32(wav, 2*sampleRate)
	wav = binary.LittleEndian.AppendUint16(wav, 2)
	wav = binary.LittleEndian.AppendUint16(wav, 16)
	wav = append(wav, "data"...)
	wav = binary.LittleEndian.AppendUint32(wav, size)
	for _, sample := range samples {
		value := int16(math.Round(math.Max(math.MinInt16, math.Min(math.MaxInt16, sample))))
		wav = binary.LittleEndian.AppendUint16(wav, uint16(value))
	}
	return wav
}
