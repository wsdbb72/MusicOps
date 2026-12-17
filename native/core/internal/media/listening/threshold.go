// Package listening 提供播放计数门槛与合理性校验，不依赖数据库。
package listening

import "math"

const (
	// MaxThresholdSeconds 是计一次播放所需累计出声时间的上限：再长的曲目也只要 4 分钟。
	MaxThresholdSeconds = 240.0
	// ThresholdToleranceSeconds 吸收浮点误差与媒体事件粒度：接受 played_seconds >= T - 1。
	ThresholdToleranceSeconds = 1.0
	// MaxPlayedSeconds 是单条 played_seconds 的上限（24 小时）。
	MaxPlayedSeconds = 86400.0
)

// Threshold 返回计一次播放所需的实际出声秒数 T = min(D/2, 240)。
// 时长未知（不是正的有限数）时取 MaxThresholdSeconds。
func Threshold(durationSeconds float64) float64 {
	if !KnownDuration(durationSeconds) {
		return MaxThresholdSeconds
	}
	return math.Min(durationSeconds/2, MaxThresholdSeconds)
}

// KnownDuration 报告曲目时长是否为可用的正有限数。
func KnownDuration(durationSeconds float64) bool {
	return !math.IsNaN(durationSeconds) && !math.IsInf(durationSeconds, 0) && durationSeconds > 0
}

// ValidPlayedSeconds 报告 played_seconds 是否合理：有限数、大于 0 且不超过 24 小时。
func ValidPlayedSeconds(playedSeconds float64) bool {
	return !math.IsNaN(playedSeconds) && !math.IsInf(playedSeconds, 0) && playedSeconds > 0 && playedSeconds <= MaxPlayedSeconds
}

// MeetsThreshold 判断播放是否达到门槛：时长已知时要求 playedSeconds >= T - 1；
// 时长未知时没有可依据的门槛，返回 true（调用方仍应先用 ValidPlayedSeconds 校验数值范围）。
func MeetsThreshold(durationSeconds, playedSeconds float64) bool {
	if !KnownDuration(durationSeconds) {
		return true
	}
	return playedSeconds >= Threshold(durationSeconds)-ThresholdToleranceSeconds
}
