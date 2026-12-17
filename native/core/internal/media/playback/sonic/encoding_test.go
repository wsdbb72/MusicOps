package sonic

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"testing"
)

func TestEmbeddingFloat16KnownValues(t *testing.T) {
	for _, tc := range []struct {
		name           string
		input, decoded float32
		word           uint16
	}{
		{"zero", 0, 0, 0x0000},
		{"negative-zero", math.Float32frombits(1 << 31), math.Float32frombits(1 << 31), 0x8000},
		{"one", 1, 1, 0x3c00},
		{"negative-one", -1, -1, 0xbc00},
		{"max-finite", 65504, 65504, 0x7bff},
		{"min-normal", 0x1p-14, 0x1p-14, 0x0400},
		{"min-subnormal", 0x1p-24, 0x1p-24, 0x0001},
		{"max-subnormal", 0x1.ff8p-15, 0x1.ff8p-15, 0x03ff},
		{"tie-to-lower-even", 1 + 0x1p-11, 1, 0x3c00},
		{"tie-to-upper-even", 1 + 3*0x1p-11, 1 + 0x1p-9, 0x3c02},
		{"tie-to-min-normal", 0x1p-14 - 0x1p-25, 0x1p-14, 0x0400},
		{"tie-to-zero", 0x1p-25, 0, 0x0000},
		{"above-tie-to-zero", math.Nextafter32(0x1p-25, 1), 0x1p-24, 0x0001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var input Embedding
			const last = 1279
			input[last] = tc.input
			encoded, err := EncodeEmbedding(input)
			if err != nil || len(encoded) != 2560 {
				t.Fatalf("编码长度 = %d，错误 = %v，期望 2560 字节", len(encoded), err)
			}
			if word := binary.LittleEndian.Uint16(encoded[2*last:]); word != tc.word {
				t.Errorf("%g 的 binary16 = %#04x，期望 %#04x", tc.input, word, tc.word)
			}
			decoded, err := DecodeEmbedding(encoded)
			if err != nil || math.Float32bits(decoded[last]) != math.Float32bits(tc.decoded) {
				t.Fatalf("解码 = %g，错误 = %v，期望 %g", decoded[last], err, tc.decoded)
			}
		})
	}
}

func TestEmbeddingFloat16RandomRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(17, 29))
	var input Embedding
	for i := range input {
		input[i] = float32(rng.NormFloat64())
	}
	encoded, err := EncodeEmbedding(input)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeEmbedding(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var dot, inputNorm, decodedNorm float64
	for i, original := range input {
		x, y := float64(original), float64(decoded[i])
		dot += x * y
		inputNorm += x * x
		decodedNorm += y * y
	}
	if cosine := dot / math.Sqrt(inputNorm*decodedNorm); !(cosine >= 0.9999) {
		t.Fatalf("1280 维向量往返余弦 = %.12f，期望至少 0.9999", cosine)
	}
}

func TestEmbeddingFloat16RejectsNonFiniteInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value float64
	}{
		{"nan", math.NaN()},
		{"positive-infinity", math.Inf(1)},
		{"negative-infinity", math.Inf(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var input Embedding
			input[1279] = float32(tc.value)
			if _, err := EncodeEmbedding(input); err == nil {
				t.Fatalf("编码接受了非有限值 %g", tc.value)
			}
		})
	}
}
