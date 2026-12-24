package mlx

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"testing"

	"earshot/internal/earshot"
)

// tone is WAV with the same sine in each channel.
func tone(rate, channels int, hertz, seconds float64) []byte {
	var samples []byte
	for i := 0; i < int(seconds*float64(rate)); i++ {
		value := int16(10000 * math.Sin(2*math.Pi*hertz*float64(i)/float64(rate)))
		for c := 0; c < channels; c++ {
			samples = binary.LittleEndian.AppendUint16(samples, uint16(value))
		}
	}
	wav := append(encodeWAV(nil), samples...)
	binary.LittleEndian.PutUint16(wav[22:], uint16(channels))
	binary.LittleEndian.PutUint32(wav[24:], uint32(rate))
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(samples)))
	return wav
}

func loudness(wav []byte) float64 {
	sum, count := 0.0, 0
	for body := wav[44:]; len(body) >= 2; body = body[2:] {
		value := float64(int16(binary.LittleEndian.Uint16(body)))
		sum += value * value
		count++
	}
	return math.Sqrt(sum / float64(count))
}

func TestReadWAV(t *testing.T) {
	speech, err := os.ReadFile("../../testdata/en.wav")
	if err != nil {
		t.Fatal(err)
	}
	if wav, ok := readWAV(speech, 60); !ok || !bytes.HasSuffix(speech, wav[44:]) {
		t.Fatal("16 kHz mono samples were changed")
	}
	for _, rate := range []int{8000, 16000, 44100, 48000} {
		for _, channels := range []int{1, 2} {
			wav, ok := readWAV(tone(rate, channels, 440, 1), 60)
			if !ok || math.Abs(float64(len(wav)-44-32000)) > 4 {
				t.Fatalf("%d Hz, %d channels: %v, %d bytes", rate, channels, ok, len(wav))
			}
			if level := loudness(wav); math.Abs(level-7071) > 100 {
				t.Errorf("%d Hz, %d channels: loudness %.0f", rate, channels, level)
			}
		}
	}
	// 10 kHz does not fit in 16 kHz audio. It must not come back as another tone.
	if wav, _ := readWAV(tone(48000, 1, 10000, 1), 60); loudness(wav) > 100 {
		t.Errorf("a tone that is too high remains: %.0f", loudness(wav))
	}
	if wav, ok := readWAV(tone(16000, 1, 440, 5), 2); !ok || len(wav) != 44+3*32000 {
		t.Errorf("long audio: %v, %d bytes", ok, len(wav))
	}
	for _, size := range []uint32{0, math.MaxUint32} {
		streamed := tone(16000, 1, 440, 1)
		binary.LittleEndian.PutUint32(streamed[40:], size)
		if wav, ok := readWAV(streamed, 60); !ok || len(wav) != 44+32000 {
			t.Errorf("streamed audio with size %d: %v, %d bytes", size, ok, len(wav))
		}
	}
	float := tone(16000, 1, 440, 1)
	float[20] = 3
	for name, data := range map[string][]byte{"float": float, "empty": nil, "header": speech[:12], "no data": speech[:36], "other": []byte("OggS")} {
		if _, ok := readWAV(data, 60); ok {
			t.Errorf("%s was accepted", name)
		}
	}
	for i := range speech[:60] { // a damaged header must not crash the server
		for _, value := range []byte{0, 1, 0x7f, 0xff} {
			damaged := bytes.Clone(speech[:200])
			damaged[i] = value
			readWAV(damaged, 60)
		}
	}
}

func TestWithoutFFmpeg(t *testing.T) {
	missing := t.TempDir() + "/ffmpeg"
	if _, err := decode(context.Background(), missing, earshot.Input{Audio: tone(48000, 2, 440, 1), MaxSeconds: 10}); err != nil {
		t.Errorf("WAV needs FFmpeg: %v", err)
	}
	if _, err := decode(context.Background(), missing, earshot.Input{Audio: []byte("OggS"), MaxSeconds: 10}); !errors.Is(err, earshot.ErrOnlyWAV) {
		t.Errorf("another format gave %v", err)
	}
}
