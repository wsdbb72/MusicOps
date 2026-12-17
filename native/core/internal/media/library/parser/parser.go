// Package parser 解析音频文件与 CUE 抄本，只产出安全、有界的事实观察，不读取音乐库之外的位置，
// 也不写入任何文件。标签规则复用 catalog/metadata 与 catalog/classical，DSD 容器事实复用 playback/dsdio。
package parser

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
)

type AudioObservation struct {
	Format                  string              `json:",omitempty"`
	FileIDs                 map[string][]string `json:",omitempty"`
	ScanTags                *metadata.ScanTags  `json:",omitempty"`
	Title, Artist, Album    string
	AlbumArtist             string
	Compilation             bool
	TrackNumber, DiscNumber int
	VinylSide               int
	LegacyText              map[string][]byte
	SourceKind              string
	Inferred                bool
	InferredFields          map[string]bool
	Artwork                 []byte
	ArtworkMIME             string
	DurationSeconds         float64
	Codec                   string
	BitDepth                int
	SampleRate              int
	Channels                int
	Bitrate                 int
	Year                    int
	Genres                  []string
	Work                    string
	MovementName            string
	MovementNumber          int
	Catalog                 string
	ISRC                    string
	Identifiers             []metadata.Identifier
	SourceType              string
	AlbumTypeTags           []string `json:",omitempty"`
	MediaType               string
	Country                 string `json:",omitempty"`
	Status                  string `json:",omitempty"`
	Language                string `json:",omitempty"`
	Script                  string `json:",omitempty"`
	MediumTitle             string `json:",omitempty"`
	Edition                 string
	Label                   string
	Barcode                 string
	Credits                 []metadata.Credit
	ArtistTagEvidence       []metadata.ArtistTagEvidence
	RawAtoms                map[string]string
	RawTags                 []RawTag `json:"-"`
	RawTagsTruncated        bool     `json:"-"`
	// ContentFingerprint 是解析时无需额外读盘就能得到的内容指纹（FLAC 的音频 MD5、OGG 的音频包哈希）；
	// 其他格式为空，需要时用 ContentFingerprint 函数计算。
	ContentFingerprint string
	// Lyrics 是规范化后的内嵌歌词原文（见 metadata.NormalizeLyrics），LyricsSource 是来源键（LyricsSource* 常量）；没有有效歌词时两者都为空。
	// 解析器只提取原文，不解析 LRC。
	Lyrics       string
	LyricsSource string

	scanInput       scanTagInput
	latinArtistTags map[int]bool
	workTags        workTags
	artworkFront    bool
	tagReaders
}

const (
	maxM4AMetadataAtom    = int64(16 << 20)
	maxM4AMetadataTotal   = int64(32 << 20)
	maxM4ARecursion       = 32
	maxM4AChildren        = 10000
	maxM4AAtoms           = 10000
	maxCueBytes           = int64(8 << 20)
	maxCueDiagnosticBytes = 512
	maxCueLineBytes       = 64 << 10
	maxCueTokenBytes      = 4096
	maxCueFiles           = 4096
	maxCueTracks          = 10000
	maxM4ARawAtoms        = 64
)

const maxMP3FrameSearchBytes = 64 << 10

func ParseAudioFile(path string) (AudioObservation, error) {
	return ParseAudioFileWithFileIDs(path, nil)
}

// ParseAudioFileWithFileIDs 按探测到的容器格式（含点扩展名）选择本次扫描声明的键。
func ParseAudioFileWithFileIDs(path string, keys map[string][]string) (AudioObservation, error) {
	file, err := os.Open(path)
	if err != nil {
		return AudioObservation{}, err
	}
	defer file.Close()
	return parseOpenedAudioFile(file, path, nil, keys)
}

// ParseOpenedAudioFile 从已打开的句柄解析容器和标签。name 用于判型和文件名推断，句柄仍由调用方关闭。
func ParseOpenedAudioFile(file *os.File, name string) (AudioObservation, error) {
	return parseOpenedAudioFile(file, name, nil, nil)
}

func ParseOpenedAudioFileWithFileIDs(file *os.File, base, relative string, keys map[string][]string) (AudioObservation, error) {
	return parseOpenedAudioFile(file, filepath.Join(base, filepath.FromSlash(relative)), nil, keys)
}

// ParseOpenedAudioFileWithRawTags 额外保留文件中的原始文本标签。句柄仍由调用方关闭。
func ParseOpenedAudioFileWithRawTags(file *os.File, name string) (AudioObservation, error) {
	tags := rawTagCollector{tags: []RawTag{}}
	observation, err := parseOpenedAudioFile(file, name, &tags, nil)
	observation.RawTags = tags.tags
	observation.RawTagsTruncated = tags.truncated
	observation.rawTags = nil
	return observation, err
}

func parseOpenedAudioFile(file *os.File, name string, rawTags *rawTagCollector, keys map[string][]string) (AudioObservation, error) {
	info, err := file.Stat()
	if err != nil {
		return AudioObservation{}, err
	}
	format, streamStart, err := detectFormat(file, info.Size(), strings.ToLower(filepath.Ext(name)))
	if err != nil {
		return AudioObservation{}, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return AudioObservation{}, err
	}
	readers := tagReaders{rawTags: rawTags}
	if len(keys[format]) > 0 {
		readers.fileIDs = &fileIDCollector{keys: keys[format]}
	}
	if (rawTags != nil || readers.fileIDs != nil) && streamStart > 0 && format != ".mp3" {
		prefix := make([]byte, streamStart)
		if _, err := file.ReadAt(prefix, 0); err != nil {
			return AudioObservation{}, err
		}
		if err := readers.addID3Prefix(prefix); err != nil {
			return AudioObservation{}, err
		}
	}
	observation, err := parseAudioFormat(file, format, streamStart, info.Size(), readers)
	observation.Format = format
	if readers.fileIDs != nil {
		observation.FileIDs = readers.fileIDs.values
	}
	if err == nil && rawTags != nil && !rawTags.truncated && (format == ".ape" || format == ".wv") {
		err = readID3v1(file, info.Size(), &observation, false)
	}
	observation.tagReaders = tagReaders{}
	if err == nil {
		observation = applyFilenameFallback(name, observation)
	}
	return observation, err
}

func parseAudioFormat(file *os.File, extension string, streamStart, size int64, readers tagReaders) (AudioObservation, error) {
	switch extension {
	case ".flac":
		return parseFLAC(io.NewSectionReader(file, streamStart, size-streamStart), readers)
	case ".mp3":
		return parseMP3(file, readers)
	case ".ogg":
		return parseOggStream(file, false, readers)
	case ".opus":
		return parseOggStream(file, true, readers)
	case ".wav":
		return parseWAV(file, readers)
	case ".m4a":
		return parseM4A(file, readers)
	case ".ape":
		return parseAPE(file, readers)
	case ".wv":
		return parseWavPack(file, readers)
	case ".aif", ".aiff":
		return parseAIFF(file, readers)
	case ".dsf":
		return parseDSF(file, readers)
	case ".dff":
		return parseDFF(file, readers)
	default:
		return AudioObservation{}, fmt.Errorf("unsupported format")
	}
}
