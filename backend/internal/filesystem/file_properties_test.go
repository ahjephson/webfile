package filesystem

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImagePropertiesReadOnlyTheHeader(t *testing.T) {
	var payload bytes.Buffer
	if err := png.Encode(&payload, image.NewGray(image.Rect(0, 0, 23, 17))); err != nil {
		t.Fatal(err)
	}
	// The PNG signature and IHDR are present, with no image data to decode.
	header := payload.Bytes()[:33]
	got := probeFileProperties(t.Context(), bytes.NewReader(header), int64(len(header)), filePropertyHandlers[".png"])
	want := ImageProperties{Format: "PNG", Width: 23, Height: 17, ColorModel: "Grayscale"}
	if got == nil || got.Image == nil || *got.Image != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
}

func TestFilePropertyProbeLimitsReadBytesAndHonorsCancellation(t *testing.T) {
	// JPEG segments can precede the dimensions. Put enough well-formed
	// APP segments before them that a header reader could keep reading.
	const segmentSize = 65535
	segment := "\xff\xe2\xff\xff" + strings.Repeat("\x00", segmentSize-2)
	prefix := "\xff\xd8" + strings.Repeat(segment, 5)
	reader := strings.NewReader(prefix)
	counted := &countingPropertyReader{source: reader}
	got := probeFileProperties(t.Context(), counted, reader.Size(), filePropertyHandlers[".jpg"])
	if got != nil || counted.read != filePropertiesReadLimit {
		t.Fatalf("properties = %v, read %d bytes, want no properties and %d bytes", got, counted.read, filePropertiesReadLimit)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	counted.read = 0
	if got := probeFileProperties(ctx, counted, reader.Size(), filePropertyHandlers[".jpg"]); got != nil || counted.read != 0 {
		t.Fatalf("canceled probe returned %v or consumed input", got)
	}
}

type countingPropertyReader struct {
	source io.ReaderAt
	read   int
}

func (r *countingPropertyReader) ReadAt(buffer []byte, offset int64) (int, error) {
	n, err := r.source.ReadAt(buffer, offset)
	r.read += n
	return n, err
}

func TestMoviePropertiesReadPastMediaDataWithoutReadingIt(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "clip.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	// Use a sparse, extended-size media box so this also exercises offsets
	// beyond the 32-bit range without allocating or reading any movie data.
	const mediaSize = 5 << 30
	prefix := testMovieBox("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	var media [16]byte
	binary.BigEndian.PutUint32(media[:4], 1)
	copy(media[4:8], "mdat")
	binary.BigEndian.PutUint64(media[8:], mediaSize)
	if _, err := file.Write(append(prefix, media[:]...)); err != nil {
		t.Fatal(err)
	}

	header := make([]byte, 32)
	header[0] = 1
	binary.BigEndian.PutUint32(header[20:], 1000)
	binary.BigEndian.PutUint64(header[24:], 7250)
	audio := testMovieBox("trak", testMovieBox("mdia", testMovieBox("hdlr", []byte("\x00\x00\x00\x00\x00\x00\x00\x00soun"))))
	videoHandler := testMovieBox("hdlr", []byte("\x00\x00\x00\x00\x00\x00\x00\x00vide"))
	entry := make([]byte, 78)
	binary.BigEndian.PutUint16(entry[24:], 1920)
	binary.BigEndian.PutUint16(entry[26:], 1080)
	description := testMovieBox("stsd", []byte{0, 0, 0, 0, 0, 0, 0, 1}, testMovieBox("avc1", entry))
	samples := testMovieBox("minf", testMovieBox("stbl", description))
	track := testMovieBox("trak", testMovieBox("mdia", videoHandler, samples))
	metadata := testMovieBox("moov", testMovieBox("mvhd", header), audio, track)
	if _, err := file.WriteAt(metadata, int64(len(prefix))+mediaSize); err != nil {
		t.Fatal(err)
	}

	reader := &countingPropertyReader{source: file}
	size := int64(len(prefix)+len(metadata)) + mediaSize
	got := probeFileProperties(t.Context(), reader, size, filePropertyHandlers[".mp4"])
	want := VideoProperties{Width: 1920, Height: 1080, Duration: 7.25, Codec: "H.264", Container: "MP4"}
	if got == nil || got.Video == nil || *got.Video != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
	if reader.read >= 256 {
		t.Fatalf("read %d bytes for a metadata-only probe", reader.read)
	}
}

func testMovieBox(name string, parts ...[]byte) []byte {
	box := make([]byte, 8)
	copy(box[4:], name)
	for _, part := range parts {
		box = append(box, part...)
	}
	binary.BigEndian.PutUint32(box, uint32(len(box)))
	return box
}

func TestMatroskaPropertiesReadVideoTrackAndOptionalDuration(t *testing.T) {
	for _, tc := range []struct {
		docType   string
		container string
		duration  float64
	}{
		{"webm", "WebM", 3.5},
		{"matroska", "Matroska", 0},
	} {
		t.Run(tc.docType, func(t *testing.T) {
			header := testEBMLElement(ebmlHeaderID, testEBMLElement(docTypeID, []byte(tc.docType)))
			var info []byte
			if tc.duration > 0 {
				// 7000 ticks at 500,000 ns per tick.
				scale := testEBMLElement(timestampScaleID, []byte{0x07, 0xa1, 0x20})
				duration := testEBMLElement(durationID, binary.BigEndian.AppendUint64(nil, math.Float64bits(7000)))
				info = testEBMLElement(infoID, scale, duration)
			}
			audio := testEBMLElement(trackEntryID, testEBMLElement(trackTypeID, []byte{2}))
			width := testEBMLElement(pixelWidthID, []byte{0x05, 0x00})
			height := testEBMLElement(pixelHeightID, []byte{0x02, 0xd0})
			video := testEBMLElement(trackEntryID, testEBMLElement(codecID, []byte("V_VP9")),
				testEBMLElement(videoID, width, height), testEBMLElement(trackTypeID, []byte{1}))
			data := append(header, testEBMLElement(segmentID, testEBMLElement(tracksID, audio, video), info)...)
			got := probeFileProperties(t.Context(), bytes.NewReader(data), int64(len(data)), filePropertyHandlers[".webm"])
			want := VideoProperties{Width: 1280, Height: 720, Duration: tc.duration, Codec: "VP9", Container: tc.container}
			if got == nil || got.Video == nil || *got.Video != want {
				t.Fatalf("properties = %+v, want %+v", got, want)
			}
		})
	}
}

func testEBMLElement(id uint32, parts ...[]byte) []byte {
	element := bytes.TrimLeft(binary.BigEndian.AppendUint32(nil, id), "\x00")
	sizeIndex := len(element)
	element = append(element, 0)
	for _, part := range parts {
		element = append(element, part...)
	}
	element[sizeIndex] = 0x80 | byte(len(element)-sizeIndex-1)
	return element
}

func TestOggVideoPropertiesUseBeginningOfStream(t *testing.T) {
	data := make([]byte, 28+42)
	copy(data, "OggS")
	data[5] = 0x02
	data[26], data[27] = 1, 42
	copy(data[28:], "\x80theora")
	binary.BigEndian.PutUint16(data[43:], 640)
	binary.BigEndian.PutUint16(data[46:], 480)
	got := probeFileProperties(t.Context(), bytes.NewReader(data), int64(len(data)), filePropertyHandlers[".ogv"])
	want := VideoProperties{Width: 640, Height: 480, Codec: "Theora", Container: "Ogg"}
	if got == nil || got.Video == nil || *got.Video != want {
		t.Fatalf("properties = %+v, want %+v", got, want)
	}
}
