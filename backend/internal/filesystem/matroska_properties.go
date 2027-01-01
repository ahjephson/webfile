package filesystem

import (
	"encoding/binary"
	"iter"
	"math"
	"math/bits"
	"strings"
)

const (
	ebmlHeaderID     = 0x1A45DFA3
	docTypeID        = 0x4282
	segmentID        = 0x18538067
	infoID           = 0x1549A966
	tracksID         = 0x1654AE6B
	trackEntryID     = 0xAE
	trackTypeID      = 0x83
	codecID          = 0x86
	videoID          = 0xE0
	pixelWidthID     = 0xB0
	pixelHeightID    = 0xBA
	timestampScaleID = 0x2AD7B1
	durationID       = 0x4489
)

type ebmlElement struct {
	id         uint64
	start, end int64 // Payload bounds, excluding the element header.
}

func matroskaProperties(r *filePropertyReader) *FileProperties {
	var container string
	for element := range ebmlElements(r, 0, r.source.Size()) {
		switch element.id {
		case ebmlHeaderID:
			for field := range ebmlElements(r, element.start, element.end) {
				if field.id != docTypeID {
					continue
				}
				switch field.text(r) {
				case "webm":
					container = "WebM"
				case "matroska":
					container = "Matroska"
				}
				break
			}
		case segmentID:
			if container == "" {
				return nil
			}
			var duration float64
			var video *VideoProperties
			var haveInfo, haveTracks bool
			for child := range ebmlElements(r, element.start, element.end) {
				switch child.id {
				case infoID:
					duration = matroskaDuration(r, child)
					haveInfo = true
				case tracksID:
					video = matroskaVideoTrack(r, child)
					haveTracks = true
				}
				if haveInfo && haveTracks {
					break
				}
			}
			if video != nil {
				video.Container = container
				video.Duration = duration
				return &FileProperties{Video: video}
			}
			return nil
		}
	}
	return nil
}

func ebmlElements(r *filePropertyReader, start, end int64) iter.Seq[ebmlElement] {
	return func(yield func(ebmlElement) bool) {
		for offset := start; offset < end; {
			id, idWidth := ebmlNumber(r, offset, end, 4, false)
			if idWidth == 0 {
				return
			}
			size, sizeWidth := ebmlNumber(r, offset+idWidth, end, 8, true)
			if sizeWidth == 0 {
				return
			}
			payload := offset + idWidth + sizeWidth
			if size == (uint64(1)<<(7*sizeWidth))-1 {
				// The Segment and live Clusters can omit a declared size.
				if id == segmentID {
					yield(ebmlElement{id: id, start: payload, end: end})
				}
				return
			}
			if size > uint64(end-payload) {
				return
			}
			offset = payload + int64(size)
			if !yield(ebmlElement{id: id, start: payload, end: offset}) {
				return
			}
		}
	}
}

func ebmlNumber(r *filePropertyReader, start, end int64, maxWidth int, maskMarker bool) (uint64, int64) {
	var buffer [8]byte
	if start >= end {
		return 0, 0
	}
	if _, err := r.ReadAt(buffer[:1], start); err != nil {
		return 0, 0
	}
	width := bits.LeadingZeros8(buffer[0]) + 1
	if width > maxWidth || int64(width) > end-start {
		return 0, 0
	}
	if width > 1 {
		if _, err := r.ReadAt(buffer[1:width], start+1); err != nil {
			return 0, 0
		}
	}
	if maskMarker {
		buffer[0] &= byte(0xff >> width)
	}
	return ebmlUint(buffer[:width]), int64(width)
}

func ebmlUint(data []byte) uint64 {
	var value uint64
	for _, digit := range data {
		value = (value << 8) | uint64(digit)
	}
	return value
}

func (e ebmlElement) uint(r *filePropertyReader) uint64 {
	var buffer [8]byte
	size := e.end - e.start
	if size < 1 || size > int64(len(buffer)) {
		return 0
	}
	if _, err := r.ReadAt(buffer[:size], e.start); err != nil {
		return 0
	}
	return ebmlUint(buffer[:size])
}

func (e ebmlElement) text(r *filePropertyReader) string {
	var buffer [64]byte
	size := e.end - e.start
	if size < 1 || size > int64(len(buffer)) {
		return ""
	}
	if _, err := r.ReadAt(buffer[:size], e.start); err != nil {
		return ""
	}
	for _, digit := range buffer[:size] {
		if digit < ' ' || digit > '~' {
			return ""
		}
	}
	return string(buffer[:size])
}

func matroskaDuration(r *filePropertyReader, info ebmlElement) float64 {
	scale := uint64(1_000_000)
	var duration float64
	for field := range ebmlElements(r, info.start, info.end) {
		switch field.id {
		case timestampScaleID:
			scale = field.uint(r)
		case durationID:
			var timing [8]byte
			size := field.end - field.start
			if size != 4 && size != 8 {
				continue
			}
			if _, err := r.ReadAt(timing[:size], field.start); err != nil {
				return 0
			}
			if size == 4 {
				duration = float64(math.Float32frombits(binary.BigEndian.Uint32(timing[:4])))
			} else {
				duration = math.Float64frombits(binary.BigEndian.Uint64(timing[:]))
			}
		}
	}
	seconds := duration * (float64(scale) / 1e9)
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return seconds
}

func matroskaVideoTrack(r *filePropertyReader, tracks ebmlElement) *VideoProperties {
	for track := range ebmlElements(r, tracks.start, tracks.end) {
		if track.id != trackEntryID {
			continue
		}
		var kind, width, height uint64
		var codec string
		for field := range ebmlElements(r, track.start, track.end) {
			switch field.id {
			case trackTypeID:
				kind = field.uint(r)
			case codecID:
				codec = field.text(r)
			case videoID:
				for detail := range ebmlElements(r, field.start, field.end) {
					switch detail.id {
					case pixelWidthID:
						width = detail.uint(r)
					case pixelHeightID:
						height = detail.uint(r)
					}
				}
			}
		}
		if kind == 1 && width > 0 && height > 0 && width <= math.MaxInt32 && height <= math.MaxInt32 {
			return &VideoProperties{Width: int(width), Height: int(height), Codec: matroskaCodec(codec)}
		}
	}
	return nil
}

func matroskaCodec(codec string) string {
	switch codec {
	case "V_MPEG4/ISO/AVC":
		return "H.264"
	case "V_MPEGH/ISO/HEVC":
		return "HEVC"
	case "V_AV1":
		return "AV1"
	case "V_VP8":
		return "VP8"
	case "V_VP9":
		return "VP9"
	case "V_MPEG4/ISO/SP", "V_MPEG4/ISO/ASP", "V_MPEG4/ISO/AP":
		return "MPEG-4 Visual"
	case "V_MPEG2":
		return "MPEG-2 Video"
	case "V_THEORA":
		return "Theora"
	default:
		return strings.TrimPrefix(codec, "V_")
	}
}
