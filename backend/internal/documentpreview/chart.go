package documentpreview

import (
	"context"
	"encoding/xml"
	"math"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

const (
	maxCharts          = 8
	maxChartSeries     = 12
	maxChartPoints     = 200
	maxChartLookupRows = 12000
)

type chartLookup struct {
	ctx      context.Context
	book     *excelize.File
	rowsLeft int
}

type WorkbookChart struct {
	Kind           string               `json:"kind"`
	Title          string               `json:"title,omitempty"`
	Labels         []string             `json:"labels"`
	Series         []ChartSeries        `json:"series"`
	Stacked        bool                 `json:"stacked,omitempty"`
	ValueFormat    string               `json:"value_format,omitempty"`
	Currency       string               `json:"currency,omitempty"`
	CurrencySuffix bool                 `json:"currency_suffix,omitempty"`
	FractionDigits *ChartFractionDigits `json:"fraction_digits,omitempty"`
}

type ChartFractionDigits struct {
	Minimum int `json:"minimum"`
	Maximum int `json:"maximum"`
}

type ChartSeries struct {
	Name   string     `json:"name,omitempty"`
	Color  string     `json:"color,omitempty"`
	Values []*float64 `json:"values"`
}

type relationship struct {
	ID     string `xml:"Id,attr"`
	Type   string `xml:"Type,attr"`
	Target string `xml:"Target,attr"`
	Mode   string `xml:"TargetMode,attr"`
}

type chartPoint struct {
	Index int    `xml:"idx,attr"`
	Value string `xml:"v"`
}

type chartRef struct {
	Formula string       `xml:"f"`
	Numbers []chartPoint `xml:"numCache>pt"`
	Strings []chartPoint `xml:"strCache>pt"`
	Format  string       `xml:"numCache>formatCode"`
}

type chartData struct {
	Value   string       `xml:"v"`
	Numbers chartRef     `xml:"numRef"`
	Strings chartRef     `xml:"strRef"`
	NumLit  []chartPoint `xml:"numLit>pt"`
	StrLit  []chartPoint `xml:"strLit>pt"`
}

type chartSeriesXML struct {
	Name       chartData `xml:"tx"`
	Categories chartData `xml:"cat"`
	Values     chartData `xml:"val"`
	Fill       chartFlag `xml:"spPr>solidFill>srgbClr"`
	Outline    chartFlag `xml:"spPr>ln>solidFill>srgbClr"`
}

type chartTypeXML struct {
	XMLName   xml.Name
	Direction chartFlag        `xml:"barDir"`
	Grouping  chartFlag        `xml:"grouping"`
	Series    []chartSeriesXML `xml:"ser"`
}

type chartFlag struct {
	Value string `xml:"val,attr"`
}

func (p *Preview) readWorkbookCharts(ctx context.Context, pkg officePackage, book *excelize.File, worksheet string) {
	paths, err := pkg.chartParts(worksheet)
	if err != nil {
		p.ChartsPartial = true
		return
	}
	if len(paths) > maxCharts {
		p.ChartsPartial = true
		paths = paths[:maxCharts]
	}
	lookup := chartLookup{ctx: ctx, book: book, rowsLeft: maxChartLookupRows}
	for _, name := range paths {
		if ctx.Err() != nil {
			return
		}
		chart, partial := p.readChart(pkg, &lookup, name)
		p.ChartsPartial = p.ChartsPartial || partial
		if chart.Kind != "" {
			p.Charts = append(p.Charts, chart)
		}
	}
}

func (p officePackage) decodeXML(name string, output any) error {
	decoder, file, err := p.open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	return decoder.Decode(output)
}

func (p officePackage) links(part string) ([]relationship, error) {
	relPath := path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")
	if part == "" {
		relPath = "_rels/.rels"
	}
	if p.parts[relPath] == nil {
		return nil, nil
	}
	var document struct {
		Links []relationship `xml:"Relationship"`
	}
	if err := p.decodeXML(relPath, &document); err != nil {
		return nil, err
	}
	for i := range document.Links {
		link := &document.Links[i]
		target, err := url.PathUnescape(link.Target)
		if err != nil || target == "" || (link.Mode != "" && link.Mode != "Internal") {
			link.Target = ""
		} else if strings.HasPrefix(target, "/") {
			link.Target = path.Clean(strings.TrimPrefix(target, "/"))
		} else {
			link.Target = path.Join(path.Dir(part), target)
		}
	}
	return document.Links, nil
}

func (p officePackage) sheetPart(sheet string) (relationship, error) {
	workbook := "xl/workbook.xml"
	rootLinks, err := p.links("")
	if err != nil {
		return relationship{}, err
	}
	for _, link := range rootLinks {
		if link.Target != "" && strings.HasSuffix(link.Type, "/officeDocument") {
			workbook = link.Target
			break
		}
	}
	var model struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			ID   string `xml:"id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := p.decodeXML(workbook, &model); err != nil {
		return relationship{}, err
	}
	var id string
	for _, entry := range model.Sheets {
		if entry.Name == sheet {
			id = entry.ID
			break
		}
	}
	if id == "" {
		return relationship{}, ErrSheet
	}
	workbookLinks, err := p.links(workbook)
	if err != nil {
		return relationship{}, err
	}
	for _, worksheet := range workbookLinks {
		if worksheet.ID == id && worksheet.Target != "" {
			return worksheet, nil
		}
	}
	return relationship{}, ErrSheet
}

func (p officePackage) chartParts(worksheet string) ([]string, error) {
	drawings, err := p.links(worksheet)
	if err != nil {
		return nil, err
	}
	var charts []string
	var drawingCount int
	for _, drawing := range drawings {
		if drawing.Target == "" || !strings.HasSuffix(drawing.Type, "/drawing") {
			continue
		}
		drawingCount++
		if drawingCount > maxCharts {
			return nil, ErrTooLarge
		}
		links, err := p.links(drawing.Target)
		if err != nil {
			return nil, err
		}
		for _, chart := range links {
			if chart.Target != "" && strings.HasSuffix(chart.Type, "/chart") {
				charts = append(charts, chart.Target)
				if len(charts) > maxCharts {
					return charts, nil
				}
			}
		}
	}
	return charts, nil
}

func (p *Preview) readChart(pkg officePackage, lookup *chartLookup, name string) (WorkbookChart, bool) {
	var document struct {
		Title []string `xml:"chart>title>tx>rich>p>r>t"`
		Plot  struct {
			Axis struct {
				Format string `xml:"formatCode,attr"`
			} `xml:"valAx>numFmt"`
			Types []chartTypeXML `xml:",any"`
		} `xml:"chart>plotArea"`
	}
	if err := pkg.decodeXML(name, &document); err != nil {
		return WorkbookChart{}, true
	}
	result := WorkbookChart{Title: p.clip(strings.Join(document.Title, " "), 256)}
	var partial bool
	for _, plot := range document.Plot.Types {
		if !strings.HasSuffix(plot.XMLName.Local, "Chart") {
			continue
		}
		kind := plot.kind()
		if kind == "" || result.Kind != "" {
			partial = true
			continue
		}
		result.Kind = kind
		result.Stacked = plot.Grouping.Value == "stacked"
		if len(plot.Series) > maxChartSeries {
			partial = true
			plot.Series = plot.Series[:maxChartSeries]
		}
		for _, series := range plot.Series {
			legend, legendPartial := lookup.strings(series.Name)
			var seriesName string
			if len(legend) > 0 {
				seriesName = p.clip(legend[0], 128)
			}
			categories, values, dataPartial := lookup.seriesPoints(series.Categories, series.Values)
			partial = partial || legendPartial || dataPartial
			if len(values) == 0 {
				partial = true
				continue
			}
			for len(result.Labels) < max(len(categories), len(values)) {
				result.Labels = append(result.Labels, "")
			}
			for i, label := range categories {
				if result.Labels[i] == "" {
					result.Labels[i] = p.clip(label, 128)
				}
			}
			result.Series = append(result.Series, ChartSeries{
				Name: seriesName, Color: previewColor(firstNonBlank(series.Fill.Value, series.Outline.Value)), Values: values,
			})
			if result.ValueFormat == "" && result.Currency == "" {
				format := firstNonBlank(document.Plot.Axis.Format, series.Values.Numbers.Format)
				result.ValueFormat, result.Currency, result.CurrencySuffix = chartValueFormat(format)
				if result.Currency != "" || result.ValueFormat == "percent" {
					result.FractionDigits = chartFractionDigits(format)
				}
			}
		}
	}
	if len(result.Series) == 0 {
		return WorkbookChart{}, true
	}
	for i, label := range result.Labels {
		if label == "" {
			result.Labels[i] = strconv.Itoa(i + 1)
		}
	}
	return result, partial
}

func (p chartTypeXML) kind() string {
	if p.Grouping.Value == "percentStacked" {
		return ""
	}
	switch p.XMLName.Local {
	case "barChart":
		if p.Direction.Value == "bar" {
			return "horizontal-bar"
		}
		return "bar"
	case "lineChart":
		return "line"
	case "areaChart":
		return "area"
	case "pieChart":
		return "pie"
	case "doughnutChart":
		return "doughnut"
	default:
		return ""
	}
}

func chartValueFormat(format string) (kind, currency string, suffix bool) {
	quoted, escaped, number := false, false, false
	for len(format) > 0 {
		if !quoted && !escaped && format[0] == '[' {
			if end := strings.IndexByte(format, ']'); end > 0 {
				if symbol, ok := strings.CutPrefix(format[1:end], "$"); ok && currency == "" {
					symbol, _, _ = strings.Cut(symbol, "-")
					if len(symbol) <= 12 && strings.IndexFunc(symbol, unicode.IsControl) == -1 {
						currency, suffix = symbol, number
					}
				}
				format = format[end+1:]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(format)
		format = format[size:]
		if unicode.Is(unicode.Sc, r) && currency == "" {
			currency, suffix = string(r), number
		}
		if escaped {
			escaped = false
			continue
		}
		if r == '"' {
			quoted = !quoted
		} else if !quoted {
			switch r {
			case ';':
				return kind, currency, suffix
			case '\\', '_', '*':
				escaped = true
			case '%':
				kind = "percent"
			case '0', '#', '?':
				number = true
			}
		}
	}
	return kind, currency, suffix
}

func chartFractionDigits(format string) *ChartFractionDigits {
	var digits ChartFractionDigits
	var quoted, bracketed, escaped, number, fraction bool
	for _, token := range format {
		if escaped {
			escaped = false
			continue
		}
		if token == '"' && !bracketed {
			quoted = !quoted
		}
		if quoted || token == '"' {
			continue
		}
		switch token {
		case '[':
			bracketed = true
		case ']':
			bracketed = false
		}
		if bracketed {
			continue
		}
		switch token {
		case ';', 'E', 'e':
			if number {
				return &digits
			}
			if token == ';' {
				return nil
			}
		case '\\', '_', '*':
			escaped = true
		case '.':
			fraction = true
		case '0', '#', '?':
			number = true
			if fraction && digits.Maximum < 15 {
				digits.Maximum++
				if token == '0' {
					digits.Minimum = digits.Maximum
				}
			}
		}
	}
	if number {
		return &digits
	}
	return nil
}

func firstNonBlank(first, second string) string {
	if first != "" {
		return first
	}
	return second
}

func (l *chartLookup) strings(data chartData) ([]string, bool) {
	if data.Value != "" {
		return []string{data.Value}, false
	}
	formula := firstNonBlank(data.Strings.Formula, data.Numbers.Formula)
	values, partial := l.readRange(formula, false)
	if len(values) != 0 {
		return values, partial
	}
	values, cachePartial := chartCache(data.Strings.Strings, data.Numbers.Numbers, data.StrLit, data.NumLit)
	return values, cachePartial || len(values) == 0 && partial
}

func (l *chartLookup) seriesPoints(categories, data chartData) ([]string, []*float64, bool) {
	categoryFormula := firstNonBlank(categories.Strings.Formula, categories.Numbers.Formula)
	cachedLabels, labelsPartial := chartCache(categories.Strings.Strings, categories.Numbers.Numbers, categories.StrLit, categories.NumLit)
	if categories.Value != "" {
		cachedLabels = []string{categories.Value}
	}
	cachedNumbers, numbersPartial := chartCache(data.Numbers.Numbers, data.NumLit)
	cachedValues := parseChartNumbers(cachedNumbers)
	if len(cachedValues) > 0 && (categoryFormula == "" || chartLabelsCoverValues(cachedLabels, cachedValues)) {
		return cachedLabels, cachedValues, labelsPartial || numbersPartial
	}
	// Chart literals are authoritative. Formula caches and worksheet cells can
	// represent different snapshots, so keep their labels and values together.
	labels, liveLabelsPartial := l.readRange(categoryFormula, false)
	if categoryFormula == "" {
		labels, liveLabelsPartial = cachedLabels, labelsPartial
	}
	values, liveNumbersPartial := cachedValues, numbersPartial
	if data.Numbers.Formula != "" {
		numbers, partial := l.readRange(data.Numbers.Formula, true)
		values, liveNumbersPartial = parseChartNumbers(numbers), partial
	}
	if len(cachedValues) > 0 && (liveLabelsPartial || liveNumbersPartial ||
		!chartLabelsCoverValues(labels, values) || !chartValuesCoverCache(values, cachedValues)) {
		return cachedLabels, cachedValues, true
	}
	if len(values) > 0 && (len(labels) > 0 || len(cachedValues) == 0) {
		return labels, values, liveLabelsPartial || liveNumbersPartial || categoryFormula != "" && len(labels) == 0
	}
	// Keep saved values when their worksheet range is unavailable. Generic
	// labels are safer than labeling older cached values with current cells.
	return cachedLabels, cachedValues, true
}

func chartLabelsCoverValues(labels []string, values []*float64) bool {
	for index, value := range values {
		if value != nil && (index >= len(labels) || labels[index] == "") {
			return false
		}
	}
	return true
}

func chartValuesCoverCache(values, cached []*float64) bool {
	for index, value := range cached {
		if value != nil && (index >= len(values) || values[index] == nil) {
			return false
		}
	}
	return true
}

func parseChartNumbers(values []string) []*float64 {
	if len(values) == 0 {
		return nil
	}
	parsed := make([]*float64, len(values))
	var hasNumbers bool
	for i, v := range values {
		if number, err := strconv.ParseFloat(v, 64); err == nil && !math.IsInf(number, 0) && !math.IsNaN(number) {
			parsed[i] = &number
			hasNumbers = true
		}
	}
	if !hasNumbers {
		return nil
	}
	return parsed
}

func chartCache(caches ...[]chartPoint) ([]string, bool) {
	for _, cache := range caches {
		if len(cache) == 0 {
			continue
		}
		var values []string
		var partial bool
		for _, point := range cache {
			if point.Index < 0 || point.Index >= maxChartPoints {
				partial = true
				continue
			}
			for len(values) <= point.Index {
				values = append(values, "")
			}
			values[point.Index] = point.Value
		}
		return values, partial
	}
	return nil, false
}

func (l *chartLookup) readRange(formula string, raw bool) ([]string, bool) {
	split := strings.LastIndexByte(formula, '!')
	if split < 1 || strings.ContainsAny(formula[:split], "[]") {
		return nil, false
	}
	sheet := strings.TrimPrefix(formula[:split], "=")
	if strings.HasPrefix(sheet, "'") && strings.HasSuffix(sheet, "'") {
		sheet = strings.ReplaceAll(sheet[1:len(sheet)-1], "''", "'")
	}
	start, end, rangeRef := strings.Cut(strings.ReplaceAll(formula[split+1:], "$", ""), ":")
	if !rangeRef {
		end = start
	}
	firstCol, firstRow, startErr := excelize.CellNameToCoordinates(start)
	lastCol, lastRow, endErr := excelize.CellNameToCoordinates(end)
	if startErr != nil || endErr != nil || firstCol > lastCol || firstRow > lastRow || (firstCol != lastCol && firstRow != lastRow) {
		return nil, false
	}
	count := max(lastCol-firstCol, lastRow-firstRow) + 1
	limit := min(firstRow+maxChartPoints-1, lastRow)
	if limit > l.rowsLeft || l.ctx.Err() != nil {
		return nil, true
	}
	l.rowsLeft -= limit
	rows, err := l.book.Rows(sheet)
	if err != nil {
		return nil, true
	}
	defer rows.Close()
	values := make([]string, min(count, maxChartPoints))
	for row := 1; row <= limit && rows.Next(); row++ {
		if l.ctx.Err() != nil {
			return nil, true
		}
		if row < firstRow {
			continue
		}
		cells, err := rows.Columns(excelize.Options{RawCellValue: raw})
		if err != nil {
			return nil, true
		}
		if firstCol != lastCol {
			if firstCol <= len(cells) {
				copy(values, cells[firstCol-1:])
			}
		} else if firstCol <= len(cells) {
			values[row-firstRow] = cells[firstCol-1]
		}
	}
	return values, count > maxChartPoints || rows.Error() != nil
}
