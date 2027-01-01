package filesystem

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"
)

func movieAudioProperties(r *filePropertyReader, movie movieBox, container string) *FileProperties {
	for entry := range movieTrackSamples(r, movie, "soun") {
		var sample [20]byte
		if !entry.read(r, 8, sample[:]) {
			continue
		}
		audio := AudioProperties{
			Codec: movieAudioCodec(entry.kind), Container: container,
			Channels:   uint32(binary.BigEndian.Uint16(sample[8:10])),
			SampleRate: binary.BigEndian.Uint32(sample[16:]) >> 16,
		}
		boxOffset := int64(28)
		switch binary.BigEndian.Uint16(sample[:2]) {
		case 1:
			boxOffset = 44
		case 2:
			var extended [16]byte
			if !entry.read(r, 28, extended[:]) {
				continue
			}
			rate := math.Float64frombits(binary.BigEndian.Uint64(extended[4:12]))
			if rate > 0 && rate <= math.MaxUint32 {
				audio.SampleRate = uint32(rate)
			}
			audio.Channels = binary.BigEndian.Uint32(extended[12:16])
			boxOffset = 64
		}
		description := movieBox{start: entry.start + boxOffset, end: entry.end}
		if descriptor, ok := description.find(r, "esds"); ok {
			readMovieAudioDescriptor(r, descriptor, &audio)
		}
		if bitrate, ok := description.find(r, "btrt"); ok {
			var value [4]byte
			if bitrate.read(r, 8, value[:]) && binary.BigEndian.Uint32(value[:]) > 0 {
				audio.Bitrate = uint64(binary.BigEndian.Uint32(value[:]))
			}
		}
		if header, ok := movie.find(r, "mvhd"); ok {
			audio.Duration = movieDuration(r, header)
		}
		if entry.kind == "Opus" {
			audio.SampleRate = 48000
		}
		readMovieAudioTags(r, movie, &audio.audioTags)
		return &FileProperties{Audio: &audio}
	}
	return nil
}

func movieAudioCodec(kind string) string {
	switch kind {
	case "mp4a":
		return "MPEG-4 Audio"
	case "alac":
		return "ALAC"
	case "Opus":
		return "Opus"
	case "fLaC":
		return "FLAC"
	case "ac-3":
		return "AC-3"
	case "ec-3":
		return "E-AC-3"
	case ".mp3":
		return "MP3"
	case "lpcm", "sowt", "twos", "in24", "in32", "raw ":
		return "PCM"
	case "fl32", "fl64":
		return "PCM (float)"
	default:
		for _, ch := range kind {
			if ch < ' ' || ch > '~' {
				return ""
			}
		}
		return strings.TrimSpace(kind)
	}
}

func readMovieAudioDescriptor(r *filePropertyReader, box movieBox, audio *AudioProperties) {
	es, ok := movieDescriptor(r, box, 4, 3)
	var header [3]byte
	if !ok || !es.read(r, 0, header[:]) {
		return
	}
	offset := int64(3)
	flags := header[2]
	if flags&0x80 != 0 {
		offset += 2
	}
	if flags&0x40 != 0 {
		var length [1]byte
		if !es.read(r, offset, length[:]) {
			return
		}
		offset += 1 + int64(length[0])
	}
	if flags&0x20 != 0 {
		offset += 2
	}
	config, ok := movieDescriptor(r, es, offset, 4)
	var fields [13]byte
	if !ok || !config.read(r, 0, fields[:]) {
		return
	}
	audio.Bitrate = uint64(binary.BigEndian.Uint32(fields[9:13]))
	switch fields[0] {
	case 0x40, 0x66, 0x67, 0x68:
		audio.Codec = "AAC"
	case 0x69, 0x6b:
		audio.Codec = "MP3"
		return
	default:
		return
	}
	specific, ok := movieDescriptor(r, config, 13, 5)
	var asc [2]byte
	if !ok || !specific.read(r, 0, asc[:]) {
		return
	}
	rateIndex := (asc[0]&7)<<1 | asc[1]>>7
	channels := (asc[1] >> 3) & 15
	if int(rateIndex) < len(aacSampleRates) {
		if audio.SampleRate == 0 {
			audio.SampleRate = aacSampleRates[rateIndex]
		}
		// Some muxers write two channels in the sample entry for mono AAC.
		if channels > 0 && int(channels) < len(aacChannelCounts) {
			audio.Channels = aacChannelCounts[channels]
		}
	}
}

func movieDescriptor(r *filePropertyReader, parent movieBox, offset int64, tag byte) (movieBox, bool) {
	var field [1]byte
	if !parent.read(r, offset, field[:]) || field[0] != tag {
		return movieBox{}, false
	}
	size := int64(0)
	for i := 1; i <= 4; i++ {
		offset++
		if !parent.read(r, offset, field[:]) {
			return movieBox{}, false
		}
		size = size<<7 | int64(field[0]&0x7f)
		if field[0]&0x80 == 0 {
			start := parent.start + offset + 1
			if size > parent.end-start {
				return movieBox{}, false
			}
			return movieBox{start: start, end: start + size}, true
		}
	}
	return movieBox{}, false
}

func readMovieAudioTags(r *filePropertyReader, movie movieBox, tags *audioTags) {
	meta, ok := movie.find(r, "udta", "meta")
	if !ok {
		meta, ok = movie.find(r, "meta")
	}
	if !ok {
		return
	}
	meta.start += 4 // Full-box version and flags.
	items, ok := meta.find(r, "ilst")
	if !ok {
		return
	}
	keys := map[string]string{"\xa9nam": "TITLE", "\xa9ART": "ARTIST", "\xa9alb": "ALBUM"}
	for item := range movieBoxes(r, items.start, items.end) {
		key := keys[item.kind]
		if key == "" && item.kind != "trkn" {
			continue
		}
		data, ok := item.find(r, "data")
		if !ok {
			continue
		}
		if item.kind == "trkn" {
			var track [6]byte
			if data.read(r, 8, track[:]) {
				number := binary.BigEndian.Uint16(track[2:4])
				total := binary.BigEndian.Uint16(track[4:6])
				if number > 0 {
					value := strconv.Itoa(int(number))
					if total > 0 {
						value += "/" + strconv.Itoa(int(total))
					}
					tags.set("TRACKNUMBER", value)
				}
			}
			continue
		}
		var text [audioTagTextLimit]byte
		size := data.end - data.start - 8
		if size > 0 && size <= int64(len(text)) && data.read(r, 8, text[:size]) {
			tags.set(key, string(text[:size]))
		}
	}
}
