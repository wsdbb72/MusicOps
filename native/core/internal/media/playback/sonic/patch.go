package sonic

import "io"

const (
	PatchFrames  = 128
	PatchHop     = 62
	EmbeddingDim = 1280
)

type Patch [PatchFrames]MelFrame
type Embedding [EmbeddingDim]float32

// Patches 的回调只在调用期间借用切片。整首不足一片时补零，已有完整切片时丢弃残尾。
func Patches(pcm io.Reader, emit func(*Patch) error) error {
	var patch Patch
	var used int
	var emitted bool
	err := MelFrames(pcm, func(frame MelFrame) error {
		patch[used] = frame
		used++
		if used < PatchFrames {
			return nil
		}
		if err := emit(&patch); err != nil {
			return err
		}
		emitted = true
		used = copy(patch[:], patch[PatchHop:])
		return nil
	})
	if err != nil {
		return err
	}
	if !emitted {
		return emit(&patch)
	}
	return nil
}

// EmbeddingMean 以双精度累加各片输出，内存占用与曲长无关。
type EmbeddingMean struct {
	sum   [EmbeddingDim]float64
	count int
}

func (m *EmbeddingMean) Add(e *Embedding) {
	for i, x := range e {
		m.sum[i] += float64(x)
	}
	m.count++
}

// Mean 在至少一次 Add 后调用。
func (m *EmbeddingMean) Mean() (e Embedding) {
	for i, sum := range m.sum {
		e[i] = float32(sum / float64(m.count))
	}
	return e
}
