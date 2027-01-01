package filesystem

import (
	"encoding/binary"
	"strconv"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

var aacSampleRates = [...]uint32{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
var aacChannelCounts = [...]uint32{0, 1, 2, 3, 4, 5, 6, 8}

func adtsAudioProperties(r *filePropertyReader) *FileProperties {
	audio := AudioProperties{Codec: "AAC", Container: "ADTS"}
	offset := readID3v2(r, &audio.audioTags)
	var header [7]byte
	if _, err := r.ReadAt(header[:], offset); err != nil || header[0] != 0xff || header[1]&0xf6 != 0xf0 {
		return nil
	}
	rateIndex := (header[2] >> 2) & 0xf
	if int(rateIndex) >= len(aacSampleRates) {
		return nil
	}
	length := int64(header[3]&3)<<11 | int64(header[4])<<3 | int64(header[5]>>5)
	if length < int64(len(header)) || length > r.source.Size()-offset {
		return nil
	}
	audio.SampleRate = aacSampleRates[rateIndex]
	audio.Channels = aacChannelCounts[(header[2]&1)<<2|header[3]>>6]
	return &FileProperties{Audio: &audio}
}

func mp3AudioProperties(r *filePropertyReader) *FileProperties {
	audio := AudioProperties{Codec: "MP3"}
	offset := readID3v2(r, &audio.audioTags)
	var header [4]byte
	if _, err := r.ReadAt(header[:], offset); err != nil || header[0] != 0xff || header[1]&0xe6 != 0xe2 {
		return nil
	}
	version := (header[1] >> 3) & 3
	bitrateIndex := header[2] >> 4
	rateIndex := (header[2] >> 2) & 3
	if version == 1 || bitrateIndex == 15 || rateIndex == 3 {
		return nil
	}
	audio.SampleRate = [...]uint32{44100, 48000, 32000}[rateIndex]
	audio.Channels = 2
	if header[3]>>6 == 3 {
		audio.Channels = 1
	}
	readMP3Timing(r, offset, header, &audio)
	readID3v1(r, offset, &audio.audioTags)
	return &FileProperties{Audio: &audio}
}

func readMP3Timing(r *filePropertyReader, offset int64, header [4]byte, audio *AudioProperties) {
	version := (header[1] >> 3) & 3
	bitrateIndex := header[2] >> 4
	bitrate := [...]int64{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}[bitrateIndex]
	sideInfo := int64(17)
	samplesPerFrame := int64(576)
	switch version {
	case 3:
		bitrate = [...]int64{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}[bitrateIndex]
		sideInfo = 32
		samplesPerFrame = 1152
		if audio.Channels == 1 {
			sideInfo = 17
		}
	case 2, 0:
		audio.SampleRate /= 2
		if version == 0 {
			audio.SampleRate /= 2
		}
		if audio.Channels == 1 {
			sideInfo = 9
		}
	}
	if bitrate == 0 {
		return
	}
	frameSize := samplesPerFrame / 8 * bitrate * 1000 / int64(audio.SampleRate)
	frameSize += int64((header[2] >> 1) & 1)
	index := sideInfo + 4
	if header[1]&1 == 0 {
		index += 2 // CRC field.
	}
	var timing [18]byte
	if frameSize >= index+int64(len(timing)) {
		if _, err := r.ReadAt(timing[:], offset+index); err == nil {
			name := string(timing[:4])
			flags := binary.BigEndian.Uint32(timing[4:8])
			if (name == "Xing" || name == "Info") && flags&1 != 0 {
				frames := binary.BigEndian.Uint32(timing[8:12])
				audio.Duration = float64(frames) * float64(samplesPerFrame) / float64(audio.SampleRate)
				if flags&2 != 0 {
					audio.Bitrate = averageAudioBitrate(uint64(binary.BigEndian.Uint32(timing[12:])), audio.Duration)
				} else if name == "Info" {
					audio.Bitrate = uint64(bitrate) * 1000
				}
				return
			}
		}
	}
	// VBRI puts its byte and frame counts after the first 32 bytes of frame data.
	if frameSize >= 36+int64(len(timing)) {
		if _, err := r.ReadAt(timing[:], offset+36); err == nil && string(timing[:4]) == "VBRI" {
			frames := binary.BigEndian.Uint32(timing[14:18])
			audio.Duration = float64(frames) * float64(samplesPerFrame) / float64(audio.SampleRate)
			audio.Bitrate = averageAudioBitrate(uint64(binary.BigEndian.Uint32(timing[10:14])), audio.Duration)
		}
	}
}

// Read selected ID3 text frames and return the offset of the audio stream.
// Large frames are skipped by size, including attached pictures.
func readID3v2(r *filePropertyReader, tags *audioTags) int64 {
	var header [10]byte
	if _, err := r.ReadAt(header[:], 0); err != nil || string(header[:3]) != "ID3" {
		return 0
	}
	size, ok := synchsafeSize(header[6:])
	if !ok || size > r.source.Size()-10 {
		return 0
	}
	end := 10 + size
	audioStart := end
	version := header[3]
	if version == 4 && header[5]&0x10 != 0 {
		audioStart += 10
	}
	if (version != 3 && version != 4) || header[5]&0x80 != 0 {
		return audioStart
	}
	offset := int64(10)
	if header[5]&0x40 != 0 {
		var extension [4]byte
		if end-offset < 4 {
			return audioStart
		}
		if _, err := r.ReadAt(extension[:], offset); err != nil {
			return audioStart
		}
		if version == 3 {
			offset += 4 + int64(binary.BigEndian.Uint32(extension[:]))
		} else {
			size, ok := synchsafeSize(extension[:])
			if !ok || size < 4 {
				return audioStart
			}
			offset += size
		}
	}
	keys := map[string]string{"TIT2": "TITLE", "TPE1": "ARTIST", "TALB": "ALBUM", "TRCK": "TRACKNUMBER"}
	for end-offset >= 10 {
		var frame [10]byte
		if _, err := r.ReadAt(frame[:], offset); err != nil || frame[0] == 0 {
			break
		}
		size := int64(binary.BigEndian.Uint32(frame[4:8]))
		if version == 4 {
			var ok bool
			size, ok = synchsafeSize(frame[4:8])
			if !ok {
				break
			}
		}
		offset += 10
		if size > end-offset {
			break
		}
		key := keys[string(frame[:4])]
		var data [audioTagTextLimit]byte
		if key != "" && frame[9] == 0 && size > 1 && size <= int64(len(data)) {
			if _, err := r.ReadAt(data[:size], offset); err != nil {
				break
			}
			tags.set(key, id3Text(data[:size]))
		}
		offset += size
	}
	return audioStart
}

func synchsafeSize(data []byte) (int64, bool) {
	var size int64
	for _, digit := range data {
		if digit >= 0x80 {
			return 0, false
		}
		size = size<<7 | int64(digit)
	}
	return size, true
}

func id3Text(data []byte) string {
	text := string(data[1:])
	switch data[0] {
	case 0:
		value, _ := charmap.ISO8859_1.NewDecoder().String(text)
		return value
	case 1:
		value, _ := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder().String(text)
		return value
	case 2:
		value, _ := unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM).NewDecoder().String(text)
		return value
	case 3:
		return text
	default:
		return ""
	}
}

func readID3v1(r *filePropertyReader, audioStart int64, tags *audioTags) {
	if tags.Title != "" && tags.Artist != "" && tags.Album != "" && tags.Track != "" {
		return
	}
	var tag [128]byte
	offset := r.source.Size() - int64(len(tag))
	if offset <= audioStart {
		return
	}
	if _, err := r.ReadAt(tag[:], offset); err != nil || string(tag[:3]) != "TAG" {
		return
	}
	latin := charmap.ISO8859_1.NewDecoder()
	title, _ := latin.String(string(tag[3:33]))
	artist, _ := latin.String(string(tag[33:63]))
	album, _ := latin.String(string(tag[63:93]))
	tags.set("TITLE", title)
	tags.set("ARTIST", artist)
	tags.set("ALBUM", album)
	if tag[125] == 0 && tag[126] != 0 {
		tags.set("TRACKNUMBER", strconv.Itoa(int(tag[126])))
	}
}
