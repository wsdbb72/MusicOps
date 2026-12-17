package app

// ReplayGain 建议值计算：基于 ffmpeg EBU R128 响度（integrated_lufs）与真峰值
// 生成 ReplayGain 2.0 轨级增益/峰值建议，不直接修改文件标签。

import (
	"errors"
	"math"
	"net/http"
	"os"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/analysis"
)

const mediaReplayGainReferenceLUFS = -18.0

func mediaReplayGainView(result analysis.Result) map[string]any {
	if result.IntegratedLUFS == nil {
		if result.TruePeakDBTP == nil {
			return nil
		}
	}
	view := map[string]any{"reference_lufs": mediaReplayGainReferenceLUFS}
	if result.IntegratedLUFS != nil && !math.IsNaN(*result.IntegratedLUFS) && !math.IsInf(*result.IntegratedLUFS, 0) {
		gain := mediaReplayGainReferenceLUFS - *result.IntegratedLUFS
		gain = math.Round(gain*100) / 100
		view["track_gain_db"] = gain
		view["integrated_lufs"] = *result.IntegratedLUFS
	}
	if result.TruePeakDBTP != nil && !math.IsNaN(*result.TruePeakDBTP) && !math.IsInf(*result.TruePeakDBTP, 0) {
		peak := math.Pow(10, *result.TruePeakDBTP/20)
		peak = math.Round(peak*1e6) / 1e6
		view["track_peak"] = peak
		view["true_peak_dbtp"] = *result.TruePeakDBTP
	}
	if result.LoudnessRangeLU != nil {
		view["loudness_range_lu"] = *result.LoudnessRangeLU
	}
	if len(view) <= 1 {
		return nil
	}
	return view
}

func analysisResultForTest(integrated, truePeak float64) analysis.Result {
	return analysis.Result{IntegratedLUFS: &integrated, TruePeakDBTP: &truePeak}
}

// mediaReplayGain is POST /v1/media/replaygain: analyze one library file and
// return ReplayGain 2.0 track gain/peak suggestions without writing tags.
func (a *App) mediaReplayGain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Path     string `json:"path"`
		CueIndex *int32 `json:"cue_index"`
		CueEnd   *int32 `json:"cue_end"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	full, err := a.resolveLibraryRelative(body.Path)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
		return
	}
	ctx := r.Context()
	analyzer, err := analysis.Open(ctx, "")
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "ANALYSIS_UNAVAILABLE", "error": err.Error()})
		return
	}
	file, err := os.Open(full)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": err.Error()})
		return
	}
	defer file.Close()
	result, err := analyzer.Analyze(ctx, file, body.CueIndex, body.CueEnd)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "ANALYSIS_FAILED", "error": err.Error()})
		return
	}
	view := mediaReplayGainView(result)
	if view == nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "REPLAYGAIN_UNAVAILABLE", "error": "无法从分析结果计算 ReplayGain 建议"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "replaygain": view,
		"integrated_lufs": result.IntegratedLUFS, "true_peak_dbtp": result.TruePeakDBTP,
		"loudness_range_lu": result.LoudnessRangeLU, "sample_peak_dbfs": result.SamplePeakDBFS,
		"duration_ms": result.DurationMS,
	})
}
