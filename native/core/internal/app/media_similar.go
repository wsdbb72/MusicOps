package app

// 声音相似度与标签索引：基于曲目向量（Sonic 1280 维嵌入）与 505 维声学标签，
// 支持相似曲目选择、混合种子选择、标签条件检索与流派统计。索引持久化到
// <state dir>/media-similar/index.json，不依赖数据库。

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/similar"
)

type mediaSimilarTrackRecord struct {
	ID        string `json:"id"`
	Album     string `json:"album,omitempty"`
	Artist    string `json:"artist,omitempty"`
	Title     string `json:"title,omitempty"`
	Embedding string `json:"embedding,omitempty"`
	Tags      string `json:"tags,omitempty"`
}

type mediaSimilarFile struct {
	Version     int                       `json:"version"`
	Model       string                    `json:"model"`
	TagsVersion int                       `json:"tags_version"`
	Tracks      []mediaSimilarTrackRecord `json:"tracks"`
}

type mediaSimilarState struct {
	records map[string]mediaSimilarTrackRecord
	index   *similar.Index
}

func (a *App) mediaSimilarPath() string {
	return filepath.Join(a.Dir, "media-similar", "index.json")
}

func (a *App) loadMediaSimilarLocked() (*mediaSimilarState, error) {
	if a.mediaSimilar != nil {
		return a.mediaSimilar, nil
	}
	state := &mediaSimilarState{records: map[string]mediaSimilarTrackRecord{}}
	raw, err := os.ReadFile(a.mediaSimilarPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(raw) > 0 {
		var file mediaSimilarFile
		if err := json.Unmarshal(raw, &file); err != nil {
			return nil, err
		}
		for _, record := range file.Tracks {
			if strings.TrimSpace(record.ID) != "" {
				state.records[record.ID] = record
			}
		}
	}
	index, err := buildMediaSimilarIndex(state.records)
	if err != nil {
		return nil, err
	}
	state.index = index
	a.mediaSimilar = state
	return state, nil
}

func decodeMediaSimilarRecord(record mediaSimilarTrackRecord) (sonic.Embedding, *sonic.Tags, error) {
	var raw sonic.Embedding
	embedding := record.Embedding
	if embedding == "" {
		return raw, nil, errors.New("缺少 embedding")
	}
	data, err := base64.StdEncoding.DecodeString(embedding)
	if err != nil {
		return raw, nil, err
	}
	raw, err = sonic.DecodeEmbedding(data)
	if err != nil {
		return raw, nil, err
	}
	var tagsPtr *sonic.Tags
	if record.Tags != "" {
		tagData, err := base64.StdEncoding.DecodeString(record.Tags)
		if err != nil {
			return raw, nil, err
		}
		decoded, err := sonic.DecodeTags(tagData)
		if err != nil {
			return raw, nil, err
		}
		tagsPtr = &decoded
	}
	return raw, tagsPtr, nil
}

func buildMediaSimilarIndex(records map[string]mediaSimilarTrackRecord) (*similar.Index, error) {
	index := similar.NewIndex()
	for _, record := range records {
		raw, tagsPtr, err := decodeMediaSimilarRecord(record)
		if err != nil {
			return nil, err
		}
		index.Add(record.ID, record.Album, record.Artist, record.Title, &raw, tagsPtr)
	}
	return index, nil
}

func mediaSimilarSnapshot(records map[string]mediaSimilarTrackRecord) []mediaSimilarTrackRecord {
	snapshot := make([]mediaSimilarTrackRecord, 0, len(records))
	for _, record := range records {
		snapshot = append(snapshot, record)
	}
	sort.Slice(snapshot, func(i, j int) bool { return snapshot[i].ID < snapshot[j].ID })
	return snapshot
}

// saveMediaSimilarSnapshot writes a deterministic snapshot without holding
// mediaSimilarMu. A newer mutation supersedes an in-flight stale write.
func (a *App) saveMediaSimilarSnapshot(tracks []mediaSimilarTrackRecord, generation uint64) error {
	a.mediaSimilarSaveMu.Lock()
	defer a.mediaSimilarSaveMu.Unlock()
	a.mediaSimilarMu.Lock()
	current := a.mediaSimilarGen
	a.mediaSimilarMu.Unlock()
	if generation != current {
		return nil
	}
	path := a.mediaSimilarPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	file := mediaSimilarFile{
		Version: 1, Model: sonic.Model, TagsVersion: sonic.TagsVersion,
		Tracks: tracks,
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".similar-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	if err = temp.Chmod(0o640); err == nil {
		_, err = temp.Write(raw)
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tempName, path)
	}
	if err != nil {
		_ = os.Remove(tempName)
		return err
	}
	return nil
}

func mediaEmbeddingFromInput(vector []float32, encoded string) (string, error) {
	if len(vector) > 0 {
		if len(vector) != sonic.EmbeddingDim {
			return "", errors.New("embedding 必须包含 1280 个数值")
		}
		var raw sonic.Embedding
		for i, value := range vector {
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
				return "", errors.New("embedding 含非有限数值")
			}
			raw[i] = value
		}
		data, err := sonic.EncodeEmbedding(raw)
		if err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(data), nil
	}
	if strings.TrimSpace(encoded) != "" {
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return "", errors.New("embedding_base64 无法解码")
		}
		if _, err := sonic.DecodeEmbedding(data); err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(data), nil
	}
	return "", nil
}

func mediaTagsFromInput(vector []float32, encoded string) (string, error) {
	if len(vector) > 0 {
		if len(vector) != sonic.TagCount {
			return "", errors.New("tags 必须包含 505 个概率值")
		}
		var tags sonic.Tags
		for i, value := range vector {
			if math.IsNaN(float64(value)) || value < 0 || value > 1 {
				return "", errors.New("tags 概率需在 0 到 1 之间")
			}
			tags[i] = value
		}
		data, err := sonic.EncodeTags(tags)
		if err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(data), nil
	}
	if strings.TrimSpace(encoded) != "" {
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return "", errors.New("tags_base64 无法解码")
		}
		if _, err := sonic.DecodeTags(data); err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(data), nil
	}
	return "", nil
}

// mediaSimilarStats is GET /v1/media/similar/stats.
func (a *App) mediaSimilarStats(w http.ResponseWriter, _ *http.Request) {
	a.mediaSimilarMu.Lock()
	defer a.mediaSimilarMu.Unlock()
	state, err := a.loadMediaSimilarLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_UNAVAILABLE", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "tracks": state.index.Len(), "model": sonic.Model,
		"embedding_dim": sonic.EmbeddingDim, "tag_count": sonic.TagCount,
		"tags_version": sonic.TagsVersion, "file": a.mediaSimilarPath(),
	})
}

// mediaSimilarIndex is POST /v1/media/similar/index.
func (a *App) mediaSimilarIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Replace bool     `json:"replace"`
		Remove  []string `json:"remove"`
		Tracks  []struct {
			ID              string    `json:"id"`
			Album           string    `json:"album"`
			Artist          string    `json:"artist"`
			Title           string    `json:"title"`
			Embedding       []float32 `json:"embedding"`
			EmbeddingBase64 string    `json:"embedding_base64"`
			Tags            []float32 `json:"tags"`
			TagsBase64      string    `json:"tags_base64"`
		} `json:"tracks"`
	}
	// 批量向量索引请求体可能包含数千首曲目，单独放宽到 32 MiB。
	if err := decodeLimit(r, &body, 32<<20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if len(body.Tracks) > 5000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "tracks 最多 5000 首"})
		return
	}
	if len(body.Remove) > 5000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "remove 最多 5000 项"})
		return
	}
	removeIDs := make([]string, 0, len(body.Remove))
	seenRemove := make(map[string]bool, len(body.Remove))
	for _, raw := range body.Remove {
		id := strings.TrimSpace(raw)
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "remove 项不能为空"})
			return
		}
		if !seenRemove[id] {
			seenRemove[id] = true
			removeIDs = append(removeIDs, id)
		}
	}
	if !body.Replace && len(body.Tracks) == 0 && len(removeIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "至少提供 tracks、remove 或 replace"})
		return
	}
	prepared := make([]mediaSimilarTrackRecord, 0, len(body.Tracks))
	for _, item := range body.Tracks {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "每首曲目都需要 id"})
			return
		}
		embedding, err := mediaEmbeddingFromInput(item.Embedding, item.EmbeddingBase64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": id + ": " + err.Error()})
			return
		}
		if embedding == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": id + ": 缺少 embedding 或 embedding_base64"})
			return
		}
		tags, err := mediaTagsFromInput(item.Tags, item.TagsBase64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": id + ": " + err.Error()})
			return
		}
		prepared = append(prepared, mediaSimilarTrackRecord{
			ID: id, Album: strings.TrimSpace(item.Album), Artist: strings.TrimSpace(item.Artist),
			Title: strings.TrimSpace(item.Title), Embedding: embedding, Tags: tags,
		})
	}
	type decodedTrack struct {
		record mediaSimilarTrackRecord
		raw    sonic.Embedding
		tags   *sonic.Tags
	}
	decoded := make([]decodedTrack, 0, len(prepared))
	for _, record := range prepared {
		raw, tags, err := decodeMediaSimilarRecord(record)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": "SIMILAR_INDEX_INVALID", "error": record.ID + ": " + err.Error()})
			return
		}
		decoded = append(decoded, decodedTrack{record: record, raw: raw, tags: tags})
	}

	a.mediaSimilarMu.Lock()
	state, err := a.loadMediaSimilarLocked()
	if err != nil {
		a.mediaSimilarMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_UNAVAILABLE", "error": err.Error()})
		return
	}
	removed := 0
	if body.Replace {
		nextRecords := make(map[string]mediaSimilarTrackRecord, len(decoded))
		nextIndex := similar.NewIndex()
		for _, item := range decoded {
			nextRecords[item.record.ID] = item.record
			nextIndex.Upsert(item.record.ID, item.record.Album, item.record.Artist, item.record.Title, &item.raw, item.tags)
		}
		for id := range state.records {
			if _, kept := nextRecords[id]; !kept {
				removed++
			}
		}
		state.records = nextRecords
		state.index = nextIndex
	} else {
		if state.index == nil {
			state.index = similar.NewIndex()
		}
		// 写时复制：读者可能正在使用旧索引指针，绝不在原索引上原地修改。
		nextIndex := state.index.Clone()
		for _, id := range removeIDs {
			if _, exists := state.records[id]; exists {
				delete(state.records, id)
				nextIndex.Remove(id)
				removed++
			}
		}
		for _, item := range decoded {
			state.records[item.record.ID] = item.record
			nextIndex.Upsert(item.record.ID, item.record.Album, item.record.Artist, item.record.Title, &item.raw, item.tags)
		}
		state.index = nextIndex
	}
	a.mediaSimilarGen++
	generation := a.mediaSimilarGen
	snapshot := mediaSimilarSnapshot(state.records)
	count := len(state.records)
	a.mediaSimilarMu.Unlock()

	if err := a.saveMediaSimilarSnapshot(snapshot, generation); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_SAVE_FAILED", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "count": count, "replaced": body.Replace,
		"upserted": len(prepared), "removed": removed,
	})
}

// mediaSimilarSelect is POST /v1/media/similar/select.
func (a *App) mediaSimilarSelect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Tracks []struct {
			ID     string  `json:"id"`
			Weight float64 `json:"weight"`
		} `json:"tracks"`
		Exclude   []string  `json:"exclude"`
		OmitStart bool      `json:"omit_start"`
		Allow     *[]string `json:"allow"`
		Count     int       `json:"count"`
		Seed      *uint64   `json:"seed"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	start := similar.Start{Kind: strings.ToLower(strings.TrimSpace(body.Kind)), ID: strings.TrimSpace(body.ID)}
	if start.Kind != "track" && start.Kind != "album" && start.Kind != "artist" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "kind 必须是 track、album 或 artist"})
		return
	}
	for _, item := range body.Tracks {
		start.Tracks = append(start.Tracks, similar.WeightedTrack{ID: item.ID, Weight: item.Weight})
	}
	start.Exclude = body.Exclude
	start.OmitStart = body.OmitStart
	if body.Allow != nil {
		start.Allow = map[string]bool{}
		for _, id := range *body.Allow {
			start.Allow[id] = true
		}
	}
	count := body.Count
	if count <= 0 {
		count = 20
	}
	if count > 200 {
		count = 200
	}
	var seed uint64 = 42
	if body.Seed != nil {
		seed = *body.Seed
	}
	a.mediaSimilarMu.Lock()
	state, err := a.loadMediaSimilarLocked()
	var index *similar.Index
	if err == nil {
		index = state.index
	}
	a.mediaSimilarMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_UNAVAILABLE", "error": err.Error()})
		return
	}
	rng := rand.New(rand.NewPCG(seed, 7))
	ids, found := index.Select(start, count, rng.Float64)
	if ids == nil {
		ids = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "found": found, "ids": ids, "count": len(ids)})
}

// mediaSimilarSeeded is POST /v1/media/similar/seeded.
func (a *App) mediaSimilarSeeded(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Seeds   []similar.Seed `json:"seeds"`
		Allow   *[]string      `json:"allow"`
		Exclude []string       `json:"exclude"`
		Count   int            `json:"count"`
		Seed    *uint64        `json:"seed"`
	}
	if err := decode(r, &body); err != nil || len(body.Seeds) == 0 || len(body.Seeds) > 20 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "seeds 需要 1 到 20 项"})
		return
	}
	for _, seed := range body.Seeds {
		switch strings.ToLower(strings.TrimSpace(seed.Type)) {
		case "track", "album", "artist":
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "seed.type 必须是 track、album 或 artist"})
			return
		}
	}
	var allow map[string]bool
	if body.Allow != nil {
		allow = map[string]bool{}
		for _, id := range *body.Allow {
			allow[id] = true
		}
	}
	count := body.Count
	if count <= 0 {
		count = 20
	}
	if count > 200 {
		count = 200
	}
	var seed uint64 = 42
	if body.Seed != nil {
		seed = *body.Seed
	}
	a.mediaSimilarMu.Lock()
	state, err := a.loadMediaSimilarLocked()
	var index *similar.Index
	if err == nil {
		index = state.index
	}
	a.mediaSimilarMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_UNAVAILABLE", "error": err.Error()})
		return
	}
	rng := rand.New(rand.NewPCG(seed, 7))
	ids, matched, found := index.SeededTracks(body.Seeds, allow, body.Exclude, count, rng.Float64)
	if ids == nil {
		ids = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "found": found, "ids": ids, "count": len(ids), "matched": matched})
}

// mediaSimilarTags is POST /v1/media/similar/tags.
func (a *App) mediaSimilarTags(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		Mode       string  `json:"mode"`
		TrackID    string  `json:"track_id"`
		Threshold  float64 `json:"threshold"`
		Conditions []struct {
			Key string   `json:"key"`
			Min *float64 `json:"min"`
			Max *float64 `json:"max"`
		} `json:"conditions"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	if mode == "" {
		mode = "matches"
	}
	a.mediaSimilarMu.Lock()
	state, err := a.loadMediaSimilarLocked()
	var index *similar.Index
	if err == nil {
		index = state.index
	}
	a.mediaSimilarMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_UNAVAILABLE", "error": err.Error()})
		return
	}
	switch mode {
	case "matches":
		conditions := make([]similar.TagCondition, 0, len(body.Conditions))
		for _, item := range body.Conditions {
			key := strings.TrimSpace(item.Key)
			if key == "" {
				key = "genre:Pop---Pop"
			}
			conditions = append(conditions, similar.TagCondition{Key: key, Min: item.Min, Max: item.Max})
		}
		matches, err := index.TagMatches(conditions)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "matches": matches, "count": len(matches)})
	case "counts":
		threshold := body.Threshold
		if threshold == 0 {
			threshold = 0.5
		}
		counts, err := index.TagCounts(threshold)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "threshold": threshold, "counts": counts})
	case "track":
		id := strings.TrimSpace(body.TrackID)
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "track 模式需要 track_id"})
			return
		}
		tags := index.TrackTags(id)
		if tags == nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "track_id": id, "tags": map[string]float64{}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "track_id": id, "tags": tags})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "mode 必须是 matches、counts 或 track"})
	}
}

// mediaSimilarDaily is POST /v1/media/similar/daily: generate a deterministic
// daily mix (familiar + fresh) from the stored similarity index and caller
// supplied listening state.
func (a *App) mediaSimilarDaily(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "METHOD_NOT_ALLOWED"})
		return
	}
	var body struct {
		User       string               `json:"user"`
		Date       string               `json:"date"`
		Generation int                  `json:"generation"`
		States     []similar.DailyTrack `json:"states"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if len(body.States) > 20000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "states 最多 20000 项"})
		return
	}
	for _, state := range body.States {
		if strings.TrimSpace(state.ID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "states 每项都需要 id"})
			return
		}
		if state.Weight < 0 || state.Plays < 0 || (state.DaysSincePlay != nil && *state.DaysSincePlay < 0) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "weight、plays、days_since_play 不能为负"})
			return
		}
	}
	user := strings.TrimSpace(body.User)
	if user == "" {
		user = "default"
	}
	date := strings.TrimSpace(body.Date)
	if date == "" {
		date = time.Now().Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", date); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "date 需为 YYYY-MM-DD"})
		return
	}
	generation := body.Generation
	if generation <= 0 {
		generation = 1
	}
	if generation > 1000000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "generation 过大"})
		return
	}
	a.mediaSimilarMu.Lock()
	state, err := a.loadMediaSimilarLocked()
	var index *similar.Index
	if err == nil {
		index = state.index
	}
	a.mediaSimilarMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SIMILAR_UNAVAILABLE", "error": err.Error()})
		return
	}
	ids, fresh, available := similar.NewRecommendationIndex(index).DailyMix(body.States, user, date, generation)
	if ids == nil {
		ids = []string{}
	}
	if fresh == nil {
		fresh = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "available": available, "user": user, "date": date, "generation": generation,
		"ids": ids, "count": len(ids), "fresh_track_ids": fresh, "fresh_count": len(fresh),
	})
}
