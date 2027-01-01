package filesystem

import (
	"encoding/binary"
	"strings"
	"unicode/utf8"
)

type AudioProperties struct {
	Codec      string  `json:"codec"`
	Container  string  `json:"container,omitempty"`
	Duration   float64 `json:"duration_seconds,omitempty"`
	SampleRate uint32  `json:"sample_rate_hz,omitempty"`
	Channels   uint32  `json:"channels,omitempty"`
	Bitrate    uint64  `json:"bitrate_bps,omitempty"`
	audioTags
}

type audioTags struct {
	Title  string `json:"title,omitempty"`
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
	Track  string `json:"track,omitempty"`
}

func (tags *audioTags) set(key, value string) {
	value, _, _ = strings.Cut(value, "\x00")
	value = strings.TrimSpace(value)
	if value == "" || !utf8.ValidString(value) {
		return
	}
	var field *string
	switch key {
	case "TITLE":
		field = &tags.Title
	case "ARTIST":
		field = &tags.Artist
	case "ALBUM":
		field = &tags.Album
	case "TRACKNUMBER":
		field = &tags.Track
	default:
		return
	}
	if *field == "" {
		*field = value
	}
}

const audioTagTextLimit = 512

// Vorbis comments are shared by FLAC, Vorbis and Opus. Skip long values,
// including inline artwork, using the length stored before each entry.
func readVorbisComments(r *filePropertyReader, start, end int64, tags *audioTags) {
	var number [4]byte
	if end-start < 8 {
		return
	}
	if _, err := r.ReadAt(number[:], start); err != nil {
		return
	}
	offset := start + 4 + int64(binary.LittleEndian.Uint32(number[:]))
	if end-offset < 4 {
		return
	}
	if _, err := r.ReadAt(number[:], offset); err != nil {
		return
	}
	count := binary.LittleEndian.Uint32(number[:])
	offset += 4
	for ; count > 0 && end-offset >= 4; count-- {
		if _, err := r.ReadAt(number[:], offset); err != nil {
			return
		}
		size := int64(binary.LittleEndian.Uint32(number[:]))
		offset += 4
		if size > end-offset {
			return
		}
		var data [audioTagTextLimit]byte
		if size <= int64(len(data)) {
			if _, err := r.ReadAt(data[:size], offset); err != nil {
				return
			}
			key, value, found := strings.Cut(string(data[:size]), "=")
			if found {
				tags.set(strings.ToUpper(key), value)
			}
		}
		offset += size
	}
}

func averageAudioBitrate(bytes uint64, seconds float64) uint64 {
	if seconds <= 0 || bytes == 0 {
		return 0
	}
	rate := float64(bytes) * 8 / seconds
	// Keep the integer conversion in range for malformed metadata.
	if rate >= 1<<53 {
		return 0
	}
	return uint64(rate)
}
