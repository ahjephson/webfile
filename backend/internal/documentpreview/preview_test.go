package documentpreview

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func TestDelimitedPreview(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		rows [][]string
	}{
		{"sample.csv", "\xef\xbb\xbfName,Note\r\nAda,\"Hello,\nworld\"\r\n", [][]string{{"Name", "Note"}, {"Ada", "Hello,\nworld"}}},
		{"sample.TSV", "Name\tValue\nAda\t3\n", [][]string{{"Name", "Value"}, {"Ada", "3"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Read(t.Context(), strings.NewReader(tc.data), int64(len(tc.data)), tc.name, 0)
			if err != nil || !reflect.DeepEqual(result.Rows, tc.rows) || result.Truncated {
				t.Fatalf("preview = %+v, error = %v", result, err)
			}
		})
	}
	content := strings.Repeat("value\n", maxRows+1)
	result, err := Read(t.Context(), strings.NewReader(content), int64(len(content)), "large.csv", 0)
	if err != nil || len(result.Rows) != maxRows || !result.Truncated {
		t.Fatalf("row limit: %d rows, truncated %v, error %v", len(result.Rows), result.Truncated, err)
	}
}

func TestWorkbookPreview(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(book.SetSheetName("Sheet1", "Summary"))
	_, err := book.NewSheet("Forecast")
	check(err)
	_, err = book.NewSheet("Internal")
	check(err)
	check(book.SetSheetVisible("Internal", false))
	check(book.SetCellValue("Summary", "A1", "Net sales"))
	check(book.MergeCell("Summary", "A1", "B1"))
	header, err := book.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true, Color: "FFFFFF"}, Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"234567"}}})
	check(err)
	check(book.SetCellStyle("Summary", "A1", "A1", header))
	currency := "$#,##0.00"
	currencyID, err := book.NewStyle(&excelize.Style{CustomNumFmt: &currency})
	check(err)
	check(book.SetCellValue("Summary", "C3", 1234.50))
	check(book.SetCellStyle("Summary", "C3", "C3", currencyID))
	date := "yyyy-mm-dd"
	dateID, err := book.NewStyle(&excelize.Style{CustomNumFmt: &date})
	check(err)
	check(book.SetCellValue("Forecast", "A1", time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)))
	check(book.SetCellStyle("Forecast", "A1", "A1", dateID))
	buffer, err := book.WriteToBuffer()
	check(err)
	data := buffer.Bytes()
	result, err := Read(t.Context(), bytes.NewReader(data), int64(len(data)), "book.xlsx", 0)
	if err != nil || !reflect.DeepEqual(result.Sheets, []string{"Summary", "Forecast"}) ||
		len(result.Rows) != 3 || len(result.Rows[1]) != 0 || result.Rows[0][0] != "Net sales" || result.Rows[2][2] != "$1,234.50" {
		t.Fatalf("first sheet = %+v, error = %v", result, err)
	}
	style := result.Styles[result.CellStyles[0][0]]
	if !style.Bold || style.Color != "#FFFFFF" || style.Background != "#234567" ||
		!reflect.DeepEqual(result.Merges, []CellMerge{{Row: 0, Column: 0, Rows: 1, Columns: 2}}) {
		t.Fatalf("style = %+v, merged ranges = %+v", style, result.Merges)
	}
	result, err = Read(t.Context(), bytes.NewReader(data), int64(len(data)), "book.xlsx", 1)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]string{{"2026-12-01"}}) {
		t.Fatalf("second sheet = %+v, error = %v", result, err)
	}
}

func TestWordPreview(t *testing.T) {
	data := officeFixture(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="urn:word"><w:body>
			<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Quarterly report</w:t></w:r></w:p>
			<w:p><w:r><w:t>See </w:t></w:r><w:hyperlink><w:r><w:t>the notes</w:t></w:r></w:hyperlink>
				<w:r><w:br/><w:t>&lt;script&gt;</w:t></w:r><w:del><w:r><w:t>old text</w:t></w:r></w:del></w:p>
			<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Revenue</w:t></w:r></w:p></w:tc>
				<w:tc><w:p><w:r><w:t>42</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
		</w:body></w:document>`,
	})
	result, err := Read(t.Context(), bytes.NewReader(data), int64(len(data)), "report.docx", 0)
	want := []Block{{Text: "Quarterly report", Heading: 1}, {Text: "See the notes\n<script>"}, {Table: [][]string{{"Revenue", "42"}}}}
	if err != nil || !reflect.DeepEqual(result.Blocks, want) {
		t.Fatalf("document = %+v, error = %v", result, err)
	}
}

func TestWorkbookChartReadsSheetReferences(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := book.NewSheet("Monthly Data")
	check(err)
	check(book.SetSheetRow("Monthly Data", "A1", &[]any{"Period", "Sales"}))
	check(book.SetSheetRow("Monthly Data", "A2", &[]any{"Jan", 120}))
	check(book.SetSheetRow("Monthly Data", "A3", &[]any{"Feb", 140}))
	check(book.AddChart("Sheet1", "A1", &excelize.Chart{
		Type:   excelize.Col,
		Title:  excelize.ChartTitle{Paragraph: []excelize.RichTextRun{{Text: "Revenue by month"}}},
		Series: []excelize.ChartSeries{{Name: "'Monthly Data'!$B$1", Categories: "'Monthly Data'!$A$2:$A$3", Values: "'Monthly Data'!$B$2:$B$3"}},
	}))
	buffer, err := book.WriteToBuffer()
	check(err)
	result, err := Read(t.Context(), bytes.NewReader(buffer.Bytes()), int64(buffer.Len()), "charts.xlsx", 0)
	if err != nil || len(result.Charts) != 1 || result.ChartsPartial {
		t.Fatalf("charts = %+v, partial = %v, error = %v", result.Charts, result.ChartsPartial, err)
	}
	chart := result.Charts[0]
	if chart.Kind != "bar" || chart.Title != "Revenue by month" || !reflect.DeepEqual(chart.Labels, []string{"Jan", "Feb"}) ||
		len(chart.Series) != 1 || chart.Series[0].Name != "Sales" {
		t.Fatalf("unexpected chart: %+v", chart)
	}
	values := chart.Series[0].Values
	if len(values) != 2 || values[0] == nil || *values[0] != 120 || values[1] == nil || *values[1] != 140 {
		t.Fatalf("unexpected chart values: %+v", values)
	}
	result, err = Read(t.Context(), bytes.NewReader(buffer.Bytes()), int64(buffer.Len()), "charts.xlsx", 1)
	if err != nil || len(result.Charts) != 0 {
		t.Fatalf("charts should only appear on their owning sheet: %+v, %v", result.Charts, err)
	}
}

func TestWorkbookChartKeepsCategoriesAndValuesFromTheSameSnapshot(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	if err := book.SetSheetRow("Sheet1", "A1", &[]any{"Current category", 42}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, valueFormula, cachedLabel, wantLabel string
		wantValue                                  float64
		partial                                    bool
	}{
		{"complete chart cache", "Sheet1!B1", "Saved category", "Saved category", 7, false},
		{"incomplete chart cache uses worksheet", "Sheet1!B1", "", "Current category", 42, false},
		{"unavailable worksheet keeps unlabeled saved values", "Missing!B1", "", "", 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := chartLookup{ctx: t.Context(), book: book, rowsLeft: maxChartLookupRows}
			categories := chartData{Strings: chartRef{Formula: "Sheet1!A1"}}
			if tc.cachedLabel != "" {
				categories.Strings.Strings = []chartPoint{{Value: tc.cachedLabel}}
			}
			values := chartData{Numbers: chartRef{Formula: tc.valueFormula, Numbers: []chartPoint{{Value: "7"}}}}
			labels, points, partial := lookup.seriesPoints(categories, values)
			var label string
			if len(labels) > 0 {
				label = labels[0]
			}
			if label != tc.wantLabel || len(points) != 1 || points[0] == nil || *points[0] != tc.wantValue || partial != tc.partial {
				t.Fatalf("labels = %v, points = %v, partial = %v", labels, points, partial)
			}
		})
	}
}

func TestWorkbookChartFallsBackWhenSavedCategoriesAreIncomplete(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	for index, row := range [][]any{{"January", 10}, {"February", 20}} {
		if err := book.SetSheetRow("Sheet1", fmt.Sprintf("A%d", index+1), &row); err != nil {
			t.Fatal(err)
		}
	}
	categories := chartData{Strings: chartRef{
		Formula: "Sheet1!A1:A2", Strings: []chartPoint{{Value: "Saved January"}},
	}}
	values := chartData{Numbers: chartRef{
		Formula: "Sheet1!B1:B2", Numbers: []chartPoint{{Value: "70"}, {Index: 1, Value: "80"}},
	}}
	lookup := chartLookup{ctx: t.Context(), book: book, rowsLeft: maxChartLookupRows}
	labels, points, partial := lookup.seriesPoints(categories, values)
	if partial || len(labels) != 2 || labels[0] != "January" || labels[1] != "February" ||
		len(points) != 2 || points[0] == nil || points[1] == nil || *points[0] != 10 || *points[1] != 20 {
		t.Fatalf("labels=%v, points=%v, partial=%v", labels, points, partial)
	}
}

func TestWorkbookChartKeepsSavedPointsWhenWorksheetFallbackIsIncomplete(t *testing.T) {
	categories := chartData{Strings: chartRef{
		Formula: "Sheet1!A1:A2", Strings: []chartPoint{{Value: "Saved January"}},
	}}
	values := chartData{Numbers: chartRef{
		Formula: "Sheet1!B1:B2", Numbers: []chartPoint{{Value: "70"}, {Index: 1, Value: "80"}},
	}}
	for _, test := range []struct {
		name string
		rows [][]any
	}{
		{name: "missing value", rows: [][]any{{"January", 10}, {"February", ""}}},
		{name: "missing label", rows: [][]any{{"January", 10}, {"", 20}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			book := excelize.NewFile()
			defer book.Close()
			for index, row := range test.rows {
				if err := book.SetSheetRow("Sheet1", fmt.Sprintf("A%d", index+1), &row); err != nil {
					t.Fatal(err)
				}
			}
			lookup := chartLookup{ctx: t.Context(), book: book, rowsLeft: maxChartLookupRows}
			labels, points, partial := lookup.seriesPoints(categories, values)
			if !partial || len(labels) != 1 || labels[0] != "Saved January" ||
				len(points) != 2 || points[0] == nil || points[1] == nil || *points[0] != 70 || *points[1] != 80 {
				t.Fatalf("labels=%v, points=%v, partial=%v", labels, points, partial)
			}
		})
	}
}

func TestChartValueFormatsPreserveCurrency(t *testing.T) {
	for _, tc := range []struct {
		format, kind, currency string
		suffix                 bool
	}{
		{`[$-409]0.00`, "", "", false},
		{`[$€-407]#,##0.00`, "", "€", false},
		{`#,##0.00 "CHF"`, "", "", false},
		{`#,##0.00 [$CHF-807]`, "", "CHF", true},
		{`$#,##0.00`, "", "$", false},
		{`0.0%`, "percent", "", false},
		{`0.0"%"`, "", "", false},
	} {
		kind, currency, suffix := chartValueFormat(tc.format)
		if kind != tc.kind || currency != tc.currency || suffix != tc.suffix {
			t.Errorf("%s: got %q, %q, %v", tc.format, kind, currency, suffix)
		}
	}
}

func TestChartFractionDigitsFollowWorkbookPlaceholders(t *testing.T) {
	for format, want := range map[string]ChartFractionDigits{
		`[$KWD]#,##0.000`: {3, 3}, `#,##0.0## [$€-407]`: {1, 3},
		`[$¥-411]#,##0`: {0, 0}, `0.000%`: {3, 3}, `"EUR." #,##0.00`: {2, 2},
	} {
		if got := chartFractionDigits(format); got == nil || *got != want {
			t.Errorf("format %q: got %v, want %+v", format, got, want)
		}
	}
}

func TestSparseWorksheetKeepsVisibleStyles(t *testing.T) {
	book := excelize.NewFile()
	defer book.Close()
	style, err := book.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := book.SetCellValue("Sheet1", "A1", "Visible"); err != nil {
		t.Fatal(err)
	}
	if err := book.SetCellStyle("Sheet1", "A1", "A1", style); err != nil {
		t.Fatal(err)
	}
	base, err := book.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(base.Bytes()), int64(base.Len()))
	if err != nil {
		t.Fatal(err)
	}
	parts := make(map[string]string)
	for _, part := range archive.File {
		data, err := fs.ReadFile(archive, part.Name)
		if err != nil {
			t.Fatal(err)
		}
		parts[part.Name] = string(data)
	}
	const sheet = "xl/worksheets/sheet1.xml"
	parts[sheet] = strings.Replace(parts[sheet], `</sheetData>`, `<row r="1048576"><c r="XFD1048576"><v>9</v></c></row></sheetData>`, 1)
	data := officeFixture(t, parts)
	result, err := Read(t.Context(), bytes.NewReader(data), int64(len(data)), "sparse.xlsx", 0)
	if err != nil || !result.Truncated || len(result.Rows) != maxRows || !result.Styles[result.CellStyles[0][0]].Bold {
		t.Fatalf("rows=%d, truncated=%v, styles=%v, error=%v", len(result.Rows), result.Truncated, result.Styles, err)
	}
}

func TestWorksheetMergesOnlyKeepVisibleRanges(t *testing.T) {
	var worksheet strings.Builder
	worksheet.WriteString(`<worksheet><sheetData/><mergeCells><mergeCell ref="A1:B1"/><mergeCell ref="A1:B1"/>`)
	for row := maxRows + 1; row < maxRows+25001; row++ {
		fmt.Fprintf(&worksheet, `<mergeCell ref="A%d:B%d"/>`, row, row)
	}
	worksheet.WriteString(`</mergeCells></worksheet>`)
	data := officeFixture(t, map[string]string{"sheet.xml": worksheet.String()})
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	pkg := officePackage{ctx: t.Context(), parts: map[string]*zip.File{"sheet.xml": archive.File[0]}}
	var result Preview
	if err := result.readMergedCells(pkg, "sheet.xml"); err != nil || !result.Truncated || len(result.Merges) != 1 || len(result.Rows) != 1 {
		t.Fatalf("merges = %+v, truncated = %v, error = %v", result.Merges, result.Truncated, err)
	}
}

func TestOversizedAndInvalidFiles(t *testing.T) {
	data := officeFixture(t, map[string]string{"word/document.xml": strings.Repeat("x", maxPartBytes+1)})
	if _, err := Read(t.Context(), bytes.NewReader(data), int64(len(data)), "large.docx", 0); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized part: %v", err)
	}
	if _, err := Read(t.Context(), strings.NewReader("invalid"), 7, "invalid.xlsx", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid office file: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Read(ctx, strings.NewReader("hello"), 5, "cancelled.csv", 0); err == nil {
		t.Fatal("cancelled input was read")
	}
}

func TestWordSourcePublishesOnlyValidatedZIP(t *testing.T) {
	const document = `<w:document xmlns:w="urn:word"><w:body/></w:document>`
	data := officeFixture(t, map[string]string{"word/document.xml": document})
	source, err := WordSource(t.Context(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(source), int64(len(source)))
	if err != nil || len(archive.File) != 1 || archive.File[0].Name != "word/document.xml" || archive.File[0].Method != zip.Store {
		t.Fatalf("unexpected preview archive: %v", err)
	}
	input := officeFixture(t, map[string]string{"word/document.xml": document, "../outside": "outside"})
	if _, err := WordSource(t.Context(), bytes.NewReader(input), int64(len(input))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid package: %v", err)
	}
}

func officeFixture(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, text := range parts {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
