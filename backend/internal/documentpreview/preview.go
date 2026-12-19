package documentpreview

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	maxSourceBytes = 32 << 20
	maxPartBytes   = 8 << 20
	maxOfficeBytes = 48 << 20
	maxZIPEntries  = 4096
	maxRows        = 250
	maxColumns     = 40
	maxCellBytes   = 1024
)

var (
	ErrUnsupported = errors.New("unsupported document type")
	ErrTooLarge    = errors.New("this document is too large to preview")
	ErrInvalid     = errors.New("this document could not be read")
	ErrSheet       = errors.New("worksheet not found")
)

type Preview struct {
	Rows          [][]string          `json:"rows,omitempty"`
	Sheets        []string            `json:"sheets,omitempty"`
	Blocks        []Block             `json:"blocks,omitempty"`
	Styles        map[int]CellStyle   `json:"styles,omitempty"`
	CellStyles    map[int]map[int]int `json:"cell_styles,omitempty"`
	Merges        []CellMerge         `json:"merges,omitempty"`
	Charts        []WorkbookChart     `json:"charts,omitempty"`
	ChartsPartial bool                `json:"charts_partial,omitempty"`
	Truncated     bool                `json:"truncated,omitempty"`
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func Read(ctx context.Context, file io.ReaderAt, size int64, filename string, sheet int) (Preview, error) {
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".csv", ".tsv":
		if size > maxPartBytes {
			return Preview{}, ErrTooLarge
		}
		return readDelimited(contextReader{ctx, io.NewSectionReader(file, 0, size)}, strings.EqualFold(path.Ext(filename), ".tsv"))
	case ".xlsx", ".docx":
		archive, err := openOfficeZIP(file, size)
		if err != nil {
			return Preview{}, err
		}
		pkg := officePackage{ctx: ctx, parts: make(map[string]*zip.File, len(archive.File))}
		for _, part := range archive.File {
			pkg.parts[part.Name] = part
		}
		if strings.EqualFold(path.Ext(filename), ".xlsx") {
			return readWorkbook(ctx, io.NewSectionReader(file, 0, size), sheet, pkg)
		}
		return pkg.word()
	default:
		return Preview{}, ErrUnsupported
	}
}

func openOfficeZIP(file io.ReaderAt, size int64) (*zip.Reader, error) {
	if size > maxSourceBytes {
		return nil, ErrTooLarge
	}
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return nil, ErrInvalid
	}
	if len(archive.File) > maxZIPEntries {
		return nil, ErrTooLarge
	}
	seen := make(map[string]bool, len(archive.File))
	var total uint64
	for _, part := range archive.File {
		name := strings.TrimSuffix(part.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00") || seen[name] {
			return nil, ErrInvalid
		}
		seen[name] = true
		if part.UncompressedSize64 > maxOfficeBytes-total {
			return nil, ErrTooLarge
		}
		total += part.UncompressedSize64
	}
	return archive, nil
}

func readDelimited(input io.Reader, tabSeparated bool) (Preview, error) {
	buffer := bufio.NewReader(input)
	if prefix, _ := buffer.Peek(3); string(prefix) == "\xef\xbb\xbf" {
		_, _ = buffer.Discard(3)
	}
	reader := csv.NewReader(buffer)
	reader.FieldsPerRecord = -1
	if tabSeparated {
		reader.Comma = '\t'
	}
	var preview Preview
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return preview, nil
		}
		if err != nil {
			return Preview{}, ErrInvalid
		}
		if len(preview.Rows) == maxRows {
			preview.Truncated = true
			return preview, nil
		}
		if len(row) > maxColumns {
			preview.Truncated = true
			row = row[:maxColumns]
		}
		for i, field := range row {
			if !utf8.ValidString(field) || strings.ContainsRune(field, 0) {
				return Preview{}, ErrInvalid
			}
			row[i] = preview.clip(field, maxCellBytes)
		}
		preview.Rows = append(preview.Rows, row)
	}
}

func (p *Preview) clip(value string, max int) string {
	if len(value) <= max {
		return value
	}
	end := max
	for !utf8.RuneStart(value[end]) {
		end--
	}
	p.Truncated = true
	// Clone cropped strings so the response does not keep the rest of a large entry in memory.
	return strings.Clone(value[:end]) + "…"
}

type officePackage struct {
	ctx   context.Context
	parts map[string]*zip.File
}

func (p officePackage) open(name string) (*xml.Decoder, io.Closer, error) {
	return p.openPart(name, maxPartBytes)
}

func (p officePackage) openPart(name string, limit uint64) (*xml.Decoder, io.Closer, error) {
	part := p.parts[name]
	if part == nil {
		return nil, nil, ErrInvalid
	}
	if part.UncompressedSize64 > limit {
		return nil, nil, ErrTooLarge
	}
	file, err := part.Open()
	if err != nil {
		return nil, nil, ErrInvalid
	}
	return xml.NewDecoder(contextReader{p.ctx, io.LimitReader(file, int64(limit)+1)}), file, nil
}

func startPartBody(decoder *xml.Decoder, rootName, bodyName string) error {
	for {
		token, err := decoder.Token()
		if err != nil {
			return ErrInvalid
		}
		if root, ok := token.(xml.StartElement); ok {
			if root.Name.Local != rootName {
				return ErrInvalid
			}
			break
		}
	}
	for {
		token, err := decoder.Token()
		if err != nil {
			return ErrInvalid
		}
		switch token := token.(type) {
		case xml.StartElement:
			if token.Name.Local == bodyName {
				return nil
			}
			if err := decoder.Skip(); err != nil {
				return ErrInvalid
			}
		case xml.EndElement:
			return ErrInvalid
		}
	}
}
