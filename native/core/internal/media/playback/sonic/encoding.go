package sonic

import (
	"encoding/binary"
	"errors"
	"math"
)

const Model = "discogs-effnet-bsdynamic-1"

// EncodeEmbedding 将有限向量按就近舍入、偶数优先编码为小端 binary16。
func EncodeEmbedding(vector Embedding) ([]byte, error) {
	return encodeHalf(vector[:])
}

// EncodeTags 将标签概率编码为小端 binary16。
func EncodeTags(tags Tags) ([]byte, error) {
	for _, v := range tags {
		if !(v >= 0 && v <= 1) {
			return nil, errors.New("invalid tag probability")
		}
	}
	return encodeHalf(tags[:])
}

func encodeHalf(vector []float32) ([]byte, error) {
	data := make([]byte, len(vector)*2)
	for i, value := range vector {
		word := math.Float32bits(value)
		exponent := int(word >> 23 & 0xff)
		if exponent == 255 {
			return nil, errors.New("non-finite embedding")
		}
		sign := uint16(word >> 16 & 0x8000)
		mantissa := word & 0x7fffff
		var magnitude uint32
		switch {
		case exponent > 142:
			magnitude = 0x7c00
		case exponent >= 113:
			// 尾数进位可自然进入下一指数，包括最大有限值舍入到无穷。
			magnitude = uint32(exponent-112)<<10 + roundShift(mantissa, 13)
		case exponent >= 102:
			magnitude = roundShift(0x800000|mantissa, uint(126-exponent))
		}
		binary.LittleEndian.PutUint16(data[2*i:], sign|uint16(magnitude))
	}
	return data, nil
}

func roundShift(value uint32, shift uint) uint32 {
	return (value + (1<<(shift-1) - 1) + ((value >> shift) & 1)) >> shift
}

// DecodeEmbedding 将持久化的小端 binary16 还原为 float32。
func DecodeEmbedding(data []byte) (Embedding, error) {
	var vector Embedding
	err := decodeHalf(data, vector[:])
	return vector, err
}

// DecodeTags 还原一首曲目的全部标签概率。
func DecodeTags(data []byte) (Tags, error) {
	var tags Tags
	err := decodeHalf(data, tags[:])
	return tags, err
}

func decodeHalf(data []byte, vector []float32) error {
	if len(data) != len(vector)*2 {
		return errors.New("invalid binary16 length")
	}
	for i := range vector {
		word := binary.LittleEndian.Uint16(data[2*i:])
		sign := uint32(word&0x8000) << 16
		exponent := uint32(word>>10) & 31
		mantissa := uint32(word & 1023)
		var magnitude uint32
		switch exponent {
		case 0:
			magnitude = math.Float32bits(float32(mantissa) * (1.0 / (1 << 24)))
		case 31:
			magnitude = 0x7f800000 | mantissa<<13
		default:
			magnitude = (exponent+112)<<23 | mantissa<<13
		}
		vector[i] = math.Float32frombits(sign | magnitude)
	}
	return nil
}
