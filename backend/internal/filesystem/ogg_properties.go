package filesystem

// Ogg Theora stores dimensions in its first packet. Ogg does not have a
// container duration field, so this handler limits itself to the beginning
// of the stream and leaves duration unset.
func oggVideoProperties(r *filePropertyReader) *FileProperties {
	for offset := int64(0); r.source.Size()-offset >= 27; {
		var page [27]byte
		if _, err := r.ReadAt(page[:], offset); err != nil || string(page[:4]) != "OggS" || page[4] != 0 || page[5]&0x02 == 0 {
			return nil
		}
		var lacing [255]byte
		segments := lacing[:page[26]]
		if len(segments) == 0 {
			return nil
		}
		if _, err := r.ReadAt(segments, offset+27); err != nil {
			return nil
		}
		payload := offset + 27 + int64(len(segments))
		var size int64
		for _, length := range segments {
			size += int64(length)
		}
		if size > r.source.Size()-payload {
			return nil
		}
		var identification [42]byte
		if int(segments[0]) >= len(identification) {
			if _, err := r.ReadAt(identification[:], payload); err != nil {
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
		offset = payload + size
	}
	return nil
}
