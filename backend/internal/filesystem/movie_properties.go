package filesystem

import (
	"encoding/binary"
	"iter"
	"math"
	"strings"
)

type movieBox struct {
	kind       string
	start, end int64 // Payload bounds, excluding the box header.
}

func movieProperties(r *filePropertyReader) *FileProperties {
	container := "QuickTime"
	for box := range movieBoxes(r, 0, r.source.Size()) {
		switch box.kind {
		case "ftyp":
			var brand [4]byte
			if !box.read(r, 0, brand[:]) {
				return nil
			}
			switch string(brand[:]) {
			case "qt  ":
				container = "QuickTime"
			case "3gp4", "3gp5", "3gp6", "3ge6", "3gg6":
				container = "3GP"
			default:
				container = "MP4"
			}
		case "moov":
			video := movieVideoTrack(r, box)
			if video == nil {
				return movieAudioProperties(r, box, container)
			}
			video.Container = container
			if header, ok := box.find(r, "mvhd"); ok {
				video.Duration = movieDuration(r, header)
			}
			return &FileProperties{Video: video}
		}
	}
	return nil
}

// Read only box headers to move across siblings. In particular, the jump over
// mdat lets a movie with trailing metadata use the same budget as a fast-start movie.
func movieBoxes(r *filePropertyReader, start, end int64) iter.Seq[movieBox] {
	return func(yield func(movieBox) bool) {
		for offset := start; end-offset >= 8; {
			var header [8]byte
			if _, err := r.ReadAt(header[:], offset); err != nil {
				return
			}
			size := uint64(binary.BigEndian.Uint32(header[:4]))
			headerSize := int64(8)
			switch size {
			case 0:
				size = uint64(end - offset)
			case 1:
				var extended [8]byte
				if end-offset < 16 {
					return
				}
				if _, err := r.ReadAt(extended[:], offset+8); err != nil {
					return
				}
				headerSize = 16
				size = binary.BigEndian.Uint64(extended[:])
			}
			if size < uint64(headerSize) || size > uint64(end-offset) {
				return
			}
			next := offset + int64(size)
			if !yield(movieBox{kind: string(header[4:]), start: offset + headerSize, end: next}) {
				return
			}
			offset = next
		}
	}
}

func (b movieBox) find(r *filePropertyReader, kinds ...string) (movieBox, bool) {
	for _, kind := range kinds {
		var found bool
		for child := range movieBoxes(r, b.start, b.end) {
			if child.kind == kind {
				b, found = child, true
				break
			}
		}
		if !found {
			return movieBox{}, false
		}
	}
	return b, true
}

func (b movieBox) read(r *filePropertyReader, offset int64, buffer []byte) bool {
	if int64(len(buffer)) > b.end-b.start-offset {
		return false
	}
	_, err := r.ReadAt(buffer, b.start+offset)
	return err == nil
}

func movieVideoTrack(r *filePropertyReader, movie movieBox) *VideoProperties {
	for entry := range movieTrackSamples(r, movie, "vide") {
		var dimensions [4]byte
		if entry.read(r, 24, dimensions[:]) {
			width := int(binary.BigEndian.Uint16(dimensions[:2]))
			height := int(binary.BigEndian.Uint16(dimensions[2:]))
			if width > 0 && height > 0 {
				return &VideoProperties{Width: width, Height: height, Codec: movieCodec(entry.kind)}
			}
		}
	}
	return nil
}

func movieTrackSamples(r *filePropertyReader, movie movieBox, mediaType string) iter.Seq[movieBox] {
	return func(yield func(movieBox) bool) {
		for track := range movieBoxes(r, movie.start, movie.end) {
			if track.kind != "trak" {
				continue
			}
			media, ok := track.find(r, "mdia")
			if !ok {
				continue
			}
			handler, ok := media.find(r, "hdlr")
			var kind [4]byte
			if !ok || !handler.read(r, 8, kind[:]) || string(kind[:]) != mediaType {
				continue
			}
			samples, ok := media.find(r, "minf", "stbl", "stsd")
			var count [4]byte
			if !ok || !samples.read(r, 4, count[:]) || binary.BigEndian.Uint32(count[:]) == 0 {
				continue
			}
			for entry := range movieBoxes(r, samples.start+8, samples.end) {
				if !yield(entry) {
					return
				}
				break
			}
		}
	}
}

func movieDuration(r *filePropertyReader, header movieBox) float64 {
	var version [1]byte
	if !header.read(r, 0, version[:]) {
		return 0
	}
	var timescale uint32
	var duration uint64
	switch version[0] {
	case 0:
		var timing [8]byte
		if !header.read(r, 12, timing[:]) {
			return 0
		}
		timescale = binary.BigEndian.Uint32(timing[:4])
		duration = uint64(binary.BigEndian.Uint32(timing[4:]))
		if duration == math.MaxUint32 {
			return 0
		}
	case 1:
		var timing [12]byte
		if !header.read(r, 20, timing[:]) {
			return 0
		}
		timescale = binary.BigEndian.Uint32(timing[:4])
		duration = binary.BigEndian.Uint64(timing[4:])
	default:
		return 0
	}
	if timescale == 0 || duration == math.MaxUint64 {
		return 0
	}
	return float64(duration) / float64(timescale)
}

func movieCodec(kind string) string {
	switch kind {
	case "avc1", "avc2", "avc3", "avc4":
		return "H.264"
	case "hvc1", "hev1":
		return "HEVC"
	case "dvh1", "dvhe":
		return "HEVC (Dolby Vision)"
	case "vvc1", "vvi1":
		return "VVC"
	case "av01":
		return "AV1"
	case "vp08":
		return "VP8"
	case "vp09":
		return "VP9"
	case "mp4v":
		return "MPEG-4 Visual"
	case "apch", "apcn", "apcs", "apco", "ap4h", "ap4x":
		return "Apple ProRes"
	case "jpeg", "mjpa", "mjpb":
		return "Motion JPEG"
	default:
		for _, ch := range kind {
			if ch < ' ' || ch > '~' {
				return ""
			}
		}
		return strings.TrimSpace(kind)
	}
}
