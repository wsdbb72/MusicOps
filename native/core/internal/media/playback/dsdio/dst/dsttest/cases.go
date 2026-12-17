package dsttest

// CompressionCase 给 Go 往返测试和独立 FFmpeg 对照测试提供相同的两帧配置。
type CompressionCase struct {
	Name               string
	Channels, Multiple int
	Options            DFFOptions
}

func CompressionCases() []CompressionCase {
	longFilter := make([]int, 128)
	for i := range longFilter {
		longFilter[i] = (i*7)%17 - 8
	}
	longProbs := make([]int, 64)
	for i := range longProbs {
		longProbs[i] = 87 + (i*5)%40
	}

	return []CompressionCase{
		{"直接表_单抽头", 1, 64, DFFOptions{Frames: []FrameOptions{{
			Filters:       []Table{{Values: []int{-17}}},
			Probabilities: []Table{{Values: []int{1, 128, 98}}},
		}}}},
		{"Rice0_相同映射", 2, 64, DFFOptions{CRC: true, Frames: []FrameOptions{{
			FilterMap: []int{0, 1}, HalfProbability: []bool{true, false},
			Filters:       []Table{{[]int{21, -5, 3, 3}, Rice0, 2}, {[]int{-31, 7, -2}, Rice0, 1}},
			Probabilities: []Table{{[]int{124, 123, 123, 111}, Rice0, 0}, {[]int{119, 126, 116}, Rice0, 3}},
		}}}},
		{"Rice1和2_分开映射_长表", 6, 64, DFFOptions{CRC: true, Index: true, Frames: []FrameOptions{{
			FilterMap: []int{0, 1, 0, 2, 1, 2}, ProbabilityMap: []int{0, 0, 1, 0, 1, 0},
			HalfProbability: []bool{true, false, true, false, true, false},
			Filters:         []Table{{longFilter, Rice2, 3}, {[]int{-19, 5, 8, 1, -3}, Rice1, 2}, {[]int{9, -3}, Direct, 0}},
			Probabilities:   []Table{{longProbs, Rice1, 3}, {[]int{116, 123, 127, 94, 115}, Rice2, 2}},
		}}}},
		{"DSD128_共享元素", 2, 128, DFFOptions{Index: true, Frames: []FrameOptions{{HalfProbability: []bool{false, true}}, {}}}},
		{"DSD256", 1, 256, DFFOptions{}},
	}
}
