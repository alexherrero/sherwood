package research

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/shopspring/decimal"
)

// FileVersion is the version of the research file "sherwood fetch-bars"
// writes beside each stock's bars and "sherwood backtest" reads.
const FileVersion = 1

// FileSuffix ends a research file's name: <SYMBOL>.research.json.
const FileSuffix = ".research.json"

// file is a research file's JSON shape. Dates are YYYY-MM-DD and numbers
// are decimal strings.
type file struct {
	Version       int         `json:"version"`
	Symbol        string      `json:"symbol"`
	DividendsFrom string      `json:"dividends_from"`
	Dividends     []fileEvent `json:"dividends"`
	Splits        []fileEvent `json:"splits"`
	Company       *fileCo     `json:"company"`
	// NoFacts says why there are no SEC facts, when there are none.
	NoFacts string     `json:"no_facts"`
	Facts   []fileFact `json:"facts"`
}

type fileEvent struct {
	Date  string `json:"date"`
	Value string `json:"value"`
}

type fileCo struct {
	CIK  int64  `json:"cik"`
	Name string `json:"name"`
}

type fileFact struct {
	Concept string `json:"concept"`
	Unit    string `json:"unit"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Value   string `json:"value"`
	Form    string `json:"form"`
	Filed   string `json:"filed"`
}

func dayText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

// WriteFile writes d as a research file. SEC.Detail is kept as the reason
// there are no facts.
func WriteFile(w io.Writer, d *Data) error {
	f := file{Version: FileVersion, Symbol: d.Symbol, DividendsFrom: dayText(d.DividendsFrom),
		Dividends: []fileEvent{}, Splits: []fileEvent{}, Facts: []fileFact{}}
	for _, x := range d.Dividends {
		f.Dividends = append(f.Dividends, fileEvent{Date: dayText(x.ExDate), Value: x.Amount.String()})
	}
	for _, x := range d.Splits {
		f.Splits = append(f.Splits, fileEvent{Date: dayText(x.ExDate), Value: x.Factor.String()})
	}
	if d.Company != nil {
		f.Company = &fileCo{CIK: d.Company.CIK, Name: d.Company.Name}
	}
	if len(d.Facts) == 0 {
		f.NoFacts = d.SEC.Detail
	}
	for _, x := range d.Facts {
		f.Facts = append(f.Facts, fileFact{Concept: x.Concept, Unit: x.Unit, Start: dayText(x.Start), End: dayText(x.End),
			Value: x.Value.String(), Form: x.Form, Filed: dayText(x.Filed)})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	return enc.Encode(f)
}

// ReadFile reads a research file for symbol. Its facts' concepts, units
// and forms must be ones sherwood keeps, and every date and number must
// parse.
func ReadFile(symbol string, r io.Reader) (*Data, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxFactsBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFactsBody {
		return nil, fmt.Errorf("%s: the research file is too large", symbol)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var f file
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: reading the research file: %w", symbol, err)
	}
	bad := func(what string, err error) error { return fmt.Errorf("%s: research file: %s: %w", symbol, what, err) }
	switch {
	case f.Version != FileVersion:
		return nil, fmt.Errorf("%s: research file version %d, want %d", symbol, f.Version, FileVersion)
	case f.Symbol != symbol:
		return nil, fmt.Errorf("%s: the research file is for %q", symbol, f.Symbol)
	}
	d := &Data{Symbol: symbol, SEC: Status{Outcome: Stored}}
	if f.DividendsFrom != "" {
		if d.DividendsFrom, err = parseDay(f.DividendsFrom); err != nil {
			return nil, bad("dividends_from", err)
		}
	}
	event := func(e fileEvent) (time.Time, decimal.Decimal, error) {
		t, v, err := dayAndNumber(e.Date, e.Value)
		if err == nil && !v.IsPositive() {
			err = fmt.Errorf("%s is not above zero", e.Value)
		}
		return t, v, err
	}
	for _, e := range f.Dividends {
		t, v, err := event(e)
		if err != nil {
			return nil, bad("dividend", err)
		}
		d.Dividends = append(d.Dividends, Dividend{ExDate: t, Amount: v})
	}
	for _, e := range f.Splits {
		t, v, err := event(e)
		if err != nil {
			return nil, bad("split", err)
		}
		d.Splits = append(d.Splits, Split{ExDate: t, Factor: v})
	}
	for i := 1; i < len(d.Dividends); i++ {
		if !d.Dividends[i].ExDate.After(d.Dividends[i-1].ExDate) {
			return nil, bad("dividends", fmt.Errorf("not in date order at %s", dayText(d.Dividends[i].ExDate)))
		}
	}
	if f.Company != nil {
		if f.Company.CIK <= 0 {
			return nil, bad("company", fmt.Errorf("cik %d", f.Company.CIK))
		}
		d.Company = &Company{CIK: f.Company.CIK, Name: f.Company.Name}
	}
	keep := map[string]bool{}
	for _, c := range Concepts() {
		keep[c] = true
	}
	for _, x := range f.Facts {
		if !keep[x.Concept] || !slices.Contains(units, x.Unit) || !slices.Contains(forms, x.Form) {
			return nil, bad("fact", fmt.Errorf("%s in %s on form %s is not one sherwood reads", x.Concept, x.Unit, x.Form))
		}
		ft := Fact{Concept: x.Concept, Unit: x.Unit, Form: x.Form}
		if x.Start != "" {
			if ft.Start, err = parseDay(x.Start); err != nil {
				return nil, bad("fact start", err)
			}
		}
		if ft.End, err = parseDay(x.End); err != nil {
			return nil, bad("fact end", err)
		}
		if ft.Filed, err = parseDay(x.Filed); err != nil {
			return nil, bad("fact filed", err)
		}
		if ft.Value, err = decimal.NewFromString(x.Value); err != nil {
			return nil, bad("fact value", err)
		}
		d.Facts = append(d.Facts, ft)
	}
	if len(d.Facts) == 0 {
		d.SEC = Status{Outcome: NotCovered, Detail: f.NoFacts}
		if f.NoFacts == "" {
			d.SEC.Detail = "the research file holds none"
		}
	}
	if len(d.Facts) > 0 && d.Company == nil {
		return nil, bad("company", fmt.Errorf("facts without a company"))
	}
	return d, nil
}
