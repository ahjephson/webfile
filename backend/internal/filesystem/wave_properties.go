package filesystem

import (
	"bytes"
	"encoding/binary"
	"iter"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

type waveChunk struct {
	kind       string
	start, end int64
}

func waveAudioProperties(r *filePropertyReader) *FileProperties {
	var header [12]byte
	if _, err := r.ReadAt(header[:], 0); err != nil || string(header[8:]) != "WAVE" {
		return nil
	}
	end := int64(binary.LittleEndian.Uint32(header[4:8])) + 8
	var extendedDataSize uint64
	switch string(header[:4]) {
	case "RIFF":
	case "RF64":
		var sizes [32]byte
		if _, err := r.ReadAt(sizes[:], 12); err != nil || string(sizes[:4]) != "ds64" || binary.LittleEndian.Uint32(sizes[4:8]) < 28 {
			return nil
		}
		riffSize := binary.LittleEndian.Uint64(sizes[8:16])
		if riffSize > uint64(r.source.Size()-8) {
			return nil
		}
		end = int64(riffSize) + 8
		extendedDataSize = binary.LittleEndian.Uint64(sizes[16:24])
	default:
		return nil
	}
	if end < 12 || end > r.source.Size() {
		return nil
	}
	audio := AudioProperties{Container: "WAV"}
	var bytesPerSecond uint32
	var dataSize, sampleCount uint64
	for chunk := range waveChunks(r, 12, end, extendedDataSize) {
		switch chunk.kind {
		case "fmt ":
			var format [16]byte
			if chunk.end-chunk.start < int64(len(format)) {
				return nil
			}
			if _, err := r.ReadAt(format[:], chunk.start); err != nil {
				return nil
			}
			audio.Codec = waveCodec(r, chunk, binary.LittleEndian.Uint16(format[:2]))
			audio.Channels = uint32(binary.LittleEndian.Uint16(format[2:4]))
			audio.SampleRate = binary.LittleEndian.Uint32(format[4:8])
			bytesPerSecond = binary.LittleEndian.Uint32(format[8:12])
		case "data":
			dataSize += uint64(chunk.end - chunk.start)
		case "ds64":
			if extendedDataSize > 0 {
				var count [8]byte
				if chunk.end-chunk.start >= 24 {
					if _, err := r.ReadAt(count[:], chunk.start+16); err == nil {
						sampleCount = binary.LittleEndian.Uint64(count[:])
					}
				}
			}
		case "fact":
			var count [4]byte
			if sampleCount == 0 && chunk.end-chunk.start >= 4 {
				if _, err := r.ReadAt(count[:], chunk.start); err == nil {
					sampleCount = uint64(binary.LittleEndian.Uint32(count[:]))
				}
			}
		case "LIST":
			readWaveTags(r, chunk, &audio.audioTags)
		}
	}
	if audio.SampleRate == 0 || audio.Channels == 0 {
		return nil
	}
	audio.Bitrate = uint64(bytesPerSecond) * 8
	if sampleCount > 0 {
		audio.Duration = float64(sampleCount) / float64(audio.SampleRate)
	} else if bytesPerSecond > 0 && (audio.Codec == "PCM" || audio.Codec == "PCM (float)" || audio.Codec == "A-law" || audio.Codec == "μ-law") {
		audio.Duration = float64(dataSize) / float64(bytesPerSecond)
	}
	return &FileProperties{Audio: &audio}
}

// Visit chunk headers and seek over their contents, including the data chunk.
func waveChunks(r *filePropertyReader, start, end int64, extendedDataSize uint64) iter.Seq[waveChunk] {
	return func(yield func(waveChunk) bool) {
		for offset := start; end-offset >= 8; {
			var header [8]byte
			if _, err := r.ReadAt(header[:], offset); err != nil {
				return
			}
			kind := string(header[:4])
			size := uint64(binary.LittleEndian.Uint32(header[4:]))
			if kind == "data" && size == 0xffffffff && extendedDataSize > 0 {
				size = extendedDataSize
			}
			payload := offset + 8
			if size > uint64(end-payload) {
				return
			}
			chunkEnd := payload + int64(size)
			if !yield(waveChunk{kind: kind, start: payload, end: chunkEnd}) {
				return
			}
			offset = chunkEnd + int64(size&1)
		}
	}
}

func waveCodec(r *filePropertyReader, chunk waveChunk, code uint16) string {
	if code == 0xfffe && chunk.end-chunk.start >= 40 {
		var subtype [16]byte
		if _, err := r.ReadAt(subtype[:], chunk.start+24); err == nil &&
			bytes.Equal(subtype[2:], []byte{0, 0, 0, 0, 0x10, 0, 0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}) {
			code = binary.LittleEndian.Uint16(subtype[:2])
		}
	}
	switch code {
	case 1:
		return "PCM"
	case 2:
		return "Microsoft ADPCM"
	case 3:
		return "PCM (float)"
	case 6:
		return "A-law"
	case 7:
		return "μ-law"
	case 0x11:
		return "IMA ADPCM"
	case 0x55:
		return "MP3"
	default:
		return ""
	}
}

func readWaveTags(r *filePropertyReader, list waveChunk, tags *audioTags) {
	var kind [4]byte
	if list.end-list.start < 4 {
		return
	}
	if _, err := r.ReadAt(kind[:], list.start); err != nil || string(kind[:]) != "INFO" {
		return
	}
	keys := map[string]string{"INAM": "TITLE", "IART": "ARTIST", "IPRD": "ALBUM", "ITRK": "TRACKNUMBER"}
	for chunk := range waveChunks(r, list.start+4, list.end, 0) {
		key := keys[chunk.kind]
		var text [audioTagTextLimit]byte
		size := chunk.end - chunk.start
		if key == "" || size > int64(len(text)) {
			continue
		}
		if _, err := r.ReadAt(text[:size], chunk.start); err != nil {
			return
		}
		value := string(text[:size])
		if !utf8.Valid(text[:size]) {
			value, _ = charmap.Windows1252.NewDecoder().String(value)
		}
		tags.set(key, value)
	}
}
