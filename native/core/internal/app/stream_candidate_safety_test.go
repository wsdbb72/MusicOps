package app

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/flactags"
	"github.com/wsdbb72/MusicOps/native/core/internal/songversion"
)

func streamTestFLAC(t *testing.T, artist, title, album string, seconds int) []byte {
	t.Helper()
	raw := syntheticFLAC(t, false)
	info := make([]byte, 34)
	binary.BigEndian.PutUint16(info[0:2], 4096)
	binary.BigEndian.PutUint16(info[2:4], 4096)
	packed := uint64(44100)<<44 | uint64(1)<<41 | uint64(15)<<36 | uint64(seconds*44100)
	binary.BigEndian.PutUint64(info[10:18], packed)
	copy(raw[8:42], info)
	raw = append(raw, make([]byte, 1200)...)
	body, err := flactags.WriteBytes(raw, flactags.Tags{Artist: artist, Title: title, Album: album})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestStreamCandidateRejectsHotDogCoverAndAcceptsOriginal(t *testing.T) {
	plan := SearchPlan{
		ExpectedTitle: "贫民百万歌星", ExpectedArtist: "MC HotDog 热狗",
		ExpectedDuration: 254,
	}
	rejects := []streamSong{
		{ID: "cover-duration", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog 热狗", Album: "贫民百万歌星", Duration: 225},
		{ID: "cover-artist", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog (Cover by XXX)", Album: "贫民百万歌星", Duration: 225},
		{ID: "cover-text", Source: "kugou", Name: "贫民百万歌星", Artist: "翻唱自MC HotDog", Album: "贫民百万歌星", Duration: 225},
		{ID: "tribute-album", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog 热狗", Album: "贫民百万歌星 (Tribute)", Duration: 254},
		{ID: "cover-missing-duration", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog 热狗", Album: "贫民百万歌星", Duration: 0},
		{ID: "extra-artist", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog 热狗 / DJ XXX", Album: "贫民百万歌星", Duration: 254},
	}
	for _, candidate := range rejects {
		if _, ok := streamCandidateScore(plan, candidate); ok {
			t.Fatalf("cover candidate %s was accepted: %+v", candidate.ID, candidate)
		}
	}
	original := streamSong{ID: "original", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog 热狗", Album: "贫民百万歌星", Duration: 254}
	score, ok := streamCandidateScore(plan, original)
	if !ok || score > 0 {
		t.Fatalf("original score=%d ok=%v", score, ok)
	}
	// The bilingual act may be credited with either reviewed script half.
	if !streamArtistIdentityMatches("MC HotDog 热狗", "MC HotDog") {
		t.Fatal("Latin half of MC HotDog 热狗 was rejected")
	}
	if !streamArtistIdentityMatches("MC HotDog 热狗", "热狗") {
		t.Fatal("Chinese half of MC HotDog 热狗 was rejected")
	}
}

func TestStreamCandidateRejectsSnowCoverAndAcceptsOriginal(t *testing.T) {
	plan := SearchPlan{
		ExpectedTitle: "Snow (Hey Oh)", ExpectedArtist: "Red Hot Chili Peppers",
		ExpectedDuration: 334,
	}
	rejects := []streamSong{
		{ID: "tribute", Source: "netease", Name: "Snow (Hey Oh)", Artist: "Red Hot Chili Peppers", Album: "Snow (Hey Oh) (Tribute)", Duration: 334},
		{ID: "cover-artist", Source: "netease", Name: "Snow (Hey Oh)", Artist: "Red Hot Chili Peppers (Cover by XXX)", Album: "Snow (Hey Oh)", Duration: 334},
		{ID: "extra-artist", Source: "netease", Name: "Snow (Hey Oh)", Artist: "Red Hot Chili Peppers / DJ XXX", Album: "Snow (Hey Oh)", Duration: 334},
		{ID: "slowed", Source: "netease", Name: "Snow (Hey Oh)", Artist: "Red Hot Chili Peppers", Album: "Snow (Hey Oh) (Slowed + Reverb)", Duration: 334},
		{ID: "duration", Source: "netease", Name: "Snow (Hey Oh)", Artist: "Red Hot Chili Peppers", Album: "Snow (Hey Oh)", Duration: 225},
	}
	for _, candidate := range rejects {
		if _, ok := streamCandidateScore(plan, candidate); ok {
			t.Fatalf("wrong-version candidate %s was accepted: %+v", candidate.ID, candidate)
		}
	}
	original := streamSong{ID: "original", Source: "netease", Name: "Snow (Hey Oh)", Artist: "Red Hot Chili Peppers", Album: "Snow (Hey Oh)", Duration: 334}
	if score, ok := streamCandidateScore(plan, original); !ok || score > 0 {
		t.Fatalf("original score=%d ok=%v", score, ok)
	}
}

func TestStreamArtistIdentityStrictlyRejectsCoverCredits(t *testing.T) {
	accept := [][2]string{
		{"MC HotDog 热狗", "MC HotDog 热狗"},
		{"MC HotDog 热狗", "MC HotDog"},
		{"MC HotDog 热狗", "热狗"},
		{"DJ奶小深", "奶小深"},
		{"DJ Snake", "DJ Snake"},
		{"Red Hot Chili Peppers", "red hot chili peppers"},
	}
	for _, pair := range accept {
		if !streamArtistIdentityMatches(pair[0], pair[1]) {
			t.Fatalf("artist alias %q -> %q was rejected", pair[0], pair[1])
		}
	}
	reject := [][2]string{
		{"MC HotDog 热狗", "翻唱自MC HotDog"},
		{"MC HotDog 热狗", "MC HotDog (Cover by XXX)"},
		{"MC HotDog 热狗", "MC HotDog 热狗 / XXX"},
		{"MC HotDog 热狗", "DJ MC HotDog 热狗"},
		{"Red Hot Chili Peppers", "Tribute to Red Hot Chili Peppers"},
		{"Red Hot Chili Peppers", "Red Hot Chili Peppers (Cover)"},
		{"Artist", "Artist / Uncredited Cover Artist"},
	}
	for _, pair := range reject {
		if streamArtistIdentityMatches(pair[0], pair[1]) {
			t.Fatalf("cover credit %q -> %q was accepted", pair[0], pair[1])
		}
	}
}

func TestStreamKnownSongRequiresFullIdentityBeforeDownload(t *testing.T) {
	downloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads++
		_, _ = w.Write([]byte("not audio"))
	}))
	defer server.Close()
	application := newApp(t)
	t.Setenv("MUSICOPS_ENGINE_URL", server.URL)
	plan := SearchPlan{
		RootJobID: "known-song-safety", ExpectedTitle: "贫民百万歌星",
		ExpectedArtist: "MC HotDog 热狗", ExpectedDuration: 254,
	}
	cover := &streamSong{ID: "cover", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog (Cover by XXX)", Album: "贫民百万歌星", Duration: 225}
	path, note, class := application.tryConfiguredStreamSong(t.Context(), "kugou", plan, cover)
	if path != "" || class != "no_result" || !contains(note, "已知候选身份") {
		t.Fatalf("cover known song path=%q note=%q class=%q", path, note, class)
	}
	if downloads != 0 {
		t.Fatalf("unverified known song triggered %d downloads", downloads)
	}
}

func TestStreamKnownSongAcceptsVerifiedOriginal(t *testing.T) {
	audio := streamTestFLAC(t, "MC HotDog 热狗", "贫民百万歌星", "贫民百万歌星", 254)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(audio)
	}))
	defer server.Close()
	application := newApp(t)
	t.Setenv("MUSICOPS_ENGINE_URL", server.URL)
	previousDecoder := streamAudioDecoder
	streamAudioDecoder = func([]byte) error { return nil }
	t.Cleanup(func() { streamAudioDecoder = previousDecoder })
	plan := SearchPlan{
		RootJobID: "known-song-original", ExpectedTitle: "贫民百万歌星",
		ExpectedArtist: "MC HotDog 热狗", ExpectedDuration: 254,
	}
	song := &streamSong{ID: "original", Source: "kugou", Name: "贫民百万歌星", Artist: "MC HotDog 热狗", Album: "贫民百万歌星", Duration: 254}
	path, note, class := application.tryConfiguredStreamSong(t.Context(), "kugou", plan, song)
	if path == "" || class != "download" || !contains(note, "已通过校验") {
		t.Fatalf("path=%q note=%q class=%q", path, note, class)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

func TestNeteaseSearchRejectsWrongDurationAndCoverAlbum(t *testing.T) {
	response := `{"result":{"songs":[
		{"id":225,"name":"贫民百万歌星","duration":225000,"album":{"id":1,"name":"贫民百万歌星"},"artists":[{"name":"MC HotDog"}]},
		{"id":2,"name":"贫民百万歌星","duration":254000,"album":{"id":2,"name":"贫民百万歌星 (Cover)"},"artists":[{"name":"MC HotDog"}]},
		{"id":254,"name":"贫民百万歌星","duration":254000,"album":{"id":3,"name":"贫民百万歌星"},"artists":[{"name":"MC HotDog"}]}
	]}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	application := newApp(t)
	application.neteaseBases = map[string]string{"api": server.URL}
	plan := SearchPlan{
		ExpectedTitle: "贫民百万歌星", ExpectedArtist: "MC HotDog 热狗", ExpectedDuration: 254,
	}
	song, err := application.neteaseSearchSong(t.Context(), plan)
	if err != nil || song == nil || song.ID != 254 {
		t.Fatalf("song=%+v err=%v", song, err)
	}
}

func TestStreamArtistIdentityKeepsCollaborationsAndSingles(t *testing.T) {
	accept := [][2]string{
		{"周杰伦 & 费玉清", "周杰伦 / 费玉清"},
		{"周杰伦 & 费玉清", "费玉清 / 周杰伦"},
		{"Artist A / Artist B", "Artist A feat. Artist B"},
		{"Artist A / Artist B", "Artist A featuring Artist B"},
		{"A", "A"},
		{"A", "a"},
		{"Red Hot Chili Peppers", "Red Hot Chili Peppers"},
	}
	for _, pair := range accept {
		if !streamArtistIdentityMatches(pair[0], pair[1]) {
			t.Fatalf("collaboration/single %q -> %q was rejected", pair[0], pair[1])
		}
	}
	reject := [][2]string{
		{"周杰伦 & 费玉清", "周杰伦"},
		{"周杰伦 & 费玉清", "费玉清"},
		{"Artist A / Artist B", "Artist A"},
		{"Artist", "Artist / Other Artist"},
	}
	for _, pair := range reject {
		if streamArtistIdentityMatches(pair[0], pair[1]) {
			t.Fatalf("incomplete collaboration %q -> %q was accepted", pair[0], pair[1])
		}
	}
}

func TestStreamCandidateKeepsLegitimateCollaborationAndSingle(t *testing.T) {
	plan := SearchPlan{
		ExpectedTitle: "千里之外", ExpectedArtist: "周杰伦 & 费玉清",
		ExpectedDuration: 200,
	}
	collaboration := streamSong{
		ID: "duet", Source: "kugou", Name: "千里之外", Artist: "周杰伦 / 费玉清",
		Album: "依然范特西", Duration: 200,
	}
	if _, ok := streamCandidateScore(plan, collaboration); !ok {
		t.Fatal("legitimate duet was rejected")
	}

	singlePlan := SearchPlan{
		ExpectedTitle: "Song", ExpectedArtist: "Artist", ExpectedDuration: 180,
	}
	single := streamSong{ID: "single", Source: "kugou", Name: "Song", Artist: "Artist", Album: "Album", Duration: 180}
	if _, ok := streamCandidateScore(singlePlan, single); !ok {
		t.Fatal("normal single from a cover-risk source was rejected")
	}
}

func TestSongVersionTokensCoverCollaborationSeparators(t *testing.T) {
	cases := map[string][]string{
		"Song":                       nil,
		"Song (feat. B)":             nil,
		"Song & Another Song":        nil,
		"Song (Cover by Another A)":  {"cover"},
		"Song (Tribute to Artist B)": {"tribute"},
		"Song (Slowed and Reverb)":   {"reverb", "slowed"},
	}
	for input, want := range cases {
		if got := songversion.Tokens(input); !reflect.DeepEqual(got, want) {
			t.Errorf("Tokens(%q)=%v, want %v", input, got, want)
		}
	}
}
