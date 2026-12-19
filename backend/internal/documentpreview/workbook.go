package documentpreview

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/xuri/excelize/v2"
)

type CellStyle struct {
	Bold       bool   `json:"bold,omitempty"`
	Italic     bool   `json:"italic,omitempty"`
	Underline  bool   `json:"underline,omitempty"`
	Color      string `json:"color,omitempty"`
	Background string `json:"background,omitempty"`
	Align      string `json:"align,omitempty"`
}

type CellMerge struct {
	Row     int `json:"row"`
	Column  int `json:"column"`
	Rows    int `json:"rows"`
	Columns int `json:"columns"`
}

var rgbColor = regexp.MustCompile(`^[[:xdigit:]]{6}$`)

func readWorkbook(ctx context.Context, source io.Reader, selected int, pkg officePackage) (Preview, error) {
	const maxSheets = 128
	book, err := excelize.OpenReader(contextReader{ctx, source}, excelize.Options{
		UnzipSizeLimit: maxOfficeBytes, UnzipXMLSizeLimit: maxPartBytes,
	})
	if err != nil {
		return Preview{}, ErrInvalid
	}
	defer book.Close()

	var result Preview
	var sheets []string
	for _, name := range book.GetSheetList() {
		visible, err := book.GetSheetVisible(name)
		if err != nil {
			return Preview{}, ErrInvalid
		}
		if !visible {
			continue
		}
		if len(sheets) == maxSheets {
			result.Truncated = true
			break
		}
		sheets = append(sheets, name)
		result.Sheets = append(result.Sheets, result.clip(name, 128))
	}
	if selected < 0 || selected >= len(sheets) {
		return Preview{}, ErrSheet
	}

	sheet := sheets[selected]
	rows, err := book.Rows(sheet)
	if err != nil {
		return Preview{}, ErrInvalid
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return Preview{}, err
		}
		if len(result.Rows) == maxRows {
			result.Truncated = true
			break
		}
		values, err := rows.Columns()
		if err != nil {
			return Preview{}, ErrInvalid
		}
		if len(values) > maxColumns {
			result.Truncated = true
			values = values[:maxColumns]
		}
		if values == nil {
			values = []string{}
		}
		for column, value := range values {
			values[column] = result.clip(value, maxCellBytes)
		}
		result.Rows = append(result.Rows, values)
	}
	if err := rows.Error(); err != nil {
		return Preview{}, ErrInvalid
	}
	if err := result.readWorksheetStyles(ctx, book, sheet); err != nil {
		return Preview{}, err
	}
	part, err := pkg.sheetPart(sheet)
	if err != nil {
		return Preview{}, err
	}
	if strings.HasSuffix(part.Type, "/worksheet") {
		if err := result.readMergedCells(pkg, part.Target); err != nil {
			return Preview{}, err
		}
	}
	result.readWorkbookCharts(ctx, pkg, book, part.Target)
	return result, nil
}

func (p *Preview) readMergedCells(pkg officePackage, name string) error {
	decoder, file, err := pkg.openPart(name, maxOfficeBytes)
	if err != nil {
		return err
	}
	defer file.Close()
	var covered [maxRows][maxColumns]bool
	// Stream valid worksheet merge references. Excelize compares every pair of
	// ranges, including those outside the preview, to repair overlapping merges.
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "mergeCells" {
			continue
		}
		for {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			if end, ok := token.(xml.EndElement); ok && end.Name == start.Name {
				return nil
			}
			if entry, ok := token.(xml.StartElement); ok && entry.Name.Local == "mergeCell" {
				for _, attr := range entry.Attr {
					if attr.Name.Local == "ref" {
						if err := p.addMergedRange(attr.Value, &covered); err != nil {
							return err
						}
						break
					}
				}
			}
		}
	}
}

func (p *Preview) addMergedRange(reference string, covered *[maxRows][maxColumns]bool) error {
	first, last, ok := strings.Cut(reference, ":")
	if !ok {
		return ErrInvalid
	}
	firstColumn, firstRow, err := excelize.CellNameToCoordinates(first)
	if err != nil {
		return ErrInvalid
	}
	lastColumn, lastRow, err := excelize.CellNameToCoordinates(last)
	if err != nil {
		return ErrInvalid
	}
	if firstRow > maxRows || firstColumn > maxColumns || lastRow > maxRows || lastColumn > maxColumns {
		p.Truncated = true
	}
	lastRow, lastColumn = min(lastRow, maxRows), min(lastColumn, maxColumns)
	if firstRow > lastRow || firstColumn > lastColumn || (firstRow == lastRow && firstColumn == lastColumn) {
		return nil
	}
	for row := firstRow - 1; row < lastRow; row++ {
		for column := firstColumn - 1; column < lastColumn; column++ {
			if covered[row][column] {
				p.Truncated = true
				return nil
			}
		}
	}
	for row := firstRow - 1; row < lastRow; row++ {
		for column := firstColumn - 1; column < lastColumn; column++ {
			covered[row][column] = true
		}
	}
	for len(p.Rows) < lastRow {
		p.Rows = append(p.Rows, []string{})
	}
	p.Merges = append(p.Merges, CellMerge{Row: firstRow - 1, Column: firstColumn - 1, Rows: lastRow - firstRow + 1, Columns: lastColumn - firstColumn + 1})
	return nil
}

func (p *Preview) readWorksheetStyles(ctx context.Context, book *excelize.File, sheet string) error {
	p.Styles = make(map[int]CellStyle)
	p.CellStyles = make(map[int]map[int]int)
	for row, values := range p.Rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for column := range values {
			cell, _ := excelize.CoordinatesToCellName(column+1, row+1)
			id, err := book.GetCellStyle(sheet, cell)
			if err != nil {
				return ErrInvalid
			}
			if id == 0 {
				continue
			}
			style, known := p.Styles[id]
			if !known {
				raw, err := book.GetStyle(id)
				if err != nil {
					return ErrInvalid
				}
				style = previewStyle(raw)
				p.Styles[id] = style
			}
			if style != (CellStyle{}) {
				if p.CellStyles[row] == nil {
					p.CellStyles[row] = make(map[int]int)
				}
				p.CellStyles[row][column] = id
			}
		}
	}
	return nil
}

func previewStyle(raw *excelize.Style) CellStyle {
	var style CellStyle
	if raw.Font != nil {
		style.Bold = raw.Font.Bold
		style.Italic = raw.Font.Italic
		style.Underline = raw.Font.Underline != "" && raw.Font.Underline != "none"
		style.Color = previewColor(raw.Font.Color)
	}
	if raw.Fill.Type == "pattern" && raw.Fill.Pattern == 1 && len(raw.Fill.Color) > 0 {
		style.Background = previewColor(raw.Fill.Color[0])
	}
	if raw.Alignment != nil {
		switch raw.Alignment.Horizontal {
		case "left", "center", "right":
			style.Align = raw.Alignment.Horizontal
		}
	}
	return style
}

func previewColor(value string) string {
	value = strings.TrimPrefix(value, "#")
	if rgbColor.MatchString(value) {
		return "#" + value
	}
	return ""
}
