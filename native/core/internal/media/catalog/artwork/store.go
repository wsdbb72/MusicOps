// Package artwork 管理本地内容寻址封面存储：校验图片头与尺寸、按内容哈希命名，
// 原子写入并从数据目录读取。不依赖数据库，也不修改音乐库。
package artwork

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Resource 是已确认存在的受管封面。ID 就是 storage_key：内容哈希加扩展名。
type Resource struct {
	ID       string
	MIMEType string
}

// Store 是数据目录下 artwork 子目录的受管封面存储。
type Store struct{ directory string }

// NewStore 返回以 dataDirectory/artwork 为根的封面存储。
func NewStore(dataDirectory string) *Store {
	return &Store{directory: filepath.Join(dataDirectory, "artwork")}
}

// Lookup 按资源标识确认文件存在并返回内容类型；找不到或键不安全时返回错误。
func (s *Store) Lookup(resourceID string) (Resource, error) {
	if !safeStorageKey(resourceID) {
		return Resource{}, errors.New("unsafe artwork storage key")
	}
	info, err := os.Lstat(filepath.Join(s.directory, resourceID))
	if err != nil {
		return Resource{}, err
	}
	if !info.Mode().IsRegular() {
		return Resource{}, errors.New("artwork is not a regular file")
	}
	return Resource{ID: resourceID, MIMEType: mimeForKey(resourceID)}, nil
}

// Read 读取封面文件的字节。文件不存在或不可读时返回错误。
func (s *Store) Read(resource Resource) ([]byte, error) {
	if !safeStorageKey(resource.ID) {
		return nil, errors.New("unsafe artwork storage key")
	}
	return os.ReadFile(filepath.Join(s.directory, resource.ID))
}

func mimeForKey(key string) string {
	switch strings.ToLower(filepath.Ext(key)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return "application/octet-stream"
}

// safeStorageKey 只接受内容寻址存储键的形状：非空、不超过 255 字节，只含字母、数字、
// 点、下划线与连字符，且不是 "." 或 ".."。这样键既不会逃出数据目录，也不会破坏
// 作为 ETag 写进响应头的引号语法。
func safeStorageKey(key string) bool {
	if key == "" || len(key) > 255 || key == "." || key == ".." {
		return false
	}
	for index := 0; index < len(key); index++ {
		character := key[index]
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '.' || character == '_' || character == '-') {
			return false
		}
	}
	return true
}

type Stored struct {
	Key, Hash, MIMEType string
	Width, Height       int
	size                int64
}

// ValidateImage 校验封面源的大小、文件头与尺寸，不访问文件系统或数据库。
func ValidateImage(data []byte) (string, error) {
	if len(data) > 16<<20 {
		return "", fmt.Errorf("artwork too large")
	}
	mimeType := SniffMIME(data)
	if mimeType == "" {
		return "", fmt.Errorf("unsupported artwork")
	}
	width, height := dimensions(data, mimeType)
	if width <= 0 || height <= 0 {
		return "", fmt.Errorf("invalid artwork")
	}
	return mimeType, nil
}

// Describe 只校验字节并确定内容寻址资源，不接触文件系统。
func (s *Store) Describe(data []byte) (Stored, error) {
	mimeType, err := ValidateImage(data)
	if err != nil {
		return Stored{}, err
	}
	width, height := dimensions(data, mimeType)
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	key := hash + "." + strings.TrimPrefix(strings.TrimPrefix(mimeType, "image/"), "x-")
	return Stored{Key: key, Hash: hash, MIMEType: mimeType, Width: width, Height: height}, nil
}

// Exists 报告内容寻址文件是否已存在。
func (s *Store) Exists(key string) bool {
	if !safeStorageKey(key) {
		return false
	}
	info, err := os.Lstat(filepath.Join(s.directory, key))
	return err == nil && info.Mode().IsRegular()
}

// Publish 校验并原子发布内容寻址文件；内容相同且已存在时直接复用。
func (s *Store) Publish(data []byte) (Stored, bool, error) {
	stored, err := s.Describe(data)
	if err != nil {
		return Stored{}, false, err
	}
	stored.size = int64(len(data))
	path := filepath.Join(s.directory, stored.Key)
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		if existing, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(existing, data) {
			return stored, false, nil
		}
	}
	if err := os.MkdirAll(s.directory, 0o750); err != nil {
		return Stored{}, false, err
	}
	temp, err := os.CreateTemp(s.directory, ".artwork-*")
	if err != nil {
		return Stored{}, false, err
	}
	tempName := temp.Name()
	if err = temp.Chmod(0o640); err == nil {
		_, err = io.Copy(temp, bytes.NewReader(data))
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tempName, path)
	}
	if err != nil {
		_ = os.Remove(tempName)
		return Stored{}, false, err
	}
	return stored, true, nil
}

// Discard 删除指定内容寻址文件；键不安全时拒绝。
func (s *Store) Discard(key string) error {
	if !safeStorageKey(key) {
		return errors.New("unsafe artwork storage key")
	}
	err := os.Remove(filepath.Join(s.directory, key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// dimensions 从图片头部读取宽高；格式不受支持或数据被截断时返回 0, 0。
func dimensions(data []byte, mimeType string) (int, int) {
	switch mimeType {
	case "image/png":
		if len(data) >= 24 {
			return int(binary.BigEndian.Uint32(data[16:20])), int(binary.BigEndian.Uint32(data[20:24]))
		}
	case "image/gif":
		if len(data) >= 10 {
			return int(binary.LittleEndian.Uint16(data[6:8])), int(binary.LittleEndian.Uint16(data[8:10]))
		}
	case "image/jpeg":
		for offset := 2; offset+9 < len(data); {
			if data[offset] != 0xff {
				offset++
				continue
			}
			marker := data[offset+1]
			offset += 2
			if marker == 0xd8 || marker == 0xd9 || marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
				continue
			}
			if offset+2 > len(data) {
				break
			}
			length := int(binary.BigEndian.Uint16(data[offset : offset+2]))
			if length < 2 || offset+length > len(data) {
				break
			}
			if (marker >= 0xc0 && marker <= 0xc3 || marker >= 0xc5 && marker <= 0xc7 || marker >= 0xc9 && marker <= 0xcb || marker >= 0xcd && marker <= 0xcf) && length >= 7 {
				return int(binary.BigEndian.Uint16(data[offset+5 : offset+7])), int(binary.BigEndian.Uint16(data[offset+3 : offset+5]))
			}
			offset += length
		}
	case "image/webp":
		if len(data) < 30 {
			break
		}
		switch string(data[12:16]) {
		case "VP8X":
			width := 1 + int(data[24]) + int(data[25])<<8 + int(data[26])<<16
			height := 1 + int(data[27]) + int(data[28])<<8 + int(data[29])<<16
			return width, height
		case "VP8 ":
			if data[23] == 0x9d && data[24] == 0x01 && data[25] == 0x2a {
				return int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
			}
		case "VP8L":
			if data[20] == 0x2f {
				width := 1 + int(data[21]) + int(data[22]&0x3f)<<8
				height := 1 + int(data[22]>>6) + int(data[23])<<2 + int(data[24]&0x0f)<<10
				return width, height
			}
		}
	}
	return 0, 0
}

// SniffMIME 按文件头识别受支持的封面格式（jpeg、png、gif、webp），无法识别时返回空串。
func SniffMIME(data []byte) string {
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg"
	}
	if len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n" {
		return "image/png"
	}
	if len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") {
		return "image/gif"
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return ""
}
