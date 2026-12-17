package parser

import (
	"bytes"
	"io"
	"strconv"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

// rememberID3Text 在有界展示值去除控制字符之前保存疑似旧编码的原字节。
func rememberID3Text(o *AudioObservation, field string, raw []byte) {
	delete(o.LegacyText, field)
	if len(raw) > metadata.MaxTextBytes || !metadata.SuspectLegacyText(raw) {
		return
	}
	if o.LegacyText == nil {
		o.LegacyText = map[string][]byte{}
	}
	o.LegacyText[field] = bytes.Clone(raw)
}

// ID3 的编码字节为零时，标题和专辑可能全由 Latin-1 控制字符组成。
// 按原字节选键，保留整张发行解码所需的证据，展示值仍沿用有界文本规则。
func setID3TextTag(o *AudioObservation, key, value string, encoding byte) error {
	if encoding != 0 {
		return setAudioTag(o, key, value)
	}
	o.markLatinArtist(key, value)
	name := tagName(key)
	spec := audioTagKeys[name]
	if spec.field == "title" || spec.field == "album" {
		raw := latinBytes(value)
		if len(raw) <= metadata.MaxTextBytes && metadata.SuspectLegacyText(raw) {
			if o.selectTag(spec, name, value) {
				rememberID3Text(o, spec.field, raw)
				if spec.field == "title" {
					o.Title = metadata.BoundedText(value)
				} else {
					o.Album = metadata.BoundedText(value)
				}
			}
			return nil
		}
	}
	return setAudioTag(o, key, value)
}

func readID3v1(reader io.ReaderAt, size int64, o *AudioObservation, project bool) error {
	var tag [128]byte
	if size < int64(len(tag)) {
		return nil
	}
	if _, err := reader.ReadAt(tag[:], size-int64(len(tag))); err != nil {
		return err
	}
	if string(tag[:3]) != "TAG" {
		return nil
	}
	if rawTags := o.rawTags; rawTags != nil && !rawTags.truncated {
		rawTags.addID3v1(tag)
	}
	if !project {
		return nil
	}
	if _, _, present, err := locateAPEv2(reader, size); err != nil {
		return err
	} else if present {
		return nil
	}
	o.SourceKind = "mp3_id3v1"
	text := func(field string, data []byte) string {
		raw := id3v1TextBytes(data)
		rememberID3Text(o, field, raw)
		var value strings.Builder
		for _, b := range raw {
			value.WriteRune(rune(b))
		}
		if o.LegacyText[field] != nil {
			return value.String()
		}
		return metadata.BoundedText(value.String())
	}
	o.Title = text("title", tag[3:33])
	artist := text("artist", tag[33:63])
	o.markLatinArtist("ARTIST", artist)
	if err := captureArtistTag(o, "ARTIST", artist); err != nil {
		return err
	}
	o.Album = text("album", tag[63:93])
	if err := setAudioTag(o, "YEAR", string(tag[93:97])); err != nil {
		return err
	}
	if tag[125] == 0 {
		o.TrackNumber = int(tag[126])
	}
	if genre := int(tag[127]); genre < len(id3v1Genres) {
		o.Genres = []string{id3v1Genres[genre]}
	}
	return nil
}

func id3v1TextBytes(data []byte) []byte {
	raw, _, _ := bytes.Cut(data, []byte{0})
	return bytes.TrimRight(raw, " ")
}

func (c *rawTagCollector) addID3v1(tag [128]byte) {
	comment := tag[97:127]
	hasTrack := tag[125] == 0 && tag[126] != 0
	if hasTrack {
		comment = comment[:28]
	}
	for _, field := range []struct {
		key  string
		data []byte
	}{
		{"ID3v1:TITLE", tag[3:33]},
		{"ID3v1:ARTIST", tag[33:63]},
		{"ID3v1:ALBUM", tag[63:93]},
		{"ID3v1:YEAR", tag[93:97]},
		{"ID3v1:COMMENT", comment},
	} {
		if raw := id3v1TextBytes(field.data); len(raw) > 0 {
			value, _ := decodeID3Lyrics(0, raw)
			c.add(field.key, value)
		}
	}
	if hasTrack {
		c.add("ID3v1:TRACK", strconv.Itoa(int(tag[126])))
	}
	if tag[127] != 255 {
		c.add("ID3v1:GENRE", strconv.Itoa(int(tag[127])))
	}
}

// ID3v1 标准的流派编号为 0 至 79。
var id3v1Genres = []string{
	"Blues", "Classic Rock", "Country", "Dance", "Disco", "Funk", "Grunge", "Hip-Hop", "Jazz", "Metal",
	"New Age", "Oldies", "Other", "Pop", "R&B", "Rap", "Reggae", "Rock", "Techno", "Industrial",
	"Alternative", "Ska", "Death Metal", "Pranks", "Soundtrack", "Euro-Techno", "Ambient", "Trip-Hop", "Vocal", "Jazz+Funk",
	"Fusion", "Trance", "Classical", "Instrumental", "Acid", "House", "Game", "Sound Clip", "Gospel", "Noise",
	"Alternative Rock", "Bass", "Soul", "Punk", "Space", "Meditative", "Instrumental Pop", "Instrumental Rock", "Ethnic", "Gothic",
	"Darkwave", "Techno-Industrial", "Electronic", "Pop-Folk", "Eurodance", "Dream", "Southern Rock", "Comedy", "Cult", "Gangsta",
	"Top 40", "Christian Rap", "Pop/Funk", "Jungle", "Native American", "Cabaret", "New Wave", "Psychedelic", "Rave", "Showtunes",
	"Trailer", "Lo-Fi", "Tribal", "Acid Punk", "Acid Jazz", "Polka", "Retro", "Musical", "Rock & Roll", "Hard Rock",
}

func (o *AudioObservation) markLatinArtist(key, raw string) {
	role := artistTagRole(key)
	if raw == "" || (role != "track_artist" && role != "album_artist") {
		return
	}
	if o.latinArtistTags == nil {
		o.latinArtistTags = map[int]bool{}
	}
	o.latinArtistTags[len(o.ArtistTagEvidence)] = true
}

// 同一展示字段可由多条署名组成；只采用实际选中的标签及其编码。
func (o *AudioObservation) collectLegacyArtists() {
	if len(o.latinArtistTags) == 0 {
		return
	}
	for _, field := range []string{"artist", "album_artist"} {
		role, priority := "track_artist", 5
		if field == "album_artist" {
			role = field
			for _, e := range o.ArtistTagEvidence {
				if p := albumArtistTagPriority(e.TagKey); e.Role == role && p > 0 && p < priority {
					priority = p
				}
			}
		}
		var parts []metadata.LegacyArtistPart
		var combined []string
		hasLegacy := false
		allLatin := true
		for i, e := range o.ArtistTagEvidence {
			if e.Role != role || field == "album_artist" && albumArtistTagPriority(e.TagKey) != priority {
				continue
			}
			part := metadata.LegacyArtistPart{Text: e.RawValue}
			if o.latinArtistTags[i] {
				raw := latinBytes(e.RawValue)
				if metadata.SuspectLegacyText(raw) {
					part = metadata.LegacyArtistPart{Raw: raw, TagKey: e.TagKey, Occurrence: e.OccurrenceIndex}
					hasLegacy = true
				}
			} else if strings.IndexFunc(e.RawValue, func(r rune) bool { return r >= 128 }) >= 0 {
				allLatin = false
			}
			parts = append(parts, part)
			combined = append(combined, e.RawValue)
		}
		if hasLegacy {
			tags := o.fileTags()
			if tags.LegacyArtistParts == nil {
				tags.LegacyArtistParts = map[string][]metadata.LegacyArtistPart{}
			}
			tags.LegacyArtistParts[field] = parts
			if allLatin {
				rememberID3Text(o, field, latinBytes(strings.Join(combined, " / ")))
			}
		}
	}
}

func latinBytes(value string) []byte {
	raw := make([]byte, 0, len(value))
	for _, r := range value {
		raw = append(raw, byte(r))
	}
	return raw
}
