package filesystem

import (
	"bytes"
	"context"
	"image"
	"image/png"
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
	got := probeFileProperties(t.Context(), bytes.NewReader(header), filePropertyHandlers[".png"])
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
	got := probeFileProperties(t.Context(), reader, filePropertyHandlers[".jpg"])
	if got != nil || reader.Size()-int64(reader.Len()) != filePropertiesReadLimit {
		t.Fatalf("properties = %v, read %d bytes, want no properties and %d bytes", got, reader.Size()-int64(reader.Len()), filePropertiesReadLimit)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	reader.Reset(prefix)
	if got := probeFileProperties(ctx, reader, filePropertyHandlers[".jpg"]); got != nil || int64(reader.Len()) != reader.Size() {
		t.Fatalf("canceled probe returned %v or consumed input", got)
	}
}
