package filesystem

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestWaveAudioPropertiesSkipDataAndReadTrailingTags(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "clip.wav"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const dataLength = 16_000_000
	format := make([]byte, 16)
	binary.LittleEndian.PutUint16(format[0:2], 1)
	binary.LittleEndian.PutUint16(format[2:4], 1)
	binary.LittleEndian.PutUint32(format[4:8], 8000)
	binary.LittleEndian.PutUint32(format[8:12], 16000)
	binary.LittleEndian.PutUint16(format[12:14], 2)
	binary.LittleEndian.PutUint16(format[14:16], 16)
	title := testWaveChunk("INAM", []byte("Trailer\x00"))
	tags := testWaveChunk("LIST", append([]byte("INFO"), title...))
	prefix := []byte("RIFF\x00\x00\x00\x00WAVE")
	prefix = append(prefix, testWaveChunk("fmt ", format)...)
	prefix = append(prefix, "data"...)
	prefix = binary.LittleEndian.AppendUint32(prefix, dataLength)
	size := int64(len(prefix) + dataLength + len(tags))
	binary.LittleEndian.PutUint32(prefix[4:8], uint32(size-8))
	if _, err := file.Write(prefix); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(tags, int64(len(prefix))+dataLength); err != nil {
		t.Fatal(err)
	}
	reader := &countingPropertyReader{source: file}
	got := probeFileProperties(t.Context(), reader, size, filePropertyHandlers[".wav"])
	want := AudioProperties{Codec: "PCM", Container: "WAV", Duration: 1000, SampleRate: 8000, Channels: 1, Bitrate: 128000, audioTags: audioTags{Title: "Trailer"}}
	if got == nil || got.Audio == nil || *got.Audio != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
	if reader.read >= 100 {
		t.Fatalf("WAV metadata probe read %d bytes", reader.read)
	}
}

func testWaveChunk(kind string, data []byte) []byte {
	chunk := binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(data)))
	chunk = append(chunk, data...)
	if len(data)%2 != 0 {
		chunk = append(chunk, 0)
	}
	return chunk
}

func TestFLACAudioPropertiesReadStreamInfoAndSkipArtwork(t *testing.T) {
	const pictureSize = 512 * 1024
	var streamInfo [34]byte
	packed := uint64(48000)<<44 | 1<<41 | 15<<36 | 96000
	binary.BigEndian.PutUint64(streamInfo[10:18], packed)
	data := append([]byte("fLaC\x00\x00\x00\x22"), streamInfo[:]...)
	data = append(data, []byte{6, 8, 0, 0}...)
	data = append(data, make([]byte, pictureSize)...)
	comments := make([]byte, 8)
	binary.LittleEndian.PutUint32(comments[4:], 2)
	for _, value := range []string{"ARTIST=Demo Artist", "TRACKNUMBER=4"} {
		comments = binary.LittleEndian.AppendUint32(comments, uint32(len(value)))
		comments = append(comments, value...)
	}
	data = append(data, 0x84, 0, 0, byte(len(comments)))
	data = append(data, comments...)
	data = append(data, make([]byte, 32000)...)

	reader := &countingPropertyReader{source: bytes.NewReader(data)}
	got := probeFileProperties(t.Context(), reader, int64(len(data)), filePropertyHandlers[".flac"])
	want := AudioProperties{Codec: "FLAC", Container: "FLAC", Duration: 2, SampleRate: 48000, Channels: 2, Bitrate: 128000,
		audioTags: audioTags{Artist: "Demo Artist", Track: "4"}}
	if got == nil || got.Audio == nil || *got.Audio != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
	if reader.read >= 100 {
		t.Fatalf("FLAC metadata probe read %d bytes", reader.read)
	}
}

func TestMP3AudioPropertiesUseStoredFrameCountAndTags(t *testing.T) {
	frame := append([]byte("TIT2\x00\x00\x00\x00\x00\x00"), "\x03Sample title"...)
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(frame)-10))
	tag := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), frame...)
	tag[9] = byte(len(frame))
	audio := make([]byte, 417)
	copy(audio, "\xff\xfb\x90\x00")
	copy(audio[36:], "Xing")
	binary.BigEndian.PutUint32(audio[40:44], 3)
	binary.BigEndian.PutUint32(audio[44:48], 100)
	binary.BigEndian.PutUint32(audio[48:52], 40000)
	data := append(tag, audio...)
	got := probeFileProperties(t.Context(), bytes.NewReader(data), int64(len(data)), filePropertyHandlers[".mp3"])
	want := AudioProperties{Codec: "MP3", SampleRate: 44100, Channels: 2, Duration: 115200.0 / 44100,
		Bitrate: 122500, audioTags: audioTags{Title: "Sample title"}}
	if got == nil || got.Audio == nil || *got.Audio != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
}

func TestOggOpusAudioPropertiesReadTagsWithoutAudioPackets(t *testing.T) {
	header := make([]byte, 19)
	copy(header, "OpusHead")
	header[8], header[9] = 1, 2
	comments := append([]byte("OpusTags"), make([]byte, 4)...)
	comments = binary.LittleEndian.AppendUint32(comments, 1)
	const album = "ALBUM=Test Album"
	comments = binary.LittleEndian.AppendUint32(comments, uint32(len(album)))
	comments = append(comments, album...)
	data := append(testOggPage(2, header), testOggPage(0, comments)...)
	got := probeFileProperties(t.Context(), bytes.NewReader(data), int64(len(data)), filePropertyHandlers[".opus"])
	want := AudioProperties{Codec: "Opus", Container: "Ogg", SampleRate: 48000, Channels: 2,
		audioTags: audioTags{Album: "Test Album"}}
	if got == nil || got.Audio == nil || *got.Audio != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
}

func testOggPage(flags byte, packet []byte) []byte {
	page := make([]byte, 28)
	copy(page, "OggS")
	page[5] = flags
	page[26], page[27] = 1, byte(len(packet))
	return append(page, packet...)
}
