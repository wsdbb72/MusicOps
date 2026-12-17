package parser

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/dsdio"
)

func parseDFF(file *os.File, readers tagReaders) (AudioObservation, error) {
	return parseDSDFile(file, dsdio.DFF, readDFFTags, readers)
}

func readDFFTags(reader io.ReaderAt, _ int64, layout dsdio.Layout, observation *AudioObservation) error {
	const id3ChunkID = "ID3 "
	var topLevelID3, propertyID3 dsdio.Chunk
	var tagChunks []dsdio.Chunk
	recordID3 := func(chunk dsdio.Chunk, location *dsdio.Chunk) error {
		if location.ID != "" {
			return fmt.Errorf("duplicate DFF ID3 chunk")
		}
		*location = chunk
		tagChunks = append(tagChunks, chunk)
		return nil
	}
	err := dsdio.WalkDFFChunks(reader, 16, layout.ContainerEnd, func(chunk dsdio.Chunk) error {
		switch chunk.ID {
		case id3ChunkID:
			return recordID3(chunk, &topLevelID3)
		case "PROP":
			var kind [4]byte
			if chunk.End-chunk.Start < int64(len(kind)) {
				return fmt.Errorf("truncated DFF property type")
			}
			if _, err := reader.ReadAt(kind[:], chunk.Start); err != nil {
				return err
			}
			if string(kind[:]) != "SND " {
				return nil
			}
			return dsdio.WalkDFFChunks(reader, chunk.Start+int64(len(kind)), chunk.End, func(child dsdio.Chunk) error {
				if child.ID == id3ChunkID {
					return recordID3(child, &propertyID3)
				}
				return nil
			})
		case "DIIN":
			tagChunks = append(tagChunks, chunk)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// 先确定优先的 ID3 块，再按出现顺序读取它和 DIIN，保留原始标签顺序。
	selectedID3 := topLevelID3
	if selectedID3.ID == "" {
		selectedID3 = propertyID3
	}
	var title, artist string
	for _, chunk := range tagChunks {
		switch chunk.ID {
		case id3ChunkID:
			if chunk == selectedID3 {
				if err := readDSDID3(reader, chunk.Start, chunk.End, observation); err != nil {
					return err
				}
			}
		case "DIIN":
			err := dsdio.WalkDFFChunks(reader, chunk.Start, chunk.End, func(child dsdio.Chunk) error {
				if child.ID != "DITI" && child.ID != "DIAR" {
					return nil
				}
				value, err := readDFFText(reader, child)
				if err != nil {
					return err
				}
				if rawTags := observation.rawTags; rawTags != nil {
					rawTags.add(child.ID, value)
				}
				if child.ID == "DITI" {
					title = value
				} else {
					artist = value
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	// 不依赖物理块顺序：ID3 的字段优先，DIIN 只填空缺，不混入被覆盖的艺人证据。
	if observation.Title == "" {
		if err := setAudioTag(observation, "TITLE", title); err != nil {
			return err
		}
	}
	if observation.Artist == "" {
		if err := setAudioTag(observation, "ARTIST", artist); err != nil {
			return err
		}
	}
	return nil
}

func readDFFText(reader io.ReaderAt, chunk dsdio.Chunk) (string, error) {
	if chunk.End-chunk.Start < 4 {
		return "", fmt.Errorf("truncated DFF text header")
	}
	var header [4]byte
	if _, err := reader.ReadAt(header[:], chunk.Start); err != nil {
		return "", err
	}
	length := int64(binary.BigEndian.Uint32(header[:]))
	if length > 16<<20 || length > chunk.End-chunk.Start-4 {
		return "", fmt.Errorf("invalid DFF text length")
	}
	data := make([]byte, length)
	if _, err := reader.ReadAt(data, chunk.Start+4); err != nil {
		return "", err
	}
	return string(bytes.TrimRight(data, "\x00")), nil
}
