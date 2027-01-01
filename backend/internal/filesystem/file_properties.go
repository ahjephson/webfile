package filesystem

import (
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/bmp"
	"golang.org/x/image/webp"
)

const (
	filePropertiesReadLimit = 256 * 1024
	filePropertiesTimeout   = 150 * time.Millisecond
)

type FileProperties struct {
	Audio *AudioProperties `json:"audio,omitempty"`
	Image *ImageProperties `json:"image,omitempty"`
	Video *VideoProperties `json:"video,omitempty"`
}

type ImageProperties struct {
	Format     string `json:"format"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	ColorModel string `json:"color_model,omitempty"`
}

type VideoProperties struct {
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	Duration  float64 `json:"duration_seconds,omitempty"`
	Codec     string  `json:"codec,omitempty"`
	Container string  `json:"container"`
}

type filePropertyHandler func(*filePropertyReader) *FileProperties

var filePropertyHandlers = map[string]filePropertyHandler{
	".aac":  adtsAudioProperties,
	".bmp":  imagePropertyHandler("BMP", bmp.DecodeConfig),
	".flac": flacAudioProperties,
	".gif":  imagePropertyHandler("GIF", gif.DecodeConfig),
	".jpeg": imagePropertyHandler("JPEG", jpeg.DecodeConfig),
	".jpg":  imagePropertyHandler("JPEG", jpeg.DecodeConfig),
	".m4a":  movieProperties,
	".m4v":  movieProperties,
	".mkv":  matroskaProperties,
	".mov":  movieProperties,
	".mp3":  mp3AudioProperties,
	".mp4":  movieProperties,
	".oga":  oggAudioProperties,
	".ogg":  oggAudioProperties,
	".ogv":  oggVideoProperties,
	".opus": oggAudioProperties,
	".png":  imagePropertyHandler("PNG", png.DecodeConfig),
	".wav":  waveAudioProperties,
	".webm": matroskaProperties,
	".webp": imagePropertyHandler("WebP", webp.DecodeConfig),
}

func (s *Service) ReadFileProperties(ctx context.Context, virtualPath string) *FileProperties {
	handler := filePropertyHandlers[strings.ToLower(filepath.Ext(virtualPath))]
	if handler == nil || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, filePropertiesTimeout)
	defer cancel()

	_, absolute, err := s.resolver.ResolveEntry(virtualPath)
	if err != nil {
		return nil
	}
	info, err := s.resolver.disk.Lstat(absolute)
	if err != nil || !info.Mode().IsRegular() || ctx.Err() != nil {
		return nil
	}
	file, err := s.resolver.disk.Open(absolute)
	if err != nil {
		return nil
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil
	}

	return probeFileProperties(ctx, file, opened.Size(), handler)
}

func probeFileProperties(ctx context.Context, source io.ReaderAt, size int64, handler filePropertyHandler) *FileProperties {
	reader := &filePropertyReader{
		ctx:       ctx,
		source:    io.NewSectionReader(source, 0, size),
		remaining: filePropertiesReadLimit,
	}
	properties := handler(reader)
	if ctx.Err() != nil {
		return nil
	}
	return properties
}

type filePropertyReader struct {
	ctx       context.Context
	source    *io.SectionReader
	offset    int64
	remaining int64
}

func (r *filePropertyReader) Read(buffer []byte) (int, error) {
	n, err := r.ReadAt(buffer, r.offset)
	r.offset += int64(n)
	return n, err
}

// All handlers share one byte budget, including reads at non-contiguous offsets.
func (r *filePropertyReader) ReadAt(buffer []byte, offset int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.source.ReadAt(buffer[:min(int64(len(buffer)), r.remaining)], offset)
	r.remaining -= int64(n)
	if err == nil && n < len(buffer) {
		err = io.EOF
	}
	return n, err
}

func imagePropertyHandler(format string, decodeConfig func(io.Reader) (image.Config, error)) filePropertyHandler {
	return func(header *filePropertyReader) *FileProperties {
		cfg, err := decodeConfig(header)
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return nil
		}
		return &FileProperties{Image: &ImageProperties{
			Format:     format,
			Width:      cfg.Width,
			Height:     cfg.Height,
			ColorModel: imageColorModel(cfg.ColorModel),
		}}
	}
}

func imageColorModel(model color.Model) string {
	if _, ok := model.(color.Palette); ok {
		return "Indexed"
	}
	switch model {
	case color.GrayModel, color.Gray16Model:
		return "Grayscale"
	case color.CMYKModel:
		return "CMYK"
	case color.YCbCrModel, color.NYCbCrAModel:
		return "YCbCr"
	case color.RGBAModel, color.RGBA64Model, color.NRGBAModel, color.NRGBA64Model:
		return "RGB"
	default:
		return ""
	}
}
