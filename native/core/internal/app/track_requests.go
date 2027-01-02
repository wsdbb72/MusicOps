package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

const (
	trackRequestMaxBatchSize        = 50
	trackRequestPollIntervalSeconds = 5
	trackRequestRetentionDays       = 30
	trackRequestPurgeGraceDays      = 90
	trackRequestReceiptPrefix       = "trrcpt_"
	trackRequestMaxIdempotencyLen   = 128
	trackRequestDefaultPageLimit    = 50
	trackRequestMaxPageLimit        = 100
	trackRequestMaxTextLen          = 300
	trackRequestMaxArtistsCount     = 32
	trackRequestMaxURLLen           = 2048
	trackRequestMaxRetryCount       = 10
)

const (
	trackStatusQueued           = "queued"
	trackStatusProcessing       = "processing"
	trackStatusNeedsReview      = "needs_review"
	trackStatusImported         = "imported"
	trackStatusAlreadyInLibrary = "already_in_library"
	trackStatusFailed           = "failed"
	trackStatusRejected         = "rejected"
)

type trackSupportedPlatform struct {
	Code    string   `json:"code"`
	Aliases []string `json:"aliases"`
}

var trackRequestSupportedPlatforms = []trackSupportedPlatform{
	{Code: "netease", Aliases: []string{"wy", "netease"}},
	{Code: "qqmusic", Aliases: []string{"tx", "qqmusic"}},
	{Code: "kugou", Aliases: []string{"kg", "kugou"}},
	{Code: "kuwo", Aliases: []string{"kw", "kuwo"}},
	{Code: "qishui", Aliases: []string{"qs", "qishui"}},
	{Code: "applemusic", Aliases: []string{"am", "applemusic"}},
	{Code: "qobuz", Aliases: []string{"qobuz"}},
}

func normalizeTrackPlatform(raw string) (string, bool) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" {
		return "", true
	}
	switch p {
	case "wy", "netease":
		return "netease", true
	case "tx", "qqmusic", "qq":
		return "qqmusic", true
	case "kg", "kugou":
		return "kugou", true
	case "kw", "kuwo":
		return "kuwo", true
	case "qs", "qishui":
		return "qishui", true
	case "am", "applemusic", "apple_music":
		return "applemusic", true
	case "qobuz":
		return "qobuz", true
	default:
		return "", false
	}
}

type trackRequestSource struct {
	Platform string `json:"platform,omitempty"`
	ID       string `json:"id,omitempty"`
}

type trackRequestInputItem struct {
	ClientItemID string              `json:"client_item_id"`
	Title        string              `json:"title"`
	Artist       string              `json:"artist"`
	Artists      []string            `json:"artists,omitempty"`
	Album        string              `json:"album,omitempty"`
	DurationMS   int64               `json:"duration_ms,omitempty"`
	Source       *trackRequestSource `json:"source,omitempty"`
	CoverURL     string              `json:"cover_url,omitempty"`
	ExactVersion bool                `json:"exact_version,omitempty"`
}

type trackRequestCreateBody struct {
	Origin string                  `json:"origin"`
	Items  []trackRequestInputItem `json:"items"`
}

type trackRequestRecord struct {
	PendingStart bool                `json:"pending_start,omitempty"`
	RequestID    string              `json:"request_id"`
	BatchID      string              `json:"batch_id"`
	UserID       string              `json:"user_id"`
	ClientItemID string              `json:"client_item_id,omitempty"`
	Origin       string              `json:"origin"`
	Title        string              `json:"title"`
	Artist       string              `json:"artist,omitempty"`
	Artists      []string            `json:"artists,omitempty"`
	Album        string              `json:"album,omitempty"`
	DurationMS   int64               `json:"duration_ms,omitempty"`
	Source       *trackRequestSource `json:"source,omitempty"`
	CoverURL     string              `json:"cover_url,omitempty"`
	ExactVersion bool                `json:"exact_version,omitempty"`
	Fingerprint  string              `json:"fingerprint,omitempty"`
	JobID        string              `json:"job_id,omitempty"`
	Status       string              `json:"status"`
	Reused       bool                `json:"reused"`
	ErrorCode    string              `json:"error_code,omitempty"`
	Message      string              `json:"message,omitempty"`
	Retryable    bool                `json:"retryable"`
	RetryCount   int                 `json:"retry_count,omitempty"`
	CreatedAt    time.Time           `json:"created_at"`
	UpdatedAt    time.Time           `json:"updated_at"`
	ExpiresAt    time.Time           `json:"expires_at"`
}

type trackRequestBatch struct {
	BatchID          string    `json:"batch_id"`
	UserID           string    `json:"user_id"`
	Origin           string    `json:"origin"`
	IdempotencyKey   string    `json:"idempotency_key,omitempty"`
	ReceiptTokenHash string    `json:"receipt_token_hash"`
	RequestIDs       []string  `json:"request_ids"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	ExpiresAt        time.Time `json:"expires_at"`
}

type trackRequestStoreFile struct {
	Version     int                            `json:"version"`
	Batches     map[string]*trackRequestBatch  `json:"batches"`
	Requests    map[string]*trackRequestRecord `json:"requests"`
	Idempotency map[string]string              `json:"idempotency"`
}

type trackRequestStore struct {
	recovering bool
	mu         sync.Mutex
	path       string
	now        func() time.Time
	// saveFail, when set, lets tests inject persistence failures portably.
	saveFail func() error
}

func newTrackRequestStore(path string, now func() time.Time) *trackRequestStore {
	if now == nil {
		now = time.Now
	}
	return &trackRequestStore{path: path, now: now}
}

func (s *trackRequestStore) loadLocked() (trackRequestStoreFile, error) {
	doc := trackRequestStoreFile{
		Version:     1,
		Batches:     map[string]*trackRequestBatch{},
		Requests:    map[string]*trackRequestRecord{},
		Idempotency: map[string]string{},
	}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, err
	}
	if doc.Batches == nil {
		doc.Batches = map[string]*trackRequestBatch{}
	}
	if doc.Requests == nil {
		doc.Requests = map[string]*trackRequestRecord{}
	}
	if doc.Idempotency == nil {
		doc.Idempotency = map[string]string{}
	}
	return doc, nil
}

func (s *trackRequestStore) saveLocked(doc trackRequestStoreFile) error {
	if s.saveFail != nil {
		if err := s.saveFail(); err != nil {
			return err
		}
	}
	now := s.now().UTC()
	purgeCutoff := now.Add(-time.Duration(trackRequestPurgeGraceDays) * 24 * time.Hour)
	for key, batchID := range doc.Idempotency {
		b, ok := doc.Batches[batchID]
		if !ok || now.After(b.ExpiresAt) {
			delete(doc.Idempotency, key)
		}
	}
	for id, b := range doc.Batches {
		if !b.ExpiresAt.IsZero() && b.ExpiresAt.Before(purgeCutoff) {
			delete(doc.Batches, id)
		}
	}
	for id, r := range doc.Requests {
		if !r.ExpiresAt.IsZero() && r.ExpiresAt.Before(purgeCutoff) {
			delete(doc.Requests, id)
		}
	}
	doc.Version = 1
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".track-requests-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

func (a *App) trackRequestsStore() *trackRequestStore {
	if a != nil {
		a.trackReqMu.Lock()
		defer a.trackReqMu.Unlock()
		if a.trackReqStore != nil {
			return a.trackReqStore
		}
	}
	dir := ""
	if a != nil {
		dir = a.Dir
	}
	if dir == "" {
		dir = os.Getenv("MUSICOPS_STATE_DIR")
	}
	if dir == "" {
		dir = "."
	}
	var now func() time.Time
	if a != nil {
		now = a.currentNow
	}
	if now == nil {
		now = defaultNow
	}
	store := newTrackRequestStore(filepath.Join(dir, "track-requests.json"), now)
	if a != nil {
		a.trackReqStore = store
	}
	return store
}

func generateRandomID(prefix string, nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func generateReceiptToken() (string, string, error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", "", err
	}
	plain := trackRequestReceiptPrefix + base64.RawURLEncoding.EncodeToString(entropy[:])
	sum := sha256.Sum256([]byte(plain))
	return plain, hex.EncodeToString(sum[:]), nil
}

func receiptTokenMatches(raw, expectedHash string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || expectedHash == "" {
		return false
	}
	sum := sha256.Sum256([]byte(raw))
	got := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedHash)) == 1
}

func extractReceiptToken(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("X-Receipt-Token")); h != "" {
		return h
	}
	return strings.TrimSpace(r.URL.Query().Get("receipt_token"))
}

// trackVersionMarkers preserves version qualifiers so Live/Remix/Acoustic/Cover
// editions never collapse onto a studio recording fingerprint or library hit.
var trackVersionKeywords = []string{
	"live", "remix", "acoustic", "instrumental", "karaoke", "demo", "cover",
	"tv size", "short ver", "radio edit", "unplugged", "orchestral", "piano ver",
	"现场", "翻唱", "伴奏", "纯音乐", "吉他版", "钢琴版", "混音", "dj版",
}

func extractVersionTokens(title, album string) string {
	combined := strings.ToLower(strings.TrimSpace(title) + " " + strings.TrimSpace(album))
	if combined == "" {
		return ""
	}
	found := make([]string, 0, 4)
	for _, kw := range trackVersionKeywords {
		if strings.Contains(combined, kw) {
			found = append(found, kw)
		}
	}
	sort.Strings(found)
	return strings.Join(found, ",")
}

func normalizeVersionSensitiveTitle(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	s = strings.Join(strings.Fields(s), " ")
	return s
}

func buildTrackFingerprint(artist, title, album string, src *trackRequestSource, exactVersion bool) string {
	ver := extractVersionTokens(title, album)
	parts := []string{
		"a:" + artistnorm.Key(artist),
		"t:" + normalizeVersionSensitiveTitle(title),
		"al:" + normalizeKey(normalizePlaylistAlbumTitle(album)),
		"v:" + ver,
	}
	if src != nil && src.Platform != "" && src.ID != "" {
		parts = append(parts, "src:"+src.Platform+":"+strings.TrimSpace(src.ID))
	}
	if exactVersion {
		parts = append(parts, "exact:1")
	}
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func validateTrackCoverURL(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > trackRequestMaxURLLen {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return scheme == "http" || scheme == "https"
}

func trackStatusIsFinal(status string) bool {
	switch status {
	case trackStatusImported, trackStatusAlreadyInLibrary, trackStatusFailed, trackStatusRejected:
		return true
	default:
		return false
	}
}

func trackStatusIsInProgress(status string) bool {
	return status == trackStatusQueued || status == trackStatusProcessing
}

// resolveLiveTrackStatus maps the underlying MusicOps workflow job family state
// into the stable third-party player status machine.
func (a *App) resolveLiveTrackStatus(rec *trackRequestRecord) (status string, final bool, retryable bool, errorCode string, message string) {
	if rec == nil {
		return trackStatusFailed, true, false, "NOT_FOUND", ""
	}
	if trackStatusIsFinal(rec.Status) {
		return rec.Status, true, rec.Retryable, rec.ErrorCode, rec.Message
	}
	if strings.TrimSpace(rec.JobID) == "" || a == nil || a.flows == nil {
		return rec.Status, trackStatusIsFinal(rec.Status), rec.Retryable, rec.ErrorCode, rec.Message
	}
	inspection, err := a.flows.Inspect(rec.JobID)
	if err != nil {
		return rec.Status, trackStatusIsFinal(rec.Status), rec.Retryable, rec.ErrorCode, rec.Message
	}
	rootID := inspection.Job.RootID
	if rootID == "" {
		rootID = inspection.Job.ID
	}
	family, err := a.flows.Family(rootID)
	if err != nil || len(family) == 0 {
		family = []workflow.Job{inspection.Job}
	}
	views := make([]jobView, 0, len(family))
	for _, job := range family {
		views = append(views, a.publicJobWithResult(job))
	}
	views = presentJobs(views)
	if a.engine != nil {
		if albums, pubErr := audiorelease.PublishedRoots(a.engine, []string{rootID}); pubErr == nil {
			views = markReleased(views, albums)
		}
	}
	summary := summarizeRootJobs(views)

	if summary.LibraryPublished {
		return trackStatusImported, true, false, "", "已入库"
	}
	switch summary.Stage {
	case "completed":
		if summary.ExecutionState == "failed" {
			return trackStatusFailed, true, true, firstNonEmpty(strings.ToUpper(summary.ErrorClass), "JOB_FAILED"), firstNonEmpty(summary.Message, summary.Headline, "入库任务失败")
		}
		return trackStatusImported, true, false, "", firstNonEmpty(summary.Headline, "已完成")
	case "needs_review":
		return trackStatusNeedsReview, false, false, firstNonEmpty(strings.ToUpper(summary.ReviewKind), "NEEDS_REVIEW"), firstNonEmpty(summary.Message, summary.Headline, "等待人工核对")
	case "failed":
		return trackStatusFailed, true, true, firstNonEmpty(strings.ToUpper(summary.ErrorClass), "JOB_FAILED"), firstNonEmpty(summary.Message, summary.Headline, "任务失败")
	case "cancelled":
		return trackStatusFailed, true, true, "JOB_CANCELLED", firstNonEmpty(summary.Message, summary.Headline, "任务已取消")
	case "skipped":
		return trackStatusFailed, true, true, "JOB_SKIPPED", firstNonEmpty(summary.Message, summary.Headline, "任务已跳过")
	case "preparing", "identifying", "queued":
		return trackStatusQueued, false, false, "", firstNonEmpty(summary.Headline, "已排队")
	default:
		return trackStatusProcessing, false, false, "", firstNonEmpty(summary.Headline, "处理中")
	}
}

type trackRequestItemView struct {
	ClientItemID string              `json:"client_item_id,omitempty"`
	RequestID    string              `json:"request_id"`
	BatchID      string              `json:"batch_id,omitempty"`
	JobID        string              `json:"job_id,omitempty"`
	Title        string              `json:"title,omitempty"`
	Artist       string              `json:"artist,omitempty"`
	Album        string              `json:"album,omitempty"`
	Source       *trackRequestSource `json:"source,omitempty"`
	Status       string              `json:"status"`
	Final        bool                `json:"final"`
	Reused       bool                `json:"reused"`
	Retryable    bool                `json:"retryable"`
	ErrorCode    string              `json:"error_code,omitempty"`
	Message      string              `json:"message,omitempty"`
	RetryCount   int                 `json:"retry_count,omitempty"`
	CreatedAt    string              `json:"created_at,omitempty"`
	UpdatedAt    string              `json:"updated_at,omitempty"`
	ExpiresAt    string              `json:"expires_at,omitempty"`
}

func (a *App) buildTrackRequestItemView(rec *trackRequestRecord, includeDetails bool) trackRequestItemView {
	status, final, retryable, errorCode, message := a.resolveLiveTrackStatus(rec)
	view := trackRequestItemView{
		ClientItemID: rec.ClientItemID,
		RequestID:    rec.RequestID,
		JobID:        rec.JobID,
		Title:        rec.Title,
		Artist:       rec.Artist,
		Status:       status,
		Final:        final,
		Reused:       rec.Reused,
		Retryable:    retryable,
		ErrorCode:    errorCode,
		Message:      message,
	}
	if includeDetails {
		view.BatchID = rec.BatchID
		view.Album = rec.Album
		view.Source = rec.Source
		view.RetryCount = rec.RetryCount
		if !rec.CreatedAt.IsZero() {
			view.CreatedAt = rec.CreatedAt.UTC().Format(time.RFC3339)
		}
		if !rec.UpdatedAt.IsZero() {
			view.UpdatedAt = rec.UpdatedAt.UTC().Format(time.RFC3339)
		}
		if !rec.ExpiresAt.IsZero() {
			view.ExpiresAt = rec.ExpiresAt.UTC().Format(time.RFC3339)
		}
	}
	return view
}

// safeTrackRequestSubjectID produces a workflow.ValidID-compliant evidence
// subject ID. Clean ASCII IDs preserve "<platform>:track:<id>"; IDs containing
// unsupported characters or exceeding the ID limit are deterministically
// normalized via a short SHA-256 hash so workflow.Start never rejects them.
func safeTrackRequestSubjectID(platform, rawID, fallback string) string {
	platform = strings.TrimSpace(platform)
	rawID = strings.TrimSpace(rawID)
	if platform != "" && rawID != "" {
		candidate := platform + ":track:" + rawID
		if workflow.ValidID(candidate) {
			return candidate
		}
		sum := sha256.Sum256([]byte(rawID))
		hashed := platform + ":track:h-" + hex.EncodeToString(sum[:12])
		if workflow.ValidID(hashed) {
			return hashed
		}
	}
	if workflow.ValidID(fallback) {
		return fallback
	}
	sum := sha256.Sum256([]byte(platform + "\x00" + rawID + "\x00" + fallback))
	return "trsub-" + hex.EncodeToString(sum[:12])
}

func isPermanentTrackStartError(err error) bool {
	return errors.Is(err, dataengine.ErrInvalidRequest)
}

type indexedTrackEntry struct {
	entry     audiorelease.Entry
	artistKey string
	album     string
	version   string
}

// trackRequestLibrarySnapshot caches one in-memory view of the local library
// index for an entire track-request batch (up to 50 tracks), avoiding 50 full
// Pebble scans per HTTP request while still verifying file presence per match.
type trackRequestLibrarySnapshot struct {
	app            *App
	loadedEntries  bool
	entriesByTitle map[string][]indexedTrackEntry
	loadedPlaylist bool
	playlistIndex  playlistLibraryIndex
}

func (a *App) newTrackRequestLibrarySnapshot() *trackRequestLibrarySnapshot {
	return &trackRequestLibrarySnapshot{app: a}
}

func (s *trackRequestLibrarySnapshot) ensureEntries() error {
	if s.loadedEntries {
		return nil
	}
	entries, err := audiorelease.ListIndexed(s.app.engine)
	if err != nil {
		return err
	}
	byTitle := make(map[string][]indexedTrackEntry, len(entries))
	for _, e := range entries {
		eArtist, eAlbum, eTitle := trackPathOf(e.File)
		if eArtist == "." {
			eArtist = ""
		}
		if eAlbum == "." {
			eAlbum = ""
		}
		titleKey := normalizeKey(eTitle)
		if titleKey == "" {
			continue
		}
		byTitle[titleKey] = append(byTitle[titleKey], indexedTrackEntry{
			entry:     e,
			artistKey: artistnorm.Key(eArtist),
			album:     eAlbum,
			version:   extractVersionTokens(eTitle, eAlbum),
		})
	}
	s.entriesByTitle = byTitle
	s.loadedEntries = true
	return nil
}

func (s *trackRequestLibrarySnapshot) contains(ctx context.Context, artist, album, title string, durationMS int64, exactVersion bool) (bool, error) {
	if s == nil || s.app == nil || s.app.engine == nil || strings.TrimSpace(title) == "" {
		return false, nil
	}
	if err := s.ensureEntries(); err != nil {
		return false, err
	}
	wantVer := extractVersionTokens(title, album)
	wantTitle := normalizeKey(title)
	wantArtist := artistnorm.Key(artist)
	var unavailable error
	for _, item := range s.entriesByTitle[wantTitle] {
		if wantArtist != "" && item.artistKey != "" && item.artistKey != wantArtist {
			continue
		}
		if wantVer != item.version {
			continue
		}
		if exactVersion && strings.TrimSpace(album) != "" && strings.TrimSpace(item.album) != "" {
			if normalizeKey(normalizePlaylistAlbumTitle(item.album)) != normalizeKey(normalizePlaylistAlbumTitle(album)) {
				continue
			}
		}
		if !item.entry.FilePresent {
			continue
		}
		unchanged, statErr := item.entry.CheckPresenceUnchanged()
		if statErr != nil {
			if !os.IsNotExist(statErr) {
				unavailable = statErr
			} else if item.entry.LibraryDir != "" {
				if _, rootErr := os.Stat(item.entry.LibraryDir); rootErr != nil {
					unavailable = rootErr
				}
			}
			continue
		}
		if unchanged {
			return true, nil
		}
	}
	if unavailable != nil {
		return false, unavailable
	}
	if wantVer != "" || exactVersion {
		return false, nil
	}
	if !s.loadedPlaylist {
		library, err := s.app.loadPlaylistLibrary()
		if err != nil {
			return false, err
		}
		s.playlistIndex = freshPlaylistVerificationIndex(library)
		s.loadedPlaylist = true
	}
	row := playlistTrack{
		Artist: artist,
		Title:  title,
		Album:  album,
	}
	if durationMS > 0 {
		row.Duration = strconv.FormatFloat(float64(durationMS)/1000.0, 'f', 3, 64)
	}
	idx := s.playlistIndex
	idx.ctx = ctx
	present, err := playlistPresenceForIndexContext(ctx, idx, []playlistTrack{row})
	return len(present) == 1 && present[0], err
}

// isTrackAlreadyInLibrary checks local library records and archive entries while
// respecting version qualifiers (Live/Remix/Acoustic/etc.) to prevent studio vs
// live mismatches.
func (a *App) isTrackAlreadyInLibrary(ctx context.Context, artist, album, title string, durationMS int64, exactVersion bool) (bool, error) {
	return a.newTrackRequestLibrarySnapshot().contains(ctx, artist, album, title, durationMS, exactVersion)
}

// One durable request attempt always maps to the same workflow, including
// recovery after Start succeeded but the acknowledgement could not be saved.
func trackAttemptID(rec *trackRequestRecord, attempt int) string {
	seed := fmt.Sprintf("%s/%s/%d", rec.RequestID, rec.Fingerprint, attempt)
	sum := sha256.Sum256([]byte(seed))
	return "trjob-" + hex.EncodeToString(sum[:16])
}

// Caller holds store.mu. Only dispatch intents already committed to disk.
func (a *App) dispatchTrackStartsLocked(store *trackRequestStore, doc trackRequestStoreFile) error {
	var failures []error
	changed := false
	now := store.now().UTC()
	for _, rec := range doc.Requests {
		if rec == nil || !rec.PendingStart {
			continue
		}
		if now.After(rec.ExpiresAt) {
			rec.PendingStart = false
			changed = true
			continue
		}
		if a.flows == nil {
			return errors.New("workflow store unavailable")
		}
		job, err := a.flows.Job(rec.JobID)
		if err == nil && job == nil {
			err = a.enqueueSingleTrackRequest(rec)
		}
		if err != nil {
			if isPermanentTrackStartError(err) {
				rec.PendingStart = false
				rec.Status = trackStatusFailed
				rec.Retryable = false
				rec.ErrorCode = "START_REJECTED"
				rec.Message = "入库任务参数校验失败，无法入队"
				rec.UpdatedAt = now
				changed = true
				continue
			}
			failures = append(failures, err)
			continue
		}
		rec.PendingStart = false
		changed = true
	}
	if changed {
		if err := store.saveLocked(doc); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// One recovery worker per store, only at startup or after a failed dispatch.
func (a *App) recoverTrackStartsLocked(store *trackRequestStore) {
	if store.recovering {
		return
	}
	store.recovering = true
	a.startBackgroundContext("track-request-recovery", func(ctx context.Context) {
		defer func() {
			store.mu.Lock()
			store.recovering = false
			store.mu.Unlock()
		}()
		for ctx.Err() == nil {
			store.mu.Lock()
			doc, err := store.loadLocked()
			if err == nil {
				err = a.dispatchTrackStartsLocked(store, doc)
			}
			store.mu.Unlock()
			if err == nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	})
}

func (a *App) saveTrackIntentsLocked(store *trackRequestStore, doc trackRequestStoreFile) error {
	if err := store.saveLocked(doc); err != nil {
		return err
	}
	if err := a.dispatchTrackStartsLocked(store, doc); err != nil {
		a.recoverTrackStartsLocked(store)
	}
	return nil
}

// enqueueSingleTrackRequest submits one track request asynchronously into the
// MusicOps workflow queue without waiting for search/download completion.
func (a *App) enqueueSingleTrackRequest(rec *trackRequestRecord) error {
	batchID, jobID := rec.BatchID, rec.JobID
	artist := strings.TrimSpace(rec.Artist)
	title := strings.TrimSpace(rec.Title)
	album := normalizePlaylistAlbumTitle(rec.Album)
	expected := title
	if album != "" {
		expected = album
	}
	sites := []string{}
	if settings, err := a.loadSiteSettings(); err == nil {
		sites = settings.EnabledSites
	}
	budget := 0
	streaming := true
	if settings, err := a.loadDownloadSettings(); err == nil {
		budget = settings.TokenBudget
		streaming = settings.StreamingEnabled
	}
	var neteaseSongID int64
	if rec.Source != nil && rec.Source.Platform == "netease" {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(rec.Source.ID), 10, 64); err == nil && parsed > 0 {
			neteaseSongID = parsed
		}
	}
	expectedDuration := 0
	if rec.DurationMS > 0 && rec.DurationMS <= 24*3600*1000 {
		expectedDuration = int((rec.DurationMS + 500) / 1000)
	}

	evPayload, _ := json.Marshal(map[string]any{
		"origin":        rec.Origin,
		"request_id":    rec.RequestID,
		"batch_id":      batchID,
		"user_id":       rec.UserID,
		"title":         title,
		"artist":        artist,
		"album":         album,
		"duration_ms":   rec.DurationMS,
		"source":        rec.Source,
		"exact_version": rec.ExactVersion,
	})
	evSum := sha256.Sum256(append([]byte(jobID+"/"), evPayload...))
	sourceName := "player"
	rawSourceID := ""
	if rec.Source != nil && rec.Source.Platform != "" {
		sourceName = rec.Source.Platform
		rawSourceID = rec.Source.ID
	}
	subjectID := safeTrackRequestSubjectID(sourceName, rawSourceID, rec.RequestID)
	identity := Identity{
		ID:                "trid" + hex.EncodeToString(evSum[:10]),
		Kind:              "api",
		Source:            sourceName,
		SubjectID:         subjectID,
		TracklistVerified: artist != "" && title != "",
		IdentityConfirmed: artist != "" && title != "",
		Payload:           string(evPayload),
	}
	plan := SearchPlan{
		RootJobID:        jobID,
		Scene:            "expand",
		TrackOnly:        true,
		NeteaseTrackOnly: album == "" || isHotSlowCompilationAlbum(album),
		NeteaseSongID:    neteaseSongID,
		PlaylistTrack:    title,
		ExpectedDuration: expectedDuration,
		Query:            strings.TrimSpace(artist + " " + title),
		ExpectedTitle:    expected,
		ExpectedArtist:   artist,
		EnabledSites:     sites,
		StreamingEnabled: streaming,
		Budget:           budget,
		Identity:         identity,
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	label := title
	if artist != "" {
		label = artist + " - " + title
	}
	label = truncateUTF8Bytes(label, 500)
	if _, err := a.flows.Start(boundedReviewRequestID("start-"+jobID), workflow.Start{
		JobID:    jobID,
		BatchID:  batchID,
		Scene:    "expand",
		Stage:    "identifying",
		Label:    label,
		Priority: workflowPriorityUserRequest,
		Payload:  raw,
		Evidence: []workflow.EvidenceInput{plan.evidence()},
		NowNS:    a.now().UnixNano(),
	}); err != nil {
		return err
	}
	return nil
}

// openTrackRequestsMe handles GET /v1/open/track-requests/me.
func (a *App) openTrackRequestsMe(w http.ResponseWriter, r *http.Request) {
	profile := listening.ProfileFrom(r)
	if profile.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "AUTH_REQUIRED", "error": "缺少有效的个人订阅令牌"})
		return
	}
	if !profile.HasAnyScope(listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"code":  "FORBIDDEN_SCOPE",
			"field": "scopes",
			"error": "当前个人令牌缺少播放器订阅权限（需要 track_requests:read 或 track_requests:write）",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"user": map[string]any{
			"user_id":      profile.UserID,
			"username":     profile.Username,
			"display_name": profile.DisplayName,
		},
		"user_id":               profile.UserID,
		"username":              profile.Username,
		"scopes":                profile.EffectiveScopes(),
		"max_batch_size":        trackRequestMaxBatchSize,
		"poll_interval_seconds": trackRequestPollIntervalSeconds,
		"retention_days":        trackRequestRetentionDays,
		"rate_limit": map[string]any{
			"requests_per_minute": listening.RateLimitRequests,
		},
		"supported_platforms": trackRequestSupportedPlatforms,
	})
}

// openCreateTrackRequests handles POST /v1/open/track-requests.
func (a *App) openCreateTrackRequests(w http.ResponseWriter, r *http.Request) {
	profile := listening.ProfileFrom(r)
	if profile.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "AUTH_REQUIRED", "error": "缺少有效的个人订阅令牌"})
		return
	}
	if !profile.HasScope(listening.ScopeTrackRequestsWrite) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"code":  "FORBIDDEN_SCOPE",
			"field": "scopes",
			"error": "当前个人令牌缺少 track_requests:write 权限",
		})
		return
	}
	var body trackRequestCreateBody
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "请求体 JSON 无效"})
		return
	}
	origin := strings.TrimSpace(body.Origin)
	if origin == "" {
		origin = "now_playing"
	}
	if origin != "now_playing" && origin != "playlist_import" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "origin", "error": "origin 仅支持 now_playing 或 playlist_import"})
		return
	}
	if len(body.Items) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "items", "error": "items 不能为空"})
		return
	}
	if len(body.Items) > trackRequestMaxBatchSize {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":             false,
			"code":           "BATCH_TOO_LARGE",
			"field":          "items",
			"max_batch_size": trackRequestMaxBatchSize,
			"error":          fmt.Sprintf("单批最多提交 %d 首曲目", trackRequestMaxBatchSize),
		})
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idemKey) > trackRequestMaxIdempotencyLen {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "Idempotency-Key", "error": "Idempotency-Key 过长"})
		return
	}

	store := a.trackRequestsStore()
	now := a.now().UTC()
	expiresAt := now.Add(time.Duration(trackRequestRetentionDays) * 24 * time.Hour)

	// Fast-path idempotent replay check before running read-only library lookups.
	if idemKey != "" {
		compositeKey := profile.UserID + "\x00" + idemKey
		store.mu.Lock()
		doc, err := store.loadLocked()
		store.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE", "error": "请求记录存储不可用"})
			return
		}
		if existingBatchID, ok := doc.Idempotency[compositeKey]; ok {
			if batch, exists := doc.Batches[existingBatchID]; exists && batch.UserID == profile.UserID && !now.After(batch.ExpiresAt) {
				items, summary := a.buildCreateResponseForBatch(doc, batch)
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":                    true,
					"batch_id":              batch.BatchID,
					"origin":                batch.Origin,
					"idempotent_replay":     true,
					"poll_interval_seconds": trackRequestPollIntervalSeconds,
					"expires_at":            batch.ExpiresAt.UTC().Format(time.RFC3339),
					"summary":               summary,
					"items":                 items,
				})
				return
			}
		}
	}

	// Pre-validate items and perform read-only library existence checks outside store.mu.
	type preparedTrackItem struct {
		clientItemID string
		title        string
		artist       string
		cleanArtists []string
		album        string
		durationMS   int64
		source       *trackRequestSource
		coverURL     string
		exactVersion bool
		fingerprint  string
		rejectCode   string
		rejectMsg    string
		inLibrary    bool
	}
	prepared := make([]preparedTrackItem, len(body.Items))
	librarySnapshot := a.newTrackRequestLibrarySnapshot()
	for idx, item := range body.Items {
		title := strings.TrimSpace(item.Title)
		artist := strings.TrimSpace(item.Artist)
		cleanArtists := make([]string, 0, len(item.Artists))
		artistElemTooLong := false
		for _, ar := range item.Artists {
			if trimmed := strings.TrimSpace(ar); trimmed != "" {
				if utf8.RuneCountInString(trimmed) > trackRequestMaxTextLen {
					artistElemTooLong = true
				}
				cleanArtists = append(cleanArtists, trimmed)
			}
		}
		if artist == "" && len(cleanArtists) > 0 {
			artist = strings.Join(cleanArtists, " / ")
		}
		album := strings.TrimSpace(item.Album)
		coverURL := strings.TrimSpace(item.CoverURL)
		var normSource *trackRequestSource
		platformValid := true
		if item.Source != nil {
			normPlat, ok := normalizeTrackPlatform(item.Source.Platform)
			if !ok {
				platformValid = false
			} else if normPlat != "" || strings.TrimSpace(item.Source.ID) != "" {
				normSource = &trackRequestSource{
					Platform: normPlat,
					ID:       strings.TrimSpace(item.Source.ID),
				}
			}
		}

		p := preparedTrackItem{
			clientItemID: strings.TrimSpace(item.ClientItemID),
			title:        title,
			artist:       artist,
			cleanArtists: cleanArtists,
			album:        album,
			durationMS:   item.DurationMS,
			source:       normSource,
			coverURL:     coverURL,
			exactVersion: item.ExactVersion,
		}
		hasSourceID := normSource != nil && normSource.Platform != "" && normSource.ID != ""
		switch {
		case title == "":
			p.rejectCode = "MISSING_TITLE"
			p.rejectMsg = "缺少曲目标题 title"
		case utf8.RuneCountInString(title) > trackRequestMaxTextLen:
			p.rejectCode = "FIELD_TOO_LONG"
			p.rejectMsg = fmt.Sprintf("title 超过 %d 字符上限", trackRequestMaxTextLen)
		case len(item.Artists) > trackRequestMaxArtistsCount:
			p.rejectCode = "TOO_MANY_ARTISTS"
			p.rejectMsg = fmt.Sprintf("artists 数量超过 %d 上限", trackRequestMaxArtistsCount)
		case artistElemTooLong || utf8.RuneCountInString(artist) > trackRequestMaxTextLen:
			p.rejectCode = "FIELD_TOO_LONG"
			p.rejectMsg = fmt.Sprintf("artist 超过 %d 字符上限", trackRequestMaxTextLen)
		case utf8.RuneCountInString(album) > trackRequestMaxTextLen:
			p.rejectCode = "FIELD_TOO_LONG"
			p.rejectMsg = fmt.Sprintf("album 超过 %d 字符上限", trackRequestMaxTextLen)
		case !validateTrackCoverURL(coverURL):
			p.rejectCode = "INVALID_COVER_URL"
			p.rejectMsg = "cover_url 仅支持 http:// 或 https:// 地址"
		case !platformValid:
			p.rejectCode = "UNSUPPORTED_PLATFORM"
			p.rejectMsg = "不支持的来源平台"
		case normSource != nil && (utf8.RuneCountInString(normSource.ID) > trackRequestMaxTextLen || strings.ContainsAny(normSource.ID, "\x00\r\n")):
			p.rejectCode = "INVALID_SOURCE_ID"
			p.rejectMsg = fmt.Sprintf("source.id 格式无效或超过 %d 字符上限", trackRequestMaxTextLen)
		case artist == "" && !hasSourceID:
			p.rejectCode = "MISSING_ARTIST_OR_SOURCE"
			p.rejectMsg = "至少需要提供歌手（artist/artists）或有效的来源平台与曲目 ID"
		default:
			p.fingerprint = buildTrackFingerprint(artist, title, album, normSource, item.ExactVersion)
			var checkErr error
			p.inLibrary, checkErr = librarySnapshot.contains(r.Context(), artist, album, title, item.DurationMS, item.ExactVersion)
			if checkErr != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE", "error": "暂时无法核验曲库，请稍后重试"})
				return
			}
		}
		prepared[idx] = p
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	doc, err := store.loadLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE", "error": "请求记录存储不可用"})
		return
	}

	// Idempotent replay double-check under lock for concurrent identical requests.
	if idemKey != "" {
		compositeKey := profile.UserID + "\x00" + idemKey
		if existingBatchID, ok := doc.Idempotency[compositeKey]; ok {
			if batch, exists := doc.Batches[existingBatchID]; exists && batch.UserID == profile.UserID && !now.After(batch.ExpiresAt) {
				items, summary := a.buildCreateResponseForBatch(doc, batch)
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":                    true,
					"batch_id":              batch.BatchID,
					"origin":                batch.Origin,
					"idempotent_replay":     true,
					"poll_interval_seconds": trackRequestPollIntervalSeconds,
					"expires_at":            batch.ExpiresAt.UTC().Format(time.RFC3339),
					"summary":               summary,
					"items":                 items,
				})
				return
			}
		}
	}

	// Build active in-flight fingerprint index for deduplication.
	// Skip already-persisted terminal records and write back newly observed
	// terminal states so saveLocked persists them and avoids repeated lookups.
	inFlightByFP := map[string]*trackRequestRecord{}
	for _, existing := range doc.Requests {
		if existing == nil || existing.Fingerprint == "" || existing.JobID == "" {
			continue
		}
		if now.After(existing.ExpiresAt) {
			continue
		}
		if trackStatusIsFinal(existing.Status) {
			continue
		}
		st, final, retryable, errCode, msg := a.resolveLiveTrackStatus(existing)
		if final {
			existing.Status = st
			existing.Retryable = retryable
			existing.ErrorCode = errCode
			existing.Message = msg
			existing.UpdatedAt = now
			continue
		}
		if trackStatusIsInProgress(st) {
			if prev, exists := inFlightByFP[existing.Fingerprint]; !exists || existing.CreatedAt.After(prev.CreatedAt) {
				inFlightByFP[existing.Fingerprint] = existing
			}
		}
	}

	batchID, err := generateRandomID("trb_", 8)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "INTERNAL_ERROR"})
		return
	}
	receiptPlain, receiptHash, err := generateReceiptToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "INTERNAL_ERROR"})
		return
	}

	batch := &trackRequestBatch{
		BatchID:          batchID,
		UserID:           profile.UserID,
		Origin:           origin,
		IdempotencyKey:   idemKey,
		ReceiptTokenHash: receiptHash,
		RequestIDs:       make([]string, 0, len(body.Items)),
		CreatedAt:        now,
		UpdatedAt:        now,
		ExpiresAt:        expiresAt,
	}

	summary := map[string]int{
		"total":              len(body.Items),
		"accepted":           0,
		"already_in_library": 0,
		"in_progress":        0,
		"rejected":           0,
	}
	respItems := make([]trackRequestItemView, 0, len(body.Items))

	for idx, p := range prepared {
		reqID, idErr := generateRandomID("trq_", 8)
		if idErr != nil {
			reqID = fmt.Sprintf("trq_%s_%d", batchID, idx)
		}

		rec := &trackRequestRecord{
			RequestID:    reqID,
			BatchID:      batchID,
			UserID:       profile.UserID,
			ClientItemID: p.clientItemID,
			Origin:       origin,
			Title:        p.title,
			Artist:       p.artist,
			Artists:      p.cleanArtists,
			Album:        p.album,
			DurationMS:   p.durationMS,
			Source:       p.source,
			CoverURL:     p.coverURL,
			ExactVersion: p.exactVersion,
			Fingerprint:  p.fingerprint,
			CreatedAt:    now,
			UpdatedAt:    now,
			ExpiresAt:    expiresAt,
		}

		switch {
		case p.rejectCode != "":
			rec.Status = trackStatusRejected
			rec.ErrorCode = p.rejectCode
			rec.Message = p.rejectMsg
			rec.Retryable = false
			summary["rejected"]++
		case p.inLibrary:
			rec.Status = trackStatusAlreadyInLibrary
			rec.Reused = false
			rec.Retryable = false
			rec.Message = "曲库中已存在同版本音轨"
			summary["already_in_library"]++
		default:
			if existing, ok := inFlightByFP[rec.Fingerprint]; ok {
				liveStatus, _, _, _, liveMsg := a.resolveLiveTrackStatus(existing)
				if !trackStatusIsInProgress(liveStatus) {
					liveStatus = trackStatusQueued
				}
				rec.JobID = existing.JobID
				rec.Status = liveStatus
				rec.Reused = true
				rec.Retryable = false
				rec.Message = firstNonEmpty(liveMsg, "已复用在途入库任务")
				summary["in_progress"]++
			} else {
				rec.JobID = trackAttemptID(rec, 0)
				rec.PendingStart = true
				rec.Status = trackStatusQueued
				rec.Message = "已加入入库队列"
				inFlightByFP[rec.Fingerprint] = rec
				summary["accepted"]++
			}
		}

		doc.Requests[reqID] = rec
		batch.RequestIDs = append(batch.RequestIDs, reqID)
		respItems = append(respItems, trackRequestItemView{
			ClientItemID: rec.ClientItemID,
			RequestID:    rec.RequestID,
			JobID:        rec.JobID,
			Title:        rec.Title,
			Artist:       rec.Artist,
			Status:       rec.Status,
			Final:        trackStatusIsFinal(rec.Status),
			Reused:       rec.Reused,
			Retryable:    rec.Retryable,
			ErrorCode:    rec.ErrorCode,
			Message:      rec.Message,
		})
	}

	doc.Batches[batchID] = batch
	if idemKey != "" {
		doc.Idempotency[profile.UserID+"\x00"+idemKey] = batchID
	}
	if err := a.saveTrackIntentsLocked(store, doc); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE", "error": "保存请求记录失败"})
		return
	}
	for i, reqID := range batch.RequestIDs {
		if rec := doc.Requests[reqID]; rec != nil && i < len(respItems) {
			respItems[i].Status = rec.Status
			respItems[i].Final = trackStatusIsFinal(rec.Status)
			respItems[i].Retryable = rec.Retryable
			respItems[i].ErrorCode = rec.ErrorCode
			respItems[i].Message = rec.Message
		}
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":                    true,
		"batch_id":              batchID,
		"receipt_token":         receiptPlain,
		"origin":                origin,
		"idempotent_replay":     false,
		"poll_interval_seconds": trackRequestPollIntervalSeconds,
		"expires_at":            expiresAt.Format(time.RFC3339),
		"summary":               summary,
		"items":                 respItems,
	})
}

func (a *App) buildCreateResponseForBatch(doc trackRequestStoreFile, batch *trackRequestBatch) ([]trackRequestItemView, map[string]int) {
	summary := map[string]int{
		"total":              len(batch.RequestIDs),
		"accepted":           0,
		"already_in_library": 0,
		"in_progress":        0,
		"rejected":           0,
	}
	items := make([]trackRequestItemView, 0, len(batch.RequestIDs))
	for _, reqID := range batch.RequestIDs {
		rec, ok := doc.Requests[reqID]
		if !ok || rec == nil {
			continue
		}
		view := a.buildTrackRequestItemView(rec, false)
		items = append(items, view)
		switch {
		case rec.Status == trackStatusAlreadyInLibrary:
			summary["already_in_library"]++
		case rec.Status == trackStatusRejected || (rec.Status == trackStatusFailed && strings.TrimSpace(rec.JobID) == ""):
			summary["rejected"]++
		case rec.Reused:
			summary["in_progress"]++
		default:
			summary["accepted"]++
		}
	}
	return items, summary
}

// openGetTrackRequest handles GET /v1/open/track-requests/{request_id}.
func (a *App) openGetTrackRequest(w http.ResponseWriter, r *http.Request) {
	profile := listening.ProfileFrom(r)
	if profile.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "AUTH_REQUIRED"})
		return
	}
	if !profile.HasAnyScope(listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_SCOPE", "error": "当前个人令牌无权访问播放器请求接口"})
		return
	}
	reqID := strings.TrimSpace(r.PathValue("request_id"))
	if reqID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "request_id"})
		return
	}

	store := a.trackRequestsStore()
	now := a.now().UTC()
	store.mu.Lock()
	doc, err := store.loadLocked()
	store.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE"})
		return
	}
	rec, exists := doc.Requests[reqID]
	if !exists || rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": "未找到该请求记录"})
		return
	}
	if rec.UserID != profile.UserID {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_OWNER", "error": "无权查看他人的请求记录"})
		return
	}
	if !profile.HasScope(listening.ScopeTrackRequestsRead) {
		batch := doc.Batches[rec.BatchID]
		if batch == nil || !receiptTokenMatches(extractReceiptToken(r), batch.ReceiptTokenHash) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_SCOPE", "error": "缺少 track_requests:read 权限或有效的 receipt_token"})
			return
		}
	}
	if !rec.ExpiresAt.IsZero() && now.After(rec.ExpiresAt) {
		writeJSON(w, http.StatusGone, map[string]any{"ok": false, "code": "EXPIRED", "error": "该请求记录已超过 30 天保留期"})
		return
	}

	view := a.buildTrackRequestItemView(rec, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"request_id":     view.RequestID,
		"batch_id":       view.BatchID,
		"client_item_id": view.ClientItemID,
		"job_id":         view.JobID,
		"title":          view.Title,
		"artist":         view.Artist,
		"album":          view.Album,
		"source":         view.Source,
		"status":         view.Status,
		"final":          view.Final,
		"reused":         view.Reused,
		"retryable":      view.Retryable,
		"error_code":     view.ErrorCode,
		"message":        view.Message,
		"retry_count":    view.RetryCount,
		"created_at":     view.CreatedAt,
		"updated_at":     view.UpdatedAt,
		"expires_at":     view.ExpiresAt,
	})
}

// openGetTrackRequestBatch handles GET /v1/open/track-request-batches/{batch_id}.
func (a *App) openGetTrackRequestBatch(w http.ResponseWriter, r *http.Request) {
	profile := listening.ProfileFrom(r)
	if profile.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "AUTH_REQUIRED"})
		return
	}
	if !profile.HasAnyScope(listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_SCOPE", "error": "当前个人令牌无权访问播放器请求接口"})
		return
	}
	batchID := strings.TrimSpace(r.PathValue("batch_id"))
	if batchID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "batch_id"})
		return
	}
	limit := trackRequestDefaultPageLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > trackRequestMaxPageLimit {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "limit", "error": "limit 必须在 1..100 之间"})
			return
		}
		limit = parsed
	}
	offset := 0
	if rawOffset := strings.TrimSpace(r.URL.Query().Get("offset")); rawOffset != "" {
		parsed, err := strconv.Atoi(rawOffset)
		if err != nil || parsed < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "offset", "error": "offset 必须为非负整数"})
			return
		}
		offset = parsed
	}

	store := a.trackRequestsStore()
	now := a.now().UTC()
	store.mu.Lock()
	doc, err := store.loadLocked()
	store.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE"})
		return
	}
	batch, exists := doc.Batches[batchID]
	if !exists || batch == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": "未找到该批次记录"})
		return
	}
	if batch.UserID != profile.UserID {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_OWNER", "error": "无权查看他人的批次记录"})
		return
	}
	if !profile.HasScope(listening.ScopeTrackRequestsRead) && !receiptTokenMatches(extractReceiptToken(r), batch.ReceiptTokenHash) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_SCOPE", "error": "缺少 track_requests:read 权限或有效的 receipt_token"})
		return
	}
	if !batch.ExpiresAt.IsZero() && now.After(batch.ExpiresAt) {
		writeJSON(w, http.StatusGone, map[string]any{"ok": false, "code": "EXPIRED", "error": "该批次记录已超过 30 天保留期"})
		return
	}

	summary := map[string]int{
		"total":              0,
		"queued":             0,
		"processing":         0,
		"needs_review":       0,
		"imported":           0,
		"already_in_library": 0,
		"failed":             0,
		"rejected":           0,
	}
	allViews := make([]trackRequestItemView, 0, len(batch.RequestIDs))
	allFinal := true
	for _, reqID := range batch.RequestIDs {
		rec, ok := doc.Requests[reqID]
		if !ok || rec == nil {
			continue
		}
		view := a.buildTrackRequestItemView(rec, true)
		allViews = append(allViews, view)
		summary["total"]++
		if _, known := summary[view.Status]; known {
			summary[view.Status]++
		}
		if !view.Final {
			allFinal = false
		}
	}

	total := len(allViews)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	pageItems := allViews[start:end]
	hasMore := end < total
	var nextOffset any
	if hasMore {
		nextOffset = end
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"batch_id":              batch.BatchID,
		"origin":                batch.Origin,
		"completed":             allFinal,
		"poll_interval_seconds": trackRequestPollIntervalSeconds,
		"created_at":            batch.CreatedAt.UTC().Format(time.RFC3339),
		"expires_at":            batch.ExpiresAt.UTC().Format(time.RFC3339),
		"summary":               summary,
		"items":                 pageItems,
		"limit":                 limit,
		"offset":                offset,
		"has_more":              hasMore,
		"next_offset":           nextOffset,
	})
}

// openRetryTrackRequest handles POST /v1/open/track-requests/{request_id}/retry.
func (a *App) openRetryTrackRequest(w http.ResponseWriter, r *http.Request) {
	profile := listening.ProfileFrom(r)
	if profile.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "AUTH_REQUIRED"})
		return
	}
	if !profile.HasScope(listening.ScopeTrackRequestsWrite) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_SCOPE", "error": "当前个人令牌缺少 track_requests:write 权限"})
		return
	}
	reqID := strings.TrimSpace(r.PathValue("request_id"))
	if reqID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "field": "request_id"})
		return
	}

	store := a.trackRequestsStore()
	now := a.now().UTC()
	store.mu.Lock()
	defer store.mu.Unlock()
	doc, err := store.loadLocked()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE"})
		return
	}
	rec, exists := doc.Requests[reqID]
	if !exists || rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "NOT_FOUND", "error": "未找到该请求记录"})
		return
	}
	if rec.UserID != profile.UserID {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "FORBIDDEN_OWNER", "error": "无权重试他人的请求"})
		return
	}
	if !rec.ExpiresAt.IsZero() && now.After(rec.ExpiresAt) {
		writeJSON(w, http.StatusGone, map[string]any{"ok": false, "code": "EXPIRED", "error": "该请求记录已超过 30 天保留期"})
		return
	}

	liveStatus, _, retryable, _, _ := a.resolveLiveTrackStatus(rec)
	if liveStatus != trackStatusFailed || !retryable {
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":     false,
			"code":   "RETRY_NOT_ALLOWED",
			"status": liveStatus,
			"error":  "仅允许对 failed 且 retryable=true 的单项执行重试",
		})
		return
	}
	if rec.RetryCount >= trackRequestMaxRetryCount {
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":          false,
			"code":        "RETRY_LIMIT_EXCEEDED",
			"retry_count": rec.RetryCount,
			"max_retries": trackRequestMaxRetryCount,
			"error":       fmt.Sprintf("已达到最大重试次数上限（%d 次）", trackRequestMaxRetryCount),
		})
		return
	}

	prevJobID := rec.JobID
	nextAttempt := rec.RetryCount + 1
	newJobID := trackAttemptID(rec, nextAttempt)
	rec.PendingStart = true
	rec.JobID = newJobID
	rec.Status = trackStatusQueued
	rec.Reused = false
	rec.Retryable = false
	rec.ErrorCode = ""
	rec.Message = "已重新加入入库队列"
	rec.RetryCount = nextAttempt
	rec.UpdatedAt = now
	doc.Requests[reqID] = rec
	if batch := doc.Batches[rec.BatchID]; batch != nil {
		batch.UpdatedAt = now
	}
	if err := a.saveTrackIntentsLocked(store, doc); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STORE_UNAVAILABLE"})
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":              true,
		"request_id":      rec.RequestID,
		"batch_id":        rec.BatchID,
		"job_id":          newJobID,
		"previous_job_id": prevJobID,
		"status":          trackStatusQueued,
		"final":           false,
		"retryable":       false,
		"retry_count":     rec.RetryCount,
	})
}
