package app

// Playlist enqueue: turn a fetched playlist into work the pipeline can run.
//
// The pipeline is album oriented: a job confirms a catalogue identity, then
// searches the trackers, then downloads the release and publishes it. A
// playlist row therefore becomes an *album* job for the album that row belongs
// to, which is also what the user asks for: if the library already holds part
// of that album, running the job fills in the rest.
//
// Two things are decided before a job starts:
//   - dedupe: a row whose track is already in the library starts nothing;
//   - album grouping: 12 rows from one album become one job, not twelve.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wsdbb72/MusicOps/native/core/internal/artistnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	mediatextnorm "github.com/wsdbb72/MusicOps/native/core/internal/media/textnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/musicbrainz"
	"github.com/wsdbb72/MusicOps/native/core/internal/textnorm"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

const hotSlowCompilationAlbum = "最新热歌慢摇"
const hotSlowCompilationArtist = "群星"

// normalizePlaylistAlbumTitle folds the numbered "最新热歌慢摇" source volumes
// back to the single compilation title users see in their library.
func normalizePlaylistAlbumTitle(album string) string {
	value := strings.TrimSpace(album)
	if !strings.HasPrefix(value, hotSlowCompilationAlbum) {
		return value
	}
	suffix := strings.TrimSpace(strings.TrimPrefix(value, hotSlowCompilationAlbum))
	if suffix == "" {
		return hotSlowCompilationAlbum
	}
	for _, r := range suffix {
		if (r < '0' || r > '9') && (r < '０' || r > '９') {
			return value
		}
	}
	return hotSlowCompilationAlbum
}

func normalizePlaylistAlbumPlan(plan *SearchPlan) {
	if plan == nil {
		return
	}
	original := plan.ExpectedTitle
	plan.ExpectedTitle = normalizePlaylistAlbumTitle(original)
	if plan.ExpectedTitle == hotSlowCompilationAlbum {
		plan.AlbumArtist = hotSlowCompilationArtist
	}
}

func isHotSlowCompilationAlbum(album string) bool {
	return normalizePlaylistAlbumTitle(album) == hotSlowCompilationAlbum
}

type playlistEnqueueOptions struct {
	// AlbumCompletion groups rows by album and starts one album job per
	// album, so a partially present album is completed rather than patched
	// track by track.
	AlbumCompletion bool
	NeteaseOnly     bool
	// VerifyFiles opts into synchronous size/time checks against the audio
	// disk. Automatic playlist ingestion uses the durable index snapshot.
	VerifyFiles bool
	// CatalogBaseURL is a test seam (loopback only); empty uses MusicBrainz.
	CatalogBaseURL string
	// Priority overrides the workflow priority for created track jobs. Zero
	// uses workflowPriorityDefault (historical/batch import) so callers such
	// as chart and hot-playlist imports can pass a higher tier.
	Priority int
}

func (o playlistEnqueueOptions) effectivePriority() int {
	if o.Priority <= 0 {
		return workflowPriorityDefault
	}
	return o.Priority
}

type playlistEnqueueReport struct {
	Created    []string `json:"created"`
	Reused     []string `json:"reused,omitempty"`
	Skipped    []string `json:"skipped"`
	Duplicates []string `json:"duplicates,omitempty"`
	Unmatched  []string `json:"unmatched"`
	Albums     int      `json:"albums"`
	Tracks     int      `json:"tracks"`
}

type playlistAlbumState uint8

const (
	playlistAlbumUnknown playlistAlbumState = iota
	playlistAlbumIncomplete
	playlistAlbumComplete
)

// Index only candidate names. Verify bytes lazily for playlist matches.
type playlistLibraryIndex struct {
	ctx              context.Context
	engine           *dataengine.Engine
	tracks           map[[3]string][]string
	albums           map[[2]string][]string
	titleCandidates  map[string][]string
	albumMembers     map[string][]string
	albumTailMembers map[string][]string
	verified         map[string]bool
	tagTitles        map[[2]string]map[string]bool
	compilationTags  map[string]map[[2]string]bool
	albumGaps        map[[2]string]bool
	records          map[string]audiorelease.Entry
	paths            map[string]string
	scanRoot         string
	scanFiles        map[string]cachedLibraryScan
	pendingSnapshots map[string]audiorelease.VerifiedPresence
	presence         *playlistPresenceCache
	metadata         *playlistMetadataCache
	signature        string
	// useIndexSnapshot keeps playlist decisions on the durable catalogue and
	// maintenance scan instead of statting thousands of files synchronously.
	useIndexSnapshot bool
}

type playlistPresenceResult struct {
	unchanged bool
	snapshot  *audiorelease.VerifiedPresence
}

type playlistPresenceFlight struct {
	done      chan struct{}
	unchanged bool
	cacheable bool
}

// playlistPresenceCache lets workers share verification results. A common
// title can have many candidate files, and without single-flight
// deduplication each worker hashed the same unchanged recording again.
type playlistPresenceCache struct {
	mu      sync.Mutex
	results map[string]playlistPresenceResult
	flights map[string]*playlistPresenceFlight
	pending map[string]audiorelease.VerifiedPresence
}

func newPlaylistPresenceCache() *playlistPresenceCache {
	return &playlistPresenceCache{
		results: map[string]playlistPresenceResult{},
		flights: map[string]*playlistPresenceFlight{},
		pending: map[string]audiorelease.VerifiedPresence{},
	}
}

func (cache *playlistPresenceCache) verify(id string, compute func() (playlistPresenceResult, bool)) bool {
	for {
		cache.mu.Lock()
		if result, found := cache.results[id]; found {
			cache.mu.Unlock()
			return result.unchanged
		}
		if flight, found := cache.flights[id]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.unchanged
			}
			continue
		}
		flight := &playlistPresenceFlight{done: make(chan struct{})}
		cache.flights[id] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.unchanged = result.unchanged
		flight.cacheable = cacheable
		if cacheable {
			cache.results[id] = result
			if result.snapshot != nil {
				cache.pending[id] = *result.snapshot
			}
		}
		delete(cache.flights, id)
		close(flight.done)
		cache.mu.Unlock()
		return result.unchanged
	}
}

func (cache *playlistPresenceCache) takePending() []audiorelease.VerifiedPresence {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.pending) == 0 {
		return nil
	}
	items := make([]audiorelease.VerifiedPresence, 0, len(cache.pending))
	for _, item := range cache.pending {
		items = append(items, item)
	}
	cache.pending = map[string]audiorelease.VerifiedPresence{}
	return items
}

// restorePending puts a failed batch back into the durable-verification queue.
// StampVerifiedPresences is idempotent, so records already written before a
// later batch error can be retried safely on the next flush.
func (cache *playlistPresenceCache) restorePending(items []audiorelease.VerifiedPresence) {
	if cache == nil || len(items) == 0 {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.pending == nil {
		cache.pending = map[string]audiorelease.VerifiedPresence{}
	}
	for _, item := range items {
		if _, exists := cache.pending[item.RequestID]; !exists {
			cache.pending[item.RequestID] = item
		}
	}
}

type playlistRecordingTags struct {
	artists         []string
	albumArtist     string
	album           string
	title           string
	duration        float64
	trackTotal      int
	trackTotalKnown bool
}

type playlistRecordingFlight struct {
	done      chan struct{}
	tags      playlistRecordingTags
	cacheable bool
}

type playlistDerivedPairKey struct {
	snapshot bool
	key      [2]string
}

type playlistDerivedAlbumKey struct {
	snapshot bool
	album    string
}

type playlistValueFlight[T any] struct {
	done      chan struct{}
	value     T
	cacheable bool
}

// playlistMetadataCache memoizes embedded tags and derived album views. A
// compilation album can contain thousands of files, so repeated previews must
// not open and parse every candidate again during the cache window.
type playlistMetadataCache struct {
	mu                 sync.Mutex
	recordings         map[string]playlistRecordingTags
	recordingFlights   map[string]*playlistRecordingFlight
	tagTitles          map[playlistDerivedPairKey]map[string]bool
	tagTitlesFlights   map[playlistDerivedPairKey]*playlistValueFlight[map[string]bool]
	compilation        map[playlistDerivedAlbumKey]map[[2]string]bool
	compilationFlights map[playlistDerivedAlbumKey]*playlistValueFlight[map[[2]string]bool]
	albumGaps          map[playlistDerivedPairKey]bool
	albumGapFlights    map[playlistDerivedPairKey]*playlistValueFlight[bool]
	albumStates        map[playlistDerivedPairKey]playlistAlbumState
	albumStateFlights  map[playlistDerivedPairKey]*playlistValueFlight[playlistAlbumState]
	trackTotals        map[string]int
	trackTotalFlights  map[string]*playlistValueFlight[int]
}

func newPlaylistMetadataCache() *playlistMetadataCache {
	return &playlistMetadataCache{
		recordings:         map[string]playlistRecordingTags{},
		recordingFlights:   map[string]*playlistRecordingFlight{},
		tagTitles:          map[playlistDerivedPairKey]map[string]bool{},
		tagTitlesFlights:   map[playlistDerivedPairKey]*playlistValueFlight[map[string]bool]{},
		compilation:        map[playlistDerivedAlbumKey]map[[2]string]bool{},
		compilationFlights: map[playlistDerivedAlbumKey]*playlistValueFlight[map[[2]string]bool]{},
		albumGaps:          map[playlistDerivedPairKey]bool{},
		albumGapFlights:    map[playlistDerivedPairKey]*playlistValueFlight[bool]{},
		albumStates:        map[playlistDerivedPairKey]playlistAlbumState{},
		albumStateFlights:  map[playlistDerivedPairKey]*playlistValueFlight[playlistAlbumState]{},
		trackTotals:        map[string]int{},
		trackTotalFlights:  map[string]*playlistValueFlight[int]{},
	}
}

func (cache *playlistMetadataCache) recording(path string, compute func() (playlistRecordingTags, bool)) playlistRecordingTags {
	for {
		cache.mu.Lock()
		if result, found := cache.recordings[path]; found {
			cache.mu.Unlock()
			return result
		}
		if flight, found := cache.recordingFlights[path]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.tags
			}
			continue
		}
		flight := &playlistRecordingFlight{done: make(chan struct{})}
		cache.recordingFlights[path] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.tags = result
		flight.cacheable = cacheable
		if cacheable {
			cache.recordings[path] = result
		}
		delete(cache.recordingFlights, path)
		close(flight.done)
		cache.mu.Unlock()
		return result
	}
}

func (cache *playlistMetadataCache) trackTotalFor(path string, compute func() (int, bool)) int {
	for {
		cache.mu.Lock()
		if result, found := cache.trackTotals[path]; found {
			cache.mu.Unlock()
			return result
		}
		if flight, found := cache.trackTotalFlights[path]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.value
			}
			continue
		}
		flight := &playlistValueFlight[int]{done: make(chan struct{})}
		cache.trackTotalFlights[path] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.value = result
		flight.cacheable = cacheable
		if cacheable {
			cache.trackTotals[path] = result
		}
		delete(cache.trackTotalFlights, path)
		close(flight.done)
		cache.mu.Unlock()
		return result
	}
}

func (cache *playlistMetadataCache) tagTitlesFor(snapshot bool, key [2]string, compute func() (map[string]bool, bool)) map[string]bool {
	ck := playlistDerivedPairKey{snapshot: snapshot, key: key}
	for {
		cache.mu.Lock()
		if result, found := cache.tagTitles[ck]; found {
			cache.mu.Unlock()
			return result
		}
		if flight, found := cache.tagTitlesFlights[ck]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.value
			}
			continue
		}
		flight := &playlistValueFlight[map[string]bool]{done: make(chan struct{})}
		cache.tagTitlesFlights[ck] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.value = result
		flight.cacheable = cacheable
		if cacheable {
			cache.tagTitles[ck] = result
		}
		delete(cache.tagTitlesFlights, ck)
		close(flight.done)
		cache.mu.Unlock()
		return result
	}
}

func (cache *playlistMetadataCache) compilationFor(snapshot bool, album string, compute func() (map[[2]string]bool, bool)) map[[2]string]bool {
	ck := playlistDerivedAlbumKey{snapshot: snapshot, album: album}
	for {
		cache.mu.Lock()
		if result, found := cache.compilation[ck]; found {
			cache.mu.Unlock()
			return result
		}
		if flight, found := cache.compilationFlights[ck]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.value
			}
			continue
		}
		flight := &playlistValueFlight[map[[2]string]bool]{done: make(chan struct{})}
		cache.compilationFlights[ck] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.value = result
		flight.cacheable = cacheable
		if cacheable {
			cache.compilation[ck] = result
		}
		delete(cache.compilationFlights, ck)
		close(flight.done)
		cache.mu.Unlock()
		return result
	}
}

func (cache *playlistMetadataCache) albumGapFor(snapshot bool, key [2]string, compute func() (bool, bool)) bool {
	ck := playlistDerivedPairKey{snapshot: snapshot, key: key}
	for {
		cache.mu.Lock()
		if result, found := cache.albumGaps[ck]; found {
			cache.mu.Unlock()
			return result
		}
		if flight, found := cache.albumGapFlights[ck]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.value
			}
			continue
		}
		flight := &playlistValueFlight[bool]{done: make(chan struct{})}
		cache.albumGapFlights[ck] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.value = result
		flight.cacheable = cacheable
		if cacheable {
			cache.albumGaps[ck] = result
		}
		delete(cache.albumGapFlights, ck)
		close(flight.done)
		cache.mu.Unlock()
		return result
	}
}

func (cache *playlistMetadataCache) albumStateFor(snapshot bool, key [2]string, compute func() (playlistAlbumState, bool)) playlistAlbumState {
	ck := playlistDerivedPairKey{snapshot: snapshot, key: key}
	for {
		cache.mu.Lock()
		if result, found := cache.albumStates[ck]; found {
			cache.mu.Unlock()
			return result
		}
		if flight, found := cache.albumStateFlights[ck]; found {
			cache.mu.Unlock()
			<-flight.done
			if flight.cacheable {
				return flight.value
			}
			continue
		}
		flight := &playlistValueFlight[playlistAlbumState]{done: make(chan struct{})}
		cache.albumStateFlights[ck] = flight
		cache.mu.Unlock()

		result, cacheable := compute()

		cache.mu.Lock()
		flight.value = result
		flight.cacheable = cacheable
		if cacheable {
			cache.albumStates[ck] = result
		}
		delete(cache.albumStateFlights, ck)
		close(flight.done)
		cache.mu.Unlock()
		return result
	}
}

var playlistTitleSeparators = strings.NewReplacer(
	" – ", "\x00",
	" — ", "\x00",
	" - ", "\x00",
	"｜", "\x00",
	" | ", "\x00",
)

func normalizeKey(s string) string {
	s = textnorm.Fold(strings.TrimSpace(s))
	replacer := strings.NewReplacer("_", " ", "-", " ", "/", " ")
	s = replacer.Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// trackPathOf strips the track number and extension while preserving the raw
// artist, album and title text. Callers choose the comparison key appropriate
// for their operation.
func trackPathOf(file string) (artist, album, title string) {
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	base = strings.TrimSpace(base)
	// Drop a leading track number ("01 ", "01 - ", "1.").
	if fields := strings.Fields(base); len(fields) > 1 {
		head := strings.TrimRight(fields[0], ".-_")
		if _, err := strconv.Atoi(head); err == nil {
			base = strings.Join(fields[1:], " ")
		}
	}
	base = strings.TrimLeft(base, "-_. ")
	dir := filepath.Dir(file)
	return filepath.Base(filepath.Dir(dir)), filepath.Base(dir), base
}

// trackKeyOfPath is the duplicate-scan key. It retains punctuation that can
// distinguish editions while folding path separators and whitespace.
func trackKeyOfPath(file string) (artist, album, title string) {
	artist, album, title = trackPathOf(file)
	return artistnorm.Key(artist), normalizeKey(album), normalizeKey(title)
}

// libraryPathKey is the playlist-presence key. Filesystem-safe publishing may
// replace punctuation such as ':' or '?' with underscores, while the source
// playlist keeps the catalogue spelling. Comparing letters and digits keeps
// those same recordings together without collapsing different worded albums.
func libraryPathKey(value string) string {
	var out strings.Builder
	for _, r := range textnorm.Fold(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out.WriteRune(r)
			continue
		}
		out.WriteByte(' ')
	}
	key := strings.Join(strings.Fields(out.String()), " ")
	if key == "" && strings.TrimSpace(value) != "" {
		return "\x00punctuation"
	}
	return key
}

// foldPlaylistMatchText normalizes bounded orthographic variants that commonly
// split the same recording between Chinese catalogue metadata and Japanese or
// Traditional tags. It deliberately does not strip title qualifiers or words.
func foldPlaylistMatchText(value string) string {
	simplified := mediatextnorm.SimplifyHan(foldTagText(value))
	var b strings.Builder
	b.Grow(len(simplified))
	for _, r := range simplified {
		switch r {
		case '～', '〜', '~', '…', '･', '・', '•':
			r = ' '
		case '—', '–', '−', '－':
			r = '-'
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func playlistMatchKey(value string) string {
	return libraryPathKey(foldPlaylistMatchText(value))
}

func trackPathKeyOfPath(file string) (artist, album, title string) {
	artist, album, title = trackPathOf(file)
	return playlistMatchKey(artist), playlistMatchKey(album), playlistMatchKey(title)
}

// playlistTitleCandidateKeys indexes both the complete stem and the possible
// title suffixes after an "Artist - Title" separator. The suffix is only a
// lookup optimization: hasTrack still verifies the embedded title, album and
// credited artists before treating a file as the same recording.
func playlistTitleCandidateKeys(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 3)
	add := func(value string) {
		for _, value := range []string{value, foldPlaylistMatchText(value)} {
			key := libraryPathKey(value)
			for _, key := range []string{key, playlistCompactTitleKey(key)} {
				if key != "" && !seen[key] {
					seen[key] = true
					out = append(out, key)
				}
			}
		}
	}
	add(raw)
	parts := strings.Split(playlistTitleSeparators.Replace(raw), "\x00")
	for i := 1; i < len(parts); i++ {
		add(strings.Join(parts[i:], " - "))
	}
	return out
}

func playlistCompactTitleKey(key string) string {
	if strings.HasPrefix(key, "\x00") {
		return ""
	}
	return "\x00compact:" + strings.ReplaceAll(key, " ", "")
}

const (
	playlistLibraryCacheTTL = 60 * time.Minute
	// Presence checks may need to inspect thousands of files on a slow library
	// disk. Immutable catalogue maps and the single-flight file verification
	// cache are shared; only each worker's tag memo remains independent.
	playlistPresenceWorkers       = 4
	playlistPresenceFlushBatch    = 200
	playlistPresencePause         = 2 * time.Millisecond
	playlistSnapshotRepairLimit   = 4
	playlistSnapshotRepairTimeout = 3 * time.Second
)

const playlistPendingEntryLimit = 2048

// observePlaylistLibraryChanges records committed library mutations so the hot
// playlist/Apple-chart path can merge one published track instead of reading
// all ~100k album records from Pebble again. Deletes, aliases and malformed
// records mark a full reload; the rare full scan remains correct, while the
// normal publish path stays incremental.
func (a *App) observePlaylistLibraryChanges(mutations []dataengine.Mutation) {
	if a == nil || len(mutations) == 0 {
		return
	}
	a.playlistPendingMu.Lock()
	defer a.playlistPendingMu.Unlock()
	albumPrefix := []byte("library/album-audio/")
	for _, mutation := range mutations {
		if bytes.Equal(mutation.Key, libraryAutomationScanKey) {
			a.playlistScanDirty = true
			continue
		}
		if !bytes.HasPrefix(mutation.Key, albumPrefix) {
			continue
		}
		if mutation.Delete || a.playlistPendingReload {
			a.playlistPendingReload = true
			continue
		}
		entry, ok, err := audiorelease.IndexedEntryFromRecord(string(mutation.Key), mutation.Value)
		if err != nil || !ok {
			a.playlistPendingReload = true
			continue
		}
		if a.playlistPendingEntries == nil {
			a.playlistPendingEntries = map[string]audiorelease.Entry{}
		}
		a.playlistPendingEntries[entry.RequestID] = entry
		if len(a.playlistPendingEntries) >= playlistPendingEntryLimit {
			a.playlistPendingEntries = nil
			a.playlistPendingReload = true
		}
	}
}

type playlistPendingChanges struct {
	entries   map[string]audiorelease.Entry
	reload    bool
	scanDirty bool
}

func (a *App) takePlaylistPendingChanges() playlistPendingChanges {
	if a == nil {
		return playlistPendingChanges{}
	}
	a.playlistPendingMu.Lock()
	defer a.playlistPendingMu.Unlock()
	out := playlistPendingChanges{entries: a.playlistPendingEntries, reload: a.playlistPendingReload, scanDirty: a.playlistScanDirty}
	a.playlistPendingEntries = nil
	a.playlistPendingReload = false
	a.playlistScanDirty = false
	return out
}

func mergePlaylistEntries(existing []audiorelease.Entry, pending map[string]audiorelease.Entry) []audiorelease.Entry {
	if len(pending) == 0 {
		return existing
	}
	out := make([]audiorelease.Entry, 0, len(existing)+len(pending))
	for _, entry := range existing {
		if _, replaced := pending[entry.RequestID]; replaced {
			continue
		}
		out = append(out, entry)
	}
	for _, entry := range pending {
		out = append(out, entry)
	}
	return out
}

func (a *App) loadPlaylistScanMetadata(root string) (string, map[string]cachedLibraryScan) {
	if a == nil || a.engine == nil {
		return "", nil
	}
	if a.playlistScanMetaReady && a.playlistScanMetaRoot == root {
		return a.playlistScanMetaRoot, a.playlistScanMetaFiles
	}
	scan := a.loadLibraryAutomationScanCache(root)
	a.playlistScanMetaRoot = scan.Root
	a.playlistScanMetaFiles = scan.Files
	a.playlistScanMetaReady = true
	return scan.Root, scan.Files
}

func (a *App) loadPlaylistLibrary() (playlistLibraryIndex, error) {
	// One immutable listing and its name index are reused by the preview and
	// its immediate enqueue. Each file's state is still verified on first use.
	a.playlistEntriesMu.Lock()
	defer a.playlistEntriesMu.Unlock()
	now := a.now()
	pending := a.takePlaylistPendingChanges()
	fresh := false
	if pending.scanDirty {
		a.playlistScanMetaReady = false
	}
	if !a.playlistEntriesCached || pending.reload || now.Sub(a.playlistEntriesAt) >= playlistLibraryCacheTTL {
		entries, err := audiorelease.ListIndexed(a.engine)
		if err != nil {
			return playlistLibraryIndex{}, err
		}
		a.playlistEntriesCache = entries
		a.playlistEntriesCached = true
		fresh = true
	} else if len(pending.entries) > 0 {
		a.playlistEntriesCache = mergePlaylistEntries(a.playlistEntriesCache, pending.entries)
		fresh = true
	}
	if fresh || pending.reload {
		a.playlistEntriesAt = now
		a.playlistIndexCached = false
	}
	if fresh || !a.playlistIndexCached {
		var scanRoot string
		var scanFiles map[string]cachedLibraryScan
		if a.engine != nil {
			scanRoot, scanFiles = a.loadPlaylistScanMetadata(a.libraryDir())
		}
		a.playlistIndexCache = indexPlaylistLibraryWithMetadata(a.engine, a.playlistEntriesCache, scanRoot, scanFiles)
		a.playlistIndexCached = true
	}
	return a.playlistIndexCache, nil
}

func (a *App) playlistLibrary() playlistLibraryIndex {
	index, err := a.loadPlaylistLibrary()
	if err != nil {
		return indexPlaylistLibraryWithMetadata(a.engine, nil, "", nil)
	}
	return index
}

func (index playlistLibraryIndex) presenceWorker() playlistLibraryIndex {
	return playlistLibraryIndex{
		ctx: index.ctx, engine: index.engine, tracks: index.tracks, albums: index.albums, useIndexSnapshot: index.useIndexSnapshot,
		titleCandidates: index.titleCandidates, albumMembers: index.albumMembers, albumTailMembers: index.albumTailMembers,
		verified: map[string]bool{}, tagTitles: map[[2]string]map[string]bool{},
		compilationTags: map[string]map[[2]string]bool{}, albumGaps: map[[2]string]bool{},
		records: index.records, paths: index.paths, scanRoot: index.scanRoot, scanFiles: index.scanFiles, signature: index.signature,
		pendingSnapshots: map[string]audiorelease.VerifiedPresence{},
		presence:         index.presence, metadata: index.metadata,
	}
}

// playlistPresence evaluates rows concurrently. The expensive step is the
// per-file unchanged check on external/mechanical library disks, so serial
// iteration made a 4,000-track list block for minutes even though catalogue
// matching itself was in memory.
func (a *App) playlistPresence(ctx context.Context, rows []playlistTrack) ([]bool, error) {
	// The cached name index and shared verification memo stay valid for this
	// cache window. Every library mutation explicitly invalidates both, while
	// a repeated preview/enqueue no longer rebuilds the 75k-record map.
	library, err := a.loadPlaylistLibrary()
	if err != nil {
		return nil, err
	}
	return playlistPresenceForIndexContext(ctx, library, rows)
}

func freshPlaylistVerificationIndex(index playlistLibraryIndex) playlistLibraryIndex {
	index.presence = newPlaylistPresenceCache()
	index.metadata = newPlaylistMetadataCache()
	return index
}

func playlistPresenceForIndex(index playlistLibraryIndex, rows []playlistTrack) []bool {
	present, _ := playlistPresenceForIndexContext(context.Background(), index, rows)
	return present
}

func playlistPresenceForIndexContext(ctx context.Context, index playlistLibraryIndex, rows []playlistTrack) ([]bool, error) {
	return playlistPresenceForIndexContextMode(ctx, index, rows, false)
}

// playlistPresenceForIndexSnapshotContext evaluates against the durable index
// only for the full catalogue pass. At most four unresolved rows receive a
// three-second embedded-metadata repair, so a cold playlist stays responsive
// even when the library is on a slow HDD. The regular maintenance pass
// refreshes the durable index outside the request path.
func playlistPresenceForIndexSnapshotContext(ctx context.Context, index playlistLibraryIndex, rows []playlistTrack) ([]bool, error) {
	present, err := playlistPresenceForIndexContextMode(ctx, index, rows, true)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// The durable scan is intentionally sparse for files added after the last
	// maintenance pass. Resolve only unresolved rows, with a hard bound, so one
	// truncated filename can still match its embedded full title without turning
	// the whole playlist into a synchronous tag-reading pass.
	repairCtx, cancel := context.WithTimeout(ctx, playlistSnapshotRepairTimeout)
	defer cancel()
	repair := freshPlaylistVerificationIndex(index)
	repair.ctx = repairCtx
	repair.useIndexSnapshot = false
	local := repair.presenceWorker()
	checked, recovered := 0, 0
	for i, ok := range present {
		if ok || checked >= playlistSnapshotRepairLimit {
			continue
		}
		if repairCtx.Err() != nil {
			break
		}
		checked++
		if local.hasPlaylistRow(rows[i]) {
			present[i] = true
			recovered++
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := repair.flushPresenceSnapshots(); err != nil {
		return nil, err
	}
	if checked > 0 {
		timedOut := repairCtx.Err() == context.DeadlineExceeded
		log.Printf("playlist audit stage=snapshot_repair checked=%d recovered=%d timed_out=%t", checked, recovered, timedOut)
	}
	return present, nil
}

func playlistPresenceForIndexContextMode(ctx context.Context, index playlistLibraryIndex, rows []playlistTrack, useIndexSnapshot bool) ([]bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The cached index is copied by value; bind this copy to the request so
	// legacy-file verification can be cancelled without mutating shared cache.
	index.ctx = runCtx
	index.useIndexSnapshot = useIndexSnapshot
	// A first scan of a large mechanical library can take minutes. Persist each
	// already-verified size/mtime snapshot as it is produced so a client timeout
	// cannot discard the completed prefix. The deferred flush also records work
	// that finished before cancellation.
	defer func() { _ = index.flushPresenceSnapshots() }()
	present := make([]bool, len(rows))
	workers := playlistPresenceWorkers
	if len(rows) < workers {
		workers = len(rows)
	}
	if workers <= 1 {
		local := index.presenceWorker()
		for i, row := range rows {
			if err := runCtx.Err(); err != nil {
				return nil, err
			}
			present[i] = local.hasPlaylistRow(row)
			if index.useIndexSnapshot {
				continue
			}
			if (i+1)%playlistPresenceFlushBatch == 0 {
				if err := index.flushPresenceSnapshots(); err != nil {
					return nil, err
				}
				timer := time.NewTimer(playlistPresencePause)
				select {
				case <-runCtx.Done():
					timer.Stop()
					return nil, runCtx.Err()
				case <-timer.C:
				}
			}
		}
		if err := index.flushPresenceSnapshots(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return present, nil
	}
	type result struct {
		index   int
		present bool
	}
	jobs := make(chan int)
	results := make(chan result, workers*2)
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		local := index.presenceWorker()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if runCtx.Err() != nil {
					return
				}
				select {
				case results <- result{index: i, present: local.hasPlaylistRow(rows[i])}:
				case <-runCtx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i := range rows {
			select {
			case jobs <- i:
			case <-runCtx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()
	verified := 0
	var flushErr error
	for item := range results {
		if flushErr != nil {
			continue
		}
		present[item.index] = item.present
		verified++
		if verified%playlistPresenceFlushBatch == 0 {
			if err := index.flushPresenceSnapshots(); err != nil {
				flushErr = err
				cancel()
			}
		}
	}
	if flushErr != nil {
		return nil, flushErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := index.flushPresenceSnapshots(); err != nil {
		return nil, err
	}
	return present, nil
}

// invalidatePlaylistLibraryCache makes the next presence check observe a
// just-published, moved or removed file. The cache only serves the large
// preview/enqueue pair; library mutations must not leave a two-minute blind
// spot that re-queues an already ingested track.
func (a *App) invalidatePlaylistLibraryCache() {
	if a == nil {
		return
	}
	a.playlistEntriesMu.Lock()
	// The engine observer already captured committed library changes in the
	// pending merge map (or marked a full reload for deletes/aliases). Keep the
	// cached listing so a publish no longer forces a ~20s 100k-record rescan;
	// only the in-memory name index is rebuilt from the merged entries.
	a.playlistIndexCache = playlistLibraryIndex{}
	a.playlistIndexCached = false
	a.playlistEntriesMu.Unlock()
	a.libraryFilesMu.Lock()
	a.libraryFilesCache = nil
	a.libraryFilesCached = false
	a.libraryFilesAt = time.Time{}
	a.libraryFilesRoot = ""
	a.libraryFilesMu.Unlock()
}
func indexPlaylistLibrary(engine *dataengine.Engine, entries []audiorelease.Entry) playlistLibraryIndex {
	index, _ := indexPlaylistLibraryContext(context.Background(), engine, entries)
	return index
}

func indexPlaylistLibraryContext(ctx context.Context, engine *dataengine.Engine, entries []audiorelease.Entry) (playlistLibraryIndex, error) {
	return indexPlaylistLibraryWithContext(ctx, engine, entries, "", nil)
}

func indexPlaylistLibraryWithMetadata(engine *dataengine.Engine, entries []audiorelease.Entry, scanRoot string, scanFiles map[string]cachedLibraryScan) playlistLibraryIndex {
	index, _ := indexPlaylistLibraryWithContext(context.Background(), engine, entries, scanRoot, scanFiles)
	return index
}

func indexPlaylistLibraryWithContext(ctx context.Context, engine *dataengine.Engine, entries []audiorelease.Entry, scanRoot string, scanFiles map[string]cachedLibraryScan) (playlistLibraryIndex, error) {
	index := playlistLibraryIndex{ctx: ctx, engine: engine, tracks: map[[3]string][]string{}, albums: map[[2]string][]string{}, titleCandidates: map[string][]string{}, albumMembers: map[string][]string{}, albumTailMembers: map[string][]string{}, verified: map[string]bool{}, tagTitles: map[[2]string]map[string]bool{}, compilationTags: map[string]map[[2]string]bool{}, albumGaps: map[[2]string]bool{}, records: map[string]audiorelease.Entry{}, paths: map[string]string{}, scanRoot: strings.TrimSpace(scanRoot), scanFiles: scanFiles, pendingSnapshots: map[string]audiorelease.VerifiedPresence{}, presence: newPlaylistPresenceCache(), metadata: newPlaylistMetadataCache(), signature: playlistLibrarySignature(entries)}
	for i, entry := range entries {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return playlistLibraryIndex{}, err
			}
		}
		if !entry.FilePresent {
			continue
		}
		index.records[entry.RequestID] = entry
		if entry.File != "" {
			path := entry.File
			if !filepath.IsAbs(path) && entry.LibraryDir != "" {
				path = filepath.Join(entry.LibraryDir, filepath.FromSlash(path))
			}
			if filepath.IsAbs(path) {
				index.paths[entry.RequestID] = filepath.Clean(path)
			}
		}
		rawArtist, rawAlbum, rawTitle := trackPathOf(entry.File)
		artist, album, title := playlistMatchKey(rawArtist), playlistMatchKey(rawAlbum), playlistMatchKey(rawTitle)
		if artist != "" && artist != "." && album != "" && album != "." && title != "" {
			key := [3]string{artist, album, title}
			index.tracks[key] = append(index.tracks[key], entry.RequestID)
			for _, candidate := range playlistTitleCandidateKeys(rawTitle) {
				index.titleCandidates[candidate] = append(index.titleCandidates[candidate], entry.RequestID)
			}
			albumKey := [2]string{artist, album}
			index.albums[albumKey] = append(index.albums[albumKey], entry.RequestID)
			index.albumMembers[album] = append(index.albumMembers[album], entry.RequestID)
			if _, tail, ok := strings.Cut(rawAlbum, " - "); ok {
				tail = playlistMatchKey(tail)
				if tail != "" && tail != album {
					index.albumTailMembers[tail] = append(index.albumTailMembers[tail], entry.RequestID)
				}
			}
		}
	}
	return index, nil
}

func (index playlistLibraryIndex) pathFor(id string) (string, bool) {
	if path := strings.TrimSpace(index.paths[id]); path != "" {
		return path, true
	}
	path, found, err := audiorelease.PathFor(index.engine, id)
	return path, err == nil && found
}

// cachedScanForPath returns only an unchanged automation scan result. The
// size/time check makes a stale cache harmless after an external move or tag
// edit; no FLAC body is opened until that check succeeds.
func (index playlistLibraryIndex) cachedScanForPath(path string) (cachedLibraryScan, bool) {
	if strings.TrimSpace(index.scanRoot) == "" || len(index.scanFiles) == 0 || strings.TrimSpace(path) == "" {
		return cachedLibraryScan{}, false
	}
	entry, found := index.scanFiles[automationCacheKey(index.scanRoot, path)]
	if !found || entry.DuplicateOnly {
		return cachedLibraryScan{}, false
	}
	if index.useIndexSnapshot {
		return entry, true
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.Size || info.ModTime().UnixNano() != entry.ModNS {
		return cachedLibraryScan{}, false
	}
	return entry, true
}

func (index playlistLibraryIndex) scanPresence(id string) bool {
	path, found := index.pathFor(id)
	if !found {
		return false
	}
	_, found = index.cachedScanForPath(path)
	return found
}

func playlistRecordingsFromScan(entry cachedLibraryScan) (playlistRecordingTags, bool) {
	artists := append([]string(nil), entry.Artists...)
	if len(artists) == 0 {
		artists = splitPlaylistArtists(firstNonEmpty(entry.Artist, entry.AlbumArtist))
	}
	if len(artists) == 0 && strings.TrimSpace(entry.Album) == "" && strings.TrimSpace(entry.Title) == "" {
		return playlistRecordingTags{}, false
	}
	return playlistRecordingTags{
		artists: artists, albumArtist: entry.AlbumArtist, album: entry.Album, title: entry.Title, duration: entry.Duration,
		trackTotal: entry.TrackTotal, trackTotalKnown: entry.MetadataVersion >= libraryAutomationMetadataVersion,
	}, true
}

func (index playlistLibraryIndex) albumTrackTotal(path string) int {
	if entry, found := index.cachedScanForPath(path); found && entry.MetadataVersion >= libraryAutomationMetadataVersion {
		return entry.TrackTotal
	}
	if index.useIndexSnapshot {
		return 0
	}
	compute := func() (int, bool) {
		if index.contextDone() {
			return 0, false
		}
		tags, err := readFLACTagsPrefix(path)
		if err != nil {
			return 0, !index.contextDone()
		}
		return flacTrackTotal(tags), !index.contextDone()
	}
	if index.metadata != nil {
		return index.metadata.trackTotalFor(path, compute)
	}
	v, _ := compute()
	return v
}

func (index playlistLibraryIndex) recording(path string) playlistRecordingTags {
	if entry, found := index.cachedScanForPath(path); found {
		if tags, ok := playlistRecordingsFromScan(entry); ok {
			return tags
		}
	}
	if index.useIndexSnapshot {
		return playlistRecordingTags{}
	}
	compute := func() (playlistRecordingTags, bool) {
		if index.contextDone() {
			return playlistRecordingTags{}, false
		}
		if strings.EqualFold(filepath.Ext(path), ".flac") {
			if tags, err := readFLACTagsPrefix(path); err == nil {
				duration, _ := flacDuration(tags.StreamInfo)
				return playlistRecordingTags{artists: tags.Artists, albumArtist: tags.AlbumArtist, album: tags.Album, title: tags.Title, duration: duration, trackTotal: flacTrackTotal(tags), trackTotalKnown: true}, !index.contextDone()
			}
			return playlistRecordingTags{}, !index.contextDone()
		}
		artists, albumArtist, album, title, duration := playlistRecordingEvidenceDetailContext(index.ctx, path)
		return playlistRecordingTags{artists: artists, albumArtist: albumArtist, album: album, title: title, duration: duration}, !index.contextDone()
	}
	if index.metadata != nil {
		return index.metadata.recording(path, compute)
	}
	v, _ := compute()
	return v
}

func (index playlistLibraryIndex) trackTags(path string) (artists []string, album, title string) {
	tags := index.recording(path)
	return tags.artists, tags.album, tags.title
}

func (index playlistLibraryIndex) albumTagTitles(key [2]string) map[string]bool {
	build := func() (map[string]bool, bool) {
		titles := map[string]bool{}
		for _, id := range index.albums[key] {
			if index.contextDone() {
				return nil, false
			}
			if !index.isUnchanged(id) {
				continue
			}
			path, found := index.pathFor(id)
			if !found || !strings.EqualFold(filepath.Ext(path), ".flac") {
				continue
			}
			tags := index.recording(path)
			if playlistMatchKey(tags.album) == key[1] && playlistMatchKey(tags.title) != "" {
				titles[playlistMatchKey(tags.title)] = true
			}
		}
		return titles, !index.contextDone()
	}
	if index.metadata != nil {
		return index.metadata.tagTitlesFor(index.useIndexSnapshot, key, build)
	}
	if titles, checked := index.tagTitles[key]; checked {
		return titles
	}
	titles, cacheable := build()
	if cacheable {
		index.tagTitles[key] = titles
	}
	return titles
}
func (index playlistLibraryIndex) hasPlaylistRow(row playlistTrack) bool {
	if index.contextDone() {
		return false
	}
	if index.hasTrack(row.Artist, row.Album, row.Title) {
		return true
	}
	seconds, err := strconv.ParseFloat(row.Duration, 64)
	if row.NeteaseSongID <= 0 || err != nil || !(seconds > 0 && seconds <= 24*3600) ||
		isHotSlowCompilationAlbum(row.Album) {
		return false
	}
	durationMS := int64(seconds * 1000)
	truncatedMS := int64(0)
	if _, err := strconv.Atoi(row.Duration); err == nil {
		truncatedMS = 999
	}
	titleKeys := []string{playlistMatchKey(row.Title)}
	if featured := playlistFeaturedTitleKey(row.Title, row.Artist); featured != "" && featured != titleKeys[0] {
		titleKeys = append(titleKeys, featured)
	}
	ids := make([]string, 0, 32)
	seen := map[string]bool{}
	add := func(candidates []string) {
		for _, id := range candidates {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	for _, key := range titleKeys {
		add(index.titleCandidates[key])
		add(index.titleCandidates[playlistCompactTitleKey(key)])
	}
	if strings.TrimSpace(row.Album) != "" {
		albumKey := [2]string{playlistMatchKey(publishComponent(row.Artist)), playlistMatchKey(publishComponent(row.Album))}
		add(index.albums[albumKey])
	}
	// Playlist membership is recording-level. A single release may be filed
	// under its parent album, while uploader tags can credit a compilation or a
	// different romanization. Accept cross-album evidence only when title,
	// credited artist and measured duration still agree; an exact album/path
	// match can use the normal three-second padding tolerance.
	for _, id := range ids {
		if index.contextDone() {
			return false
		}
		if !index.isUnchanged(id) {
			continue
		}
		path, found := index.pathFor(id)
		if !found {
			continue
		}
		tags := index.recording(path)
		artists, albumTag, titleTag, duration := tags.artists, tags.album, tags.title, tags.duration
		pathArtist, pathAlbum, pathTitle := trackPathOf(path)
		if titleTag == "" {
			titleTag = pathTitle
		}
		if !neteaseAlternateTitleMatches(row.Title, titleTag) {
			continue
		}
		if duration <= 0 {
			continue
		}
		albumMatches := strings.TrimSpace(row.Album) == "" || playlistAlbumTagMatches(row.Album, albumTag) ||
			playlistMatchKey(row.Album) == playlistMatchKey(pathAlbum)
		// 歌单明确指向某张原专辑时，群星/Various Artists 合辑里的同曲副本
		// 不能算作该行已入库，否则原专辑版本永远不会被补齐，歌单会一直播放合辑版。
		specificRow := !isHotSlowCompilationAlbum(row.Album) && !isCompilationArtistLabel(row.Artist)
		if specificRow && !albumMatches && (isCompilationRelease(tags.albumArtist, albumTag) || isCompilationArtistLabel(pathArtist)) {
			continue
		}
		tolerance := int64(1500)
		if albumMatches {
			tolerance = 3000
		}
		delta := int64(duration*1000) - durationMS
		if delta < 0 {
			delta = -delta
		}
		if delta <= tolerance+truncatedMS {
			artistMatches := playlistArtistTagMatches(row.Artist, artists)
			if !artistMatches {
				artistMatches = playlistArtistFallbackMatches(row.Artist, pathArtist)
			}
			if artistMatches || albumMatches && playlistSuperCreditArtistMatches(row.Artist, artists, pathArtist) {
				return true
			}
		}
	}
	return false
}

// Charity singles and award compilations can credit dozens of performers while
// a local release tag names only the few artists printed on that edition. Once
// title, album and duration already agree, one exact shared credit is strong
// enough for these unusually long credit lists. Short multi-artist credits keep
// the stricter all-credited-artists rule.
func playlistSuperCreditArtistMatches(expected string, actual []string, pathArtist string) bool {
	want := flattenPlaylistArtists(splitPlaylistArtists(expected))
	if len(want) < 5 {
		return false
	}
	got := append([]string(nil), flattenPlaylistArtists(actual)...)
	normalizedPath := strings.NewReplacer(
		",", "\n", "，", "\n", "、", "\n", ";", "\n", "；", "\n", "&", "\n", "＆", "\n", " / ", "\n", "／", "\n",
	).Replace(pathArtist)
	got = append(got, flattenPlaylistArtists(splitPlaylistArtists(normalizedPath))...)
	for _, expectedArtist := range want {
		for _, actualArtist := range got {
			if key := normalizeNeteaseArtist(expectedArtist); key != "" && key == normalizeNeteaseArtist(actualArtist) {
				return true
			}
		}
	}
	return false
}

// hasRecordingIdentity answers the narrow recovery question used for stale
// tracker failures: is there a verified local file with this exact title and
// credited artist? Duration is intentionally unavailable on old failure
// records, so callers must only use this after an explicit library reindex and
// only for acquisition failures that can never hide a quality-upgrade debt.
func (index playlistLibraryIndex) hasRecordingIdentity(artist, title string) bool {
	if index.contextDone() {
		return false
	}
	artist = strings.TrimSpace(artist)
	title = strings.TrimSpace(title)
	if artist == "" || title == "" {
		return false
	}
	seen := map[string]bool{}
	for _, key := range playlistTitleCandidateKeys(title) {
		for _, id := range index.titleCandidates[key] {
			if index.contextDone() {
				return false
			}
			if seen[id] || !index.isUnchanged(id) {
				continue
			}
			seen[id] = true
			path, found := index.pathFor(id)
			if !found {
				continue
			}
			tags := index.recording(path)
			artists, titleTag := tags.artists, tags.title
			pathArtist, _, pathTitle := trackPathOf(path)
			if titleTag == "" {
				titleTag = pathTitle
			}
			if !neteaseAlternateTitleMatches(title, titleTag) {
				continue
			}
			if playlistArtistTagMatches(artist, artists) ||
				playlistArtistFallbackMatches(artist, pathArtist) {
				return true
			}
		}
	}
	return false
}
func (index playlistLibraryIndex) hasSamePCMRecording(source, title string) bool {
	if index.contextDone() {
		return false
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return false
	}
	ids := make([]string, 0, 32)
	seen := map[string]bool{}
	for _, key := range []string{playlistMatchKey(title), playlistCompactTitleKey(playlistMatchKey(title))} {
		for _, id := range index.titleCandidates[key] {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	for _, id := range ids {
		if index.contextDone() {
			return false
		}
		if !index.isUnchanged(id) {
			continue
		}
		path, found := index.pathFor(id)
		if !found || !strings.EqualFold(filepath.Ext(path), ".flac") {
			continue
		}
		tags := index.recording(path)
		if neteaseAlternateTitleMatches(title, tags.title) && playlistSamePCM(source, []string{path}) {
			return true
		}
	}
	return false
}
func (index playlistLibraryIndex) hasTrack(artist, album, title string) bool {
	if index.contextDone() {
		return false
	}
	// A source row without an album is published under its own title.
	// Use that same folder when checking whether it has already been filed.
	key := [2]string{playlistMatchKey(artist), playlistMatchKey(firstNonEmpty(album, title))}
	want := playlistMatchKey(title)
	if key[0] == "" || key[1] == "" || want == "" {
		return false
	}
	if isHotSlowCompilationAlbum(album) {
		return index.hasCompilationTrack(artist, key[1], want)
	}
	for _, id := range index.tracks[[3]string{key[0], key[1], want}] {
		if index.contextDone() {
			return false
		}
		if index.isUnchanged(id) {
			return true
		}
	}
	if index.albumTagTitles(key)[want] {
		return true
	}
	// A filesystem component may be truncated or otherwise altered after the
	// catalogue identity was written. Candidate files are found by title, then
	// accepted only when the embedded full album and every credited artist also
	// match and the file snapshot is unchanged.
	expectedAlbum := firstNonEmpty(album, title)
	titleKeys := []string{want}
	featuredTitle := playlistFeaturedTitleKey(title, artist)
	if featuredTitle != "" && featuredTitle != want {
		titleKeys = append(titleKeys, featuredTitle)
	}
	for _, titleKey := range titleKeys {
		ids := append([]string(nil), index.titleCandidates[titleKey]...)
		ids = append(ids, index.titleCandidates[playlistCompactTitleKey(titleKey)]...)
		for _, id := range ids {
			if index.contextDone() {
				return false
			}
			if !index.isUnchanged(id) {
				continue
			}
			path, found := index.pathFor(id)
			if !found {
				continue
			}
			artists, albumTag, titleTag := index.trackTags(path)
			if playlistMatchKey(titleTag) != titleKey || !playlistAlbumTagMatches(expectedAlbum, albumTag) {
				continue
			}
			if playlistArtistTagMatches(artist, artists) {
				return true
			}
		}
	}
	return false
}

// A title may repeat a guest already present in the playlist credits. Keep
// every other version suffix and still require matching album and artist tags.
func playlistFeaturedTitleKey(title, artist string) string {
	marker := playlistFeaturing.FindStringIndex(title)
	if marker == nil {
		return ""
	}
	guest := libraryPathKey(strings.TrimSpace(strings.TrimSuffix(title[marker[1]:], ")")))
	credits := splitPlaylistArtists(artist)
	if len(credits) < 2 || guest == "" {
		return ""
	}
	for _, credit := range credits {
		if libraryPathKey(credit) == guest {
			return playlistMatchKey(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(title[:marker[0]]), "(")))
		}
	}
	return ""
}

var playlistFeaturing = regexp.MustCompile(`(?i) feat\. +`)

func playlistRecordingEvidence(path string) (artists []string, album, title string, duration float64) {
	return playlistRecordingEvidenceContext(context.Background(), path)
}

func playlistRecordingEvidenceContext(parent context.Context, path string) (artists []string, album, title string, duration float64) {
	artists, _, album, title, duration = playlistRecordingEvidenceDetailContext(parent, path)
	return artists, album, title, duration
}

func playlistRecordingEvidenceDetailContext(parent context.Context, path string) (artists []string, albumArtist, album, title string, duration float64) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return nil, "", "", "", 0
	}
	if strings.EqualFold(filepath.Ext(path), ".flac") {
		if tags, err := readFLACTagsPrefix(path); err == nil {
			duration, _ = flacDuration(tags.StreamInfo)
			return fileArtistValues(tags), tags.AlbumArtist, tags.Album, tags.Title, duration
		}
		return nil, "", "", "", 0
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if info, err := probeGenericAudio(ctx, path); err == nil {
		artist := firstNonEmpty(info.Artist, info.AlbumArtist, info.Tags["artist"], info.Tags["artists"])
		return splitPlaylistArtists(artist), info.AlbumArtist, firstNonEmpty(info.Album, info.Tags["album"]), firstNonEmpty(info.Title, info.Tags["title"]), info.Duration
	}
	return nil, "", "", "", 0
}

func playlistTrackTags(path string) (artists []string, album, title string) {
	artists, album, title, _ = playlistRecordingEvidence(path)
	return artists, album, title
}

func playlistAlbumTagMatches(expected, actual string) bool {
	want := playlistMatchKey(expected)
	got := playlistMatchKey(actual)
	if want == "" || got == "" {
		return false
	}
	if got == want {
		return true
	}
	// 有些工具会在专辑标签前拼上发行艺人，但直接按词后缀匹配会让
	// "Hits" 误命中 "Greatest Hits"。只有实际标签明确以分隔符拼接时才接受后缀。
	raw := strings.TrimSpace(actual)
	for _, sep := range []string{" - ", " – ", " — ", " － ", " / "} {
		if idx := strings.LastIndex(raw, sep); idx > 0 {
			if playlistMatchKey(raw[idx+len(sep):]) == want {
				return true
			}
		}
	}
	return false
}

func playlistArtistFallbackMatches(expected, pathArtist string) bool {
	want := splitPlaylistArtists(expected)
	if playlistArtistsMatch(want, []string{pathArtist}) {
		return true
	}
	// Publish paths use an underscore where the source catalogue used a slash,
	// while imported folders often use a comma or ampersand between credits.
	// Split those separators only when the playlist itself names multiple
	// artists, so a legitimate comma inside one stage name cannot regress.
	if len(flattenPlaylistArtists(want)) < 2 {
		return false
	}
	normalized := strings.NewReplacer(
		",", " / ", "，", " / ", "&", " / ", "＆", " / ", "+", " / ", "＋", " / ", " and ", " / ", " & ", " / ",
	).Replace(pathArtist)
	return playlistArtistsMatch(want, splitPlaylistArtists(normalized))
}
func playlistArtistTagMatches(expected string, actual []string) bool {
	if len(actual) == 0 {
		return false
	}
	switch libraryPathKey(expected) {
	case "various artists", "群星":
		for _, artist := range actual {
			if libraryPathKey(artist) != "" {
				return true
			}
		}
		return false
	default:
		return playlistArtistsMatch(splitPlaylistArtists(expected), actual)
	}
}

// Compilation folders share an album artist, so only the embedded track
// artist can distinguish recordings with the same title.
func (index playlistLibraryIndex) hasCompilationTrack(artist, album, title string) bool {
	if index.contextDone() {
		return false
	}
	pathArtist := playlistMatchKey(artist)
	for _, id := range index.tracks[[3]string{pathArtist, album, playlistMatchKey(title)}] {
		if index.contextDone() {
			return false
		}
		if pathArtist != playlistMatchKey(hotSlowCompilationArtist) && index.isUnchanged(id) {
			return true
		}
	}
	unified := playlistMatchKey(hotSlowCompilationAlbum)
	track := [2]string{compilationArtistKey([]string{artist}), playlistMatchKey(title)}
	return index.compilationMatches(unified)[track] || album != unified && index.compilationMatches(album)[track]
}

func (index playlistLibraryIndex) compilationMatches(album string) map[[2]string]bool {
	if index.contextDone() {
		return nil
	}
	build := func() (map[[2]string]bool, bool) {
		matches := map[[2]string]bool{}
		for _, id := range index.albumMembers[album] {
			if index.contextDone() {
				return nil, false
			}
			if !index.isUnchanged(id) {
				continue
			}
			path, found := index.pathFor(id)
			if !found {
				continue
			}
			artists, albumTag, titleTag := index.trackTags(path)
			artistKey := compilationArtistKey(artists)
			if isHotSlowCompilationAlbum(albumTag) && artistKey != "" && titleTag != "" {
				matches[[2]string{artistKey, playlistMatchKey(titleTag)}] = true
			}
		}
		return matches, !index.contextDone()
	}
	if index.metadata != nil {
		return index.metadata.compilationFor(index.useIndexSnapshot, album, build)
	}
	if matches, checked := index.compilationTags[album]; checked {
		return matches
	}
	matches, cacheable := build()
	if cacheable {
		index.compilationTags[album] = matches
	}
	return matches
}

func compilationArtistKey(values []string) string {
	var artists []string
	for _, value := range values {
		for _, artist := range splitPlaylistArtists(value) {
			if key := playlistMatchKey(artist); key != "" {
				artists = append(artists, key)
			}
		}
	}
	sort.Strings(artists)
	return strings.Join(artists, "\x00")
}

func compilationTrackTags(path string) (artists []string, album, title string) {
	return playlistTrackTags(path)
}

func (index playlistLibraryIndex) contextDone() bool {
	return index.ctx != nil && index.ctx.Err() != nil
}

func (index playlistLibraryIndex) isUnchanged(id string) bool {
	if index.useIndexSnapshot {
		_, found := index.records[id]
		return found
	}
	if len(index.scanFiles) > 0 && index.scanPresence(id) {
		return true
	}
	compute := func() (playlistPresenceResult, bool) {
		ctx := index.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if err := ctx.Err(); err != nil {
			return playlistPresenceResult{}, false
		}
		if entry, found := index.records[id]; found {
			path, pathFound := index.pathFor(id)
			if !pathFound {
				return playlistPresenceResult{}, ctx.Err() == nil
			}
			info, statErr := os.Lstat(path)
			if statErr != nil || !info.Mode().IsRegular() {
				return playlistPresenceResult{}, ctx.Err() == nil
			}
			if entry.HasIndexedStat() {
				return playlistPresenceResult{unchanged: entry.IndexedStatMatches(info.Size(), info.ModTime().UnixNano())}, ctx.Err() == nil
			}
			// Playlist presence asks whether the indexed release still exists,
			// not whether every byte is uncorrupted. A regular file at the indexed
			// path is enough to stamp the current size/mtime snapshot. Content
			// integrity remains the job of full-library verification, so a large
			// playlist must never hash the whole music disk just to render.
			return playlistPresenceResult{unchanged: true, snapshot: &audiorelease.VerifiedPresence{RequestID: id, RootID: entry.RootID, Track: entry.Track}}, ctx.Err() == nil
		}
		// Every indexed release is present in records above. An unknown id must
		// not fall back to a full-file hash on a playlist request.
		return playlistPresenceResult{}, ctx.Err() == nil
	}
	if index.presence != nil {
		return index.presence.verify(id, compute)
	}
	ok, checked := index.verified[id]
	if !checked {
		result, cacheable := compute()
		ok = result.unchanged
		if cacheable {
			if result.snapshot != nil {
				index.pendingSnapshots[id] = *result.snapshot
			}
			index.verified[id] = ok
		}
	}
	return ok
}

func (index *playlistLibraryIndex) commitPresenceSnapshots() {
	_ = index.flushPresenceSnapshots()
}

func (index *playlistLibraryIndex) flushPresenceSnapshots() error {
	if index == nil || index.engine == nil {
		return nil
	}
	items := []audiorelease.VerifiedPresence{}
	if index.presence != nil {
		items = index.presence.takePending()
	} else {
		for _, item := range index.pendingSnapshots {
			items = append(items, item)
		}
		index.pendingSnapshots = map[string]audiorelease.VerifiedPresence{}
	}
	if len(items) == 0 {
		return nil
	}
	if err := audiorelease.StampVerifiedPresences(index.engine, items); err != nil {
		// StampVerifiedPresences is idempotent. Keep failed items pending so a
		// later batch can retry them without forcing a full file hash again.
		if index.presence != nil {
			index.presence.restorePending(items)
		} else {
			for _, item := range items {
				index.pendingSnapshots[item.RequestID] = item
			}
		}
		return err
	}
	return nil
}

// hasAlbum reports whether the requested album already exists as a verified
// library release. hasAlbumGap alone cannot answer this: it is false both for
// a complete album and for an album that is entirely absent. Album completion
// must distinguish those states so a recording that happens to exist in a
// compilation does not suppress the requested album.
func (index playlistLibraryIndex) hasAlbum(artist, album string) bool {
	if index.contextDone() {
		return false
	}
	artist, album = strings.TrimSpace(artist), strings.TrimSpace(album)
	if artist == "" || album == "" {
		return false
	}
	key := [2]string{libraryPathKey(artist), libraryPathKey(album)}
	for _, id := range index.albums[key] {
		if index.contextDone() {
			return false
		}
		if index.isUnchanged(id) {
			return true
		}
	}
	// Embedded tags and sanitized filesystem names can still identify an album
	// even when the path components do not form the normal artist/album pair.
	candidates := append([]string(nil), index.albumMembers[playlistMatchKey(album)]...)
	candidates = append(candidates, index.albumTailMembers[playlistMatchKey(album)]...)
	seen := map[string]bool{}
	for _, id := range candidates {
		if index.contextDone() {
			return false
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if !index.isUnchanged(id) {
			continue
		}
		path, found := index.pathFor(id)
		if !found {
			continue
		}
		artists, albumTag, _ := index.trackTags(path)
		if !playlistAlbumTagMatches(album, albumTag) {
			continue
		}
		pathArtist, _, _ := trackPathOf(path)
		if playlistArtistTagMatches(artist, artists) || playlistArtistFallbackMatches(artist, pathArtist) {
			return true
		}
	}
	return false
}

func (index playlistLibraryIndex) needsAlbumCompletion(artist, album, title string) bool {
	if !index.hasAlbum(artist, album) || !index.hasTrack(artist, album, title) {
		return true
	}
	switch index.albumCompletionState(artist, album) {
	case playlistAlbumComplete:
		return false
	case playlistAlbumIncomplete:
		return true
	default:
		// A missing TRACKTOTAL is not evidence of a gap. Many legitimate
		// singles, compilations and older rips omit it. Queue only when the
		// persisted metadata proves that a same-path candidate belongs to a
		// different album; the bounded background catalogue audit resolves the
		// remaining unknowns without creating thousands of speculative jobs.
		return index.albumHasConflictingMetadata(artist, album, title)
	}
}

func (index playlistLibraryIndex) albumHasConflictingMetadata(artist, album, title string) bool {
	if index.contextDone() {
		return false
	}
	want := playlistMatchKey(title)
	if want == "" {
		return false
	}
	keys := []string{want}
	if featured := playlistFeaturedTitleKey(title, artist); featured != "" && featured != want {
		keys = append(keys, featured)
	}
	seen := map[string]bool{}
	sawConflicting := false
	for _, key := range keys {
		ids := append([]string(nil), index.titleCandidates[key]...)
		ids = append(ids, index.titleCandidates[playlistCompactTitleKey(key)]...)
		for _, id := range ids {
			if index.contextDone() {
				return false
			}
			if seen[id] || !index.isUnchanged(id) {
				continue
			}
			seen[id] = true
			path, found := index.pathFor(id)
			if !found {
				continue
			}
			tags := index.recording(path)
			if playlistMatchKey(tags.title) != key || !playlistArtistTagMatches(artist, tags.artists) {
				continue
			}
			if playlistAlbumTagMatches(album, tags.album) {
				// One exact recording in the catalogued release is enough to
				// explain an unknown total. Other unrelated files in the folder
				// must not turn every playlist row into speculative work.
				return false
			}
			sawConflicting = true
		}
	}
	return sawConflicting
}

// A path-only match is not proof that an album is complete. A local release is
// confirmed complete only when an unchanged FLAC in the target artist/album
// folder carries a matching album tag and an explicit track total equal to the
// number of unchanged files in that folder. Unknown evidence is deliberately
// reported as not complete so the album job can verify the source release
// instead of suppressing it forever.
func (index playlistLibraryIndex) albumCompletionState(artist, album string) playlistAlbumState {
	if index.contextDone() {
		return playlistAlbumUnknown
	}
	key := [2]string{libraryPathKey(artist), libraryPathKey(album)}
	build := func() (playlistAlbumState, bool) {
		ids := append([]string(nil), index.albums[key]...)
		exact := make(map[string]bool, len(ids))
		for _, id := range ids {
			exact[id] = true
		}
		// Sanitized or flat folder layouts can live outside the canonical
		// artist/album pair. Include embedded album-name candidates, but only
		// after repeating the same artist and album checks used by hasAlbum.
		fallback := append([]string(nil), index.albumMembers[playlistMatchKey(album)]...)
		fallback = append(fallback, index.albumTailMembers[playlistMatchKey(album)]...)
		seen := make(map[string]bool, len(ids)+len(fallback))
		for _, id := range ids {
			seen[id] = true
		}
		for _, id := range fallback {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
		present := 0
		explicitTotal := 0
		for _, id := range ids {
			if index.contextDone() {
				return playlistAlbumUnknown, false
			}
			path, found := index.pathFor(id)
			if !found || !index.isUnchanged(id) {
				continue
			}
			isFLAC := strings.EqualFold(filepath.Ext(path), ".flac")
			var tags playlistRecordingTags
			if isFLAC {
				tags = index.recording(path)
			}
			if !exact[id] {
				artists, albumTag := tags.artists, tags.album
				if !isFLAC {
					artists, albumTag, _ = index.trackTags(path)
				}
				pathArtist, _, _ := trackPathOf(path)
				if !playlistAlbumTagMatches(album, albumTag) ||
					(!playlistArtistTagMatches(artist, artists) && !playlistArtistFallbackMatches(artist, pathArtist)) {
					continue
				}
			}
			present++
			trackTotal := tags.trackTotal
			if isFLAC && !tags.trackTotalKnown {
				trackTotal = index.albumTrackTotal(path)
			}
			if !isFLAC || trackTotal <= 0 || !playlistAlbumTagMatches(album, tags.album) {
				continue
			}
			if explicitTotal != 0 && explicitTotal != trackTotal {
				return playlistAlbumIncomplete, !index.contextDone()
			}
			explicitTotal = trackTotal
		}
		if index.contextDone() {
			return playlistAlbumUnknown, false
		}
		switch {
		case explicitTotal == 0:
			return playlistAlbumUnknown, true
		case present < explicitTotal:
			return playlistAlbumIncomplete, true
		case present == explicitTotal:
			return playlistAlbumComplete, true
		default:
			// Duplicate formats or stale extra rows exceed the advertised
			// track total. They require verification instead of claiming the
			// album is complete.
			return playlistAlbumUnknown, true
		}
	}
	if index.metadata != nil {
		return index.metadata.albumStateFor(index.useIndexSnapshot, key, build)
	}
	v, _ := build()
	return v
}

func (index playlistLibraryIndex) hasAlbumGap(artist, album string) bool {
	return index.albumCompletionState(artist, album) == playlistAlbumIncomplete
}

// enqueuePlaylistTracks starts the work for the selected rows.
func (a *App) enqueuePlaylistTracks(ctx context.Context, playlistJobID string, rows []playlistTrack, indices []int, opts playlistEnqueueOptions) (playlistEnqueueReport, error) {
	report := playlistEnqueueReport{}
	library, err := a.loadPlaylistLibrary()
	if err != nil {
		return report, err
	}
	selectedRows := make([]playlistTrack, len(indices))
	for position, index := range indices {
		if index < 0 || index >= len(rows) {
			return report, fmt.Errorf("曲目序号超出范围：%d", index)
		}
		selectedRows[position] = rows[index]
	}
	snapshotMode := !opts.VerifyFiles && len(library.scanFiles) > 0
	library.ctx = ctx
	library.useIndexSnapshot = snapshotMode
	var selectedPresence []bool
	var presenceErr error
	if !snapshotMode {
		selectedPresence, presenceErr = playlistPresenceForIndexContext(ctx, freshPlaylistVerificationIndex(library), selectedRows)
	} else {
		selectedPresence, presenceErr = playlistPresenceForIndexSnapshotContext(ctx, library, selectedRows)
	}
	if presenceErr != nil {
		return report, presenceErr
	}
	present := make(map[int]bool, len(indices))
	for position, index := range indices {
		present[index] = selectedPresence[position]
	}
	sites := []string{}
	if settings, err := a.loadSiteSettings(); err == nil {
		sites = settings.EnabledSites
	}
	budget := 0
	if settings, err := a.loadDownloadSettings(); err == nil {
		budget = settings.TokenBudget
	}
	// Playlist rows lack the measured duration required for catalogue confirmation.
	// Do not issue one serial external lookup per album while building the queue.
	var client *musicbrainz.Client
	if opts.CatalogBaseURL != "" && loopbackURL(opts.CatalogBaseURL) {
		client = musicbrainz.NewClient()
		client.BaseURL = opts.CatalogBaseURL
	}
	seenTracks := map[string]bool{}
	seenAlbums := map[string]bool{}
	albumJobIDs := map[string]string{}
	createdSet := map[string]bool{}
	reusedSet := map[string]bool{}
	for _, index := range indices {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if index < 0 || index >= len(rows) {
			return report, fmt.Errorf("曲目序号超出范围：%d", index)
		}
		row := rows[index]
		title := strings.TrimSpace(row.Title)
		artist := strings.TrimSpace(row.Artist)
		if title == "" {
			continue
		}
		trackKey := artistnorm.Key(artist) + "\x00" + normalizeKey(normalizePlaylistAlbumTitle(row.Album)) + "\x00" + normalizeKey(title)
		if row.NeteaseSongID > 0 {
			trackKey = "netease:" + strconv.FormatInt(row.NeteaseSongID, 10)
		}
		if seenTracks[trackKey] {
			dup := artist + " - " + title + "（歌单内重复）"
			report.Skipped = append(report.Skipped, dup)
			report.Duplicates = append(report.Duplicates, dup)
			continue
		}
		seenTracks[trackKey] = true
		report.Tracks++
		album := normalizePlaylistAlbumTitle(row.Album)
		albumCompletion := opts.AlbumCompletion && album != "" && !isHotSlowCompilationAlbum(album)
		// A recording can already exist in a compilation or another release
		// while the playlist's target album is missing. Album completion is a
		// separate requirement: only skip the row when that target album is
		// present and has no known missing tracks.
		if present[index] && (!albumCompletion || !library.needsAlbumCompletion(artist, album, title)) {
			report.Skipped = append(report.Skipped, artist+" - "+title)
			continue
		}
		if albumCompletion && album != "" {
			key := playlistAlbumGroupKey(row, album)
			if seenAlbums[key] {
				if !present[index] {
					a.recordPlaylistPlacementForManifest(playlistJobID, rows, index, row, albumJobIDs[key])
				}
				continue
			}
			jobID, reused, err := a.startPlaylistAlbumJobWithStatus(ctx, client, playlistJobID, sites, budget, row, albumCompletion, opts.NeteaseOnly, opts.effectivePriority())
			if err != nil {
				report.Unmatched = append(report.Unmatched, artist+" - "+album+": "+err.Error())
				continue
			}
			seenAlbums[key] = true
			albumJobIDs[key] = jobID
			if !present[index] {
				a.recordPlaylistPlacementForManifest(playlistJobID, rows, index, row, jobID)
			}
			if reused {
				if !reusedSet[jobID] {
					reusedSet[jobID] = true
					report.Reused = append(report.Reused, jobID)
				}
			} else if !createdSet[jobID] {
				createdSet[jobID] = true
				report.Created = append(report.Created, jobID)
				report.Albums++
			}
			continue
		}
		jobID, reused, err := a.startPlaylistAlbumJobWithStatus(ctx, client, playlistJobID, sites, budget, row, albumCompletion, opts.NeteaseOnly, opts.effectivePriority())
		if err != nil {
			report.Unmatched = append(report.Unmatched, artist+" - "+title+": "+err.Error())
			continue
		}
		if !present[index] {
			a.recordPlaylistPlacementForManifest(playlistJobID, rows, index, row, jobID)
		}
		if reused {
			if !reusedSet[jobID] {
				reusedSet[jobID] = true
				report.Reused = append(report.Reused, jobID)
			}
		} else if !createdSet[jobID] {
			createdSet[jobID] = true
			report.Created = append(report.Created, jobID)
		}
	}
	library.commitPresenceSnapshots()
	return report, nil
}

func playlistAlbumGroupKey(row playlistTrack, album string) string {
	if isHotSlowCompilationAlbum(album) {
		return "compilation:" + normalizeKey(album)
	}
	if row.NeteaseAlbumID > 0 {
		return "netease-album:" + strconv.FormatInt(row.NeteaseAlbumID, 10)
	}
	return "artist-album:" + artistnorm.Key(row.Artist) + "\x00" + normalizeKey(album)
}

func playlistJobReusable(stage string) bool {
	switch stage {
	case "completed", "failed", "cancelled", "skipped", "needs_review":
		return false
	default:
		return true
	}
}

// playlistJobTargetReusable 用于按目标 digest 定位到的既有任务：目标未变时
// needs_review 是等待人工核对的有效任务，复用而不是反复取消重建。
func playlistJobTargetReusable(stage string) bool {
	if stage == "needs_review" {
		return true
	}
	return playlistJobReusable(stage)
}

func playlistJobNeedsSupersede(job workflow.Job) bool {
	return !job.CancelRequested && (job.Stage == "needs_review" || liveWorkflowStage(job.Stage))
}

// supersedePlaylistFamily cancels every live or review descendant of an old
// playlist revision. A root may already be completed while its search child is
// still queued or blocked; cancelling only the root would leave that child
// running beside the replacement revision.
func (a *App) supersedePlaylistFamily(root string) error {
	return a.supersedePlaylistFamilyExcept(root, "")
}

func (a *App) supersedePlaylistFamilyExcept(root, keep string) error {
	family, err := a.flows.Family(root)
	if err != nil {
		return err
	}
	for _, job := range family {
		if job.ID == keep || !playlistJobNeedsSupersede(job) {
			continue
		}
		requestID := boundedReviewRequestID("supersede-" + job.ID + "-" + strconv.FormatUint(job.Revision, 10))
		if _, err := a.flows.Control(requestID, job.ID, "cancel", a.now().UnixNano()); err != nil && !errors.Is(err, workflow.ErrStale) {
			return err
		}
	}
	family, err = a.flows.Family(root)
	if err != nil {
		return err
	}
	for _, job := range family {
		if job.ID != keep && playlistJobNeedsSupersede(job) {
			return fmt.Errorf("旧歌单任务 %s 未能安全取消", job.ID)
		}
	}
	return nil
}

func replacementPlaylistCandidateID(base string, revision uint64, attempt int64) string {
	seed := fmt.Sprintf("%s/%d/%d", base, revision, attempt)
	sum := sha256.Sum256([]byte(seed))
	return base + "-r-" + hex.EncodeToString(sum[:6])
}

func (a *App) replacementPlaylistJobID(base string, revision uint64) (string, bool, error) {
	for attempt := int64(0); attempt < 64; attempt++ {
		candidate := replacementPlaylistCandidateID(base, revision, attempt)
		existing, err := a.flows.Job(candidate)
		if err != nil {
			return "", false, err
		}
		if existing == nil {
			return candidate, false, nil
		}
		if !existing.CancelRequested && playlistJobTargetReusable(existing.Stage) {
			return candidate, true, nil
		}
	}
	return "", false, fmt.Errorf("could not allocate a replacement playlist job id")
}

// findReusableReplacementJob finds a live replacement family for base without
// scanning the whole workflow root index. Replacement IDs are deterministic
// hashes of (base, prior revision, attempt), so checking the bounded candidate
// grid is enough to recover replacements created before this process started
// or before the in-memory observation cache was populated.
func (a *App) findReusableReplacementJob(base string, revision uint64, priority int) (string, string, error) {
	if revision == 0 {
		revision = 1
	}
	const revWindow = 64
	const maxAttempts = 64
	const maxProbes = 2048
	probes := 0
	minRevision := uint64(1)
	if revision > revWindow {
		minRevision = revision - revWindow + 1
	}
	for rev := revision; rev >= minRevision; rev-- {
		for attempt := int64(0); attempt < maxAttempts; attempt++ {
			probes++
			if probes > maxProbes {
				return "", "", nil
			}
			candidate := replacementPlaylistCandidateID(base, rev, attempt)
			job, err := a.flows.Job(candidate)
			if err != nil {
				return "", "", err
			}
			if job == nil {
				// A missing attempt for this revision ends the deterministic
				// attempt chain; later attempts were never allocated.
				if attempt == 0 {
					break
				}
				continue
			}
			if !job.CancelRequested && playlistJobTargetReusable(job.Stage) && job.Priority > 0 && job.Priority <= priority {
				return job.ID, job.Stage, nil
			}
		}
		if rev == 1 || rev == 0 {
			break
		}
	}
	return "", "", nil
}

// startPlaylistAlbumJob creates one expand job. The album is the unit the
// pipeline works in, so the job is named after it and the row is the evidence.
func (a *App) startPlaylistAlbumJob(ctx context.Context, client *musicbrainz.Client, playlistJobID string, sites []string, budget int, row playlistTrack, albumCompletion, neteaseOnly bool) (string, error) {
	jobID, _, err := a.startPlaylistAlbumJobWithStatus(ctx, client, playlistJobID, sites, budget, row, albumCompletion, neteaseOnly, workflowPriorityDefault)
	return jobID, err
}

func (a *App) startPlaylistAlbumJobWithStatus(ctx context.Context, client *musicbrainz.Client, playlistJobID string, sites []string, budget int, row playlistTrack, albumCompletion, neteaseOnly bool, priority int) (string, bool, error) {
	artist := strings.TrimSpace(row.Artist)
	album := normalizePlaylistAlbumTitle(row.Album)
	title := strings.TrimSpace(row.Title)
	expected := title
	if album != "" {
		expected = album
	}
	slug := strings.TrimPrefix(playlistJobID, "pl-")
	if len(slug) > 32 {
		slug = slug[:32]
	}
	keyTitle := title
	if albumCompletion && album != "" {
		keyTitle = ""
	}
	parts := []string{playlistJobID, artistnorm.Key(artist), normalizeKey(album), normalizeKey(keyTitle)}
	// 同名不同网易云专辑必须生成不同 jobKey，否则会复用另一张专辑的任务。
	if row.NeteaseAlbumID > 0 {
		parts = append(parts, "netease-album:"+strconv.FormatInt(row.NeteaseAlbumID, 10))
	}
	if neteaseOnly {
		parts = append(parts, "netease-only")
	}
	jobKey, _ := json.Marshal(parts)
	sum := sha256.Sum256(jobKey)
	baseJobID := "trk-" + slug + "-" + hex.EncodeToString(sum[:6])
	unlockBase := a.lockKey("playlist:" + baseJobID)
	defer unlockBase()
	jobID := baseJobID
	replacing := false
	existing, err := a.flows.Job(baseJobID)
	if err != nil {
		return "", false, err
	}
	if existing != nil {
		if !existing.CancelRequested && playlistJobTargetReusable(existing.Stage) && workflow.EffectivePriority(*existing) <= priority {
			return baseJobID, true, nil
		}
		var reusedReplacement bool
		jobID, reusedReplacement, err = a.replacementPlaylistJobID(baseJobID, existing.Revision)
		if err != nil {
			return "", false, err
		}
		if reusedReplacement {
			return jobID, true, nil
		}
		replacing = true
	}
	identity := a.playlistIdentity(ctx, client, jobID, row)
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	expectedDuration := 0
	if seconds, parseErr := strconv.ParseFloat(strings.TrimSpace(row.Duration), 64); parseErr == nil && seconds > 0 && seconds <= 24*3600 {
		expectedDuration = int(seconds + 0.5)
	}
	plan := SearchPlan{
		RootJobID: jobID, Scene: "expand",
		Query: strings.TrimSpace(artist + " " + firstNonEmpty(title, expected)), ExpectedTitle: expected, ExpectedArtist: artist,
		EnabledSites: sites, StreamingEnabled: true, Identity: identity, Budget: budget, PlaylistTrack: title, ExpectedDuration: expectedDuration,
		NeteaseOnly: neteaseOnly, NeteaseTrackOnly: album == "" || isHotSlowCompilationAlbum(album) || neteaseOnly && !albumCompletion, NeteaseSongID: row.NeteaseSongID, NeteaseAlbumID: row.NeteaseAlbumID,
		AlbumArtist: func() string {
			if isHotSlowCompilationAlbum(album) {
				return hotSlowCompilationArtist
			}
			return ""
		}(),
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return "", false, err
	}
	label := expected
	if artist != "" {
		label = artist + " - " + expected
	}
	evidence := plan.evidence()
	if evidence.ID == "" {
		evidence = playlistRowEvidence(jobID, playlistJobID, row)
	}
	if priority <= 0 {
		priority = workflowPriorityDefault
	}
	if _, err := a.flows.Start(boundedReviewRequestID("start-"+jobID), workflow.Start{
		JobID: jobID, BatchID: playlistJobID, Scene: "expand", Stage: "identifying", Label: label,
		Priority: priority, Payload: raw, Evidence: []workflow.EvidenceInput{evidence}, NowNS: a.now().UnixNano(),
	}); err != nil {
		return "", false, err
	}
	// 先成功创建替换任务，再取消旧任务：替换任务创建失败时旧任务保持原状。
	// 若随后取消失败，撤掉刚创建的替换任务并返回错误，避免并发/重试产生重复任务。
	if replacing {
		if err := a.supersedePlaylistFamilyExcept(baseJobID, jobID); err != nil {
			nowNS := a.now().UnixNano()
			_, _ = a.flows.Control(boundedReviewRequestID("cancel-replacement-"+jobID+"-"+strconv.FormatInt(nowNS, 10)), jobID, "cancel", nowNS)
			return "", false, err
		}
	}
	return jobID, false, nil
}

// playlistIdentity states what the playlist itself asserted. NetEase rows
// carry song and album IDs, so those platform IDs are the strongest evidence
// already available at enqueue time and no external lookup is needed. For
// imported rows without those IDs a caller may inject a loopback catalogue in
// tests; production never performs one serial lookup per album here.
func (a *App) playlistIdentity(ctx context.Context, client *musicbrainz.Client, jobID string, row playlistTrack) Identity {
	artist := strings.TrimSpace(row.Artist)
	album := normalizePlaylistAlbumTitle(row.Album)
	title := strings.TrimSpace(row.Title)
	if artist == "" || album == "" {
		return Identity{}
	}
	if row.NeteaseSongID > 0 || row.NeteaseAlbumID > 0 {
		payload, _ := json.Marshal(map[string]any{
			"source": "netease", "artist": artist, "album": album, "title": title,
			"netease_song_id": row.NeteaseSongID, "netease_album_id": row.NeteaseAlbumID,
			"duration_ms": playlistDurationMillis(row.Duration),
		})
		subject := fmt.Sprintf("netease:track:%d", row.NeteaseSongID)
		if row.NeteaseAlbumID > 0 {
			subject = fmt.Sprintf("netease:album:%d", row.NeteaseAlbumID)
		}
		sum := sha256.Sum256(append([]byte(jobID+"/netease/"+subject+"/"), payload...))
		return Identity{
			ID: "plsrc" + hex.EncodeToString(sum[:10]), Kind: "api", Source: "netease",
			SubjectID: subject, TracklistVerified: true, IdentityConfirmed: true, Payload: string(payload),
		}
	}
	if client != nil {
		if lookup, err := identifyCatalogLookup(ctx, client, a.engine, catalogIdentifyRequest{
			Artist: artist, Album: album, Title: title,
			Tracks: []catalogTrackRequest{{Title: title, Artists: []string{artist}}},
		}, catalogBudget, catalogTTL); err == nil && lookup.MusicBrainz != nil && lookup.MusicBrainz.ReleaseID != "" {
			for _, result := range lookup.Results {
				if result.IdentityConfirmed && result.Status == "confirmed" {
					payload, _ := json.Marshal(lookup.MusicBrainz)
					sum := sha256.Sum256([]byte(jobID + "/" + lookup.MusicBrainz.ReleaseID))
					return Identity{
						ID:   "plid" + hex.EncodeToString(sum[:10]),
						Kind: "catalog", Source: "musicbrainz", SubjectID: lookup.MusicBrainz.ReleaseID,
						TracklistVerified: true, IdentityConfirmed: true, Payload: string(payload),
					}
				}
			}
		}
	}
	payload, _ := json.Marshal(map[string]any{"artist": artist, "album": album, "title": title, "source": "playlist"})
	// The evidence id includes the job: the store keeps ids unique across the
	// whole profile, so two jobs built from the same row (a re-enqueue, or a
	// second row from the same album) must not reuse one.
	sum := sha256.Sum256(append([]byte(jobID+"/"+artist+"/"+album+"/"+title+"/"), payload...))
	return Identity{
		ID: "plsrc" + hex.EncodeToString(sum[:10]), Kind: "api", Source: "playlist",
		SubjectID: "", TracklistVerified: true, IdentityConfirmed: true, Payload: string(payload),
	}
}

func playlistDurationMillis(secondsText string) int64 {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(secondsText), 64)
	if err != nil || seconds <= 0 || seconds > 24*3600 {
		return 0
	}
	return int64(seconds*1000 + 0.5)
}

// playlistRowEvidence records the row a job came from when the catalogue had
// nothing to confirm.
func playlistRowEvidence(jobID, playlistJobID string, row playlistTrack) workflow.EvidenceInput {
	payload, _ := json.Marshal(map[string]any{"artist": row.Artist, "title": row.Title, "album": row.Album, "duration_ms": playlistDurationMillis(row.Duration), "netease_song_id": row.NeteaseSongID, "netease_album_id": row.NeteaseAlbumID, "playlist_job": playlistJobID})
	sum := sha256.Sum256(append([]byte(jobID+"/"), payload...))
	return workflow.EvidenceInput{
		ID: "plrow" + hex.EncodeToString(sum[:10]), Kind: "catalog", Source: "playlist",
		SubjectID: playlistJobID, Payload: payload,
	}
}

func playlistSelection(total int, requested []int) []int {
	if len(requested) == 0 {
		out := make([]int, total)
		for i := range out {
			out[i] = i
		}
		return out
	}
	seen := map[int]bool{}
	out := make([]int, 0, len(requested))
	for _, index := range requested {
		if index < 0 || index >= total || seen[index] {
			continue
		}
		seen[index] = true
		out = append(out, index)
	}
	return out
}

// playlistTrackRows reads the M3U a playlist job was created with.
func (a *App) playlistTrackRows(jobID string) ([]playlistTrack, string, error) {
	path, found := a.playlistFile(jobID)
	if !found {
		return nil, "", fmt.Errorf("没有找到这份歌单的曲目文件")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	rows, name, err := parseM3U(data)
	if err != nil {
		return nil, "", err
	}
	if len(rows) == 0 {
		return nil, name, fmt.Errorf("歌单里没有曲目")
	}
	return rows, name, nil
}

func playlistAuditVerification(r *http.Request) string {
	if r != nil && r.URL.Query().Get("verify") == "1" {
		return "file_stat"
	}
	return "index_snapshot"
}

// playlistTracksView is GET /v1/playlists/tracks?job=<id>.
func (a *App) playlistTracksView(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.URL.Query().Get("job"))
	if !workflow.ValidID(jobID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	rows, name, err := a.playlistTrackRows(jobID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "PLAYLIST_NOT_FOUND", "error": err.Error()})
		return
	}
	type rowView struct {
		Index                  int    `json:"index"`
		Artist                 string `json:"artist"`
		Title                  string `json:"title"`
		Album                  string `json:"album,omitempty"`
		Present                bool   `json:"present"`
		AlbumPresent           bool   `json:"album_present"`
		AlbumIncomplete        bool   `json:"album_incomplete"`
		AlbumCompletionNeeded  bool   `json:"album_completion_needed"`
		AlbumCompletionUnknown bool   `json:"album_completion_unknown"`
	}
	includeTracks := r.URL.Query().Get("summary") != "1"
	started := time.Now()
	library, err := a.loadPlaylistLibrary()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "LIBRARY_UNAVAILABLE", "error": "曲库索引读取失败：" + err.Error()})
		return
	}
	log.Printf("playlist audit job=%s stage=index records=%d elapsed=%s", jobID, len(library.records), time.Since(started).Round(time.Millisecond))
	playlistDigest := playlistRowsDigest(name, rows)
	if cached, found := a.loadPlaylistAuditCacheEntry(a.libraryDir(), jobID); found && cached.valid(playlistDigest, library.signature, len(rows), a.now()) && playlistAuditVerification(r) == "index_snapshot" {
		var out any
		if includeTracks {
			tracks := make([]rowView, 0, len(rows))
			for i, row := range rows {
				state := cached.States[i]
				tracks = append(tracks, rowView{
					Index: i, Artist: row.Artist, Title: row.Title, Album: row.Album, Present: state.Present,
					AlbumPresent: state.AlbumPresent, AlbumIncomplete: state.AlbumIncomplete, AlbumCompletionNeeded: state.AlbumCompletionNeeded, AlbumCompletionUnknown: state.AlbumCompletionUnknown,
				})
			}
			out = tracks
		}
		response := map[string]any{
			"ok": true, "name": name, "summary": cached.Summary, "total": len(rows),
			"cached": true, "checked_ns": cached.CheckedNS, "verification": playlistAuditVerification(r),
		}
		if includeTracks {
			response["tracks"] = out
		}
		writeJSON(w, http.StatusOK, response)
		return
	}

	verifyFiles := playlistAuditVerification(r) == "file_stat"
	library.ctx = r.Context()
	library.useIndexSnapshot = !verifyFiles
	var present []bool
	var presenceErr error
	if verifyFiles {
		present, presenceErr = playlistPresenceForIndexContext(r.Context(), freshPlaylistVerificationIndex(library), rows)
	} else {
		present, presenceErr = playlistPresenceForIndexSnapshotContext(r.Context(), library, rows)
	}
	log.Printf("playlist audit job=%s stage=presence rows=%d mode=%s elapsed=%s", jobID, len(rows), playlistAuditVerification(r), time.Since(started).Round(time.Millisecond))
	if presenceErr != nil {
		if r.Context().Err() == nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "PLAYLIST_PRESENCE_FAILED", "error": presenceErr.Error()})
		}
		return
	}
	states := make([]playlistAuditRowState, len(rows))
	out := make([]rowView, 0, len(rows))
	if !includeTracks {
		out = nil
	}
	summary := playlistAuditSummary{Total: len(rows)}
	for i, row := range rows {
		albumPresent, albumIncomplete, completionNeeded, completionUnknown := true, false, !present[i], false
		album := normalizePlaylistAlbumTitle(row.Album)
		if album != "" && !isHotSlowCompilationAlbum(album) {
			albumPresent = library.hasAlbum(row.Artist, album)
			albumState := library.albumCompletionState(row.Artist, album)
			albumIncomplete = albumPresent && albumState == playlistAlbumIncomplete
			completionUnknown = albumPresent && albumState == playlistAlbumUnknown
			completionNeeded = !present[i] || library.needsAlbumCompletion(row.Artist, album, row.Title)
		}
		states[i] = playlistAuditRowState{
			Present: present[i], AlbumPresent: albumPresent, AlbumIncomplete: albumIncomplete,
			AlbumCompletionNeeded: completionNeeded, AlbumCompletionUnknown: completionUnknown,
		}
		if present[i] {
			summary.Present++
		}
		if albumPresent {
			summary.AlbumPresent++
		}
		if albumIncomplete {
			summary.AlbumIncomplete++
		}
		if completionNeeded {
			summary.CompletionNeeded++
		}
		if completionUnknown {
			summary.CompletionUnknown++
		}
		if includeTracks {
			out = append(out, rowView{
				Index: i, Artist: row.Artist, Title: row.Title, Album: row.Album, Present: present[i],
				AlbumPresent: albumPresent, AlbumIncomplete: albumIncomplete, AlbumCompletionNeeded: completionNeeded, AlbumCompletionUnknown: completionUnknown,
			})
		}
	}
	summary.Missing = summary.Total - summary.Present
	checkedNS := a.now().UnixNano()
	_ = a.savePlaylistAuditCacheEntry(a.libraryDir(), jobID, playlistAuditCacheEntry{
		PlaylistDigest: playlistDigest, LibrarySignature: library.signature, States: states, Summary: summary, CheckedNS: checkedNS,
	})
	response := map[string]any{
		"ok": true, "name": name, "summary": summary, "total": len(rows),
		"cached": false, "checked_ns": checkedNS, "verification": playlistAuditVerification(r),
	}
	if includeTracks {
		response["tracks"] = out
	}
	writeJSON(w, http.StatusOK, response)
}

// enqueuePlaylist is POST /v1/playlists/enqueue {job_id, indices, album_completion}.
func (a *App) enqueuePlaylist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		JobID           string `json:"job_id"`
		Indices         []int  `json:"indices"`
		AlbumCompletion *bool  `json:"album_completion"`
		NeteaseOnly     bool   `json:"netease_only"`
		VerifyFiles     bool   `json:"verify_files"`
		Priority        int    `json:"priority"`
	}
	if err := decode(r, &body); err != nil || !workflow.ValidID(body.JobID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if body.Priority < 0 || body.Priority > 9999 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "优先级须为 1-9999"})
		return
	}
	if body.NeteaseOnly && !strings.HasPrefix(body.JobID, "pl-netease-") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "NETEASE_ORIGIN_REQUIRED"})
		return
	}
	rows, name, err := a.playlistTrackRows(body.JobID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "PLAYLIST_NOT_FOUND", "error": err.Error()})
		return
	}
	indices := playlistSelection(len(rows), body.Indices)
	if len(indices) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "没有选中任何曲目"})
		return
	}
	albumCompletion := true
	if body.AlbumCompletion != nil {
		albumCompletion = *body.AlbumCompletion
	}
	report, err := a.enqueuePlaylistTracks(r.Context(), body.JobID, rows, indices, playlistEnqueueOptions{AlbumCompletion: albumCompletion, NeteaseOnly: body.NeteaseOnly, VerifyFiles: body.VerifyFiles, Priority: body.Priority})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "PLAYLIST_ENQUEUE_FAILED", "error": err.Error()})
		return
	}
	// Retiring the list job is cosmetic: if it fails (already terminal),
	// the track jobs still started, so the response stays a success.
	_, _ = a.flows.Control(boundedReviewRequestID("pl-enqueue-"+body.JobID), body.JobID, "cancel", a.now().UnixNano())
	librarySkipped := len(report.Skipped) - len(report.Duplicates)
	if librarySkipped < 0 {
		librarySkipped = 0
	}
	note := "已开始 " + strconv.Itoa(len(report.Created)) + " 个任务（" + strconv.Itoa(report.Albums) + " 张专辑），已跳过库里已有的 " + strconv.Itoa(librarySkipped) + " 首。"
	if len(report.Reused) > 0 {
		note += " 复用在途任务 " + strconv.Itoa(len(report.Reused)) + " 个。"
	}
	if len(report.Duplicates) > 0 {
		note += " 忽略歌单内重复 " + strconv.Itoa(len(report.Duplicates)) + " 首。"
	}
	if len(report.Unmatched) > 0 {
		note += " 有 " + strconv.Itoa(len(report.Unmatched)) + " 项没能自动建任务，会留在核对里。"
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "name": name, "report": report, "note": note})
}
