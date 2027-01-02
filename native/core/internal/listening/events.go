package listening

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	DefaultTimezone = "Asia/Shanghai"
	MaxRangeDays    = 366
	MaxDaySeconds   = 86400
	MaxLimit        = 200
	DefaultLimit    = 50
)

// Event is one de-duplicated play record attributed to a bound user.
type Event struct {
	PlayID                string  `json:"play_id"`
	UserID                string  `json:"user_id"`
	PlayedAt              string  `json:"played_at"`
	Title                 string  `json:"title"`
	Artist                string  `json:"artist"`
	Album                 string  `json:"album"`
	PlayedSeconds         float64 `json:"played_seconds"`
	TrackDurationSeconds  float64 `json:"track_duration_seconds"`
	ArtworkKey            string  `json:"artwork_key"`
	Source                string  `json:"source"`
}

// EventStore reads the local incremental JSON events file or, when configured,
// the companion bot's read-only upstream export.
type EventStore struct {
	Path     string
	Upstream string
	Key      string
	HTTP     *http.Client
	Now      func() time.Time
}

func (s *EventStore) events(userID string) ([]Event, error) {
	if s == nil {
		return nil, errors.New("event store unavailable")
	}
	raw, err := s.read(userID)
	if err != nil {
		return nil, err
	}
	var all []Event
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &all); err != nil {
			return nil, err
		}
	} else {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		for dec.More() {
			var ev Event
			if err := dec.Decode(&ev); err != nil {
				return nil, err
			}
			all = append(all, ev)
		}
	}
	type sortableEvent struct {
		ev      Event
		ts      int64
		hasTime bool
		playID  string
	}
	sortable := make([]sortableEvent, 0, len(all))
	for _, ev := range all {
		if ev.UserID != userID {
			continue
		}
		t, ok := parsePlayedAt(ev.PlayedAt)
		ts := int64(0)
		if ok {
			ts = t.UnixNano()
		}
		playID := strings.TrimSpace(ev.PlayID)
		if playID == "" && ok {
			playID = strconv.FormatInt(ts, 10)
		}
		sortable = append(sortable, sortableEvent{ev: ev, ts: ts, hasTime: ok, playID: playID})
	}
	sort.SliceStable(sortable, func(i, j int) bool {
		if sortable[i].hasTime != sortable[j].hasTime {
			return sortable[i].hasTime
		}
		if sortable[i].hasTime && sortable[i].ts != sortable[j].ts {
			return sortable[i].ts > sortable[j].ts
		}
		if !sortable[i].hasTime && sortable[i].ev.PlayedAt != sortable[j].ev.PlayedAt {
			return sortable[i].ev.PlayedAt > sortable[j].ev.PlayedAt
		}
		return sortable[i].playID > sortable[j].playID
	})
	events := make([]Event, len(sortable))
	for i, item := range sortable {
		events[i] = item.ev
	}
	return events, nil
}

func LoadTimezone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = DefaultTimezone
	}
	if len(name) > 64 || strings.Contains(name, "..") || strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("invalid tz")
	}
	return time.LoadLocation(name)
}

func ParseDate(raw string) (time.Time, error) {
	if len(raw) != 10 {
		return time.Time{}, fmt.Errorf("invalid date")
	}
	for i := 0; i < 10; i++ {
		c := raw[i]
		if i == 4 || i == 7 {
			if c != '-' {
				return time.Time{}, fmt.Errorf("invalid date")
			}
			continue
		}
		if c < '0' || c > '9' {
			return time.Time{}, fmt.Errorf("invalid date")
		}
	}
	return time.ParseInLocation("2006-01-02", raw, time.UTC)
}

func ValidateRange(from, to string, required bool) (time.Time, time.Time, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if from == "" && to == "" {
		if required {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid from")
		}
		return time.Time{}, time.Time{}, nil
	}
	if required && (from == "" || to == "") {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid date")
	}
	var a, b time.Time
	if from != "" {
		var err error
		a, err = ParseDate(from)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid from")
		}
	}
	if to != "" {
		var err error
		b, err = ParseDate(to)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid to")
		}
	}
	if !a.IsZero() && !b.IsZero() {
		if b.Before(a) {
			return time.Time{}, time.Time{}, fmt.Errorf("from must not be after to")
		}
		if int(b.Sub(a).Hours()/24)+1 > MaxRangeDays {
			return time.Time{}, time.Time{}, fmt.Errorf("range exceeds %d days", MaxRangeDays)
		}
	}
	return a, b, nil
}

func clampSeconds(v float64) int {
	if v <= 0 {
		return 0
	}
	if v > MaxDaySeconds {
		return MaxDaySeconds
	}
	return int(v + 0.5)
}

func parsePlayedAt(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func eventTime(ev Event, loc *time.Location) (time.Time, bool) {
	t, ok := parsePlayedAt(ev.PlayedAt)
	if !ok {
		return time.Time{}, false
	}
	return t.In(loc), true
}

func dayOf(t time.Time) string { return t.Format("2006-01-02") }

func safeArtwork(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	if len(key) != 64 {
		return ""
	}
	for _, r := range key {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return "/v1/media/artwork/" + key + ".jpg"
}

type DayStats struct {
	Date            string `json:"date"`
	DurationSeconds int    `json:"duration_seconds"`
	PlayCount       int    `json:"play_count"`
	Finalized       bool   `json:"finalized"`
	UpdatedAt       string `json:"updated_at"`
}

type DayResponse struct {
	OK                  bool       `json:"ok"`
	Timezone            string     `json:"timezone"`
	From                string     `json:"from"`
	To                  string     `json:"to"`
	TotalDurationSeconds int       `json:"total_duration_seconds"`
	TotalPlayCount      int        `json:"total_play_count"`
	Days                []DayStats `json:"days"`
}

func (s *EventStore) Days(userID, from, to, tz string, now time.Time) (DayResponse, error) {
	loc, err := LoadTimezone(tz)
	if err != nil {
		return DayResponse{}, err
	}
	if loc.String() == "" {
		loc, _ = time.LoadLocation(DefaultTimezone)
	}
	a, b, err := ValidateRange(from, to, true)
	if err != nil {
		return DayResponse{}, err
	}
	events, err := s.events(userID)
	if err != nil {
		return DayResponse{}, err
	}
	today := dayOf(now.In(loc))
	byDate := map[string]*DayStats{}
	for d := a; !d.After(b); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		byDate[key] = &DayStats{
			Date:      key,
			Finalized: key < today,
			UpdatedAt: now.In(loc).Format(time.RFC3339),
		}
	}
	for _, ev := range events {
		t, ok := eventTime(ev, loc)
		if !ok {
			continue
		}
		key := dayOf(t)
		slot := byDate[key]
		if slot == nil {
			continue
		}
		seconds := clampSeconds(ev.PlayedSeconds)
		if seconds == 0 && ev.TrackDurationSeconds > 0 {
			seconds = clampSeconds(ev.TrackDurationSeconds)
		}
		slot.DurationSeconds += seconds
		if slot.DurationSeconds > MaxDaySeconds {
			slot.DurationSeconds = MaxDaySeconds
		}
		slot.PlayCount++
		stamp := t.Format(time.RFC3339)
		if stamp > slot.UpdatedAt {
			slot.UpdatedAt = stamp
		}
	}
	out := DayResponse{
		OK:       true,
		Timezone: loc.String(),
		From:     a.Format("2006-01-02"),
		To:       b.Format("2006-01-02"),
		Days:     make([]DayStats, 0, len(byDate)),
	}
	for d := a; !d.After(b); d = d.AddDate(0, 0, 1) {
		slot := byDate[d.Format("2006-01-02")]
		out.Days = append(out.Days, *slot)
		out.TotalDurationSeconds += slot.DurationSeconds
		out.TotalPlayCount += slot.PlayCount
	}
	return out, nil
}

type HistoryItem struct {
	PlayID               string `json:"play_id"`
	PlayedAt             string `json:"played_at"`
	Date                 string `json:"date"`
	Title                string `json:"title"`
	Artist               string `json:"artist"`
	Album                string `json:"album"`
	PlayedSeconds        int    `json:"played_seconds"`
	TrackDurationSeconds int    `json:"track_duration_seconds"`
	ArtworkURL           string `json:"artwork_url"`
	Source               string `json:"source"`
}

type Pagination struct {
	Limit      int     `json:"limit"`
	NextCursor *string `json:"next_cursor"`
	HasMore    bool    `json:"has_more"`
}

type HistoryResponse struct {
	OK         bool          `json:"ok"`
	Timezone   string        `json:"timezone"`
	Items      []HistoryItem `json:"items"`
	Pagination Pagination    `json:"pagination"`
}

type historyCursor struct {
	PlayedAt string `json:"played_at"`
	PlayID   string `json:"play_id"`
}

func encodeCursor(c historyCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// ErrInvalidCursor indicates a malformed or unreadable pagination cursor.
var ErrInvalidCursor = errors.New("invalid cursor")

func decodeCursor(raw string) (historyCursor, int64, error) {
	var c historyCursor
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return c, 0, fmt.Errorf("%w: %v", ErrInvalidCursor, err)
	}
	if err := json.Unmarshal(data, &c); err != nil || c.PlayedAt == "" || c.PlayID == "" {
		return c, 0, ErrInvalidCursor
	}
	ts, ok := parsePlayedAt(c.PlayedAt)
	if !ok {
		return c, 0, ErrInvalidCursor
	}
	return c, ts.UnixNano(), nil
}

func (s *EventStore) History(userID, from, to, tz, cursor string, limit int, now time.Time) (HistoryResponse, error) {
	loc, err := LoadTimezone(tz)
	if err != nil {
		return HistoryResponse{}, err
	}
	if loc.String() == "" {
		loc, _ = time.LoadLocation(DefaultTimezone)
	}
	a, b, err := ValidateRange(from, to, false)
	if err != nil {
		return HistoryResponse{}, err
	}
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaxLimit {
		return HistoryResponse{}, fmt.Errorf("limit must be 1..%d", MaxLimit)
	}
	var after historyCursor
	var afterNS int64
	cursor = strings.TrimSpace(cursor)
	if cursor != "" {
		after, afterNS, err = decodeCursor(cursor)
		if err != nil {
			return HistoryResponse{}, ErrInvalidCursor
		}
	}
	events, err := s.events(userID)
	if err != nil {
		return HistoryResponse{}, err
	}
	out := HistoryResponse{
		OK:       true,
		Timezone: loc.String(),
		Items:    []HistoryItem{},
		Pagination: Pagination{
			Limit: limit,
		},
	}
	itemTimes := make([]time.Time, 0, limit+1)
	for _, ev := range events {
		t, ok := eventTime(ev, loc)
		if !ok {
			continue
		}
		key := dayOf(t)
		if !a.IsZero() && key < a.Format("2006-01-02") {
			continue
		}
		if !b.IsZero() && key > b.Format("2006-01-02") {
			continue
		}
		evNS := t.UnixNano()
		playID := strings.TrimSpace(ev.PlayID)
		if playID == "" {
			playID = strconv.FormatInt(evNS, 10)
		}
		if cursor != "" {
			if evNS > afterNS || (evNS == afterNS && playID >= after.PlayID) {
				continue
			}
		}
		iso := t.Format(time.RFC3339)
		if t.Nanosecond() != 0 {
			iso = t.Format(time.RFC3339Nano)
		}
		seconds := clampSeconds(ev.PlayedSeconds)
		if seconds == 0 && ev.TrackDurationSeconds > 0 {
			seconds = clampSeconds(ev.TrackDurationSeconds)
		}
		out.Items = append(out.Items, HistoryItem{
			PlayID:               playID,
			PlayedAt:             iso,
			Date:                 key,
			Title:                ev.Title,
			Artist:               ev.Artist,
			Album:                ev.Album,
			PlayedSeconds:        seconds,
			TrackDurationSeconds: clampSeconds(ev.TrackDurationSeconds),
			ArtworkURL:           safeArtwork(ev.ArtworkKey),
			Source:               ev.Source,
		})
		itemTimes = append(itemTimes, t)
		if len(out.Items) > limit {
			break
		}
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		last := out.Items[len(out.Items)-1]
		lastTime := itemTimes[len(out.Items)-1]
		next := encodeCursor(historyCursor{PlayedAt: lastTime.UTC().Format(time.RFC3339Nano), PlayID: last.PlayID})
		out.Pagination.NextCursor = &next
		out.Pagination.HasMore = true
	}
	return out, nil
}

func (s *EventStore) read(_ string) (string, error) {
	if s == nil {
		return "", errors.New("event store unavailable")
	}
	if s.Upstream != "" {
		return s.readUpstream()
	}
	if s.Path == "" {
		return "", errors.New("event store unavailable")
	}
	raw, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
