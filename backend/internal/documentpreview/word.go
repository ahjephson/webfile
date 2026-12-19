package documentpreview

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

// WordSource copies validated ZIP members into a fresh archive before the
// browser inflates them. The browser never receives the source ZIP structure.
func WordSource(ctx context.Context, input io.ReaderAt, size int64) ([]byte, error) {
	archive, err := openOfficeZIP(input, size)
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	output := zip.NewWriter(&data)
	hasDocument := false
	for _, part := range archive.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if part.FileInfo().IsDir() {
			continue
		}
		hasDocument = hasDocument || part.Name == "word/document.xml"
		writer, err := output.CreateHeader(&zip.FileHeader{Name: part.Name, Method: zip.Store})
		if err != nil {
			return nil, ErrInvalid
		}
		if err := copyWordPart(ctx, writer, part); err != nil {
			return nil, err
		}
	}
	if err := output.Close(); err != nil || !hasDocument {
		return nil, ErrInvalid
	}
	return data.Bytes(), nil
}

func copyWordPart(ctx context.Context, writer io.Writer, part *zip.File) error {
	file, err := part.Open()
	if err != nil {
		return ErrInvalid
	}
	defer file.Close()
	size := int64(part.UncompressedSize64)
	count, err := io.Copy(writer, contextReader{ctx, io.LimitReader(file, size+1)})
	if err != nil || count != size {
		return ErrInvalid
	}
	return nil
}

type Block struct {
	Text    string     `json:"text,omitempty"`
	Heading int        `json:"heading,omitempty"`
	Table   [][]string `json:"table,omitempty"`
}

type paragraph struct {
	text    string
	heading int
}

func (p *paragraph) UnmarshalXML(decoder *xml.Decoder, start xml.StartElement) error {
	var text strings.Builder
	for {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case xml.EndElement:
			if token.Name == start.Name {
				p.text = text.String()
				return nil
			}
		case xml.StartElement:
			if token.Name.Space != start.Name.Space {
				if err := decoder.Skip(); err != nil {
					return err
				}
				continue
			}
			switch token.Name.Local {
			case "pStyle":
				for _, attr := range token.Attr {
					if attr.Name.Local == "val" {
						style := strings.ToLower(attr.Value)
						if style == "title" {
							p.heading = 1
						} else if level, err := strconv.Atoi(strings.TrimPrefix(style, "heading")); strings.HasPrefix(style, "heading") && err == nil && level >= 1 && level <= 6 {
							p.heading = level
						}
					}
				}
			case "t":
				var value string
				if err := decoder.DecodeElement(&value, &token); err != nil {
					return err
				}
				text.WriteString(value)
			case "tab":
				text.WriteByte('\t')
			case "br", "cr":
				text.WriteByte('\n')
			case "drawing", "pict", "del", "p":
				if err := decoder.Skip(); err != nil {
					return err
				}
			}
		}
	}
}

func (p officePackage) word() (Preview, error) {
	const maxBlocks = 300
	decoder, file, err := p.open("word/document.xml")
	if err != nil {
		return Preview{}, err
	}
	defer file.Close()
	if err := startPartBody(decoder, "document", "body"); err != nil {
		return Preview{}, err
	}
	var result Preview
	for {
		token, err := decoder.Token()
		if err != nil {
			return Preview{}, ErrInvalid
		}
		switch token := token.(type) {
		case xml.EndElement:
			return result, nil
		case xml.StartElement:
			switch token.Name.Local {
			case "p", "tbl":
				if len(result.Blocks) == maxBlocks {
					result.Truncated = true
					return result, nil
				}
			}
			switch token.Name.Local {
			case "p":
				var para paragraph
				if err := decoder.DecodeElement(&para, &token); err != nil {
					return Preview{}, ErrInvalid
				}
				result.Blocks = append(result.Blocks, Block{Text: result.clip(para.text, 8192), Heading: para.heading})
			case "tbl":
				table, err := readWordTable(decoder, token, &result)
				if err != nil {
					return Preview{}, err
				}
				if len(table) > 0 {
					result.Blocks = append(result.Blocks, Block{Table: table})
				}
			default:
				if err := decoder.Skip(); err != nil {
					return Preview{}, ErrInvalid
				}
			}
		}
	}
}

func readWordTable(decoder *xml.Decoder, start xml.StartElement, preview *Preview) ([][]string, error) {
	const maxTableRows = 50
	var table struct {
		Rows []struct {
			Cells []struct {
				Paragraphs []paragraph `xml:"p"`
			} `xml:"tc"`
		} `xml:"tr"`
	}
	if err := decoder.DecodeElement(&table, &start); err != nil {
		return nil, ErrInvalid
	}
	if len(table.Rows) > maxTableRows {
		preview.Truncated = true
		table.Rows = table.Rows[:maxTableRows]
	}
	rows := make([][]string, 0, len(table.Rows))
	for _, row := range table.Rows {
		if len(row.Cells) > maxColumns {
			preview.Truncated = true
			row.Cells = row.Cells[:maxColumns]
		}
		cells := make([]string, 0, len(row.Cells))
		for _, cell := range row.Cells {
			lines := make([]string, 0, len(cell.Paragraphs))
			for _, para := range cell.Paragraphs {
				lines = append(lines, para.text)
			}
			cells = append(cells, preview.clip(strings.Join(lines, "\n"), maxCellBytes))
		}
		rows = append(rows, cells)
	}
	return rows, nil
}
