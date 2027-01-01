package filesystem

import "encoding/binary"

func flacAudioProperties(r *filePropertyReader) *FileProperties {
	var signature [4]byte
	if _, err := r.ReadAt(signature[:], 0); err != nil || string(signature[:]) != "fLaC" {
		return nil
	}
	var audio *AudioProperties
	for offset := int64(4); r.source.Size()-offset >= 4; {
		var header [4]byte
		if _, err := r.ReadAt(header[:], offset); err != nil {
			break
		}
		size := int64(header[1])<<16 | int64(header[2])<<8 | int64(header[3])
		start := offset + 4
		if size > r.source.Size()-start {
			break
		}
		end := start + size
		if audio == nil {
			if header[0]&0x7f != 0 || size != 34 {
				return nil
			}
			var streamInfo [8]byte
			if _, err := r.ReadAt(streamInfo[:], start+10); err != nil {
				return nil
			}
			packed := binary.BigEndian.Uint64(streamInfo[:])
			rate := uint32(packed >> 44)
			if rate == 0 {
				return nil
			}
			audio = &AudioProperties{
				Codec: "FLAC", Container: "FLAC", SampleRate: rate, Channels: uint32((packed>>41)&7) + 1,
				Duration: float64(packed&((1<<36)-1)) / float64(rate),
			}
		} else if header[0]&0x7f == 4 {
			readVorbisComments(r, start, end, &audio.audioTags)
		}
		if header[0]&0x80 != 0 {
			audio.Bitrate = averageAudioBitrate(uint64(r.source.Size()-end), audio.Duration)
			break
		}
		offset = end
	}
	if audio == nil {
		return nil
	}
	return &FileProperties{Audio: audio}
}
