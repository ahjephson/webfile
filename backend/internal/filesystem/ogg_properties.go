package filesystem

import "encoding/binary"

const (
	oggPageHeaderSize = 27
	oggBeginning      = 0x02
)

type oggPage struct {
	header       [oggPageHeaderSize]byte
	lacing       [255]byte
	payload, end int64
}

func readOggPage(r *filePropertyReader, offset int64) (oggPage, bool) {
	var page oggPage
	if _, err := r.ReadAt(page.header[:], offset); err != nil || string(page.header[:4]) != "OggS" || page.header[4] != 0 {
		return oggPage{}, false
	}
	segments := page.lacing[:page.header[26]]
	if len(segments) > 0 {
		if _, err := r.ReadAt(segments, offset+oggPageHeaderSize); err != nil {
			return oggPage{}, false
		}
	}
	page.payload = offset + oggPageHeaderSize + int64(len(segments))
	var bodySize int64
	for _, length := range segments {
		bodySize += int64(length)
	}
	if bodySize > r.source.Size()-page.payload {
		return oggPage{}, false
	}
	page.end = page.payload + bodySize
	return page, true
}

func (p oggPage) firstPacketSize() int64 {
	var size int64
	for _, segment := range p.lacing[:p.header[26]] {
		size += int64(segment)
		if segment < 255 {
			return size
		}
	}
	return 0 // The packet continues onto another page.
}

func (p oggPage) serial() uint32 {
	return binary.LittleEndian.Uint32(p.header[14:18])
}

// Ogg Theora stores dimensions in its first packet. Ogg does not have a
// container duration field, so this handler limits itself to the beginning
// of the stream and leaves duration unset.
func oggVideoProperties(r *filePropertyReader) *FileProperties {
	for offset := int64(0); r.source.Size()-offset >= oggPageHeaderSize; {
		page, ok := readOggPage(r, offset)
		if !ok || page.header[5]&oggBeginning == 0 {
			return nil
		}
		var identification [42]byte
		if page.firstPacketSize() >= int64(len(identification)) {
			if _, err := r.ReadAt(identification[:], page.payload); err != nil {
				return nil
			}
			if string(identification[:7]) == "\x80theora" {
				width := int(identification[14])<<16 | int(identification[15])<<8 | int(identification[16])
				height := int(identification[17])<<16 | int(identification[18])<<8 | int(identification[19])
				if width > 0 && height > 0 {
					return &FileProperties{Video: &VideoProperties{Width: width, Height: height, Codec: "Theora", Container: "Ogg"}}
				}
			}
		}
		offset = page.end
	}
	return nil
}

func oggAudioProperties(r *filePropertyReader) *FileProperties {
	for offset := int64(0); r.source.Size()-offset >= oggPageHeaderSize; {
		page, ok := readOggPage(r, offset)
		if !ok || page.header[5]&oggBeginning == 0 {
			return nil
		}
		var identification [30]byte
		size := min(page.firstPacketSize(), int64(len(identification)))
		if _, err := r.ReadAt(identification[:size], page.payload); err != nil && size > 0 {
			return nil
		}
		audio := AudioProperties{Container: "Ogg"}
		var comments string
		switch {
		case size >= 19 && string(identification[:8]) == "OpusHead":
			audio.Codec = "Opus"
			audio.SampleRate = 48000
			audio.Channels = uint32(identification[9])
			comments = "OpusTags"
		case size == 30 && string(identification[:7]) == "\x01vorbis":
			audio.Codec = "Vorbis"
			audio.Channels = uint32(identification[11])
			audio.SampleRate = binary.LittleEndian.Uint32(identification[12:16])
			if nominal := int32(binary.LittleEndian.Uint32(identification[20:24])); nominal > 0 {
				audio.Bitrate = uint64(nominal)
			}
			comments = "\x03vorbis"
		}
		if audio.SampleRate > 0 && audio.Channels > 0 {
			readOggAudioTags(r, page, comments, &audio.audioTags)
			return &FileProperties{Audio: &audio}
		}
		offset = page.end
	}
	return nil
}

func readOggAudioTags(r *filePropertyReader, identification oggPage, signature string, tags *audioTags) {
	for offset := identification.end; r.source.Size()-offset >= oggPageHeaderSize; {
		page, ok := readOggPage(r, offset)
		if !ok {
			return
		}
		offset = page.end
		if page.serial() != identification.serial() {
			continue
		}
		size := page.firstPacketSize()
		if page.header[5]&1 != 0 || size < int64(len(signature)) {
			return
		}
		var magic [8]byte
		if _, err := r.ReadAt(magic[:len(signature)], page.payload); err == nil && string(magic[:len(signature)]) == signature {
			readVorbisComments(r, page.payload+int64(len(signature)), page.payload+size, tags)
		}
		return
	}
}
